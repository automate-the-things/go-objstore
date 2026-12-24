package objstore

import (
	"context"
	"fmt"
	"path"
	"strings"
	"sync"

	"github.com/jeremyhahn/go-objstore/pkg/validation"
)

// putLocks holds the locks LockKey hands out. It belongs to the process, not
// to one facade, so a lock taken before Reset still excludes later callers.
var putLocks keyLocks

// LockKey takes the lock of the object keyRef names and returns the function
// that releases it. The servers hold it from the existence check of a put
// until the storage write has returned, which makes the two one step for every
// transport in this process. It does not cover other processes on the same
// storage, and the functions of this package do not take it themselves.
//
// "key" and "name:key" share a lock when name is the default backend, and so
// do spellings of a key that a backend may map to one object ("a//b", "./a/b"
// and, on a case-insensitive file system, "A/b").
//
// LockKey waits until the lock is free or ctx ends; in the latter case it
// returns the context's error. It refuses a key reference the put would refuse,
// with the same error. The returned function may be called more than once.
func LockKey(ctx context.Context, keyRef string) (unlock func(), err error) {
	name, err := lockName(keyRef)
	if err != nil {
		return nil, err
	}
	return putLocks.lock(ctx, name)
}

// lockName returns the name of the lock for keyRef: the resolved backend name
// and the folded key. Backend names hold no colon, so it is unambiguous.
func lockName(keyRef string) (string, error) {
	if err := validation.ValidateKeyReference(keyRef); err != nil {
		return "", fmt.Errorf("invalid key reference: %w", err)
	}
	backend, key := parseKeyReference(keyRef)
	if backend == "" {
		initMu.RLock()
		f := facade
		initMu.RUnlock()
		if f == nil {
			return "", ErrNotInitialized
		}
		f.mu.RLock()
		backend = f.defaultBackend
		f.mu.RUnlock()
	} else if _, err := Backend(backend); err != nil {
		return "", err
	}
	return backend + ":" + strings.ToLower(path.Clean(key)), nil
}

// keyLocks is a set of named locks. An entry exists only while somebody holds
// or waits for its lock. The zero value is ready to use.
type keyLocks struct {
	mu      sync.Mutex
	entries map[string]*keyLock
}

// keyLock is one named lock.
type keyLock struct {
	held chan struct{} // capacity 1; full while the lock is held
	refs int           // holder and waiters; guarded by keyLocks.mu
}

// lock takes the lock called name, waiting until it is free or ctx ends.
func (l *keyLocks) lock(ctx context.Context, name string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	l.mu.Lock()
	entry, ok := l.entries[name]
	if !ok {
		entry = &keyLock{held: make(chan struct{}, 1)}
		if l.entries == nil {
			l.entries = make(map[string]*keyLock)
		}
		l.entries[name] = entry
	}
	entry.refs++
	l.mu.Unlock()

	select {
	case entry.held <- struct{}{}:
		return sync.OnceFunc(func() {
			<-entry.held
			l.release(name, entry)
		}), nil
	case <-ctx.Done():
		l.release(name, entry)
		return nil, ctx.Err()
	}
}

// release drops one reference to entry and removes it when none is left.
func (l *keyLocks) release(name string, entry *keyLock) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry.refs--
	if entry.refs == 0 {
		delete(l.entries, name)
	}
}
