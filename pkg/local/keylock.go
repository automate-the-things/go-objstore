// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed:
//
// 1. GNU Affero General Public License v3.0 (AGPL-3.0)
//    See LICENSE file or visit https://www.gnu.org/licenses/agpl-3.0.html
//
// 2. Commercial License
//    Contact licensing@automatethethings.com for commercial licensing options.

package local

import (
	"context"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// keyLocks is a set of mutexes, one per object key, created on first use
// and dropped when no caller holds or waits for it. Keys that name the same
// file (see lockName) share one lock. The zero value is ready to use.
type keyLocks struct {
	mu    sync.Mutex
	locks map[string]*keyLock
}

// keyLock is held while its one-slot channel is full: a channel rather than
// a mutex, so lockCtx can stop waiting when its context ends.
type keyLock struct {
	held chan struct{}
	refs int
}

// otherNames is the lock name of every key that has a character outside ASCII.
// No key holds a null byte, so it is the lock name of no other key.
const otherNames = "\x00"

// lockName returns the name of the lock of key, equal for keys that may name the
// same file. Two ASCII keys do when they differ only in case.
//
// Outside ASCII a file system may take more spellings for one name: macOS, and
// a directory of ext4 that ignores case, find an object under the composed and
// the decomposed form of its name. Which spellings are equal depends on the file
// system and on its version, so all these keys share one lock. That costs them a
// wait for the renames of one another.
//
// A letter outside ASCII whose other case is an ASCII letter (the Kelvin sign
// and the long s) counts as that letter.
func lockName(key string) string {
	name := strings.Map(foldToASCII, rootName(key))
	for i := range len(name) {
		if name[i] >= utf8.RuneSelf {
			return otherNames
		}
	}
	return name
}

// foldToASCII returns the lower-case ASCII letter that r equals without case,
// or r when there is none.
func foldToASCII(r rune) rune {
	for f := r; ; {
		if 'A' <= f && f <= 'Z' {
			return f + ('a' - 'A')
		}
		if f = unicode.SimpleFold(f); f == r {
			return r
		}
	}
}

// acquire returns the entry for key with a reference taken.
func (k *keyLocks) acquire(name string) *keyLock {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.locks == nil {
		k.locks = make(map[string]*keyLock)
	}
	e := k.locks[name]
	if e == nil {
		e = &keyLock{held: make(chan struct{}, 1)}
		k.locks[name] = e
	}
	e.refs++
	return e
}

// release drops a reference to the entry for name, and the entry with it
// when it was the last.
func (k *keyLocks) release(name string, e *keyLock) {
	k.mu.Lock()
	defer k.mu.Unlock()
	e.refs--
	if e.refs == 0 {
		delete(k.locks, name)
	}
}

// lock locks key and returns the function that unlocks it.
func (k *keyLocks) lock(key string) (unlock func()) {
	name := lockName(key)
	e := k.acquire(name)
	e.held <- struct{}{}
	return k.unlocker(name, e)
}

// lockCtx locks key as lock does, but stops waiting and returns ctx.Err()
// when ctx ends first. It checks ctx again once the lock is held, so a
// caller whose context ended while it waited does not go on to write; in
// both cases the lock is not held and unlock is nil.
func (k *keyLocks) lockCtx(ctx context.Context, key string) (unlock func(), err error) {
	name := lockName(key)
	e := k.acquire(name)
	select {
	case e.held <- struct{}{}:
	case <-ctx.Done():
		k.release(name, e)
		return nil, ctx.Err()
	}
	unlock = k.unlocker(name, e)
	if err := ctx.Err(); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// unlocker returns the function that unlocks the held entry e for name.
func (k *keyLocks) unlocker(name string, e *keyLock) func() {
	return func() {
		<-e.held
		k.release(name, e)
	}
}
