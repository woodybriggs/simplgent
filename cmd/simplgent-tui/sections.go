package main

import (
	"encoding/json"
	"strings"
)

// --- Sidebar sections (plan 2445e040) ---
//
// The sidebar is a generic list of markdown sections pushed by tools via
// the Lua `sidebar` module. The whole panel travels as one snapshot —
// {"sections":[{tool,markdown}]} — on both transports: sidebar_update
// (push, after a tool call) and GetSidebarSnapshot (400ms poll reconcile).
// Everything in this file is pure so sections_test.go can exercise it
// without a live TUI.

// sidebarSection is one tool's markdown for the viewed root thread.
type sidebarSection struct {
	Tool     string `json:"tool"`
	Markdown string `json:"markdown"`
}

// sidebarSnapshot is the sidebar_update payload: the whole panel keyed to
// the root thread. Sections arrive sorted by tool name. A "delegates"
// array still arriving from core is ignored — thread rows come from the
// store now.
type sidebarSnapshot struct {
	Sections []sidebarSection `json:"sections"`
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
// sections concise), or the empty state when no tool has pushed anything.
// Thread rows live in the left THREADS tree (buildThreadTreeLines), not here.
func buildSidebarLines(snap sidebarSnapshot, innerW int) []string {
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

	if len(lines) == 0 {
		lines = append(lines, "", dimStyle.Render("sidebar is empty"),
			faintStyle.Render("tools render sections here"))
	}
	return lines
}
