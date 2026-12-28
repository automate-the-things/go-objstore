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
// and dropped when no caller holds or waits for it. Keys that differ only in
// case share one lock (see lockName), and a key that hasOtherNames excludes
// every other key. The zero value is ready to use.
type keyLocks struct {
	mu    sync.Mutex
	locks map[string]*keyLock
	gate  keyGate
}

// keyLock is held while its one-slot channel is full: a channel rather than
// a mutex, so lockCtx can stop waiting when its context ends.
type keyLock struct {
	held chan struct{}
	refs int
}

// keyGate is what the writer of an ASCII key passes together with the others, and
// the writer of a key that hasOtherNames alone. A writer that waits to pass
// alone goes before those that come after it. The zero value is ready to use.
type keyGate struct {
	mu sync.Mutex
	// turn is full while a writer enters, and for as long as one is alone.
	turn chan struct{}
	// inside counts the writers that passed together and have not left.
	inside int
	// empty is closed when inside gets to 0; nil when nobody waits for it.
	empty chan struct{}
}

// enter takes the turn, or returns ctx.Err() when ctx ends first.
func (g *keyGate) enter(ctx context.Context) error {
	g.mu.Lock()
	if g.turn == nil {
		g.turn = make(chan struct{}, 1)
	}
	turn := g.turn
	g.mu.Unlock()
	select {
	case turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// together waits until no writer is alone or waits to be.
func (g *keyGate) together(ctx context.Context) (leave func(), err error) {
	if err := g.enter(ctx); err != nil {
		return nil, err
	}
	g.mu.Lock()
	g.inside++
	g.mu.Unlock()
	<-g.turn
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.inside--
		if g.inside == 0 && g.empty != nil {
			close(g.empty)
			g.empty = nil
		}
	}, nil
}

// alone waits until every other writer has left, and keeps them out.
func (g *keyGate) alone(ctx context.Context) (leave func(), err error) {
	if err := g.enter(ctx); err != nil {
		return nil, err
	}
	leave = func() { <-g.turn }
	g.mu.Lock()
	if g.inside == 0 {
		g.mu.Unlock()
		return leave, nil
	}
	empty := make(chan struct{})
	g.empty = empty
	g.mu.Unlock()
	select {
	case <-empty:
		return leave, nil
	case <-ctx.Done():
		g.mu.Lock()
		g.empty = nil
		g.mu.Unlock()
		leave()
		return nil, ctx.Err()
	}
}

// hasOtherNames reports whether a file system may take a key that is spelled
// otherwise, by more than the case of ASCII letters, for the name of the same
// file. It may for every key with a byte outside ASCII: macOS, and a directory
// of ext4 that ignores case, find an object under the composed and the
// decomposed form of its name, and some find "stra\u00dfe" as "strasse". Which
// spellings are equal depends on the file system and on its version, and the
// other one can be plain ASCII. So the writer of such a key excludes the
// writers of all keys.
func hasOtherNames(key string) bool {
	for i := range len(key) {
		if key[i] >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

// lockName returns the name of the lock of an ASCII key, equal for keys that may
// name the same file: those that differ only in case. A key that hasOtherNames
// has no lock of its own.
func lockName(key string) string {
	return strings.Map(foldToASCII, rootName(key))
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
	// Without an end of the context there is no error.
	unlock, _ = k.wait(context.Background(), key)
	return unlock
}

// lockCtx locks key as lock does, but stops waiting and returns ctx.Err()
// when ctx ends first. It checks ctx again once the lock is held, so a
// caller whose context ended while it waited does not go on to write; in
// both cases the lock is not held and unlock is nil.
func (k *keyLocks) lockCtx(ctx context.Context, key string) (unlock func(), err error) {
	unlock, err = k.wait(ctx, key)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// wait takes the lock of key and then passes the gate with the writers of other
// keys, or passes it alone when key hasOtherNames. The one alone holds no key's
// lock, so it never keeps a writer that it waits for.
func (k *keyLocks) wait(ctx context.Context, key string) (unlock func(), err error) {
	if hasOtherNames(key) {
		return k.gate.alone(ctx)
	}
	name := lockName(key)
	e := k.acquire(name)
	select {
	case e.held <- struct{}{}:
	case <-ctx.Done():
		k.release(name, e)
		return nil, ctx.Err()
	}
	unlockKey := k.unlocker(name, e)
	leave, err := k.gate.together(ctx)
	if err != nil {
		unlockKey()
		return nil, err
	}
	return func() {
		leave()
		unlockKey()
	}, nil
}

// unlocker returns the function that unlocks the held entry e for name.
func (k *keyLocks) unlocker(name string, e *keyLock) func() {
	return func() {
		<-e.held
		k.release(name, e)
	}
}
