package luasbox

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Shopify/go-lua"

	"simplgent/internal/kv"
)

// Sandbox runs a Lua script in a restricted environment governed by a ToolPolicy.
type Sandbox struct {
	L          *lua.State
	policy     *ToolPolicy
	gatekeeper Gatekeeper
	output     bytes.Buffer
	scriptDir  string // directory of the currently executing script, for require resolution
	kv         *kv.Store
	// sidebar persists Lua-owned sidebar sections (see WithSidebar;
	// nil = require("sidebar") is unavailable).
	sidebar SidebarSetter
	// openers holds per-sandbox module openers checked before the package
	// moduleOpeners map. Modules that need a handle bound to this sandbox
	// (e.g. kv → the store) register here via Options.
	openers map[string]lua.Function
	// inUpdate is set while an kv.update callback is running: any nested
	// kv.* call must fail cleanly because the store's stripe locks are not
	// reentrant (see Sandbox.kvGuard).
	inUpdate bool
	// idGen mints unique record IDs for scripts that create durable
	// entries (registered via WithIDGen; nil = no new_id() global).
	idGen func() string
}

// Option customizes a Sandbox at construction time.
type Option func(*Sandbox)

// WithKV binds a kv.Store to the sandbox so require("kv") resolves. Without
// it, require("kv") falls through to the normal "module not found" path.
func WithKV(store *kv.Store) Option {
	return func(sb *Sandbox) {
		sb.kv = store
		if sb.openers == nil {
			sb.openers = make(map[string]lua.Function)
		}
		sb.openers["kv"] = sb.openKV
	}
}

// WithIDGen registers a global new_id() function backed by fn so scripts
// that create durable records (e.g. plan.lua) can mint unique identifiers
// without a math library in the sandbox.
func WithIDGen(fn func() string) Option {
	return func(sb *Sandbox) {
		sb.idGen = fn
	}
}

// NewSandbox creates a sandboxed Lua VM. The policy controls which standard
// libraries are available and whether each module/function requires approval.
// If gatekeeper is nil, an AutoApprover is used.
func NewSandbox(policy *ToolPolicy, gatekeeper Gatekeeper, opts ...Option) *Sandbox {
	if policy == nil {
		policy = &ToolPolicy{}
	}
	if gatekeeper == nil {
		gatekeeper = AutoApprover{}
	}

	l := lua.NewState()
	sb := &Sandbox{
		L:          l,
		policy:     policy,
		gatekeeper: gatekeeper,
		openers:    make(map[string]lua.Function),
	}
	for _, opt := range opts {
		opt(sb)
	}

	// Open only the base library (_G, print, type, tostring, pcall, etc.).
	// All other libraries are loaded on demand through our custom require.
	lua.Require(l, "_G", lua.BaseOpen, true)
	l.Pop(1) // pop the base library table

	// Register safe os globals (time, difftime).
	sb.registerSafeOS()

	// Register custom require that checks the policy.
	l.PushGoFunction(sb.luaRequire)
	l.SetGlobal("require")

	// Register result(), exec(), and a capturing print().
	l.PushGoFunction(sb.luaResult)
	l.SetGlobal("result")
	l.PushGoFunction(sb.luaExec)
	l.SetGlobal("exec")
	l.PushGoFunction(sb.luaPrint)
	l.SetGlobal("print")

	// Register runtime globals (date, time, locale, platform, cwd).
	sb.registerRuntimeGlobals()

	// Optional new_id() for scripts minting durable record IDs.
	if sb.idGen != nil {
		idGen := sb.idGen
		l.PushGoFunction(func(l *lua.State) int {
			l.PushString(idGen())
			return 1
		})
		l.SetGlobal("new_id")
	}

	return sb
}

// Execute runs the Lua script at scriptPath with the given args. The script
// can call result(s) to set the output and exec(cmd) to run shell commands.
// If args contains a "thread_meta" key, it is also registered as a global.
func (sb *Sandbox) Execute(scriptPath string, args map[string]any) (string, error) {
	// Reset output buffer.
	sb.output.Reset()

	// Track the script directory for require resolution.
	sb.scriptDir = filepath.Dir(scriptPath)

	sb.setArgs(args)

	// Run the script.
	if err := lua.DoFile(sb.L, scriptPath); err != nil {
		return "", fmt.Errorf("lua error: %w", err)
	}

	return sb.output.String(), nil
}

