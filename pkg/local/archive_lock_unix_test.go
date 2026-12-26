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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	oldBody = "old"
	newBody = "new"
)

// passCopyName returns the name at the destination of the copy a pass makes
// of key. A direct Archive writes to key itself.
func passCopyName(key string) string { return key }

// replaceWithOldObject stores newBody under key and makes it two days old, so
// the replacement is expired as well.
func replaceWithOldObject(t *testing.T, l *Local, key string) {
	t.Helper()
	if err := l.Put(key, strings.NewReader(newBody)); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, l.path, key, time.Now().Add(-48*time.Hour))
}

// stopFirstPut makes the first put to destination read its whole body and
// then stop until letGo is called. The copy is stored when that put returns.
func stopFirstPut(t *testing.T, destination *archiveStore) (stopped *gate, letGo func()) {
	t.Helper()
	stopped = newGate()
	letGo = sync.OnceFunc(func() { close(stopped.open) })
	t.Cleanup(letGo)
	var first sync.Once
	destination.onPut = func(_ string, r io.Reader) (string, error) {
		data, err := io.ReadAll(r)
		first.Do(func() {
			close(stopped.reached)
			<-stopped.open
		})
		return string(data), err
	}
	return stopped, letGo
}

// requirePuts checks how many puts destination was asked for.
func requirePuts(t *testing.T, destination *archiveStore, want int) {
	t.Helper()
	destination.mu.Lock()
	defer destination.mu.Unlock()
	if len(destination.puts) != want {
		t.Errorf("puts at the destination: %v, want %d", destination.puts, want)
	}
}

// requireCopy checks the body destination holds under name.
func requireCopy(t *testing.T, destination *archiveStore, name, want string) {
	t.Helper()
	destination.mu.Lock()
	defer destination.mu.Unlock()
	if got, ok := destination.bodies[name]; !ok || got != want {
		t.Errorf("copy %q = %q (stored: %v), want %q", name, got, ok, want)
	}
}

// requireSlowArchiveKeepsNewerRevision runs archive, a call that archives an
// object through one store, and replaces the object through a second store
// while the destination has not returned from the put. slowCopy is the name
// of the copy the call makes.
func requireSlowArchiveKeepsNewerRevision(t *testing.T, key, slowCopy string,
	archive func(l *Local, destination *archiveStore) (wait func())) {
	t.Helper()
	setStoreLockWait(t, 100*time.Millisecond)
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	putOldObject(t, a, key)
	destination := &archiveStore{}
	stopped, letGo := stopFirstPut(t, destination)
	mustAddPolicy(t, b, archivePolicy(destination))

	wait := archive(a, destination)
	stopped.await(t)
	replaceWithOldObject(t, b, key)
	b.processLifecycle(t.Context())
	requirePuts(t, destination, 1)
	requireSource(t, b, key, true)
	wantContent(t, b, key, newBody)

	letGo()
	wait()
	requireCopy(t, destination, slowCopy, oldBody)
	requireSource(t, b, key, true)
	wantContent(t, b, key, newBody)

	b.processLifecycle(t.Context())
	requirePuts(t, destination, 2)
	requireCopy(t, destination, passCopyName(key), newBody)
	requireSource(t, b, key, false)
}

// TestLifecycle_TwoStores_SlowArchiveKeepsNewerRevision: a put that ends late
// does not overwrite the copy of a newer revision, because no pass copies that
// revision, or removes it, before the put has returned.
func TestLifecycle_TwoStores_SlowArchiveKeepsNewerRevision(t *testing.T) {
	const key = "logs/a"
	requireSlowArchiveKeepsNewerRevision(t, key, passCopyName(key),
		func(l *Local, destination *archiveStore) func() {
			mustAddPolicy(t, l, archivePolicy(destination))
			return passInBackground(t.Context(), t, l)
		})
}

// TestArchive_DirectCallIsOrdered: a direct Archive takes its turn with the
// passes. Only a platform without the lock copies without it.
func TestArchive_DirectCallIsOrdered(t *testing.T) {
	const key = "logs/a"
	t.Run("slow", func(t *testing.T) {
		requireSlowArchiveKeepsNewerRevision(t, key, key,
			func(l *Local, destination *archiveStore) func() {
				done := make(chan error, 1)
				go func() { done <- l.Archive(key, destination) }()
				return func() {
					t.Helper()
					select {
					case err := <-done:
						if err != nil {
							t.Errorf("Archive() = %v", err)
						}
					case <-time.After(signalTimeout):
						t.Fatal("Archive did not return")
					}
				}
			})
	})

	for name, tc := range map[string]struct {
		lockErr error
		copied  bool
	}{
		"no lock on the platform": {common.ErrNotSupported, true},
		"no permission":           {os.ErrPermission, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			putOldObject(t, l, key)
			old := lockArchiveFile
			t.Cleanup(func() { lockArchiveFile = old })
			lockArchiveFile = func(*Local, context.Context) (func(), error) {
				return nil, fmt.Errorf("the archive lock: %w", tc.lockErr)
			}
			destination := &archiveStore{}
			err := l.Archive(key, destination)
			if tc.copied {
				if err != nil {
					t.Errorf("Archive() = %v", err)
				}
				requireCopy(t, destination, key, oldBody)
			} else {
				if !errors.Is(err, tc.lockErr) {
					t.Errorf("Archive() = %v, want %v", err, tc.lockErr)
				}
				requirePuts(t, destination, 0)
			}
			requireSource(t, l, key, true)
		})
	}
}
