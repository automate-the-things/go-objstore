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

package shutdown

import (
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

// plainStore has no Close method.
type plainStore struct{ common.Storage }

// closerStore has the Close method of a local store.
type closerStore struct {
	common.Storage
	close func()
}

func (s *closerStore) Close() { s.close() }

// errorCloserStore has the Close method of an io.Closer.
type errorCloserStore struct {
	common.Storage
	err error
}

func (s *errorCloserStore) Close() error { return s.err }

func TestCloseWithin(t *testing.T) {
	errClose := errors.New("close failed")
	release := make(chan struct{})
	defer close(release)

	tests := []struct {
		name    string
		storage common.Storage
		wait    time.Duration
		want    error
	}{
		{"no Close method", plainStore{}, time.Minute, nil},
		{"closes in time", &closerStore{close: func() {}}, time.Minute, nil},
		{"still busy at the end of the wait", &closerStore{close: func() { <-release }}, 20 * time.Millisecond, errStoreBusy},
		{"closes without an error", &errorCloserStore{}, time.Minute, nil},
		{"close fails", &errorCloserStore{err: errClose}, time.Minute, errClose},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := closeWithin(tt.storage, tt.wait); !errors.Is(err, tt.want) {
				t.Errorf("closeWithin() = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestDefaultStore checks that the storage has closed when DefaultStore returns,
// and that a missing facade is no panic.
func TestDefaultStore(t *testing.T) {
	objstore.Reset()
	DefaultStore()

	closed := false
	storage := &closerStore{close: func() {
		time.Sleep(20 * time.Millisecond)
		closed = true
	}}
	if err := objstore.Initialize(&objstore.FacadeConfig{
		Backends:       map[string]common.Storage{"default": storage},
		DefaultBackend: "default",
	}); err != nil {
		t.Fatal(err)
	}
	defer objstore.Reset()

	DefaultStore()
	if !closed {
		t.Error("DefaultStore() returned before the storage had closed")
	}
}
