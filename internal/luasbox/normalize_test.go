package luasbox

import (
	"strings"
	"testing"
)

func TestNormalizeEscapes_Newlines(t *testing.T) {
	in := map[string]any{
		"diff": "@@ -1,1 +1,1 @@\\n-old\\n+new",
	}
	out := normalizeEscapes(in)
	got := out["diff"].(string)
	want := "@@ -1,1 +1,1 @@\n-old\n+new"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNormalizeEscapes_Quotes(t *testing.T) {
	in := map[string]any{
		"code": `printf(\"hello\")`,
	}
	out := normalizeEscapes(in)
	got := out["code"].(string)
	want := `printf("hello")`
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNormalizeEscapes_BackslashPreserved(t *testing.T) {
	in := map[string]any{
		"path": `C:\\Users\\test`,
	}
	out := normalizeEscapes(in)
	got := out["path"].(string)
	want := `C:\Users\test`
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNormalizeEscapes_BackslashN(t *testing.T) {
	// \n (literal backslash + n) should become a newline.
	// In Go source, "\\n" is the 2-char string: backslash + n.
	in := map[string]any{
		"text": "line1\\nline2",
	}
	out := normalizeEscapes(in)
	got := out["text"].(string)
	want := "line1\nline2"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNormalizeEscapes_Tabs(t *testing.T) {
	in := map[string]any{
		"code": "func() {\\treturn\\t}",
	}
	out := normalizeEscapes(in)
	got := out["code"].(string)
	want := "func() {\treturn\t}"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNormalizeEscapes_NestedMap(t *testing.T) {
	in := map[string]any{
		"outer": map[string]any{
			"inner": "hello\\nworld",
		},
	}
	out := normalizeEscapes(in)
	inner := out["outer"].(map[string]any)
	got := inner["inner"].(string)
	want := "hello\nworld"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNormalizeEscapes_Slice(t *testing.T) {
	in := map[string]any{
		"items": []any{"a\\nb", "c\\td"},
	}
	out := normalizeEscapes(in)
	items := out["items"].([]any)
	if items[0] != "a\nb" {
		t.Errorf("items[0]: got %q, want %q", items[0], "a\nb")
	}
	if items[1] != "c\td" {
		t.Errorf("items[1]: got %q, want %q", items[1], "c\td")
	}
}

func TestNormalizeEscapes_NilMap(t *testing.T) {
	out := normalizeEscapes(nil)
	if out != nil {
		t.Errorf("expected nil, got %v", out)
	}
}

func TestNormalizeEscapes_NonStringValuesUntouched(t *testing.T) {
	in := map[string]any{
		"num":   42.0,
		"bool":  true,
		"empty": "",
	}
	out := normalizeEscapes(in)
	if out["num"] != 42.0 {
		t.Errorf("num changed: %v", out["num"])
	}
	if out["bool"] != true {
		t.Errorf("bool changed: %v", out["bool"])
	}
	if out["empty"] != "" {
		t.Errorf("empty changed: %v", out["empty"])
	}
}

func TestNormalizeEscapes_Integration(t *testing.T) {
	// Simulate what the LLM sends through json.Unmarshal for a diff.
	in := map[string]any{
		"diff_content": "@@ -18,1 +18,1 @@\\n     /* Print greeting */\\n-    printf(\\\"Hi %s\\\\n\\\", username);\\n+    printf(\\\"Hello %s\\\\n\\\", username);\\n",
	}
	out := normalizeEscapes(in)
	got := out["diff_content"].(string)

	if len(got) == 0 {
		t.Fatal("empty result")
	}
	if !strings.Contains(got, `printf("Hello %s`) {
		t.Errorf("expected unescaped quotes in output: %q", got)
	}
	if !strings.Contains(got, "\n") {
		t.Errorf("expected newlines in output: %q", got)
	}
}
