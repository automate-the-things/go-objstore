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
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	markedKey = "logs/a"
	markedOld = "the first write"
	markedNew = "the second write"
)

var errFlushFailed = errors.New("the flush failed")

// dirState is what a power failure right after a flush leaves.
type dirState struct {
	marker bool
	data   string
	value  string
}

func stateOf(t *testing.T, l *Local, dir *os.Root) dirState {
	t.Helper()
	data, err := dir.ReadFile("a")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	state := dirState{marker: isMarked(t, dir), data: string(data)}
	if metadata, err := l.GetMetadata(t.Context(), markedKey); err == nil {
		state.value = metadata.Custom["write"]
	}
	return state
}

func isMarked(t *testing.T, dir *os.Root) bool {
	t.Helper()
	_, err := dir.Lstat(unfinishedName("a"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func putMarked(t *testing.T, l *Local, body string) error {
	t.Helper()
	return l.PutWithMetadata(t.Context(), markedKey, strings.NewReader(body),
		&common.Metadata{Custom: map[string]string{"write": body}})
}

// openLogs opens the directory of markedKey.
func openLogs(t *testing.T, path string) *os.Root {
	t.Helper()
	store, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	dir, err := store.OpenRoot("logs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dir.Close() })
	return dir
}

// TestPublishMarker_DurableAroundBothRenames: the directory is flushed with the
// marker before the first rename, and with both renames before the marker goes.
// So whatever part of the changes after a flush a power failure keeps, a data
// file of one write beside the sidecar of another has the marker.
func TestPublishMarker_DurableAroundBothRenames(t *testing.T) {
	for name, left := range map[string]bool{"new marker": false, "marker of an earlier write": true} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir()
			l := newConfigured(t, path)
			if err := putMarked(t, l, markedOld); err != nil {
				t.Fatal(err)
			}
			dir := openLogs(t, path)
			if left {
				if err := dir.WriteFile(unfinishedName("a"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var states []dirState
			l.flushRenamed = func(root *os.Root, names ...string) error {
				states = append(states, stateOf(t, l, dir))
				return syncRenamed(root, names...)
			}
			if err := putMarked(t, l, markedNew); err != nil {
				t.Fatal(err)
			}
			want := []dirState{
				{marker: true, data: markedOld, value: markedOld},
				{marker: true, data: markedNew, value: markedNew},
			}
			if !slices.Equal(states, want) {
				t.Errorf("state at each flush %+v, want %+v", states, want)
			}
			if isMarked(t, dir) {
				t.Error("the marker is there after the write")
			}
		})
	}
}

// TestPublishMarker_FirstFlushFails: without a durable marker no rename is
// made, so the object is as it was. Only a marker of this write goes.
func TestPublishMarker_FirstFlushFails(t *testing.T) {
	for name, left := range map[string]bool{"new marker": false, "marker of an earlier write": true} {
		t.Run(name, func(t *testing.T) {
			path := t.TempDir()
			l := newConfigured(t, path)
			if err := putMarked(t, l, markedOld); err != nil {
				t.Fatal(err)
			}
			dir := openLogs(t, path)
			if left {
				if err := dir.WriteFile(unfinishedName("a"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			l.flushRenamed = func(*os.Root, ...string) error { return errFlushFailed }
			if err := putMarked(t, l, markedNew); !errors.Is(err, errFlushFailed) {
				t.Errorf("PutWithMetadata() = %v, want the error of the flush", err)
			}
			want := dirState{marker: left, data: markedOld, value: markedOld}
			if got := stateOf(t, l, dir); got != want {
				t.Errorf("state %+v, want %+v", got, want)
			}
		})
	}
}

// TestPublishMarker_SecondFlushFails: the marker stays while the renames may
// not be durable, and the next write takes it away.
func TestPublishMarker_SecondFlushFails(t *testing.T) {
	path := t.TempDir()
	l := newConfigured(t, path)
	if err := putMarked(t, l, markedOld); err != nil {
		t.Fatal(err)
	}
	dir := openLogs(t, path)
	flushes := 0
	l.flushRenamed = func(root *os.Root, names ...string) error {
		if flushes++; flushes == 2 {
			return errFlushFailed
		}
		return syncRenamed(root, names...)
	}
	if err := putMarked(t, l, markedNew); !errors.Is(err, errFlushFailed) {
		t.Errorf("PutWithMetadata() = %v, want the error of the flush", err)
	}
	if !isMarked(t, dir) {
		t.Error("the marker is gone, and the renames may not be durable")
	}
	if err := putMarked(t, l, markedNew); err != nil {
		t.Fatal(err)
	}
	if isMarked(t, dir) {
		t.Error("the marker is there after the next write")
	}
}
