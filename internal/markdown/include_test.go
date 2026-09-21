package markdown_test

import (
	"fmt"
	"os"
	"path/filepath"
	"simplgent/internal/markdown"
	"strings"
	"testing"
)

// --- helpers ---

type stubLua struct {
	script string
	err    error
}

func (s *stubLua) Execute(scriptPath string, args map[string]any) (string, error) {
	if s.err != nil {
		return "", s.err
	}
	return s.script, nil
}

// trackLua records which scripts were executed.
type trackLua struct {
	calls []string
	stub  stubLua
}

func (t *trackLua) Execute(scriptPath string, args map[string]any) (string, error) {
	t.calls = append(t.calls, scriptPath)
	return t.stub.Execute(scriptPath, nil)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func mustResolve(t *testing.T, r *markdown.Resolver, body, baseDir string) string {
	t.Helper()
	out, err := r.Resolve(body, baseDir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return out
}

func expectErr(t *testing.T, r *markdown.Resolver, body, baseDir, substr string) {
	t.Helper()
	_, err := r.Resolve(body, baseDir)
	if err == nil {
		t.Fatalf("expected error containing %q, got nil", substr)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("expected error containing %q, got: %v", substr, err)
	}
}

// --- passthrough ---

func TestEmptyBody(t *testing.T) {
	r := markdown.NewResolver(nil)
	out := mustResolve(t, r, "", t.TempDir())
	if out != "" {
		t.Fatalf("expected empty, got %q", out)
	}
}

func TestNoDirectives(t *testing.T) {
	r := markdown.NewResolver(nil)
	body := "# Hello\n\nSome **markdown** with no includes."
	out := mustResolve(t, r, body, t.TempDir())
	if out != body {
		t.Fatalf("body changed unexpectedly")
	}
}

func TestPlainCommandLine(t *testing.T) {
	r := markdown.NewResolver(nil)
	out := mustResolve(t, r, "one line no newline", t.TempDir())
	if out != "one line no newline" {
		t.Fatalf("got %q", out)
	}
}

// --- text includes ---

func TestTextIncludeBasic(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "before\n![[text:greeting.md]]\nafter")
	writeFile(t, dir+"/greeting.md", "HELLO")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/main.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "before\nHELLO\nafter" {
		t.Fatalf("got %q", out)
	}
}

func TestTextIncludeShorthand(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[b.md]]")
	writeFile(t, dir+"/b.md", "CONTENT")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "CONTENT" {
		t.Fatalf("got %q", out)
	}
}

func TestTextIncludeAtStart(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[b.md]]tail")
	writeFile(t, dir+"/b.md", "HEAD")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "HEADtail" {
		t.Fatalf("got %q", out)
	}
}

func TestTextIncludeAtEnd(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "head![[b.md]]")
	writeFile(t, dir+"/b.md", "TAIL")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "headTAIL" {
		t.Fatalf("got %q", out)
	}
}

func TestMultipleIncludesSameLine(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[x.md]] and ![[y.md]]")
	writeFile(t, dir+"/x.md", "X")
	writeFile(t, dir+"/y.md", "Y")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "X and Y" {
		t.Fatalf("got %q", out)
	}
}

func TestAdjacentIncludes(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[x.md]]![[y.md]]")
	writeFile(t, dir+"/x.md", "A")
	writeFile(t, dir+"/y.md", "B")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "AB" {
		t.Fatalf("got %q", out)
	}
}

func TestMultipleTextIncludes(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[first.md]]\n![[second.md]]")
	writeFile(t, dir+"/first.md", "FIRST")
	writeFile(t, dir+"/second.md", "SECOND")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "FIRST\nSECOND" {
		t.Fatalf("got %q", out)
	}
}

// --- nesting and recursion ---

func TestNestedTextIncludes(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[b.md]]")
	writeFile(t, dir+"/b.md", "X ![[c.md]] Y")
	writeFile(t, dir+"/c.md", "MIDDLE")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "X MIDDLE Y" {
		t.Fatalf("got %q", out)
	}
}

