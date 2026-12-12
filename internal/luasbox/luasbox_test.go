package luasbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"simplgent/internal/luasbox"
)

// writeScript creates a temporary Lua script and returns its path.
func writeScript(t *testing.T, code string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.lua")
	if err := os.WriteFile(path, []byte(code), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestResult(t *testing.T) {
	script := writeScript(t, `result("hello world")`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "hello world" {
		t.Fatalf("got %q, want %q", out, "hello world")
	}
}

func TestResultConcat(t *testing.T) {
	script := writeScript(t, `
result("foo")
result("bar")
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "foobar" {
		t.Fatalf("got %q, want %q", out, "foobar")
	}
}

func TestPrintCaptures(t *testing.T) {
	script := writeScript(t, `print("line one")`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "line one\n" {
		t.Fatalf("got %q, want %q", out, "line one\n")
	}
}

func TestArgsString(t *testing.T) {
	script := writeScript(t, `result(args.name)`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, map[string]any{"name": "alice"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "alice" {
		t.Fatalf("got %q, want %q", out, "alice")
	}
}

func TestArgsNested(t *testing.T) {
	script := writeScript(t, `result(args.config.host .. ":" .. tostring(args.config.port))`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, map[string]any{
		"config": map[string]any{
			"host": "localhost",
			"port": float64(8080),
		},
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "localhost:8080" {
		t.Fatalf("got %q, want %q", out, "localhost:8080")
	}
}

func TestArgsBoolean(t *testing.T) {
	script := writeScript(t, `
if args.verbose then
    result("yes")
else
    result("no")
end
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, map[string]any{"verbose": true})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "yes" {
		t.Fatalf("got %q, want %q", out, "yes")
	}
}

func TestExec(t *testing.T) {
	script := writeScript(t, `result(exec("echo -n hello"))`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "hello" {
		t.Fatalf("got %q, want %q", out, "hello")
	}
}

func TestExecError(t *testing.T) {
	script := writeScript(t, `
local out, err = exec("false")
result("ok")
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "ok" {
		t.Fatalf("got %q, want %q", out, "ok")
	}
}

func TestStringModule(t *testing.T) {
	script := writeScript(t, `
local s = require("string")
result(s.upper("hello"))
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "HELLO" {
		t.Fatalf("got %q, want %q", out, "HELLO")
	}
}

func TestMathModule(t *testing.T) {
	script := writeScript(t, `
local m = require("math")
result(tostring(m.floor(3.7)))
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "3" {
		t.Fatalf("got %q, want %q", out, "3")
	}
}

func TestTableModule(t *testing.T) {
	script := writeScript(t, `
local t = require("table")
local list = {"c", "a", "b"}
t.sort(list)
result(list[1] .. list[2] .. list[3])
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "abc" {
		t.Fatalf("got %q, want %q", out, "abc")
	}
}

func TestModuleAuto(t *testing.T) {
	policy := &luasbox.ToolPolicy{
		Modules: map[string]string{"string": "auto"},
	}
	script := writeScript(t, `
local s = require("string")
result(s.reverse("abc"))
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "cba" {
		t.Fatalf("got %q, want %q", out, "cba")
	}
}

func TestModulePromptApproved(t *testing.T) {
	policy := &luasbox.ToolPolicy{
		Modules: map[string]string{"string": "prompt"},
	}
	gk := &luasbox.AutoApprover{}
	script := writeScript(t, `
local s = require("string")
result(s.len("test"))
`)
	sb := luasbox.NewSandbox(policy, gk)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "4" {
		t.Fatalf("got %q, want %q", out, "4")
	}
}

func TestModuleDenied(t *testing.T) {
	policy := &luasbox.ToolPolicy{
		Modules: map[string]string{"io": "deny"},
	}
	script := writeScript(t, `
local ok, err = require("io")
if ok == nil then
    result("denied: " .. err)
else
    result("should not reach here")
end
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "denied: module \"io\" denied by policy" {
		t.Fatalf("got %q", out)
	}
}

func TestModuleNotAvailable(t *testing.T) {
	script := writeScript(t, `
local ok, err = require("nonexistent")
if ok == nil then
    result("not found: " .. err)
end
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "not found: module \"nonexistent\" not found" {
		t.Fatalf("got %q", out)
	}
}

func TestFunctionPromptApproved(t *testing.T) {
	var capturedName string
	var capturedArgs []string

	policy := &luasbox.ToolPolicy{
		Modules:   map[string]string{"io": "prompt"},
		Functions: map[string]string{"io.write": "prompt"},
	}
	gk := &mockGatekeeper{
		approveCall: func(name string, args []string) bool {
			capturedName = name
			capturedArgs = args
			return true
		},
	}
	// io.write goes to real stdout, not our capture buffer, so we verify
	// the gatekeeper was called with the right name and args.
	script := writeScript(t, `
local io = require("io")
io.write("from prompt func")
result("ok")
`)
	sb := luasbox.NewSandbox(policy, gk)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "ok" {
		t.Fatalf("got %q, want %q", out, "ok")
	}
	if capturedName != "io.write" {
		t.Fatalf("gatekeeper got name %q, want %q", capturedName, "io.write")
	}
	if len(capturedArgs) == 0 || capturedArgs[0] != "from prompt func" {
		t.Fatalf("gatekeeper got args %v, want [from prompt func]", capturedArgs)
	}
}

func TestFunctionDenied(t *testing.T) {
	policy := &luasbox.ToolPolicy{
		Modules:   map[string]string{"io": "prompt"},
		Functions: map[string]string{"io.open": "deny"},
	}
	gk := &luasbox.AutoApprover{}
	script := writeScript(t, `
local io = require("io")
local ok, err = io.open("/etc/passwd", "r")
if ok == nil then
    result("blocked: " .. err)
else
    result("should not reach here")
end
`)
	sb := luasbox.NewSandbox(policy, gk)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "blocked: function \"io.open\" denied by policy" {
		t.Fatalf("got %q", out)
	}
}

func TestFunctionPromptArgs(t *testing.T) {
	var capturedName string
	var capturedArgs []string

	policy := &luasbox.ToolPolicy{
		Modules:   map[string]string{"io": "prompt"},
		Functions: map[string]string{"io.open": "prompt:args"},
	}
	gk := &mockGatekeeper{
		approveCall: func(name string, args []string) bool {
			capturedName = name
			capturedArgs = args
			return true
		},
	}
	script := writeScript(t, `
local io = require("io")
local f, err = io.open("/tmp/test.txt", "w")
if f then
    result("opened")
    f:close()
else
    result("failed: " .. err)
end
`)
	sb := luasbox.NewSandbox(policy, gk)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "opened" {
		t.Fatalf("got %q, want %q", out, "opened")
	}
	if capturedName != "io.open" {
		t.Fatalf("gatekeeper got name %q, want %q", capturedName, "io.open")
	}
	if len(capturedArgs) < 2 || capturedArgs[0] != "/tmp/test.txt" || capturedArgs[1] != "w" {
		t.Fatalf("gatekeeper got args %v, want [/tmp/test.txt w]", capturedArgs)
	}
}

func TestGatekeeperDeniesCall(t *testing.T) {
	policy := &luasbox.ToolPolicy{
		Modules:   map[string]string{"io": "prompt"},
		Functions: map[string]string{"io.open": "prompt:args"},
	}
	gk := &mockGatekeeper{
		approveCall: func(name string, args []string) bool {
			return false // deny everything
		},
	}
	script := writeScript(t, `
local io = require("io")
local f, err = io.open("/etc/passwd", "r")
if f == nil then
    result("denied: " .. err)
else
    result("should not reach here")
end
`)
	sb := luasbox.NewSandbox(policy, gk)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "denied: function \"io.open\" denied by user" {
		t.Fatalf("got %q", out)
	}
}

func TestGatekeeperDeniesModule(t *testing.T) {
	policy := &luasbox.ToolPolicy{
		Modules: map[string]string{"io": "prompt"},
	}
	gk := &mockGatekeeper{
		approveModule: func(name string) bool {
			return false
		},
	}
	script := writeScript(t, `
local ok, err = require("io")
if ok == nil then
    result("denied: " .. err)
end
`)
	sb := luasbox.NewSandbox(policy, gk)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "denied: module \"io\" denied by user" {
		t.Fatalf("got %q", out)
	}
}

func TestOsTimeAvailable(t *testing.T) {
	script := writeScript(t, `
local t = os.time()
result(tostring(type(t)))
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	_, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
}

func TestOsExecuteBlocked(t *testing.T) {
	script := writeScript(t, `
if os.execute == nil then
    result("blocked")
end
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "blocked" {
		t.Fatalf("got %q, want blocked", out)
	}
}

func TestLuaError(t *testing.T) {
	script := writeScript(t, `error("something went wrong")`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	_, err := sb.Execute(script, nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestSyntaxError(t *testing.T) {
	script := writeScript(t, `if then end`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	_, err := sb.Execute(script, nil)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestSandboxIsolation(t *testing.T) {
	// os.execute should always be nil since it's not in the safe os table.
	script := writeScript(t, `
if os.execute == nil then result("safe") end
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "safe" {
		t.Fatalf("got %q, want safe", out)
	}
}

func TestIoLines(t *testing.T) {
	policy := &luasbox.ToolPolicy{
		Modules: map[string]string{"io": "auto", "table": "auto"},
	}
	dir := t.TempDir()
	path := dir + "/lines.txt"
	os.WriteFile(path, []byte("aaa\nbbb\nccc\n"), 0644)

	script := writeScript(t, `
local io = require("io")
local table = require("table")
local f = io.open("`+path+`", "r")
local lines = {}
for line in f:lines() do
    lines[#lines+1] = line
end
f:close()
result(table.concat(lines, "|"))
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "aaa|bbb|ccc" {
		t.Fatalf("got %q, want %q", out, "aaa|bbb|ccc")
	}
}

func TestMultipleExecs(t *testing.T) {
	script := writeScript(t, `
local a = exec("echo -n one")
local b = exec("echo -n two")
result(a .. " " .. b)
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "one two" {
		t.Fatalf("got %q, want %q", out, "one two")
	}
}

func TestExecuteIsolationBetweenRuns(t *testing.T) {
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	s1 := writeScript(t, `result("first")`)
	out1, err := sb.Execute(s1, nil)
	if err != nil {
		t.Fatalf("Execute 1: %v", err)
	}
	if out1 != "first" {
		t.Fatalf("run 1: got %q, want %q", out1, "first")
	}

	s2 := writeScript(t, `result("second")`)
	out2, err := sb.Execute(s2, nil)
	if err != nil {
		t.Fatalf("Execute 2: %v", err)
	}
	if out2 != "second" {
		t.Fatalf("run 2: got %q, want %q", out2, "second")
	}
}

// --- io.read tests ----------------------------------------------------------

func TestIoReadStarL(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto", "table": "auto"}}
	dir := t.TempDir()
	path := dir + "/read_l.txt"
	os.WriteFile(path, []byte("line one\nline two\nline three\n"), 0644)

	script := writeScript(t, `
local io = require("io")
local table = require("table")
local f = io.open("`+path+`", "r")
local a = f:read("*l")
local b = f:read("*l")
local c = f:read("*l")
f:close()
result(a .. "|" .. b .. "|" .. c)
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "line one|line two|line three" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadStarLCRLF(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/crlf.txt"
	os.WriteFile(path, []byte("aaa\r\nbbb\r\n"), 0644)

	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local a = f:read("*l")
local b = f:read("*l")
f:close()
result(a .. "|" .. b)
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "aaa|bbb" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadStarLDefault(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/default.txt"
	os.WriteFile(path, []byte("hello\nworld\n"), 0644)

	// read() with no args defaults to *l
	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local a = f:read()
local b = f:read()
f:close()
result(a .. "|" .. b)
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "hello|world" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadStarCapitalL(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/read_L.txt"
	os.WriteFile(path, []byte("aaa\nbbb\n"), 0644)

	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local a = f:read("*L")
local b = f:read("*L")
f:close()
result(a .. "|" .. b)
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "aaa\n|bbb\n" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadStarA(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/read_a.txt"
	os.WriteFile(path, []byte("hello world"), 0644)

	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local all = f:read("*a")
f:close()
result(all)
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "hello world" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadStarAEmpty(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/empty.txt"
	os.WriteFile(path, []byte(""), 0644)

	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local all = f:read("*a")
f:close()
result(all)
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "" {
		t.Fatalf("expected empty, got %q", out)
	}
}

func TestIoReadStarN(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/read_n.txt"
	os.WriteFile(path, []byte("42 3.14"), 0644)

	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local a = f:read("*n")
local b = f:read("*n")
f:close()
result(tostring(a) .. "|" .. tostring(b))
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "42|3.14" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadByteCount(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/bytes.txt"
	os.WriteFile(path, []byte("abcdef"), 0644)

	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local a = f:read(3)
local b = f:read(3)
f:close()
result(a .. "|" .. b)
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "abc|def" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadMultipleFormats(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto", "table": "auto"}}
	dir := t.TempDir()
	path := dir + "/multi.txt"
	// Two lines: first has a word, second has a number.
	os.WriteFile(path, []byte("hello\n42\n"), 0644)

	script := writeScript(t, `
local io = require("io")
local table = require("table")
local f = io.open("`+path+`", "r")
local word, num = f:read("*l", "*n")
f:close()
result(word .. "|" .. tostring(num))
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "hello|42" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadEOF(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/eof.txt"
	os.WriteFile(path, []byte("one line\n"), 0644)

	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local a = f:read("*l")
local b = f:read("*l")
f:close()
result(tostring(a) .. "|" .. tostring(b))
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "one line|nil" {
		t.Fatalf("got %q", out)
	}
}

func TestIoReadSeek(t *testing.T) {
	policy := &luasbox.ToolPolicy{Modules: map[string]string{"io": "auto"}}
	dir := t.TempDir()
	path := dir + "/seek.txt"
	os.WriteFile(path, []byte("abcdef"), 0644)

	script := writeScript(t, `
local io = require("io")
local f = io.open("`+path+`", "r")
local a = f:read(3)
	f:seek("set", 0)
local b = f:read(3)
f:close()
result(a .. "|" .. b)
`)
	sb := luasbox.NewSandbox(policy, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "abc|abc" {
		t.Fatalf("got %q", out)
	}
}

func TestRuntimeGlobals(t *testing.T) {
	script := writeScript(t, `
result(runtime.platform)
`)
	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out == "" {
		t.Fatal("runtime.platform is empty")
	}
	// Should contain arch and os separated by dashes.
	if len(out) < 3 {
		t.Fatalf("runtime.platform too short: %q", out)
	}

	// Verify all fields are accessible without error.
	script2 := writeScript(t, `
local parts = ""
parts = parts .. tostring(runtime.date) .. "|"
parts = parts .. tostring(runtime.time) .. "|"
parts = parts .. tostring(runtime.language) .. "|"
parts = parts .. tostring(runtime.region) .. "|"
parts = parts .. tostring(runtime.platform) .. "|"
parts = parts .. tostring(runtime.working_directory)
result(parts)
`)
	out2, err := sb.Execute(script2, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	parts := strings.Split(out2, "|")
	if len(parts) != 6 {
		t.Fatalf("expected 6 fields, got %d: %q", len(parts), out2)
	}
	// language and region come from the system locale (go-locale) and are
	// environment-dependent: on minimal environments such as locale "C" on
	// CI runners, region is empty and language may be a bare token like "C".
	// Their presence is already guaranteed by the 6-field split above, so
	// only the environment-independent fields must be non-empty.
	for i, name := range []string{"date", "time", "language", "region", "platform", "working_directory"} {
		if name == "language" || name == "region" {
			continue
		}
		if parts[i] == "" {
			t.Fatalf("field %s is empty in %q", name, out2)
		}
	}
}

func TestRuntimeGlobalsForEachSandbox(t *testing.T) {
	// Verify that each sandbox gets its own runtime globals.
	sb1 := luasbox.NewSandbox(nil, nil)
	defer sb1.Close()
	sb2 := luasbox.NewSandbox(nil, nil)
	defer sb2.Close()

	s1 := writeScript(t, `result(runtime.working_directory)`)
	s2 := writeScript(t, `result(runtime.working_directory)`)

	out1, err := sb1.Execute(s1, nil)
	if err != nil {
		t.Fatalf("Execute 1: %v", err)
	}
	out2, err := sb2.Execute(s2, nil)
	if err != nil {
		t.Fatalf("Execute 2: %v", err)
	}
	if out1 != out2 {
		t.Fatalf("working_directory differs: %q vs %q", out1, out2)
	}
}

func TestRequireLuaFile(t *testing.T) {
	dir := t.TempDir()

	// Write a simple module that returns a table.
	os.WriteFile(filepath.Join(dir, "mymod.lua"), []byte(`
local M = {}
function M.greet(name)
  return "hello " .. name
end
return M
`), 0644)

	script := filepath.Join(dir, "main.lua")
	os.WriteFile(script, []byte(`
local mymod = require("mymod")
result(mymod.greet("world"))
`), 0644)

	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "hello world" {
		t.Fatalf("got %q, want %q", out, "hello world")
	}
}

func TestRequireLuaFileDotPath(t *testing.T) {
	dir := t.TempDir()

	// Write nested module: lib/utils.lua
	os.MkdirAll(filepath.Join(dir, "lib"), 0755)
	os.WriteFile(filepath.Join(dir, "lib", "utils.lua"), []byte(`
local string = require("string")
local utils = {}
function utils.upper(s)
  return string.upper(s)
end
return utils
`), 0644)

	script := filepath.Join(dir, "main.lua")
	os.WriteFile(script, []byte(`
local utils = require("lib.utils")
result(utils.upper("hello"))
`), 0644)

	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "HELLO" {
		t.Fatalf("got %q, want %q", out, "HELLO")
	}
}

func TestRequireLuaFileCaching(t *testing.T) {
	dir := t.TempDir()

	// Module with a counter to verify caching.
	os.WriteFile(filepath.Join(dir, "counter.lua"), []byte(`
local M = _G._counter_test or { n = 0 }
M.n = M.n + 1
_G._counter_test = M
return M
`), 0644)

	script := filepath.Join(dir, "main.lua")
	os.WriteFile(script, []byte(`
local a = require("counter")
local b = require("counter")
result(tostring(a == b) .. "|" .. tostring(a.n))
`), 0644)

	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out != "true|1" {
		t.Fatalf("got %q, want %q", out, "true|1")
	}
}

func TestRequireLuaNotFound(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "main.lua")
	os.WriteFile(script, []byte(`
local ok, err = require("nonexistent")
result(tostring(ok) .. "|" .. tostring(err))
`), 0644)

	sb := luasbox.NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.Execute(script, nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(out, "not found") {
		t.Fatalf("expected 'not found' in output, got %q", out)
	}
}

// --- mock gatekeeper --------------------------------------------------------

type mockGatekeeper struct {
	approveModule func(name string) bool
	approveCall   func(name string, args []string) bool
}

func (m *mockGatekeeper) ApproveModule(name string) bool {
	if m.approveModule != nil {
		return m.approveModule(name)
	}
	return true
}

func (m *mockGatekeeper) ApproveCall(name string, args []string) bool {
	if m.approveCall != nil {
		return m.approveCall(name, args)
	}
	return true
}
