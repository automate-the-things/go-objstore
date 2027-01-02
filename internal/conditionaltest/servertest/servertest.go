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

// Package servertest is the shared test suite of the servers' put paths for
// callers with and without the overwrite permission. It is apart from
// conditionaltest because it needs the facade, which imports the backends.
package servertest

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

// Role is the role the server's authenticator must give every caller.
const Role = "reader"

// ContentType is the content type every put must send.
const ContentType = "text/plain"

const key = "dir/key"

// Put sends one put with ContentType and returns the transport's answer:
// Stored, or the code of the refusal as the transport writes it.
type Put func(key, body string) (answer string)

// Stored is the answer of a put that succeeded.
const Stored = "stored"

// Answers are the refusals of one transport.
type Answers struct {
	Taken       string // the key has an object
	Unsupported string // the backend has no atomic create
	Forbidden   string // the caller may not write
}

// Authorizer returns the RBAC authorizer that gives Role the actions.
func Authorizer(actions ...string) adapters.Authorizer {
	return adapters.NewRBACAuthorizer(map[string][]string{Role: actions})
}

// NewLocal returns a local store in dir.
func NewLocal(t *testing.T, dir string) common.Storage {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return store
}

// localCreates tells whether the local backend has a create-only put on the
// system of this run.
const localCreates = runtime.GOOS == "linux"

// NeedsLocalCreate skips the test on a system where the local backend has no
// create-only put.
func NeedsLocalCreate(t *testing.T) {
	t.Helper()
	if !localCreates {
		t.Skip("the local backend has no create-only put on " + runtime.GOOS)
	}
}

// InitFacade makes backends the facade's backends for the test, the one named
// "main" the default.
func InitFacade(t *testing.T, backends map[string]common.Storage) {
	t.Helper()
	objstore.Reset()
	t.Cleanup(objstore.Reset)
	if err := objstore.Initialize(&objstore.FacadeConfig{Backends: backends, DefaultBackend: "main"}); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
}

// Plain returns store without its optional capabilities, so it has no atomic
// create.
func Plain(store common.Storage) common.Storage {
	return struct{ common.Storage }{store}
}

// Run tests the put path that start builds. start gets the facade's default
// backend and must give the server authz as its authorizer and an authenticator
// that gives every caller Role.
//
// The cases run on the memory backend, which has an atomic create on every
// system. The Local cases run the same path on the local backend: on Linux its
// create-only put, and elsewhere its refusal.
func Run(t *testing.T, want Answers, start func(t *testing.T, store common.Storage, authz adapters.Authorizer) Put) {
	t.Helper()
	serve := func(t *testing.T, store common.Storage, actions ...string) Put {
		t.Helper()
		InitFacade(t, map[string]common.Storage{"main": store})
		return start(t, store, Authorizer(actions...))
	}
	seed := func(t *testing.T, store common.Storage) {
		t.Helper()
		if err := store.PutWithMetadata(context.Background(), key, strings.NewReader("original"), &common.Metadata{ContentType: "text/original"}); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	expect := func(t *testing.T, got, want string) {
		t.Helper()
		if got != want {
			t.Fatalf("answer = %q, want %q", got, want)
		}
	}

	t.Run("CreatesNewKey", func(t *testing.T) {
		store := memory.New()
		expect(t, serve(t, store, adapters.ActionWrite)(key, "new"), Stored)
		conditionaltest.RequireObject(t, store, key, "new", ContentType)
	})

	t.Run("ExistingKeyRefused", func(t *testing.T) {
		store := memory.New()
		seed(t, store)
		expect(t, serve(t, store, adapters.ActionWrite)(key, "new"), want.Taken)
		conditionaltest.RequireObject(t, store, key, "original", "text/original")
	})

	t.Run("ConcurrentOneWinner", func(t *testing.T) {
		store := memory.New()
		put := serve(t, store, adapters.ActionWrite)
		OneWinner(t, store, key, want.Taken, slices.Repeat([]Put{put}, 8)...)
	})

	t.Run("UnsupportedBackendRefused", func(t *testing.T) {
		store := memory.New()
		seed(t, store)
		put := serve(t, Plain(store), adapters.ActionWrite)
		expect(t, put(key, "new"), want.Unsupported)
		conditionaltest.RequireObject(t, store, key, "original", "text/original")
		expect(t, put("absent", "new"), want.Unsupported)
		conditionaltest.RequireAbsent(t, store, "absent")
	})

	t.Run("WithOverwriteReplaces", func(t *testing.T) {
		store := memory.New()
		seed(t, store)
		// The plain put needs no capability.
		put := serve(t, Plain(store), adapters.ActionWrite, adapters.ActionOverwrite)
		expect(t, put(key, "new"), Stored)
		conditionaltest.RequireObject(t, store, key, "new", ContentType)
	})

	t.Run("OverwriteAloneRefused", func(t *testing.T) {
		store := memory.New()
		seed(t, store)
		put := serve(t, store, adapters.ActionOverwrite)
		expect(t, put(key, "new"), want.Forbidden)
		conditionaltest.RequireObject(t, store, key, "original", "text/original")
		expect(t, put("absent", "new"), want.Forbidden)
		conditionaltest.RequireAbsent(t, store, "absent")
	})

	t.Run("LocalCreatesOnce", func(t *testing.T) {
		NeedsLocalCreate(t)
		store := NewLocal(t, t.TempDir())
		put := serve(t, store, adapters.ActionWrite)
		expect(t, put(key, "new"), Stored)
		expect(t, put(key, "later"), want.Taken)
		conditionaltest.RequireObject(t, store, key, "new", ContentType)
	})

	t.Run("LocalConcurrentOneWinner", func(t *testing.T) {
		NeedsLocalCreate(t)
		store := NewLocal(t, t.TempDir())
		put := serve(t, store, adapters.ActionWrite)
		OneWinner(t, store, key, want.Taken, slices.Repeat([]Put{put}, 8)...)
	})

	t.Run("LocalRefusesOffLinux", func(t *testing.T) {
		if localCreates {
			t.Skip("the local backend has a create-only put on " + runtime.GOOS)
		}
		store := NewLocal(t, t.TempDir())
		seed(t, store)
		put := serve(t, store, adapters.ActionWrite)
		expect(t, put(key, "new"), want.Unsupported)
		conditionaltest.RequireObject(t, store, key, "original", "text/original")
		expect(t, put("absent", "new"), want.Unsupported)
		conditionaltest.RequireAbsent(t, store, "absent")
	})
}

// OneWinner starts every put on key at once. One must store its bytes, all
// others must get the answer taken.
func OneWinner(t *testing.T, store common.Storage, key, taken string, puts ...Put) {
	t.Helper()
	answers := make([]string, len(puts))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, put := range puts {
		wg.Go(func() {
			body, _ := conditionaltest.Creator(i)
			<-start
			answers[i] = put(key, body)
		})
	}
	close(start)
	wg.Wait()

	winner := -1
	for i, answer := range answers {
		switch {
		case answer == Stored && winner >= 0:
			t.Errorf("puts %d and %d both succeeded", winner, i)
		case answer == Stored:
			winner = i
		case answer != taken:
			t.Errorf("put %d = %q, want %q", i, answer, taken)
		}
	}
	if winner < 0 {
		t.Fatal("no put succeeded")
	}
	body, _ := conditionaltest.Creator(winner)
	conditionaltest.RequireObject(t, store, key, body, ContentType)
}