// ExecuteCode runs in-memory Lua code with the same args contract as
// Execute (args global, thread_meta/agent passthrough) but no script
// path — used for embedded scripts such as plan.lua. The script dir is
// cleared, so require resolves built-ins only (plus .lua files relative
// to the working directory).
func (sb *Sandbox) ExecuteCode(code string, args map[string]any) (string, error) {
	sb.output.Reset()
	sb.scriptDir = ""
	sb.setArgs(args)
	if err := lua.DoString(sb.L, code); err != nil {
		return "", fmt.Errorf("lua error: %w", err)
	}
	return sb.output.String(), nil
}

// setArgs publishes the call arguments as the args global — normalizing
// escape sequences first so diffs and multi-line content survive the
// JSON → Go → Lua pipeline (LLMs often double-escape \\n) — and mirrors
// thread_meta/agent as top-level globals when present.
func (sb *Sandbox) setArgs(args map[string]any) {
	args = normalizeEscapes(args)
	pushMap(sb.L, args)
	sb.L.SetGlobal("args")

	if args != nil {
		if meta, ok := args["thread_meta"]; ok {
			pushAny(sb.L, meta)
			sb.L.SetGlobal("thread_meta")
		}
		if agent, ok := args["agent"]; ok {
			pushAny(sb.L, agent)
			sb.L.SetGlobal("agent")
		}
	}
}

// ExecuteString runs a Lua code string (no file path). Used for config files
// and other inline scripts.
func (sb *Sandbox) ExecuteString(code string) (string, error) {
	sb.output.Reset()
	if err := lua.DoString(sb.L, code); err != nil {
		return "", fmt.Errorf("lua error: %w", err)
	}
	return sb.output.String(), nil
}

// Close releases the Lua VM.
func (sb *Sandbox) Close() {
	// go-lua has no public Close; GC handles cleanup.
	_ = sb.L
}

// --- Custom Lua functions ---------------------------------------------------

// require(name) — loads a module through the policy gate.
func (sb *Sandbox) luaRequire(l *lua.State) int {
	name := lua.CheckString(l, 1)
	status := sb.policy.GetModule(name)

	// For non-prompt modules, check _LOADED first (standard caching).
	if status != "prompt" {
		l.Field(lua.RegistryIndex, "_LOADED")
		l.Field(-1, name)
		if !l.IsNil(-1) {
			l.Remove(-2) // remove _LOADED, keep module
			return 1
		}
		l.Pop(2) // pop _LOADED and nil
	}

	switch status {
	case "deny":
		l.PushNil()
		l.PushString(fmt.Sprintf("module %q denied by policy", name))
		return 2

	case "prompt":
		if !sb.gatekeeper.ApproveModule(name) {
			l.PushNil()
			l.PushString(fmt.Sprintf("module %q denied by user", name))
			return 2
		}
	}

	// Find the opener for this module.
	opener, ok := sb.openers[name]
	if ok {
		// Per-sandbox opener wins: it carries handles this sandbox owns.
	} else if opener, ok = moduleOpeners[name]; !ok {
		// Not a built-in module — try to load a .lua file.
		return sb.luaRequireFile(l, name)
	}

	// Open into _LOADED (not as global).
	lua.Require(l, name, opener, false)

	if status == "prompt" {
		// Build a proxy that gates function access.
		sb.buildFunctionProxy(name, l.AbsIndex(-1))
	}

	// Push a copy as the return value, then set the original as global.
	l.PushValue(-1)
	l.SetGlobal(name)
	return 1
}

// luaRequireFile attempts to load a Lua file for require(name).
// It resolves the name by converting dots to path separators (foo.bar → foo/bar.lua)
// and searching relative to the script directory.
func (sb *Sandbox) luaRequireFile(l *lua.State, name string) int {
	// Convert dots to path separators: "json" → "json", "foo.bar" → "foo/bar".
	filePath := strings.ReplaceAll(name, ".", string(os.PathSeparator))

	// Try relative to the script directory first, then absolute/relative as-is.
	var candidates []string
	if sb.scriptDir != "" {
		candidates = append(candidates, filepath.Join(sb.scriptDir, filePath+".lua"))
	}
	candidates = append(candidates, filePath+".lua")

	// Also check if the name already ends in .lua or is a direct path.
	if strings.HasSuffix(name, ".lua") {
		if sb.scriptDir != "" {
			candidates = append(candidates, filepath.Join(sb.scriptDir, name))
		}
		candidates = append(candidates, name)
	}

	var found string
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			found = c
			break
		}
	}

	if found == "" {
		l.PushNil()
		l.PushString(fmt.Sprintf("module %q not found", name))
		return 2
	}

	// Load the file. DoFile pushes the return value (the module table).
	if err := lua.DoFile(l, found); err != nil {
		l.PushNil()
		l.PushString(fmt.Sprintf("error loading module %q: %s", name, err))
		return 2
	}

	// Cache in _LOADED so subsequent require returns the same value.
	l.Field(lua.RegistryIndex, "_LOADED")
	l.PushValue(-2) // copy module value
	l.SetField(-2, name)
	l.Pop(1) // pop _LOADED

	return 1
}

