package luasbox

import (
	"github.com/Shopify/go-lua"
)

// PullTable reads a Lua table at the given stack index and returns it as a
// map[string]any. Nested tables become nested maps; arrays become []any.
// Numbers are returned as float64 (Lua's only number type).
func PullTable(l *lua.State, idx int) map[string]any {
	if !l.IsTable(idx) {
		return nil
	}
	// Normalize before PushNil: a negative idx would otherwise shift onto
	// the nil key and make Next index a non-table.
	idx = l.AbsIndex(idx)
	result := make(map[string]any)

	// Push nil for the first key.
	l.PushNil()
	for l.Next(idx) {
		// key is at -2, value at -1.
		key, ok := l.ToString(-2)
		if !ok {
			l.Pop(1) // pop value, keep key
			continue
		}
		result[key] = pullAny(l, -1)
		l.Pop(1) // pop value, keep key for Next
	}

	return result
}

// pullAny converts a Lua value at the given stack index to a Go value.
func pullAny(l *lua.State, idx int) any {
	switch l.TypeOf(idx) {
	case lua.TypeNone, lua.TypeNil:
		return nil
	case lua.TypeBoolean:
		return l.ToBoolean(idx)
	case lua.TypeNumber:
		v, _ := l.ToNumber(idx)
		return v
	case lua.TypeString:
		v, _ := l.ToString(idx)
		return v
	case lua.TypeTable:
		// Check if this is an array-like table (sequential integer keys starting at 1).
		if isArrayTable(l, idx) {
			return pullArray(l, idx)
		}
		return PullTable(l, idx)
	default:
		return nil
	}
}

// isArrayTable checks if a table is a sequential array (integer keys 1..n).
func isArrayTable(l *lua.State, idx int) bool {
	idx = l.AbsIndex(idx)
	l.PushNil()
	i := 0
	for l.Next(idx) {
		i++
		// Check that the key is an integer.
		if l.TypeOf(-2) != lua.TypeNumber {
			l.Pop(2) // pop value AND key — a leaked key corrupts relative indices for nested pulls
			return false
		}
		key, _ := l.ToNumber(-2)
		if int(key) != i {
			l.Pop(2)
			return false
		}
		l.Pop(1)
	}
	return i > 0
}

// pullArray reads an array-like Lua table into a Go slice.
func pullArray(l *lua.State, idx int) []any {
	idx = l.AbsIndex(idx)
	var result []any
	l.PushNil()
	for l.Next(idx) {
		result = append(result, pullAny(l, -1))
		l.Pop(1)
	}
	return result
}

// ParseLuaTable parses a Lua table literal string (e.g. '{ x = 1, y = "hello" }')
// and returns it as a map[string]any. Returns nil and error on parse failure.
func ParseLuaTable(tableStr string) (map[string]any, error) {
	l := lua.NewState()

	// Wrap in a return statement so Lua evaluates it as an expression.
	code := "return " + tableStr
	if err := lua.DoString(l, code); err != nil {
		return nil, err
	}

	// The return value is on top of the stack.
	if !l.IsTable(-1) {
		return nil, nil
	}

	idx := l.AbsIndex(-1)
	return PullTable(l, idx), nil
}
