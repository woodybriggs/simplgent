package main

import (
	"strings"
	"testing"

	"simplgent"
)

func TestParsePlanSnapshot(t *testing.T) {
	if _, err := parsePlanSnapshot(`{bad json`); err == nil {
		t.Fatal("malformed snapshot must error so callers keep last good state")
	}
	snap, err := parsePlanSnapshot(`{"plan":{"id":"t1","title":"Ship","owner_thread_id":"t1","status":"active"},"tasks":[` +
		`{"id":"t1.0","title":"one","status":"pending"},` +
		`{"id":"t1.1","title":"two","status":"done"}]}`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if snap.Plan == nil || snap.Plan.ID != "t1" || snap.Plan.OwnerThreadID != "t1" || len(snap.Tasks) != 2 {
		t.Fatalf("bad snapshot: %+v", snap)
	}
	// Payload without a plan (feature off / no board) parses to empty state.
	snap, err = parsePlanSnapshot(`{}`)
	if err != nil || snap.Plan != nil || len(snap.Tasks) != 0 {
		t.Fatalf("empty payload: snap=%+v err=%v", snap, err)
	}
}

func TestBuildPlanRows(t *testing.T) {
	tasks := []simplgent.Task{{ID: "t.0"}, {ID: "t.1"}}
	delegates := []taskEntry{{id: "t.1", agent: "worker"}}
	rows := buildPlanRows(tasks, delegates)
	if len(rows) != 3 {
		t.Fatalf("want 3 rows, got %d", len(rows))
	}
	if rows[0].kind != rowTask || rows[0].id != "t.0" {
		t.Fatalf("task rows come first: %+v", rows[0])
	}
	if rows[2].kind != rowDelegate || rows[2].id != "t.1" || rows[2].agent != "worker" {
		t.Fatalf("delegates come last: %+v", rows[2])
	}
}

func TestTaskGlyph(t *testing.T) {
	cases := []struct{ status, assignee, want string }{
		{simplgent.TaskPending, "", "·"},
		{simplgent.TaskInProgress, "", "▶"},
		{simplgent.TaskInProgress, "t.1", "⏸"}, // claimed reads amber
		{simplgent.TaskDone, "", "✓"},
		{simplgent.TaskFailed, "", "✗"},
		{simplgent.TaskBlocked, "", "⊘"},
		{simplgent.TaskCancelled, "", "⊘"},
		{"unknown", "", "·"},
	}
	for _, c := range cases {
		got, _ := taskGlyph(c.status, c.assignee)
		if got != c.want {
			t.Errorf("taskGlyph(%q, %q) = %q, want %q", c.status, c.assignee, got, c.want)
		}
	}
}

func TestPlanProgressAndCurrentTask(t *testing.T) {
	done, total := planProgress([]simplgent.Task{
		{Status: simplgent.TaskDone},
		{Status: simplgent.TaskPending},
		{Status: simplgent.TaskDone},
	})
	if done != 2 || total != 3 {
		t.Fatalf("progress = %d/%d, want 2/3", done, total)
	}
	tasks := []simplgent.Task{
		{ID: "t.0", AssigneeThreadID: "root.a"},
		{ID: "t.1", AssigneeThreadID: "root.b"},
	}
	if got := currentTaskID(tasks, "root.b"); got != "t.1" {
		t.Fatalf("currentTaskID = %q, want t.1", got)
	}
	if got := currentTaskID(tasks, "root"); got != "" {
		t.Fatalf("root has no assigned task, got %q", got)
	}
	if got := currentTaskID(tasks, ""); got != "" {
		t.Fatalf("empty thread must yield empty id, got %q", got)
	}
}

func TestShortThreadID(t *testing.T) {
	if got := shortThreadID("t1.abc123def456"); got != "abc123" {
		t.Fatalf("shortThreadID = %q, want abc123", got)
	}
	if got := shortThreadID("solo"); got != "solo" {
		t.Fatalf("shortThreadID = %q, want solo", got)
	}
}

func TestRenderTaskRow(t *testing.T) {
	row := planRow{id: "t.0", kind: rowTask, task: simplgent.Task{ID: "t.0", Title: "write code", Status: simplgent.TaskPending}}
	got := renderTaskRow(row, 40, rowState{selected: true})
	if !strings.Contains(got, "write code") || !strings.Contains(got, "▸") {
		t.Fatalf("selected row missing marker/title: %q", got)
	}
	// Narrow columns drop the @assignee suffix; wide ones keep it.
	assigned := planRow{id: "t.1", kind: rowTask, task: simplgent.Task{ID: "t.1", Title: "review", Status: simplgent.TaskInProgress, AssigneeThreadID: "root.a1b2c3d"}}
	if got := renderTaskRow(assigned, 20, rowState{}); strings.Contains(got, "@") {
		t.Fatalf("suffix should be dropped below 34 cols: %q", got)
	}
	if got := renderTaskRow(assigned, 40, rowState{}); !strings.Contains(got, "@a1b2c3") {
		t.Fatalf("suffix missing at 40 cols: %q", got)
	}
}

func TestRenderProgressBar(t *testing.T) {
	if got := renderProgressBar(0, 0, 10); got != "" {
		t.Fatalf("zero total must render empty, got %q", got)
	}
	got := renderProgressBar(1, 2, 10)
	if !strings.Contains(got, "█") || !strings.Contains(got, "░") {
		t.Fatalf("half-done bar should mix fills: %q", got)
	}
	if got := renderProgressBar(1, 100, 10); !strings.Contains(got, "█") {
		t.Fatalf("a started plan must show at least one filled cell: %q", got)
	}
}

func TestRenderPlanHeader(t *testing.T) {
	empty := strings.Join(renderPlanHeader("Ship", nil, 40), " ")
	if !strings.Contains(empty, "0/0") || !strings.Contains(empty, "no tasks yet") {
		t.Fatalf("empty plan header: %q", empty)
	}
	all := strings.Join(renderPlanHeader("Ship", []simplgent.Task{
		{Status: simplgent.TaskDone}, {Status: simplgent.TaskDone},
	}, 40), " ")
	if !strings.Contains(all, "2/2") || !strings.Contains(all, "all tasks complete") {
		t.Fatalf("all-done header: %q", all)
	}
	// Progress bar only appears at >= 30 cols.
	narrow := strings.Join(renderPlanHeader("Ship", []simplgent.Task{{Status: simplgent.TaskPending}}, 20), " ")
	if strings.Contains(narrow, "█") {
		t.Fatalf("no bar at narrow width: %q", narrow)
	}
}
