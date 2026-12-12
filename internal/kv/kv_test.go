package kv

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// TestSetGetDeleteRoundtrip covers basic CRUD, binary-safe values (NUL bytes
// and invalid UTF-8), full-overwrite semantics, delete→ErrNotFound, and
// idempotent delete.
func TestSetGetDeleteRoundtrip(t *testing.T) {
	st := openTestStore(t)

	if _, err := st.Get("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing Get: want ErrNotFound, got %v", err)
	}

	binary := []byte{0x00, 0x01, 0xff, 0xfe, 'h', 'i', 0x80, 0x81}
	if err := st.Set("bin", binary); err != nil {
		t.Fatalf("Set: %v", err)
	}
	got, err := st.Get("bin")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !bytes.Equal(got, binary) {
		t.Fatalf("binary roundtrip: got %v, want %v", got, binary)
	}

	// Overwrite is a full replacement, not a merge.
	if err := st.Set("bin", []byte("x")); err != nil {
		t.Fatalf("overwrite Set: %v", err)
	}
	got, _ = st.Get("bin")
	if string(got) != "x" {
		t.Fatalf("overwrite: got %q, want %q", got, "x")
	}

	if err := st.Delete("bin"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := st.Get("bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after Delete: want ErrNotFound, got %v", err)
	}
	if err := st.Delete("bin"); err != nil {
		t.Fatalf("second Delete must be idempotent nil: %v", err)
	}
}

// TestDurabilityCloseOpenAndDoubleOpen proves data survives Close→Open,
// Close is idempotent, and a second concurrent Open of the same path fails
// on bbolt's file lock.
func TestDurabilityCloseOpenAndDoubleOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kv.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := st.Set("persist", []byte{0x00, 'p'}); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("second Close must be idempotent nil: %v", err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	got, err := st2.Get("persist")
	if err != nil {
		t.Fatalf("Get after reopen: %v", err)
	}
	if !bytes.Equal(got, []byte{0x00, 'p'}) {
		t.Fatalf("value not durable across reopen: %v", got)
	}

	// Concurrent second Open must fail on the flock — this is the signal
	// another process (or System) owns the file.
	if _, err := Open(path); err == nil {
		t.Fatal("second concurrent Open must fail while the first holds the lock")
	}

	// The held store keeps working after the failed attempt.
	if err := st2.Set("after", []byte("ok")); err != nil {
		t.Fatalf("Set after failed double-open: %v", err)
	}
}

// TestUpdateAtomicity hammers one key with concurrent read-modify-write
// increments: the final value must be exactly N×M (no lost updates).
func TestUpdateAtomicity(t *testing.T) {
	st := openTestStore(t)
	const goroutines, per = 8, 200

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				err := st.Update("rmw", func(old []byte, exists bool) ([]byte, error) {
					n := 0
					if exists {
						n, _ = strconv.Atoi(string(old))
					}
					return []byte(strconv.Itoa(n + 1)), nil
				})
				if err != nil {
					t.Errorf("Update: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	got, err := st.Get("rmw")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	n, err := strconv.Atoi(string(got))
	if err != nil {
		t.Fatalf("final value not a number: %q", got)
	}
	if want := goroutines * per; n != want {
		t.Fatalf("lost updates: final=%d, want %d", n, want)
	}
}

// TestConcurrentMixedOps runs Set/Get/List/Delete across several prefixes
// concurrently: race-clean under -race, and every List snapshot is byte-lex
// sorted with only prefix-matching keys.
func TestConcurrentMixedOps(t *testing.T) {
	st := openTestStore(t)
	const n = 60
	var wg sync.WaitGroup

	for _, p := range []string{"p1/", "p2/", "plan/", "z"} {
		p := p
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				if err := st.Set(fmt.Sprintf("%s%03d", p, i), []byte(fmt.Sprintf("val-%s-%03d", p, i))); err != nil {
					t.Errorf("Set: %v", err)
					return
				}
			}
		}()
	}

	for l := 0; l < 2; l++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				keys, err := st.List("p1/")
				if err != nil {
					t.Errorf("List: %v", err)
					return
				}
				if !sort.StringsAreSorted(keys) {
					t.Errorf("List snapshot not byte-sorted: %v", keys)
					return
				}
				for _, k := range keys {
					if !strings.HasPrefix(k, "p1/") {
						t.Errorf("List leaked key %q outside prefix", k)
						return
					}
				}
			}
		}()
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			if _, err := st.Get(fmt.Sprintf("p2/%03d", i)); err != nil && !errors.Is(err, ErrNotFound) {
				t.Errorf("Get: %v", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			if err := st.Delete(fmt.Sprintf("z%03d", i)); err != nil {
				t.Errorf("Delete: %v", err)
				return
			}
		}
	}()
	wg.Wait()

	// Settle the racy prefix deterministically, then confirm Delete.
	for i := 0; i < n; i++ {
		if err := st.Delete(fmt.Sprintf("z%03d", i)); err != nil {
			t.Fatalf("final Delete: %v", err)
		}
	}
	keys, err := st.List("z")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("deleted prefix still present: %v", keys)
	}
}

