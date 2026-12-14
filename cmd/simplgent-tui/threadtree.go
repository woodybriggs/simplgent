package main

import (
	"sort"
	"strings"

	"simplgent"

	"github.com/charmbracelet/lipgloss"
)

// --- Left THREADS sidebar: the thread tree ---
//
// The left panel lists every thread the ThreadManager knows as a tree:
// roots at the top (the viewed root first), children nested under their
// parent, arbitrarily deep. Everything in this file is pure — the model
// supplies the thread list and the anchors — so threadtree_test.go can
// exercise it without a live TUI.

// threadRow is one row of the thread tree: identity, display depth and
// running state. Title is the root's sidebar title (children never have
// one — the titles map is keyed by root ID). Running is decided by
// shareStatus, never re-derived here.
type threadRow struct {
	ID      string
	Agent   string
	Title   string
	Running bool
	Depth   int
}

// shareStatus is the single source of truth for the sidebar's running
// dots: the set of thread IDs currently running, one pass over the thread
// store. It folds the three former row builders — sidebarDelegates (the
// root, via ThreadBusy), runningDelegates (children, via snapshot status
// strings) and runningPeerRoots (peers, via the store) — into one place,
// so a running peer root and a running child can never disagree about
// their dot.
func shareStatus(threads []*simplgent.ManagedThread) map[string]bool {
	running := make(map[string]bool, len(threads))
	for _, mt := range threads {
		if mt != nil && mt.Status == simplgent.StatusRunning {
			running[mt.ID] = true
		}
	}
	return running
}

