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

package conditionaltest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// conflictStore reads the body of its first conflicts creates and answers them
// with ErrUnavailable.
type conflictStore struct {
	common.Storage
	create    common.ConditionalPutter
	conflicts int64
	calls     atomic.Int64
}

func newConflictStore(t *testing.T, conflicts int64) *conflictStore {
	t.Helper()
	store := memory.New()
	return &conflictStore{Storage: store, create: putter(t, store), conflicts: conflicts}
}

func (c *conflictStore) PutIfAbsent(ctx context.Context, key string, data io.Reader, md *common.Metadata) error {
	if c.calls.Add(1) <= c.conflicts {
		if _, err := io.Copy(io.Discard, data); err != nil {
			return err
		}
		return fmt.Errorf("conflict: %w", common.ErrUnavailable)
	}
	return c.create.PutIfAbsent(ctx, key, data, md)
}

// TestCreatorsRetryUnavailable: with the option the creators get past the
// conflicts, and one of them stores its whole body and its metadata.
func TestCreatorsRetryUnavailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const creators, conflicts = 8, 20
		store := newConflictStore(t, conflicts)
		runCreators(t, options{retryUnavailable: true}, "key", creators, store)
		if got := store.calls.Load(); got != creators+conflicts {
			t.Errorf("creates = %d, want %d", got, creators+conflicts)
		}
	})
}

// TestCreatorsUnavailableIsAnError: without the option one conflict is enough,
// and with it a service that never decides is.
func TestCreatorsUnavailableIsAnError(t *testing.T) {
	for _, tt := range []struct {
		name      string
		o         options
		conflicts int64
		calls     int64
	}{
		{"strict", options{}, 1, 4},
		{"never decided", options{retryUnavailable: true}, 1 << 30, 4 * createAttempts},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := newConflictStore(t, tt.conflicts)
				_, err := oneWinner(createAll(tt.o, "key", 4, []common.ConditionalPutter{store}))
				if !errors.Is(err, common.ErrUnavailable) {
					t.Errorf("err = %v, want %v", err, common.ErrUnavailable)
				}
				if got := store.calls.Load(); got != tt.calls {
					t.Errorf("creates = %d, want %d", got, tt.calls)
				}
			})
		})
	}
}

func TestOneWinner(t *testing.T) {
	taken := common.ErrAlreadyExists
	for _, tt := range []struct {
		name    string
		answers []error
		winner  int
		ok      bool
	}{
		{"one", []error{taken, nil, taken}, 1, true},
		{"two", []error{nil, taken, nil}, 0, false},
		{"none", []error{taken, taken}, -1, false},
		{"another error", []error{nil, io.EOF}, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			winner, err := oneWinner(tt.answers)
			if winner != tt.winner || (err == nil) != tt.ok {
				t.Errorf("oneWinner = %d, %v, want %d and ok %v", winner, err, tt.winner, tt.ok)
			}
		})
	}
}
