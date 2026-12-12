package luasbox

import (
	"encoding/json"

	"github.com/Shopify/go-lua"
)

// --- Lua `json` module ------------------------------------------------------
//
// Stateless, built on encoding/json. Follows the same nil+err convention as
// the other Go-backed functions:
//
//	json.encode(v) → string, err | nil
//	json.decode(s) → table, err | nil
//
// decode converts JSON objects/arrays to Lua tables via the shared any→Lua
// push path (pushAny); encode converts a Lua value to Go via the shared
// Lua→any pull path (pullAny) before marshaling.

func jsonOpen(l *lua.State) int {
	l.NewTable()
	idx := l.AbsIndex(-1)
	l.PushGoFunction(jsonEncode)
	l.SetField(idx, "encode")
	l.PushGoFunction(jsonDecode)
	l.SetField(idx, "decode")
	return 1
}

// json.encode(v) → string, err | nil.
func jsonEncode(l *lua.State) int {
	if l.Top() < 1 {
		l.PushNil()
		l.PushString("json.encode: argument 1 expected")
		return 2
	}
	data, err := json.Marshal(pullAny(l, 1))
	if err != nil {
		l.PushNil()
		l.PushString("json: " + err.Error())
		return 2
	}
	l.PushString(string(data))
	l.PushNil()
	return 2
}

// json.decode(s) → table, err | nil. Bad argument type raises (CheckString),
// malformed JSON is an operational failure → nil + err.
func jsonDecode(l *lua.State) int {
	s := lua.CheckString(l, 1)
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		l.PushNil()
		l.PushString("json: " + err.Error())
		return 2
	}
	pushAny(l, v)
	l.PushNil()
	return 2
}
