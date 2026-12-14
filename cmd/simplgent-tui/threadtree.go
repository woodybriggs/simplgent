package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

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
// one — the titles map is keyed by root ID): a live row reads the titles
// map first with the persisted title as fallback, while a dormant row
// reads the persisted title first because it never emits title events
// (so the map can only be stale for it).
// Running is decided by shareStatus, never re-derived here. Updated and
// Messages come from the persisted listing when the row has one and are
// zero for a live-only thread. Dormant marks a store-only thread: one the
// ThreadManager has never tracked, so this process has not resumed it and
// it can never be Running.
type threadRow struct {
	ID       string
	Agent    string
	Title    string
	Running  bool
	Depth    int
	Updated  time.Time
	Messages int
	Dormant  bool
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
// stored is the persisted root-thread listing (System.ListThreads): IDs
// present only there render as dormant rows, which is what folds disk
// threads this process never resumed into the sidebar. Roots order by
// Updated desc (stable, so equal or unknown timestamps keep ID order).
// hidden is the set of thread IDs dropped from the sidebar (finished
// delegated children); nil is fine, it applies to live and persisted
// rows alike, and the viewed root is never dropped.
func buildThreadRows(threads []*simplgent.ManagedThread, stored []simplgent.ThreadInfo, currentRoot string, titles map[string]string, hidden map[string]bool) []threadRow {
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
	// The persisted listing supplies roots the ThreadManager never saw.
	// Same hidden rule as live threads; a duplicate ID keeps the live
	// entry (it carries Agent/ParentID) and only borrows the persisted
	// metadata below.
	storedByID := make(map[string]simplgent.ThreadInfo, len(stored))
	for _, ti := range stored {
		if ti.ID == "" || hidden[ti.ID] && ti.ID != currentRoot {
			continue
		}
		if _, dup := storedByID[ti.ID]; dup {
			continue
		}
		storedByID[ti.ID] = ti
	}
	ids := make([]string, 0, len(byID)+len(storedByID))
	for id := range byID {
		ids = append(ids, id)
	}
	for id := range storedByID {
		if _, live := byID[id]; !live {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	// Link children under parents that exist in the store; anything else
	// is root-level, which is what keeps an orphaned root visible.
	kids := make(map[string][]string, len(ids))
	var roots []string
	for _, id := range ids {
		if mt, live := byID[id]; live {
			p := mt.ParentID
			if p != "" && p != id {
				if _, parent := byID[p]; parent {
					kids[p] = append(kids[p], id)
					continue
				}
			}
		}
		roots = append(roots, id)
	}
	// Most recent first, so the newest conversation tops the sidebar
	// (the same recency `--continue` follows); the stable sort leaves
	// ties (equal or unknown timestamps) in ID order.
	sort.SliceStable(roots, func(i, j int) bool {
		return storedByID[roots[i]].Updated.After(storedByID[roots[j]].Updated)
	})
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
		row := threadRow{ID: id, Depth: depth}
		if mt, live := byID[id]; live {
			row.Agent = mt.Agent
			row.Running = running[id]
		} else {
			row.Dormant = true // persisted only: never tracked, never running
		}
		if ti, ok := storedByID[id]; ok {
			row.Updated = ti.Updated
			row.Messages = ti.Messages
		}
		// Precedence differs by row kind. A dormant row never emits
		// thread_title_update events, so the titles map can only be
		// stale for it — the persisted title wins. A live row reads the
		// map first (events patch it) and falls back to the persisted
		// title for roots the map has not caught up with yet.
		if row.Dormant {
			row.Title = storedByID[id].Title
		} else {
			row.Title = titles[id]
			if row.Title == "" {
				row.Title = storedByID[id].Title
			}
		}
		rows = append(rows, row)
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

// leftPad is how many rows of context leftWindow tries to keep visible
// above and below the selection when the list is longer than the panel.
const leftPad = 2

// relTime formats a timestamp for the sidebar's width-constrained row
// metadata: "now", "5m", "3h", "2d", then an absolute "Jan 2" past a
// week. No "ago" word — a root row has at most 15 cells for decorations
// (9 at the typical innerW=24) and every one of them goes to
// information. One definition, living in this pure file, so every
// sidebar row reads time the same way.
func relTime(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return t.Format("Jan 2")
}

// leftWindow returns the scroll offset that keeps row sel visible in a
// window of h rows out of n total, preferring to keep at least leftPad
// rows of context around the selection when the list is long enough.
// prev is the previous offset: the window only moves as far as needed, so
// scrolling does not jump when the selection stays visible. Offsets are
// clamped to [0, n-h] so a shrinking list can never leave the window past
// the end; a list that fits (n <= h) always scrolls to the top.
func leftWindow(n, sel, h, prev int) int {
	if n <= h || h <= 0 {
		return 0
	}
	maxOff := n - h
	off := min(max(prev, 0), maxOff)
	if sel-leftPad < off {
		off = max(sel-leftPad, 0)
	} else if sel+leftPad > off+h-1 {
		off = min(sel+leftPad-(h-1), maxOff)
	}
	return min(max(off, 0), maxOff)
}

// threadTreeMarks names the three row decorations: sel is the ↑↓
// navigation anchor (accent "▸ " prefix), current is the thread this view
// is on (accent agent name plus a faint "· current" suffix), and attached
// is the thread whose turn this view streams — marked with a faint
// "· live" suffix when it differs from current. current and attached are
// mutually exclusive suffixes: a row never carries both.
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
		switch {
		case r.Running:
			dot = dotRun.Render(spinnerFrames[(frame+i)%len(spinnerFrames)])
		case r.Dormant:
			// Store-only row: this process never tracked the thread, so
			// it gets a hollow marker instead of the filled idle dot —
			// dormant and idle-live read apart at a glance.
			dot = faintStyle.Render("○")
		default:
			dot = dimStyle.Render("•")
		}
		// Prefix display width is 2 for both "▸ " and "  " (the triangle
		// is a single cell), so the name budget stays stable while the
		// selection moves.
		prefix := "  "
		if r.ID == marks.sel {
			prefix = nameSel.Render("▸ ")
		}
		// The viewed row reads "· current"; any other attached row (the
		// turn this view streams from a different thread) reads "· live".
		suffix := ""
		switch {
		case r.ID == marks.current:
			suffix = faintStyle.Render(" · current")
		case r.ID == marks.attached:
			suffix = faintStyle.Render(" · live")
		}
		// Sidebar metadata: relative update time and message count, faint,
		// on every row the persisted listing knows — dormant rows
		// included. Compact by necessity: " · 3h·12" is 8 cells, inside
		// the ≤9-cell decorations budget at the typical innerW=24 (11
		// cells fixed overhead, 4 reserved for the name) — the old
		// " · 3h ago · 12 msgs" (17–19 cells) never fit there. Zero
		// values never render: a live row not yet on disk (zero Updated)
		// gets no suffix at all — nothing truthful to show — and a dated
		// row with no messages reads " · 3h", never "·0".
		meta := ""
		if !r.Updated.IsZero() {
			meta = " · " + relTime(r.Updated)
			if r.Messages > 0 {
				meta += fmt.Sprintf("·%d", r.Messages)
			}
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
		// indent + prefix + dot + space + name + space + 6-char ID + meta +
		// live suffix. lipgloss.Width (not len) measures the styled pieces —
		// ANSI bytes are not cells — so the budget is the real display
		// width and long titles truncate into the space the suffixes leave.
		fixedW := lipgloss.Width(indent) + 2 + 1 + 1 + 1 + 6
		// Decorations yield to the title: a panel too narrow for the
		// metadata plus a 4-cell name drops the metadata first, then the
		// current/live suffix — the title is the row's point, so a
		// narrow panel keeps a readable name instead of a 1-cell stub.
		if lipgloss.Width(meta) > max(innerW-fixedW-4-lipgloss.Width(suffix), 0) {
			meta = ""
		}
		if lipgloss.Width(suffix) > max(innerW-fixedW-4-lipgloss.Width(meta), 0) {
			suffix = ""
		}
		nameW := innerW - fixedW - lipgloss.Width(meta) - lipgloss.Width(suffix)
		name = wrapOneLine(name, max(nameW, 1))
		styled := nameStyle.Render(name)
		if r.ID == marks.current {
			styled = nameCurrent.Render(name)
		}
		if r.ID == marks.sel {
			styled = nameSel.Render(name)
		}
		id := faintStyle.Render(r.ID[:min(6, len(r.ID))])
		lines = append(lines, indent+prefix+dot+" "+styled+" "+id+faintStyle.Render(meta)+suffix)
	}
	return lines
}

// threadRows assembles the tree the left panel needs: every thread the
// ThreadManager tracks, plus every persisted root from the cached
// System.ListThreads listing, plus the viewed root when it is not tracked —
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
	// m.storedThreads is the 400ms-poll cache: no store I/O on render.
	return buildThreadRows(threads, m.storedThreads, root, m.titles, m.hidden)
}
