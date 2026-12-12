package luasbox

import (
	"strings"

	"github.com/Shopify/go-lua"
)

// --- Lua `sidebar` module ---------------------------------------------------
//
// sidebar.set(markdown)  → true, err | nil
// sidebar.clear()        → true, err | nil    -- idempotent
//
// The section key is self-scoped from the thread_meta global injected per
// tool call (thread_id + tool): scripts write their own section and cannot
// cross-write another tool's. Failures follow the nil+err convention of the
// other Go-backed functions; argument TYPE errors raise via lua.CheckString.
// The size cap lives in core (SetSidebarSection) as the single source of
// that knowledge — this layer only propagates its errors.

// SidebarSetter persists one sidebar section for (threadID, tool). It is a
// func type rather than a *core.System reference so luasbox stays free of a
// core import (core → tools → luasbox would cycle).
type SidebarSetter func(threadID, tool, markdown string) error

// WithSidebar binds a SidebarSetter to the sandbox so require("sidebar")
// resolves. Without it, require("sidebar") falls through to the normal
// "module not found" path.
func WithSidebar(set SidebarSetter) Option {
	return func(sb *Sandbox) {
		sb.sidebar = set
		if sb.openers == nil {
			sb.openers = make(map[string]lua.Function)
		}
		sb.openers["sidebar"] = sb.openSidebar
	}
}

// sidebarScope reads the thread_meta global that setArgs mirrors per call
// and returns its thread_id/tool fields. ok is false when thread_meta is
// absent or lacks either field — the scope of a write can never be guessed.
func sidebarScope(l *lua.State) (threadID, tool string, ok bool) {
	l.Global("thread_meta")
	defer l.Pop(1)
	if l.TypeOf(-1) != lua.TypeTable {
		return "", "", false
	}
	idx := l.AbsIndex(-1)

	l.Field(idx, "thread_id")
	if !l.IsString(-1) {
		return "", "", false
	}
	threadID, _ = l.ToString(-1)
	l.Pop(1)

	l.Field(idx, "tool")
	if !l.IsString(-1) {
		return "", "", false
	}
	tool, _ = l.ToString(-1)
	l.Pop(1)

	return threadID, tool, true
}

// openSidebar builds the sidebar module table bound to this sandbox's setter.
func (sb *Sandbox) openSidebar(l *lua.State) int {
	l.NewTable()
	idx := l.AbsIndex(-1)
	l.PushGoFunction(sb.luaSidebarSet)
	l.SetField(idx, "set")
	l.PushGoFunction(sb.luaSidebarClear)
	l.SetField(idx, "clear")
	return 1
}

// sidebar.set(markdown) → true, err | nil.
func (sb *Sandbox) luaSidebarSet(l *lua.State) int {
	markdown := lua.CheckString(l, 1)
	return sb.sidebarWrite(l, markdown)
}

// sidebar.clear() → true, err | nil (idempotent; "" clears in core).
func (sb *Sandbox) luaSidebarClear(l *lua.State) int {
	return sb.sidebarWrite(l, "")
}

// sidebarWrite dispatches a section write through the bound setter.
func (sb *Sandbox) sidebarWrite(l *lua.State, markdown string) int {
	if sb.sidebar == nil {
		l.PushNil()
		l.PushString("sidebar: not configured")
		return 2
	}
	threadID, tool, ok := sidebarScope(l)
	if !ok {
		l.PushNil()
		l.PushString("sidebar: missing thread_meta")
		return 2
	}
	if err := sb.sidebar(threadID, tool, markdown); err != nil {
		l.PushNil()
		msg := err.Error()
		// Core errors already carrying the prefix keep it (single source,
		// same rule as kvErr) — only bare errors get tagged here.
		if !strings.HasPrefix(msg, "sidebar: ") {
			msg = "sidebar: " + msg
		}
		l.PushString(msg)
		return 2
	}
	l.PushBoolean(true)
	l.PushNil()
	return 2
}