func TestDeeplyNested(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "A![[b.md]]A")
	writeFile(t, dir+"/b.md", "B![[c.md]]B")
	writeFile(t, dir+"/c.md", "C![[d.md]]C")
	writeFile(t, dir+"/d.md", "D")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "ABCDCBA" {
		t.Fatalf("got %q", out)
	}
}

func TestDepthExactlyAtLimit(t *testing.T) {
	dir := t.TempDir()
	// maxDepth is 10. Chain: d0→d1→...→d10→END
	// depth 0 through 10 each process one directive, all <= maxDepth.
	for i := 0; i < 11; i++ {
		writeFile(t, dir+fmt.Sprintf("/d%d.md", i),
			fmt.Sprintf("![[d%d.md]]", i+1))
	}
	writeFile(t, dir+"/d11.md", "END")

	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/d0.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "END" {
		t.Fatalf("got %q", out)
	}
}

func TestDepthExceedsLimit(t *testing.T) {
	dir := t.TempDir()
	// maxDepth is 10. Chain: d0→d1→...→d11→d12
	// d11 at depth 11 tries to include d12, exceeding limit.
	for i := 0; i < 12; i++ {
		writeFile(t, dir+fmt.Sprintf("/d%d.md", i),
			fmt.Sprintf("![[d%d.md]]", i+1))
	}
	writeFile(t, dir+"/d12.md", "END")

	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/d0.md")
	expectErr(t, r, string(body), dir, "depth")
}

// --- relative paths ---

func TestRelativePathFromIncluded(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/sub/outer.md", "![[inner.md]]")
	writeFile(t, dir+"/sub/inner.md", "FROM_SUB")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/sub/outer.md")
	out := mustResolve(t, r, string(body), dir+"/sub")
	if out != "FROM_SUB" {
		t.Fatalf("got %q", out)
	}
}

func TestRelativePathNested(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[sub/b.md]]")
	writeFile(t, dir+"/sub/b.md", "![[c.md]]")
	writeFile(t, dir+"/sub/c.md", "NESTED")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "NESTED" {
		t.Fatalf("got %q", out)
	}
}

func TestDotDotPath(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a/b/main.md", "![[../shared.md]]")
	writeFile(t, dir+"/a/shared.md", "SHARED")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a/b/main.md")
	out := mustResolve(t, r, string(body), dir+"/a/b")
	if out != "SHARED" {
		t.Fatalf("got %q", out)
	}
}

func TestAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "abs.md")
	writeFile(t, abs, "ABSOLUTE")
	writeFile(t, dir+"/main.md", "![[text:"+abs+"]]")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/main.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "ABSOLUTE" {
		t.Fatalf("got %q", out)
	}
}

// --- pragma-once ---

func TestPragmaOnceSameLine(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[shared.md]] and ![[shared.md]]")
	writeFile(t, dir+"/shared.md", "SHARED")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	expectErr(t, r, string(body), dir, "pragma-once")
}

func TestPragmaOnceCrossBranch(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[b.md]]")
	writeFile(t, dir+"/b.md", "![[shared.md]] ![[c.md]]")
	writeFile(t, dir+"/c.md", "![[shared.md]]")
	writeFile(t, dir+"/shared.md", "SHARED")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	expectErr(t, r, string(body), dir, "pragma-once")
}

func TestPragmaOnceDifferentPathsSameFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[sub/../real.md]] ![[real.md]]")
	writeFile(t, dir+"/real.md", "REAL")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	// Both resolve to the same absolute path after cleaning.
	expectErr(t, r, string(body), dir, "pragma-once")
}

func TestPragmaOnceFirstIncludeSucceeds(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[shared.md]] ![[shared.md]]")
	writeFile(t, dir+"/shared.md", "SHARED")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	_, err := r.Resolve(string(body), dir)
	if err == nil {
		t.Fatal("expected error")
	}
	// The error should mention the path that was duplicated.
	if !strings.Contains(err.Error(), "shared.md") {
		t.Fatalf("error should mention file, got: %v", err)
	}
}