// result(s) — sets the script output.
func (sb *Sandbox) luaResult(l *lua.State) int {
	s := lua.OptString(l, 1, "")
	sb.output.WriteString(s)
	return 0
}

// exec(cmd) — runs a shell command and returns stdout.
func (sb *Sandbox) luaExec(l *lua.State) int {
	cmd := lua.CheckString(l, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	c := exec.CommandContext(ctx, "bash", "-c", cmd)
	out, err := c.CombinedOutput()
	result := strings.TrimSpace(string(out))

	if err != nil {
		l.PushNil()
		if result != "" {
			l.PushString(result + "\nError: " + err.Error())
		} else {
			l.PushString("Error: " + err.Error())
		}
		return 2
	}

	l.PushString(result)
	return 1
}

// print(...) — captures output to the sandbox buffer instead of stdout.
func (sb *Sandbox) luaPrint(l *lua.State) int {
	n := l.Top()
	for i := 1; i <= n; i++ {
		if i > 1 {
			sb.output.WriteString("\t")
		}
		s, _ := l.ToString(i)
		sb.output.WriteString(s)
	}
	sb.output.WriteString("\n")
	return 0
}

// --- Module loading ---------------------------------------------------------

var moduleOpeners = map[string]lua.Function{
	"string": lua.StringOpen,
	"math":   lua.MathOpen,
	"table":  lua.TableOpen,
	"io":     lua.IOOpen,
	"os":     lua.OSOpen,
	"debug":  lua.DebugOpen,
	"bit32":  lua.Bit32Open,
	"json":   jsonOpen,
}

// registerSafeOS opens the full os library, creates a safe table with only
// time and difftime, and stores it as both the "os" global and in _LOADED so
// require("os") returns the safe version.
func (sb *Sandbox) registerSafeOS() {
	l := sb.L

	// Load the full os library into _LOADED.
	lua.Require(l, "os", lua.OSOpen, false)
	osIdx := l.AbsIndex(-1)

	// Create a new table with only safe functions.
	l.NewTable()
	safeIdx := l.AbsIndex(-1)

	// Copy time and difftime from the real os table.
	l.Field(osIdx, "time")
	l.SetField(safeIdx, "time")
	l.Field(osIdx, "difftime")
	l.SetField(safeIdx, "difftime")

	// Overwrite _LOADED["os"] with the safe table.
	l.Field(lua.RegistryIndex, "_LOADED")
	l.PushValue(safeIdx)
	l.SetField(-2, "os")
	l.Pop(1) // pop _LOADED

	// Set as the os global.
	l.SetGlobal("os") // pops safe table

	// Clean stack (pop full os table).
	l.Pop(1)
}

// registerRuntimeGlobals pushes a "runtime" global table containing date, time,
// locale, platform, and working directory information.
func (sb *Sandbox) registerRuntimeGlobals() {
	l := sb.L
	g := GetLuaRuntimeGlobals()

	l.CreateTable(0, 6)
	l.PushString(g.Date)
	l.SetField(-2, "date")
	l.PushString(g.Time)
	l.SetField(-2, "time")
	l.PushString(g.Language)
	l.SetField(-2, "language")
	l.PushString(g.Region)
	l.SetField(-2, "region")
	l.PushString(g.PlatformTriple)
	l.SetField(-2, "platform")
	l.PushString(g.WorkingDirectory)
	l.SetField(-2, "working_directory")

	l.SetGlobal("runtime")
}

// --- Function-level proxy ---------------------------------------------------

// buildFunctionProxy creates a proxy table for a module that gates function
// access through the policy. Each function in the real module table is wrapped
// at init time based on the policy.
func (sb *Sandbox) buildFunctionProxy(moduleName string, realTableIdx int) {
	l := sb.L

	// Store the real module table in the registry so we can reference it.
	l.SetField(lua.RegistryIndex, "_mod_"+moduleName)

	// Create an empty proxy table.
	l.NewTable()
	proxyIdx := l.AbsIndex(-1)

	// Iterate the real module table and build the proxy.
	l.Field(lua.RegistryIndex, "_mod_"+moduleName)
	realIdx := l.AbsIndex(-1)

	l.PushNil() // first key for Next
	for l.Next(realIdx) {
		// key is at -2, value at -1
		keyIdx := l.AbsIndex(-2)
		valIdx := l.AbsIndex(-1)

		key, ok := l.ToString(keyIdx)
		if !ok {
			l.Pop(1) // pop value, keep key for next iteration
			continue
		}

		fullName := moduleName + "." + key
		funcPolicy := sb.policy.GetFunction(fullName)

		switch funcPolicy {
		case "deny":
			denyName := fullName
			l.PushGoFunction(func(l *lua.State) int {
				l.PushNil()
				l.PushString(fmt.Sprintf("function %q denied by policy", denyName))
				return 2
			})

		case "prompt", "prompt:args":
			// Copy real function as upvalue for the wrapper closure.
			l.PushValue(valIdx)
			fname := fullName
			gk := sb.gatekeeper
			l.PushGoClosure(func(l *lua.State) int {
				// Collect call arguments for the gatekeeper.
				nargs := l.Top()
				callArgs := make([]string, nargs)
				for i := 1; i <= nargs; i++ {
					callArgs[i-1], _ = l.ToString(i)
				}

				if !gk.ApproveCall(fname, callArgs) {
					l.PushNil()
					l.PushString(fmt.Sprintf("function %q denied by user", fname))
					return 2
				}

				// Call the real function (upvalue 1).
				l.PushValue(lua.UpValueIndex(1))
				l.Insert(1)
				l.Call(nargs, lua.MultipleReturns)
				return l.Top()
			}, 1)

		default: // auto or undeclared
			l.PushValue(valIdx) // copy real function directly
		}

		l.SetField(proxyIdx, key)
		l.Pop(1) // pop value from Next iteration
	}

	l.Pop(1) // pop real table from Next

	// Clean stack to just the proxy.
	l.SetTop(proxyIdx)
}

// --- Helpers ----------------------------------------------------------------

// pushMap pushes a Go map as a Lua table onto the stack.
func pushMap(l *lua.State, m map[string]any) {
	if m == nil {
		l.CreateTable(0, 0)
		return
	}
	l.CreateTable(0, len(m))
	for k, v := range m {
		pushAny(l, v)
		l.SetField(-2, k)
	}
}

// pushAny pushes a Go value as the closest Lua type.
func pushAny(l *lua.State, v any) {
	switch val := v.(type) {
	case nil:
		l.PushNil()
	case bool:
		l.PushBoolean(val)
	case float64:
		l.PushNumber(val)
	case int:
		l.PushInteger(val)
	case string:
		l.PushString(val)
	case map[string]any:
		pushMap(l, val)
	case []any:
		l.CreateTable(len(val), 0)
		for i, elem := range val {
			pushAny(l, elem)
			l.RawSetInt(-2, i+1)
		}
	case []string:
		l.CreateTable(len(val), 0)
		for i, elem := range val {
			l.PushString(elem)
			l.RawSetInt(-2, i+1)
		}
	default:
		l.PushString(fmt.Sprintf("%v", val))
	}
}

// normalizeEscapes deep-copies a map and decodes residual escape sequences
// in string values. After json.Unmarshal, double-escaped content like \\n
// (literal backslash-n) is restored to \n (actual newline), and \\" to ".
// Order matters: \\ must be handled before \n to avoid \\n → newline.
func normalizeEscapes(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = normalizeValue(v)
	}
	return out
}

func normalizeValue(v any) any {
	switch val := v.(type) {
	case string:
		s := strings.ReplaceAll(val, `\\`, "\x00")
		s = strings.ReplaceAll(s, `\n`, "\n")
		s = strings.ReplaceAll(s, `\t`, "\t")
		s = strings.ReplaceAll(s, `\"`, `"`)
		s = strings.ReplaceAll(s, `\r`, "\r")
		s = strings.ReplaceAll(s, "\x00", `\`)
		return s
	case map[string]any:
		return normalizeEscapes(val)
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = normalizeValue(elem)
		}
		return out
	default:
		return v
	}
}
