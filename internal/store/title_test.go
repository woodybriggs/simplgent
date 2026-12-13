package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SetThreadTitle round-trips through the sidecar: persisted, cached, and
// readable back with its source. The sidecar file must exist on disk so a
// restart's loadTitles sees it.
func TestSetThreadTitleRoundTrip(t *testing.T) {
	s := tempStore(t)
	if err := s.SetThreadTitle("t1", "  Fix the   parser ", "explicit"); err != nil {
		t.Fatalf("SetThreadTitle: %v", err)
	}
	// Whitespace collapses to single spaces.
	if title, src := s.ThreadTitle("t1"); title != "Fix the parser" || src != "explicit" {
		t.Fatalf("ThreadTitle: got (%q, %q), want (%q, %q)", title, src, "Fix the parser", "explicit")
	}
	// Sidecar on disk for restart survival.
	b, err := os.ReadFile(filepath.Join(s.dir, "t1.meta.json"))
	if err != nil {
		t.Fatalf("sidecar not written: %v", err)
	}
	if !strings.Contains(string(b), "Fix the parser") {
		t.Fatalf("sidecar missing title: %s", b)
	}
	// Cache write-through: a fresh load from the same dir sees it.
	s2, err := New(s.dir)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if title, src := s2.ThreadTitle("t1"); title != "Fix the parser" || src != "explicit" {
		t.Fatalf("after reload: got (%q, %q)", title, src)
	}
}

// Validation mirrors TitleMaxLen and rejects empty titles, over-long titles,
// and unknown sources — without writing a sidecar.
func TestSetThreadTitleValidation(t *testing.T) {
	s := tempStore(t)
	if err := s.SetThreadTitle("t1", "   ", "auto"); err == nil {
		t.Fatal("empty title accepted")
	}
	long := strings.Repeat("x", TitleMaxLen+1)
	if err := s.SetThreadTitle("t1", long, "auto"); err == nil {
		t.Fatal("over-long title accepted")
	}
	if err := s.SetThreadTitle("t1", "ok", "derived"); err == nil {
		t.Fatal("unknown source accepted")
	}
	if title, src := s.ThreadTitle("t1"); title != "" || src != "" {
		t.Fatalf("rejected write leaked: (%q, %q)", title, src)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "t1.meta.json")); !os.IsNotExist(err) {
		t.Fatalf("rejected write left a sidecar: %v", err)
	}
}

// An explicit title is protected: auto writes bounce with ErrTitleProtected
// and the stored title is unchanged. Explicit over explicit is allowed
// (rename beats rename).
func TestSetThreadTitleExplicitProtection(t *testing.T) {
	s := tempStore(t)
	if err := s.SetThreadTitle("t1", "Manual name", "explicit"); err != nil {
		t.Fatalf("seed explicit: %v", err)
	}
	if err := s.SetThreadTitle("t1", "Auto guess", "auto"); !errors.Is(err, ErrTitleProtected) {
		t.Fatalf("auto over explicit: got %v, want ErrTitleProtected", err)
	}
	if title, _ := s.ThreadTitle("t1"); title != "Manual name" {
		t.Fatalf("auto write changed the title: %q", title)
	}
	if err := s.SetThreadTitle("t1", "Renamed", "explicit"); err != nil {
		t.Fatalf("explicit over explicit: %v", err)
	}
	// The renamed title is still explicit: auto stays refused.
	if err := s.SetThreadTitle("t1", "Auto guess", "auto"); !errors.Is(err, ErrTitleProtected) {
		t.Fatalf("auto after explicit rename: got %v, want ErrTitleProtected", err)
	}
	// Auto over auto refreshes (never-protected case).
	if err := s.SetThreadTitle("t2", "First auto", "auto"); err != nil {
		t.Fatalf("seed auto: %v", err)
	}
	if err := s.SetThreadTitle("t2", "Refreshed auto", "auto"); err != nil {
		t.Fatalf("auto over auto: %v", err)
	}
}

// An unknown thread reads back as the ("", "") contract: no sidecar, no
// source — callers treat it as "derive the fallback title".
func TestThreadTitleUnknownThread(t *testing.T) {
	s := tempStore(t)
	if title, src := s.ThreadTitle("nope"); title != "" || src != "" {
		t.Fatalf("got (%q, %q), want empty title and source", title, src)
	}
}