// TestUpdateFnErrorPreservesOldValue: an fn error propagates and performs
// no write — on an existing key the old value survives, on a missing key
// the key stays missing.
func TestUpdateFnErrorPreservesOldValue(t *testing.T) {
	st := openTestStore(t)
	if err := st.Set("u", []byte("old")); err != nil {
		t.Fatalf("Set: %v", err)
	}

	boom := errors.New("boom")
	if err := st.Update("u", func([]byte, bool) ([]byte, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("fn error must propagate: got %v", err)
	}
	got, err := st.Get("u")
	if err != nil || string(got) != "old" {
		t.Fatalf("old value must be preserved: got %q, err %v", got, err)
	}

	if err := st.Update("absent", func([]byte, bool) ([]byte, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("fn error on missing key must propagate: got %v", err)
	}
	if _, err := st.Get("absent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("key must stay missing after fn error: got %v", err)
	}

	// Success path creates the missing key and reports exists=false.
	if err := st.Update("absent", func(old []byte, exists bool) ([]byte, error) {
		if exists {
			t.Error("fn must see exists=false for a missing key")
		}
		return []byte("made"), nil
	}); err != nil {
		t.Fatalf("Update create: %v", err)
	}
	got, err = st.Get("absent")
	if err != nil || string(got) != "made" {
		t.Fatalf("created value: got %q, err %v", got, err)
	}
}

// TestListPrefixEdges pins the byte-lex ordering and prefix-boundary
// semantics: "" lists everything, "a" matches "a" and "ab" but not "b",
// "plan/" does not leak "plan/xy" past "plan/x" ordering, and no match is
// an empty non-nil slice.
func TestListPrefixEdges(t *testing.T) {
	st := openTestStore(t)
	for _, k := range []string{"a", "ab", "b", "plan/x", "plan/xy"} {
		if err := st.Set(k, []byte(k)); err != nil {
			t.Fatalf("Set %q: %v", k, err)
		}
	}

	cases := []struct {
		prefix string
		want   []string
	}{
		{"", []string{"a", "ab", "b", "plan/x", "plan/xy"}},
		{"a", []string{"a", "ab"}},
		{"plan/", []string{"plan/x", "plan/xy"}},
		{"zzz", []string{}},
	}
	for _, c := range cases {
		got, err := st.List(c.prefix)
		if err != nil {
			t.Fatalf("List(%q): %v", c.prefix, err)
		}
		if got == nil {
			t.Fatalf("List(%q) must return a non-nil slice", c.prefix)
		}
		if len(got) != len(c.want) {
			t.Fatalf("List(%q) = %v, want %v", c.prefix, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("List(%q) = %v, want %v", c.prefix, got, c.want)
			}
		}
	}
}

// TestLimitsAndClosed: 1 MiB value cap, 1–4096 byte key contract, and
// ErrClosed on every operation after Close.
func TestLimitsAndClosed(t *testing.T) {
	st := openTestStore(t)

	exact := make([]byte, maxValueBytes)
	if err := st.Set("max", exact); err != nil {
		t.Fatalf("exactly 1 MiB must fit: %v", err)
	}
	if err := st.Set("max", make([]byte, maxValueBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("1 MiB+1: want ErrTooLarge, got %v", err)
	}
	if err := st.Update("max", func([]byte, bool) ([]byte, error) {
		return make([]byte, maxValueBytes+1), nil
	}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Update oversize: want ErrTooLarge, got %v", err)
	}
	if got, _ := st.Get("max"); len(got) != maxValueBytes {
		t.Fatalf("oversize Update must not write: len=%d", len(got))
	}

	if err := st.Set("", nil); !errors.Is(err, ErrKeyInvalid) {
		t.Fatalf("empty key: want ErrKeyInvalid, got %v", err)
	}
	if err := st.Set(strings.Repeat("k", maxKeyBytes+1), nil); !errors.Is(err, ErrKeyInvalid) {
		t.Fatalf("4097-byte key: want ErrKeyInvalid, got %v", err)
	}
	if err := st.Set(strings.Repeat("k", maxKeyBytes), []byte("ok")); err != nil {
		t.Fatalf("4096-byte key must be accepted: %v", err)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := st.Get("max"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Get after Close: want ErrClosed, got %v", err)
	}
	if err := st.Set("max", []byte("x")); !errors.Is(err, ErrClosed) {
		t.Fatalf("Set after Close: want ErrClosed, got %v", err)
	}
	if err := st.Delete("max"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Delete after Close: want ErrClosed, got %v", err)
	}
	if _, err := st.List(""); !errors.Is(err, ErrClosed) {
		t.Fatalf("List after Close: want ErrClosed, got %v", err)
	}
	if err := st.Update("max", func([]byte, bool) ([]byte, error) { return nil, nil }); !errors.Is(err, ErrClosed) {
		t.Fatalf("Update after Close: want ErrClosed, got %v", err)
	}
}
