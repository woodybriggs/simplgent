package luasbox

import (
	"fmt"
	"os"

	"github.com/Shopify/go-lua"
)

// LoadConfigFile reads a Lua config file and returns its result table.
// The file should return a table literal, e.g.:
//
//	return { compaction_threshold = 0.25, context_window = 200000 }
func LoadConfigFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	l := lua.NewState()
	lua.Require(l, "_G", lua.BaseOpen, true)
	l.Pop(1)

	if err := lua.DoString(l, string(data)); err != nil {
		return nil, fmt.Errorf("config error in %s: %w", path, err)
	}

	if !l.IsTable(-1) {
		return nil, nil
	}

	idx := l.AbsIndex(-1)
	return PullTable(l, idx), nil
}
