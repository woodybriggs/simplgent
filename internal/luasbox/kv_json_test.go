package luasbox

import (
	"path/filepath"
	"testing"
	"time"

	"simplgent/internal/kv"
)

func openTempKV(t *testing.T) *kv.Store {
	t.Helper()
	st, err := kv.Open(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatalf("kv.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestKVBridgeSemantics pins the nil+err surface: missing get is (nil,nil),
// list is {} (never nil) with a working #, set/get roundtrip, delete
// idempotent, and errors come back as nil+"kv: …" — no raises.
func TestKVBridgeSemantics(t *testing.T) {
	st := openTempKV(t)
	sb := NewSandbox(nil, nil, WithKV(st))
	defer sb.Close()

	out, err := sb.ExecuteString(`
local kv = require("kv")

-- missing key: (nil, nil)
local v, e = kv.get("missing")
assert(v == nil and e == nil, "missing get must be (nil,nil), got " .. tostring(v) .. "," .. tostring(e))

-- no match: {} (never nil), err nil, # works
local ks, ke = kv.list("nope/")
assert(type(ks) == "table" and #ks == 0, "empty list must be a table with # == 0")
assert(ke == nil, "empty list err must be nil, got " .. tostring(ke))

-- set/get roundtrip + prefixed list
local ok, se = kv.set("app/config", "hello")
assert(ok == true and se == nil, "set: " .. tostring(se))
local got, ge = kv.get("app/config")
assert(got == "hello" and ge == nil, "get: " .. tostring(ge))
local keys, le = kv.list("app/")
assert(le == nil and #keys == 1 and keys[1] == "app/config", "list: " .. tostring(le))

-- delete idempotent
local d1, e1 = kv.delete("app/config")
local d2, e2 = kv.delete("app/config")
assert(d1 == true and e1 == nil and d2 == true and e2 == nil, "delete must be idempotent")

result("ok")
`)
	if err != nil {
		t.Fatalf("ExecuteString: %v", err)
	}
	if out != "ok" {
		t.Fatalf("unexpected output: %q", out)
	}
}

// TestKVClosedStoreError: a closed store surfaces as nil + "kv: …" on every
// operation, never a raise or a hang.
func TestKVClosedStoreError(t *testing.T) {
	st, err := kv.Open(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatalf("kv.Open: %v", err)
	}
	st.Close()

	sb := NewSandbox(nil, nil, WithKV(st))
	defer sb.Close()

	out, err := sb.ExecuteString(`
local string = require("string")
local kv = require("kv")
local v, e = kv.get("x")
-- go-lua's string.find does plain substring matching (no patterns), so
-- assert the "kv: " prefix with sub instead of an anchored find.
assert(v == nil and e ~= nil and e:sub(1, 4) == "kv: ", "want nil + kv: err, got " .. tostring(v) .. "," .. tostring(e))
local l, le = kv.list("")
assert(l == nil and le ~= nil and le:sub(1, 4) == "kv: ", "closed list: " .. tostring(le))
local ok, se = kv.set("x", "y")
assert(ok == nil and se ~= nil and se:sub(1, 4) == "kv: ", "closed set: " .. tostring(se))
result("ok")
`)
	if err != nil {
		t.Fatalf("ExecuteString: %v", err)
	}
	if out != "ok" {
		t.Fatalf("unexpected output: %q", out)
	}
}

// TestKVRequiresWithKV: without the WithKV option, require("kv") falls
// through to the normal "module not found" path.
func TestKVRequiresWithKV(t *testing.T) {
	sb := NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.ExecuteString(`
local string = require("string")
local m, e = require("kv")
assert(m == nil and e ~= nil and e:find("not found"), "want module-not-found, got " .. tostring(m) .. "," .. tostring(e))
result("ok")
`)
	if err != nil {
		t.Fatalf("ExecuteString: %v", err)
	}
	if out != "ok" {
		t.Fatalf("unexpected output: %q", out)
	}
}

// TestKVUpdateReentrancyGuard: kv.update holds the key's stripe across the
// callback, so a nested kv.* call must return nil + the guard message
// immediately — not deadlock. The whole run is bounded by a timeout.
func TestKVUpdateReentrancyGuard(t *testing.T) {
	st := openTempKV(t)
	sb := NewSandbox(nil, nil, WithKV(st))
	defer sb.Close()

	done := make(chan error, 1)
	go func() {
		_, err := sb.ExecuteString(`
local kv = require("kv")
kv.set("k", "1")
local nested_v, nested_e
local v, e = kv.update("k", function(old)
  nested_v, nested_e = kv.get("k")
  return old .. "x"
end)
assert(v == "1x" and e == nil, "update must succeed, got " .. tostring(v) .. "," .. tostring(e))
assert(nested_v == nil, "nested get must return nil, got " .. tostring(nested_v))
assert(nested_e == "kv: call not allowed inside kv.update", "nested err: " .. tostring(nested_e))
result("ok")
`)
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ExecuteString: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("kv.update deadlocked on a nested kv call")
	}
}

// TestJSONRoundTripAndErrors: encode(decode(s)) is stable, values survive
// the Lua → Go → JSON → Lua trip, and malformed JSON is nil + err.
func TestJSONRoundTripAndErrors(t *testing.T) {
	sb := NewSandbox(nil, nil)
	defer sb.Close()

	out, err := sb.ExecuteString(`
local string = require("string")
local json = require("json")
local src = {a = 1, b = "x", c = true, d = {1, 2}, e = json.null}
local s, e = json.encode(src)
assert(e == nil and type(s) == "string", "encode: " .. tostring(e))
local t2, de = json.decode(s)
assert(de == nil and type(t2) == "table", "decode: " .. tostring(de))
assert(json.encode(t2) == s, "round-trip must be stable")
assert(t2.a == 1 and t2.b == "x", "round-trip must preserve scalar types")
local bad, be = json.decode("{nope")
assert(bad == nil and be ~= nil and be:sub(1, 5) == "json:", "bad decode must be nil + json: err, got " .. tostring(bad) .. "," .. tostring(be))
result("ok")
`)
	if err != nil {
		t.Fatalf("ExecuteString: %v", err)
	}
	if out != "ok" {
		t.Fatalf("unexpected output: %q", out)
	}
}