func TestPragmaOnceSelfInclude(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "text ![[a.md]] more")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	expectErr(t, r, string(body), dir, "pragma-once")
}

// --- lua includes ---

func TestLuaIncludeBasic(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:count.lua]]")
	lua := &stubLua{script: "result from lua"}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/main.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "result from lua" {
		t.Fatalf("got %q", out)
	}
}

func TestLuaIncludeEmpty(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:empty.lua]]")
	lua := &stubLua{script: ""}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/main.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "" {
		t.Fatalf("expected empty, got %q", out)
	}
}

func TestLuaIncludeMultiline(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:gen.lua]]")
	lua := &stubLua{script: "line one\nline two\nline three"}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/main.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "line one\nline two\nline three" {
		t.Fatalf("got %q", out)
	}
}

func TestLuaIncludeError(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:bad.lua]]")
	lua := &stubLua{err: fmt.Errorf("compile error")}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/main.md")
	expectErr(t, r, string(body), dir, "compile error")
}

func TestLuaNotConfigured(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:script.lua]]")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/main.md")
	expectErr(t, r, string(body), dir, "no lua runner")
}

func TestLuaIncludePassesCorrectPath(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:helper.lua]]")
	tracker := &trackLua{stub: stubLua{script: "ok"}}
	r := markdown.NewResolver(tracker)
	body, _ := os.ReadFile(dir + "/main.md")
	mustResolve(t, r, string(body), dir)
	if len(tracker.calls) != 1 {
		t.Fatalf("expected 1 call, got %d", len(tracker.calls))
	}
	got := filepath.Clean(tracker.calls[0])
	want := filepath.Clean(dir + "/helper.lua")
	if got != want {
		t.Fatalf("expected path %q, got %q", want, got)
	}
}

func TestLuaIncludeTwice(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:a.lua]] ![[lua:b.lua]]")
	tracker := &trackLua{stub: stubLua{script: "x"}}
	r := markdown.NewResolver(tracker)
	body, _ := os.ReadFile(dir + "/main.md")
	mustResolve(t, r, string(body), dir)
	if len(tracker.calls) != 2 {
		t.Fatalf("expected 2 calls, got %d", len(tracker.calls))
	}
}

func TestLuaPragmaOnce(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:same.lua]] ![[lua:same.lua]]")
	lua := &stubLua{script: "x"}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/main.md")
	expectErr(t, r, string(body), dir, "pragma-once")
}

// --- mixed text + lua ---

func TestTextIncludeContainsLua(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/outer.md", "![[inner.md]]")
	writeFile(t, dir+"/inner.md", "pre ![[lua:gen.lua]] post")
	lua := &stubLua{script: "DYNAMIC"}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/outer.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "pre DYNAMIC post" {
		t.Fatalf("got %q", out)
	}
}

func TestMixedContent(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "# Header\n![[rules.md]]\n\nFinal text.")
	writeFile(t, dir+"/rules.md", "Rule 1\nRule 2")
	lua := &stubLua{script: "dynamic content"}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/main.md")
	out := mustResolve(t, r, string(body), dir)
	want := "# Header\nRule 1\nRule 2\n\nFinal text."
	if out != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

func TestLuaThenText(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", "![[lua:gen.lua]]\n![[static.md]]")
	writeFile(t, dir+"/static.md", "STATIC")
	lua := &stubLua{script: "DYNAMIC"}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/main.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "DYNAMIC\nSTATIC" {
		t.Fatalf("got %q", out)
	}
}

// --- error cases ---

func TestMissingFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[nonexistent.md]]")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	expectErr(t, r, string(body), dir, "nonexistent.md")
}

func TestMissingNestedFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[b.md]]")
	writeFile(t, dir+"/b.md", "![[c.md]]")
	// c.md doesn't exist
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	expectErr(t, r, string(body), dir, "c.md")
}

func TestIncludeDirectory(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(dir+"/adir", 0755)
	writeFile(t, dir+"/a.md", "![[adir]]")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	_, err := r.Resolve(string(body), dir)
	if err == nil {
		t.Fatal("expected error for directory include")
	}
}

