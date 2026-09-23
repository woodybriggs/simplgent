package luasbox

import (
	"fmt"
	"testing"
)

func TestParseLuaTable(t *testing.T) {
	tests := []struct {
		input string
		key   string
		want  any
	}{
		{`{ pattern = "hello" }`, "pattern", "hello"},
		{`{ count = 42 }`, "count", float64(42)},
		{`{ flag = true }`, "flag", true},
		{`{ a = "x", b = "y" }`, "b", "y"},
		{`{ pattern = "*.go" }`, "pattern", "*.go"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s_%s", tt.input, tt.key), func(t *testing.T) {
			m, err := ParseLuaTable(tt.input)
			if err != nil {
				t.Fatalf("ParseLuaTable(%q) error: %v", tt.input, err)
			}
			got := m[tt.key]
			if got != tt.want {
				t.Errorf("ParseLuaTable(%q)[%q] = %v (%T), want %v (%T)", tt.input, tt.key, got, got, tt.want, tt.want)
			}
		})
	}
}
