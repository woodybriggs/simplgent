package tools_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"simplgent/internal/luasbox"
	"simplgent/internal/tools"
)

func TestLuaFileReadTool(t *testing.T) {
	dir := t.TempDir()
	setTestWorkingDir(t, dir)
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

// setTestWorkingDir points the Lua sandbox's runtime.working_directory at dir
// for the duration of the test. pathcheck prefers runtime.working_directory
// (initialized from os.Getwd() at package init), while t.TempDir() lives under
// /tmp, so without this every tool call reports "path escapes working
// directory". The original value is restored on cleanup.
func setTestWorkingDir(t *testing.T, dir string) {
	t.Helper()
	prev := luasbox.GetLuaRuntimeGlobals().WorkingDirectory
	luasbox.SetWorkingDirectory(dir)
	t.Cleanup(func() { luasbox.SetWorkingDirectory(prev) })
}

func TestLuaFileEditTool(t *testing.T) {
	dir := t.TempDir()
	setTestWorkingDir(t, dir)

	reg := tools.NewRegistry()
	if err := reg.LoadFromMarkdown("../../example/tools/file_edit.md"); err != nil {
		t.Fatalf("LoadFromMarkdown: %v", err)
	}

	tool, ok := reg.Get("file_edit")
	if !ok {
		t.Fatal("file_edit tool not registered")
	}

	tests := []struct {
		name       string
		filename   string // file created inside dir; empty = no file created
		initial    string // initial file content
		path       string // overrides the target path (for escape cases)
		diff       string
		wantOutput string // substring the tool must report
		wantFile   string // expected file content after the call
		checkFile  bool   // whether to compare file content
	}{
		{
			name:       "happy path applies unified diff",
			filename:   "hello.txt",
			initial:    "line one\nline two\nline three\n",
			diff:       "@@ -1,3 +1,3 @@\n line one\n-line two\n+line 2\n line three",
			wantOutput: "Successfully edited file",
			wantFile:   "line one\nline 2\nline three\n",
			checkFile:  true,
		},
		{
			// Regression: a deleted line containing digits (and "+") like
			// "local y = 2 + 2" must not be misparsed as a @@ hunk header.
			name:       "digits in deleted line not misparsed as hunk header",
			filename:   "script.lua",
			initial:    "local x = 1\nlocal y = 2 + 2\nprint(x)\n",
			diff:       "@@ -1,3 +1,2 @@\n local x = 1\n-local y = 2 + 2\n print(x)",
			wantOutput: "Successfully edited file",
			wantFile:   "local x = 1\nprint(x)\n",
			checkFile:  true,
		},
		{
			name:       "preserves missing trailing newline",
			filename:   "no_newline.txt",
			initial:    "alpha\nbeta",
			diff:       "@@ -1,2 +1,3 @@\n alpha\n+gamma\n beta",
			wantOutput: "Successfully edited file",
			wantFile:   "alpha\ngamma\nbeta",
			checkFile:  true,
		},
		{
			name:       "preserves existing trailing newline",
			filename:   "with_newline.txt",
			initial:    "alpha\nbeta\n",
			diff:       "@@ -1,2 +1,3 @@\n alpha\n+gamma\n beta",
			wantOutput: "Successfully edited file",
			wantFile:   "alpha\ngamma\nbeta\n",
			checkFile:  true,
		},
		{
			name:       "nonexistent target file refuses to create",
			filename:   "", // do not create the file
			diff:       "@@ -1,1 +1,1 @@\n-old\n+new",
			wantOutput: "Error: Target file does not exist",
		},
		{
			name:       "absolute path outside working dir rejected",
			path:       "/tmp/simplgent-escape-test.txt",
			filename:   "unused.txt",
			initial:    "x\n",
			diff:       "@@ -1,1 +1,1 @@\n-x\n+y",
			wantOutput: "path escapes working directory",
		},
		{
			name:       "parent-relative path escapes working dir",
			path:       "../escape.txt",
			filename:   "unused.txt",
			initial:    "x\n",
			diff:       "@@ -1,1 +1,1 @@\n-x\n+y",
			wantOutput: "path escapes working directory",
		},
		{
			name:       "patch content mismatch leaves file unchanged",
			filename:   "stable.txt",
			initial:    "hello world\nsecond line\n",
			diff:       "@@ -1,2 +1,2 @@\n totally different context\n-foo\n+bar",
			wantOutput: "Hunk matching failed: Patch content does not match target file layout.",
			wantFile:   "hello world\nsecond line\n",
			checkFile:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := ""
			if tc.filename != "" {
				target = filepath.Join(dir, tc.filename)
				if err := os.WriteFile(target, []byte(tc.initial), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.path != "" {
				target = tc.path
			}
			if target == "" {
				target = filepath.Join(dir, "missing.txt")
			}

			out, err := tool.Execute(map[string]any{
				"path":         target,
				"diff_content": tc.diff,
			})
			if err != nil {
				t.Fatalf("Execute: unexpected Go error: %v", err)
			}
			if !strings.Contains(out, tc.wantOutput) {
				t.Fatalf("output:\ngot:  %q\nwant substring: %q", out, tc.wantOutput)
			}

			if tc.checkFile && tc.filename != "" {
				got, err := os.ReadFile(filepath.Join(dir, tc.filename))
				if err != nil {
					t.Fatalf("ReadFile: %v", err)
				}
				if string(got) != tc.wantFile {
					t.Fatalf("file content:\ngot:  %q\nwant: %q", string(got), tc.wantFile)
				}
			}
		})
	}
}
