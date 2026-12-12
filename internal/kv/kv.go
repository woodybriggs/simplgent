// Package kv provides the durable key-value store backing the Lua `kv`
// module (and any other Go-side consumers). Keys are opaque bytes — Lua
// owns namespacing — and values are limited to 1 MiB.
//
// Concurrency model: a single bbolt DB with one bucket ("kv"). Every
// read-modify-write primitive (Set, Delete, Update) serializes on a
// striped mutex taken BEFORE touching bolt, so concurrent writers never
// interleave a read and write of the same key. Readers (Get, List) rely
// on bolt MVCC read snapshots and take no lock. Stripes are a fixed
// 256-entry array indexed by fnv1a(key)&255: a key→mutex map would be
// unbounded cardinality and mutexes can't be safely deleted, so
// colliding keys merely share a stripe (correct, slightly coarser).
package kv

import (
	"errors"
	"hash/fnv"
	"sync"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Sentinel errors returned by every Store method. Callers should compare
// with errors.Is.
var (
	// ErrNotFound: Get on a key that does not exist.
	ErrNotFound = errors.New("kv: key not found")
	// ErrClosed: any operation on a closed Store.
	ErrClosed = errors.New("kv: store closed")
	// ErrTooLarge: value exceeds the 1 MiB limit.
	ErrTooLarge = errors.New("kv: value too large")
	// ErrKeyInvalid: key is empty or longer than 4096 bytes.
	ErrKeyInvalid = errors.New("kv: invalid key")
)

const (
	bucketName    = "kv"
	maxValueBytes = 1 << 20 // 1 MiB
	maxKeyBytes   = 4096
	stripeCount   = 256
)

// Store is a durable key-value store backed by a single bbolt database.
// The zero value is not usable; call Open.
type Store struct {
	db      *bolt.DB
	stripes [stripeCount]sync.Mutex
	closed  atomic.Bool
}

// Open opens (creating if needed) the store at path. Timeout guards
// against another process holding the file lock: two Opens of the same
// path fail with a timeout error (see NewSystem for how that surfaces).
func Open(path string) (*Store, error) {
	db, err := bolt.Open(path, 0600, &bolt.Options{Timeout: 1 * time.Second, NoSync: false})
	if err != nil {
		return nil, err
	}
	// Ensure the bucket exists up front so Get/List never special-case it.
	err = db.Update(func(tx *bolt.Tx) error {
		_, e := tx.CreateBucketIfNotExists([]byte(bucketName))
		return e
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close shuts the store down. Idempotent: closing an already-closed (or
// nil-receiver) store is a no-op returning nil.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	if s.closed.Swap(true) {
		return nil
	}
	return s.db.Close()
}

// stripe returns the mutex guarding key. Pure function of the key bytes.
func (s *Store) stripe(key string) *sync.Mutex {
	h := fnv.New32a()
	h.Write([]byte(key))
	return &s.stripes[h.Sum32()&(stripeCount-1)]
}

func checkKey(key string) error {
	if len(key) == 0 || len(key) > maxKeyBytes {
		return ErrKeyInvalid
	}
	return nil
}

// Get returns the value for key, or (nil, ErrNotFound) if absent.
// Reads use a bolt MVCC snapshot; no lock is taken.
func (s *Store) Get(key string) ([]byte, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	if err := checkKey(key); err != nil {
		return nil, err
	}
	var val []byte
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketName))
		if b == nil {
			return ErrNotFound
		}
		v := b.Get([]byte(key))
		if v == nil {
			return ErrNotFound
		}
		// Copy: bolt's value is only valid inside the transaction.
		val = append([]byte(nil), v...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return val, nil
}

// Set stores val under key, fully overwriting any existing value.
func (s *Store) Set(key string, val []byte) error {
	if s.closed.Load() {
		return ErrClosed
	}
	if err := checkKey(key); err != nil {
		return err
	}
	if len(val) > maxValueBytes {
		return ErrTooLarge
	}
	m := s.stripe(key)
	m.Lock()
	defer m.Unlock()
	if s.closed.Load() {
		return ErrClosed
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(bucketName)).Put([]byte(key), val)
	})
}

// Delete removes key. Deleting a missing key succeeds (idempotent).
func (s *Store) Delete(key string) error {
	if s.closed.Load() {
		return ErrClosed
	}
	if err := checkKey(key); err != nil {
		return err
	}
	m := s.stripe(key)
	m.Lock()
	defer m.Unlock()
	if s.closed.Load() {
		return ErrClosed
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(bucketName)).Delete([]byte(key))
	})
}

// List returns all keys starting with prefix, byte-lex sorted. Keys only.
// No match yields an empty (non-nil) slice and a nil error.
func (s *Store) List(prefix string) ([]string, error) {
	if s.closed.Load() {
		return nil, ErrClosed
	}
	keys := make([]string, 0)
	p := []byte(prefix)
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketName))
		if b == nil {
			return nil
		}
		c := b.Cursor()
		for k, _ := c.Seek(p); k != nil; k, _ = c.Next() {
			if !hasPrefix(k, p) {
				break
			}
			keys = append(keys, string(k))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// bolt cursors iterate in byte order, which for strings is the
	// byte-lex order the contract promises.
	return keys, nil
}

func hasPrefix(b, prefix []byte) bool {
	if len(b) < len(prefix) {
		return false
	}
	for i := range prefix {
		if b[i] != prefix[i] {
			return false
		}
	}
	return true
}

// Update performs an atomic read-modify-write on key. It takes the key's
// stripe lock, reads the current value in a short bolt read transaction,
// calls fn (with NO bolt transaction open — fn must not re-enter the
// store's mutators for the same key, and the Lua bridge forbids kv.*
// calls inside the callback), then writes the result in a short bolt
// write transaction, all under the stripe. If fn returns an error the
// write is skipped and the error propagated; the old value is preserved.
func (s *Store) Update(key string, fn func(old []byte, exists bool) (new []byte, err error)) error {
	if s.closed.Load() {
		return ErrClosed
	}
	if err := checkKey(key); err != nil {
		return err
	}
	m := s.stripe(key)
	m.Lock()
	defer m.Unlock()
	if s.closed.Load() {
		return ErrClosed
	}

	// Short read snapshot: bolt txn is closed before fn runs.
	var (
		old    []byte
		exists bool
	)
	err := s.db.View(func(tx *bolt.Tx) error {
		b := tx.Bucket([]byte(bucketName))
		if b == nil {
			return nil
		}
		if v := b.Get([]byte(key)); v != nil {
			old = append([]byte(nil), v...)
			exists = true
		}
		return nil
	})
	if err != nil {
		return err
	}

	newVal, err := fn(old, exists)
	if err != nil {
		return err // no write: old value preserved
	}
	if len(newVal) > maxValueBytes {
		return ErrTooLarge
	}

	// Short write transaction.
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(bucketName)).Put([]byte(key), newVal)
	})
}