// --- edge cases ---

func TestBodyWithNoTrailingNewline(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "X![[b.md]]Y")
	writeFile(t, dir+"/b.md", "MID")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "XMIDY" {
		t.Fatalf("got %q", out)
	}
}

func TestIncludeBodyWithNoTrailingNewline(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[b.md]]")
	writeFile(t, dir+"/b.md", "no newline here")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "no newline here" {
		t.Fatalf("got %q", out)
	}
}

func TestEmptyIncludeFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[b.md]]")
	writeFile(t, dir+"/b.md", "")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "" {
		t.Fatalf("expected empty, got %q", out)
	}
}

func TestOnlyDirectives(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/a.md", "![[b.md]]\n![[c.md]]")
	writeFile(t, dir+"/b.md", "B")
	writeFile(t, dir+"/c.md", "C")
	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/a.md")
	out := mustResolve(t, r, string(body), dir)
	if out != "B\nC" {
		t.Fatalf("got %q", out)
	}
}

// --- realistic composition ---

func TestAgentComposition(t *testing.T) {
	dir := t.TempDir()

	writeFile(t, dir+"/shared/coding_rules.md", `- Always add error handling
- Prefer table-driven tests`)

	writeFile(t, dir+"/shared/style.md", `- Use short variable names
- No comments on obvious code`)

	writeFile(t, dir+"/coder.md", `---
name: coder
model: claude-sonnet-4-20250514
---
You are a Go programmer.

## Rules
![[text:shared/coding_rules.md]]
![[text:shared/style.md]]

Write clean, idiomatic Go.`)

	r := markdown.NewResolver(nil)
	body, _ := os.ReadFile(dir + "/coder.md")
	out := mustResolve(t, r, string(body), dir)

	if !strings.Contains(out, "Always add error handling") {
		t.Fatal("missing coding rules")
	}
	if !strings.Contains(out, "Use short variable names") {
		t.Fatal("missing style rules")
	}
	if !strings.Contains(out, "Write clean, idiomatic Go") {
		t.Fatal("missing closing text")
	}
}

func TestDynamicPromptWithLua(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir+"/main.md", `---
name: assistant
---
You are helpful.

![[lua:context.lua]]

Be concise.`)

	lua := &stubLua{script: "Project: simplgent\nGo version: 1.24"}
	r := markdown.NewResolver(lua)
	body, _ := os.ReadFile(dir + "/main.md")
	out := mustResolve(t, r, string(body), dir)

	if !strings.Contains(out, "Project: simplgent") {
		t.Fatal("missing lua output")
	}
	if !strings.Contains(out, "Be concise.") {
		t.Fatal("missing closing text")
	}
}

func TestEscapedInclude(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "inner.md"), "INCLUDED")

	body := "before\n`![[inner.md]]`\nafter"

	resolver := markdown.NewResolver(nil)
	resolved, err := resolver.Resolve(body, dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	want := "before\n`![[inner.md]]`\nafter"
	if resolved != want {
		t.Errorf("got:\n%s\n\nwant:\n%s", resolved, want)
	}
}

func TestEscapedIncludeStillIncludesElsewhere(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.md"), "AAA")
	writeFile(t, filepath.Join(dir, "b.md"), "BBB")

	body := "`![[a.md]]`\n![[b.md]]"

	resolver := markdown.NewResolver(nil)
	resolved, err := resolver.Resolve(body, dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	want := "`![[a.md]]`\nBBB"
	if resolved != want {
		t.Errorf("got:\n%s\n\nwant:\n%s", resolved, want)
	}
}

func TestEscapedLuaInclude(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "run.lua"), "print('hello')")

	body := "`![[lua:run.lua]]`"

	resolver := markdown.NewResolver(nil)
	resolved, err := resolver.Resolve(body, dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	want := "`![[lua:run.lua]]`"
	if resolved != want {
		t.Errorf("got %q, want %q", resolved, want)
	}
}
