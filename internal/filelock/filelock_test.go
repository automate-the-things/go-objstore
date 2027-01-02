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

package filelock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Wait asks again while the lock is held, and gives the first other result back.
func TestWait(t *testing.T) {
	other := errors.New("other")
	for _, want := range []error{nil, other} {
		calls := 0
		err := Wait(t.Context(), func() error {
			if calls++; calls < 3 {
				return ErrLocked
			}
			return want
		})
		require.Equal(t, want, err)
		require.Equal(t, 3, calls)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, Wait(ctx, func() error { return ErrLocked }), context.DeadlineExceeded)
}

// One caller at a time holds a directory, whatever path leads to it. The hold makes no
// file, and it does not count for other directories.
func TestHoldDir(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "held"), 0700))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "free"), 0700))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	held, err := root.OpenRoot("held")
	require.NoError(t, err)
	t.Cleanup(func() { _ = held.Close() })

	require.NoError(t, CheckDir(root, "held"))
	release, err := HoldDir(root, "held")
	require.NoError(t, err)
	require.ErrorIs(t, CheckDir(held, "."), ErrLocked)
	_, err = HoldDir(held, ".")
	require.ErrorIs(t, err, ErrLocked)
	require.NoError(t, CheckDir(root, "free"))
	entries, err := os.ReadDir(filepath.Join(dir, "held"))
	require.NoError(t, err)
	require.Empty(t, entries)

	release()
	require.NoError(t, CheckDir(root, "held"))
	release, err = HoldDir(held, ".")
	require.NoError(t, err)
	release()

	require.ErrorIs(t, CheckDir(root, "missing"), os.ErrNotExist)
	_, err = HoldDir(root, "missing")
	require.ErrorIs(t, err, os.ErrNotExist)
}
