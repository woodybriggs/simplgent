package tools_test

import (
	"os"
	"path/filepath"
	"testing"

	"simplgent/internal/tools"
)

func TestLuaFileReadTool(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "hello.txt")
	content := "line one\nline two\nline three\nline four\nline five\n"
	if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	reg := tools.NewRegistry()
	if err := reg.LoadFromMarkdown("../../example/tools/file_read.md"); err != nil {
		t.Fatalf("LoadFromMarkdown: %v", err)
	}

	tool, ok := reg.Get("file_read")
	if !ok {
		t.Fatal("file_read tool not registered")
	}

	// Test 1: Read full file.
	out, err := tool.Execute(map[string]any{"path": filePath})
	if err != nil {
		t.Fatalf("Execute full: %v", err)
	}
	expected := "   1 | line one\n   2 | line two\n   3 | line three\n   4 | line four\n   5 | line five"
	if out != expected {
		t.Fatalf("full read:\ngot:  %q\nwant: %q", out, expected)
	}

	// Test 2: Read with offset=2.
	out, err = tool.Execute(map[string]any{"path": filePath, "offset": float64(2)})
	if err != nil {
		t.Fatalf("Execute offset: %v", err)
	}
	expected = "   2 | line two\n   3 | line three\n   4 | line four\n   5 | line five"
	if out != expected {
		t.Fatalf("offset read:\ngot:  %q\nwant: %q", out, expected)
	}

	// Test 3: Read with offset=1, limit=3.
	out, err = tool.Execute(map[string]any{"path": filePath, "offset": float64(1), "limit": float64(3)})
	if err != nil {
		t.Fatalf("Execute limit: %v", err)
	}
	expected = "   1 | line one\n   2 | line two\n   3 | line three"
	if out != expected {
		t.Fatalf("limit read:\ngot:  %q\nwant: %q", out, expected)
	}

	// Test 4: Nonexistent file.
	out, err = tool.Execute(map[string]any{"path": filepath.Join(dir, "nope.txt")})
	if err != nil {
		t.Fatalf("Execute nonexistent: unexpected Go error: %v", err)
	}
	if out == "" {
		t.Fatal("expected error message for nonexistent file")
	}

	// Test 5: Missing path.
	out, err = tool.Execute(map[string]any{})
	if err != nil {
		t.Fatalf("Execute missing path: unexpected Go error: %v", err)
	}
	if out == "" {
		t.Fatal("expected error message for missing path")
	}
}