// buildThreadRows flattens the thread store into display rows: roots
// first — the viewed root leads so the current conversation is always at
// the top — then each root's children recursively, indented one level per
// hop. Children sort by ID like the rest of the sidebar so the order is
// deterministic. An orphan (its parent missing from the store) stays
// visible as its own root-level row, and a duplicate ID keeps the first
// entry so a synthesized row never masks the store's. titles is the root
// ID → sidebar title map; a nil map (no titles loaded yet) is fine —
// rows just render their agent name.
// hidden is the set of thread IDs dropped from the sidebar (finished
// delegated children); nil is fine. A hidden thread's children fall back
// to root-level orphan rows, and the viewed root is never dropped.
func buildThreadRows(threads []*simplgent.ManagedThread, currentRoot string, titles map[string]string, hidden map[string]bool) []threadRow {
	running := shareStatus(threads)

	byID := make(map[string]*simplgent.ManagedThread, len(threads))
	for _, mt := range threads {
		if mt == nil || mt.ID == "" {
			continue
		}
		// Hidden threads (finished delegated children) never render;
		// the viewed root is never dropped.
		if hidden[mt.ID] && mt.ID != currentRoot {
			continue
		}
		if _, dup := byID[mt.ID]; dup {
			continue
		}
		byID[mt.ID] = mt
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	// Link children under parents that exist in the store; anything else
	// is root-level, which is what keeps an orphaned root visible.
	kids := make(map[string][]string, len(ids))
	var roots []string
	for _, id := range ids {
		p := byID[id].ParentID
		if p != "" && p != id {
			if _, ok := byID[p]; ok {
				kids[p] = append(kids[p], id)
				continue
			}
		}
		roots = append(roots, id)
	}
	// The viewed root leads; the rest stay sorted by ID.
	if currentRoot != "" {
		for i, id := range roots {
			if id == currentRoot {
				roots = append(roots[:i], roots[i+1:]...)
				roots = append([]string{id}, roots...)
				break
			}
		}
	}

	var rows []threadRow
	visited := make(map[string]bool, len(ids))
	var walk func(id string, depth int)
	walk = func(id string, depth int) {
		if visited[id] {
			return
		}
		visited[id] = true
		mt := byID[id]
		rows = append(rows, threadRow{
			ID:      id,
			Agent:   mt.Agent,
			Title:   titles[id],
			Running: running[id],
			Depth:   depth,
		})
		for _, c := range kids[id] {
			walk(c, depth+1)
		}
	}
	for _, id := range roots {
		walk(id, 0)
	}
	// Defensive: a cycle that never reaches a root would otherwise vanish
	// from the panel — surface it as a root-level row instead.
	for _, id := range ids {
		if !visited[id] {
			walk(id, 0)
		}
	}
	return rows
}

// threadTreeMarks names the three row decorations: sel is the ↑↓
// navigation anchor (accent "▸ " prefix), current is the thread this view
// is on (accent agent name), and attached is the thread whose turn this
// view streams — marked with a faint "· live" suffix — when it differs
// from current.
type threadTreeMarks struct {
	sel      string
	current  string
	attached string
}

// buildThreadTreeLines renders the panel body: one line per thread —
// indent, status dot, agent name, faint 6-char ID suffix — with the marks
// applied. Pure, and fed the same rows the ↑↓ navigation walks, so the
// rendered tree and the selection cannot drift apart.
func buildThreadTreeLines(rows []threadRow, marks threadTreeMarks, frame, innerW int) []string {
	if len(rows) == 0 {
		return []string{
			dimStyle.Render("no threads yet"),
			faintStyle.Render("threads appear here as you work"),
		}
	}
	dotRun := lipgloss.NewStyle().Foreground(lipgloss.Color(colGreen))
	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(colPink))
	nameCurrent := lipgloss.NewStyle().Foreground(lipgloss.Color(colAccent2))
	nameSel := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAccent2))

	lines := make([]string, 0, len(rows))
	for i, r := range rows {
		indent := strings.Repeat("  ", r.Depth)
		var dot string
		if r.Running {
			dot = dotRun.Render(spinnerFrames[(frame+i)%len(spinnerFrames)])
		} else {
			dot = dimStyle.Render("•")
		}
		// Prefix display width is 2 for both "▸ " and "  " (the triangle
		// is a single cell), so the name budget stays stable while the
		// selection moves.
		prefix := "  "
		if r.ID == marks.sel {
			prefix = nameSel.Render("▸ ")
		}
		suffix := ""
		if r.ID == marks.attached && r.ID != marks.current {
			suffix = faintStyle.Render(" · live")
		}
		// The root's title is the display name when present — that is
		// what the user calls the conversation; agent name is the
		// fallback for untitled roots and children.
		name := r.Title
		if name == "" {
			name = r.Agent
		}
		if name == "" {
			name = "main"
		}
		// indent + prefix + dot + space + name + space + 6-char ID + suffix
		nameW := innerW - len(indent) - 2 - 1 - 1 - 1 - 6 - len(suffix)
		name = wrapOneLine(name, max(nameW, 1))
		styled := nameStyle.Render(name)
		if r.ID == marks.current {
			styled = nameCurrent.Render(name)
		}
		if r.ID == marks.sel {
			styled = nameSel.Render(name)
		}
		id := faintStyle.Render(r.ID[:min(6, len(r.ID))])
		lines = append(lines, indent+prefix+dot+" "+styled+" "+id+suffix)
	}
	return lines
}

// threadRows assembles the tree the left panel needs: every thread the
// ThreadManager tracks, plus the viewed root when it is not tracked —
// HandleMessage roots live in the event-log registry and never enter the
// ThreadManager, so without a synthesized row the current conversation
// would be missing from its own tree. A root with no turn in flight reads
// as stopped; busy-ness is the only running signal a HandleMessage root
// has.
func (m *model) threadRows() []threadRow {
	if m.system == nil {
		return nil
	}
	threads := m.system.Threads().All()
	root := m.rootOf(m.threadID)
	if m.threadID != "" && root != "" {
		tracked := false
		for _, mt := range threads {
			if mt.ID == root {
				tracked = true
				break
			}
		}
		if !tracked {
			status := simplgent.StatusStopped
			if m.system.ThreadBusy(root) {
				status = simplgent.StatusRunning
			}
			agent := m.agent
			if agent == "" {
				agent = "main"
			}
			threads = append(threads, &simplgent.ManagedThread{ID: root, Agent: agent, Status: status})
		}
	}
	return buildThreadRows(threads, root, m.titles, m.hidden)
}
