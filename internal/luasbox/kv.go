package luasbox

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Shopify/go-lua"

	"simplgent/internal/kv"
)

// --- Lua `kv` module --------------------------------------------------------
//
// Surface follows the nil+err convention of the existing Go-backed functions
// (e.g. exec): operational failures return (nil, "…") rather than raising.
// Argument TYPE errors raise via lua.CheckString, matching existing code.
//
//	kv.get(key)       → value | nil, err | nil   -- (nil,nil) = missing
//	kv.set(key, val)  → true, err | nil
//	kv.delete(key)    → true, err | nil          -- idempotent
//	kv.list(prefix)   → {k1, …}, err | nil       -- {} (never nil) on no match
//	kv.update(key, fn)→ newvalue, err | nil      -- fn(old|nil) must return a string

// kvCallNotAllowed is the exact error returned by any kv.* call made while
// an update callback is running. The store's per-key stripe locks are not
// reentrant, so re-entering the store from inside fn would deadlock; VMs
// are per-tool-call and single-goroutine, so a per-Sandbox bool is a sound
// guard.
const kvCallNotAllowed = "kv: call not allowed inside kv.update"

// kvGuard runs before any kv.* operation. Returns false (having pushed
// nil + err) when the call must be rejected.
func (sb *Sandbox) kvGuard(l *lua.State) bool {
	if sb.inUpdate {
		l.PushNil()
		l.PushString(kvCallNotAllowed)
		return false
	}
	if sb.kv == nil {
		l.PushNil()
		l.PushString("kv: store not configured")
		return false
	}
	return true
}

// kvErr pushes the nil+err pair for a store error. The store's sentinel
// errors already carry the "kv: " prefix — they are the single source of
// that knowledge — so only non-sentinel errors (raw bolt failures) get
// prefixed here, keeping every Lua-visible error on the "kv: …" contract
// without doubling the prefix.
func kvErr(l *lua.State, err error) int {
	l.PushNil()
	msg := err.Error()
	if !strings.HasPrefix(msg, "kv: ") {
		msg = "kv: " + msg
	}
	l.PushString(msg)
	return 2
}

// openKV builds the kv module table bound to this sandbox's store.
func (sb *Sandbox) openKV(l *lua.State) int {
	l.NewTable()
	idx := l.AbsIndex(-1)
	l.PushGoFunction(sb.luaKVGet)
	l.SetField(idx, "get")
	l.PushGoFunction(sb.luaKVSet)
	l.SetField(idx, "set")
	l.PushGoFunction(sb.luaKVDelete)
	l.SetField(idx, "delete")
	l.PushGoFunction(sb.luaKVList)
	l.SetField(idx, "list")
	l.PushGoFunction(sb.luaKVUpdate)
	l.SetField(idx, "update")
	return 1
}

// kv.get(key) → value | nil, err | nil. Missing key is (nil, nil).
func (sb *Sandbox) luaKVGet(l *lua.State) int {
	if !sb.kvGuard(l) {
		return 2
	}
	key := lua.CheckString(l, 1)
	val, err := sb.kv.Get(key)
	if err != nil {
		if errors.Is(err, kv.ErrNotFound) {
			l.PushNil()
			l.PushNil()
			return 2
		}
		return kvErr(l, err)
	}
	l.PushString(string(val))
	l.PushNil()
	return 2
}

// kv.set(key, val) → true, err | nil.
func (sb *Sandbox) luaKVSet(l *lua.State) int {
	if !sb.kvGuard(l) {
		return 2
	}
	key := lua.CheckString(l, 1)
	val := lua.CheckString(l, 2)
	if err := sb.kv.Set(key, []byte(val)); err != nil {
		return kvErr(l, err)
	}
	l.PushBoolean(true)
	l.PushNil()
	return 2
}

// kv.delete(key) → true, err | nil (idempotent).
func (sb *Sandbox) luaKVDelete(l *lua.State) int {
	if !sb.kvGuard(l) {
		return 2
	}
	key := lua.CheckString(l, 1)
	if err := sb.kv.Delete(key); err != nil {
		return kvErr(l, err)
	}
	l.PushBoolean(true)
	l.PushNil()
	return 2
}

// kv.list(prefix) → {k1, …}, err | nil. Empty (never nil) table on no match.
func (sb *Sandbox) luaKVList(l *lua.State) int {
	if !sb.kvGuard(l) {
		return 2
	}
	prefix := lua.CheckString(l, 1)
	keys, err := sb.kv.List(prefix)
	if err != nil {
		return kvErr(l, err)
	}
	l.CreateTable(len(keys), 0)
	for i, k := range keys {
		l.PushString(k)
		l.RawSetInt(-2, i+1)
	}
	l.PushNil()
	return 2
}

// kv.update(key, fn) → newvalue, err | nil.
//
// The store holds the key's stripe across fn, but the read transaction is
// closed before the callback runs and the write transaction opens only
// after it returns. While fn runs, sb.inUpdate is set so any nested kv.*
// call fails cleanly with kvCallNotAllowed instead of deadlocking on the
// held stripe.
func (sb *Sandbox) luaKVUpdate(l *lua.State) int {
	if !sb.kvGuard(l) {
		return 2
	}
	key := lua.CheckString(l, 1)
	lua.ArgumentCheck(l, l.IsFunction(2), 2, "function expected")
	fnIdx := l.AbsIndex(2)

	err := sb.kv.Update(key, func(old []byte, exists bool) ([]byte, error) {
		sb.inUpdate = true
		defer func() { sb.inUpdate = false }()

		base := l.Top()
		l.PushValue(fnIdx)
		if exists {
			l.PushString(string(old))
		} else {
			l.PushNil()
		}
		if perr := l.ProtectedCall(1, 1, 0); perr != nil {
			msg := ""
			if l.Top() > base {
				msg, _ = l.ToString(-1)
			}
			l.SetTop(base)
			return nil, fmt.Errorf("kv: update callback failed: %s", msg)
		}
		if l.TypeOf(-1) != lua.TypeString {
			l.Pop(1)
			return nil, errors.New("kv: update callback must return a string")
		}
		s, _ := l.ToString(-1)
		l.Pop(1)
		l.SetTop(base)
		return []byte(s), nil
	})
	if err != nil {
		return kvErr(l, err)
	}
	// Success: return what fn produced. Re-read through the store would be a
	// redundant round-trip; the written value is exactly fn's return, which
	// Update has already persisted — fetch it for the reply.
	val, err := sb.kv.Get(key)
	if err != nil {
		return kvErr(l, err)
	}
	l.PushString(string(val))
	l.PushNil()
	return 2
}
