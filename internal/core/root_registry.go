package core

import (
	"strings"
	"sync"
)

// rootFlagPrefix is the kv key namespace for the durable root registry:
// "root:<threadID>" marks a thread as a root of its own conversation even
// though its ID still carries the dots of its former parentage. Only
// orphaned (formerly dotted) threads ever need a flag — a dotless ID is a
// root by construction (store.NewThread, SpawnSummoned), so the registry
// stores the exception, not the rule.
const rootFlagPrefix = "root:"

// rootRegistry is the in-memory mirror of the kv root flags. Reads are on
// the hot path (rootLog, root gates, plan/sidebar scoping), so the cache
// is authoritative for lookups and kv is the durable write-through —
// orphan_thread writes kv first, then the cache, so a failed write leaves
// no phantom root.
type rootRegistry struct {
	mu    sync.RWMutex
	flags map[string]struct{}
}

func newRootRegistry() *rootRegistry {
	return &rootRegistry{flags: make(map[string]struct{})}
}

// Has reports whether threadID carries the root flag.
func (r *rootRegistry) Has(threadID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.flags[threadID]
	return ok
}

// All returns the flagged thread IDs. Listings need it: an orphan keeps
// its dotted ID, which the structural rules skip as a child, so the merge
// in System.ListThreads reads the registry to find threads that exist
// only because they were flagged.
func (r *rootRegistry) All() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.flags))
	for id := range r.flags {
		out = append(out, id)
	}
	return out
}

// Add records threadID as a root (cache side of the write-through).
func (r *rootRegistry) Add(threadID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flags[threadID] = struct{}{}
}

// RootOf maps any thread ID to the root of its conversation. It extends
// rootThreadID with the durable root registry: a flagged thread is its
// own root even though its ID still contains dots, and its descendants
// resolve to the nearest flagged ancestor (children of an orphan keep the
// "<orig>.<child>.<uuid>" shape). Unflagged IDs behave exactly like
// rootThreadID — the prefix before the first dot, with a dotless ID its
// own root — so the registry only ever overrides the structural default.
// A nil registry (a System built as a bare literal, e.g. in tests) carries
// no flags, so RootOf degrades to the structural rule rather than panicking.
func (s *System) RootOf(threadID string) string {
	rest := threadID
	for {
		if s.rootFlags != nil && s.rootFlags.Has(rest) {
			return rest
		}
		i := strings.LastIndex(rest, ".")
		if i < 0 {
			// No flagged ancestor: the structural rule (first segment).
			return rest
		}
		rest = rest[:i]
	}
}

// IsRootThread reports whether threadID is the root of its own
// conversation: itself flagged (or dotless) and not a descendant of one.
func (s *System) IsRootThread(threadID string) bool {
	return s.RootOf(threadID) == threadID
}

// markRoot durably flags threadID as a root: kv first (the source of
// truth), then the in-memory cache. A kv failure leaves both sides
// unchanged, so the flag can never exist only in memory.
func (s *System) markRoot(threadID string) error {
	if err := s.kv.Set(rootFlagPrefix+threadID, []byte("1")); err != nil {
		return err
	}
	s.rootFlags.Add(threadID)
	return nil
}

// loadRootFlags populates the in-memory registry from kv at startup so
// orphans survive a restart.
func (s *System) loadRootFlags() error {
	keys, err := s.kv.List(rootFlagPrefix)
	if err != nil {
		return err
	}
	for _, key := range keys {
		s.rootFlags.Add(strings.TrimPrefix(key, rootFlagPrefix))
	}
	return nil
}
