package main

import (
	"encoding/json"
	"strings"

	"simplgent"

	"github.com/charmbracelet/lipgloss"
)

// --- Sidebar sections (plan 2445e040) ---
//
// The sidebar is a generic list of markdown sections pushed by tools via
// the Lua `sidebar` module, plus the derived delegates list. The whole
// panel travels as one snapshot — {"sections":[{tool,markdown}],
// "delegates":[{id,agent,status}]} — on both transports: sidebar_update
// (push, after a tool call) and GetSidebarSnapshot (400ms poll reconcile).
// Everything in this file is pure so sections_test.go can exercise it
// without a live TUI.

// sidebarSection is one tool's markdown for the viewed root thread.
type sidebarSection struct {
	Tool     string `json:"tool"`
	Markdown string `json:"markdown"`
}

// sidebarDelegate is one child thread of the viewed root, derived at read
// time by core from the ThreadManager (never stored).
type sidebarDelegate struct {
	ID     string `json:"id"`
	Agent  string `json:"agent"`
	Status string `json:"status"`
}

// sidebarSnapshot is the sidebar_update payload: the whole panel keyed to
// the root thread. Sections arrive sorted by tool name, delegates by ID.
type sidebarSnapshot struct {
	Sections  []sidebarSection  `json:"sections"`
	Delegates []sidebarDelegate `json:"delegates"`
}

// parseSidebarSnapshot decodes a snapshot payload. "" is the empty sidebar
// (core returns it when there are no sections and no delegates) and parses
// to empty state; a malformed payload errors so callers keep the last good
// state instead of blanking the panel.
func parseSidebarSnapshot(raw string) (sidebarSnapshot, error) {
	if raw == "" {
		return sidebarSnapshot{}, nil
	}
	var snap sidebarSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return sidebarSnapshot{}, err
	}
	return snap, nil
}

// sectionHeader renders one section's title line: the tool that produced
// it, dim so the markdown body below carries the visual weight.
func sectionHeader(tool string, width int) string {
	return dimStyle.Render(wrapOneLine("▸ "+tool, width))
}

// buildSidebarLines assembles the panel body: every section rendered as
// markdown (clipped later to the panel height — tools should keep their
// sections concise), then the running delegates — selID, when non-empty,
// marks the selected row — then the empty states. `frame` drives the
// delegate spinners.
func buildSidebarLines(snap sidebarSnapshot, innerW, frame int, selID string) []string {
	var lines []string
	for _, sec := range snap.Sections {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, sectionHeader(sec.Tool, innerW))
		if md := renderMarkdown(sec.Markdown, innerW); md != "" {
			lines = append(lines, strings.Split(md, "\n")...)
		}
	}

	// Delegates: running child threads only — finished work lives in the
	// transcript, not the panel.
	var delegates []string
	for i, d := range snap.Delegates {
		if d.Status != string(simplgent.StatusRunning) {
			continue
		}
		dot := lipgloss.NewStyle().Foreground(lipgloss.Color(colGreen)).Render(spinnerFrames[(frame+i*3)%len(spinnerFrames)])
		name := wrapOneLine(d.Agent, innerW-4)
		id := faintStyle.Render(d.ID[:min(6, len(d.ID))])
		row := dot + " " + lipgloss.NewStyle().Foreground(lipgloss.Color(colPink)).Render(name)
		if d.ID == selID {
			row = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colAccent2)).Render("▸ ") + row
		} else {
			row = "  " + row
		}
		delegates = append(delegates, row, "    "+id)
	}
	switch {
	case len(delegates) > 0 && len(lines) > 0:
		lines = append(lines, faintStyle.Render(strings.Repeat("─", innerW)), dimStyle.Render("delegates"))
		lines = append(lines, delegates...)
	case len(delegates) > 0:
		lines = append(lines, delegates...)
	case len(lines) == 0:
		lines = append(lines, "", dimStyle.Render("sidebar is empty"),
			faintStyle.Render("tools render sections here"))
	default:
		lines = append(lines, faintStyle.Render("no active delegates"))
	}
	return lines
}
