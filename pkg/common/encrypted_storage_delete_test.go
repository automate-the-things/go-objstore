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

package common

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// conditionalCall records the condition a conditional call carried, and
// answers it with err.
type conditionalCall struct {
	err         error
	key         string
	modified    time.Time
	destination Archiver
}

type deleteRecorder struct{ conditionalCall }

func (d *deleteRecorder) DeleteIfUnmodified(_ context.Context, key string, lastModified time.Time) error {
	d.key, d.modified = key, lastModified
	return d.err
}

type archiveRecorder struct{ conditionalCall }

func (a *archiveRecorder) ArchiveIfUnmodified(_ context.Context, key string, lastModified time.Time, destination Archiver) error {
	a.key, a.modified, a.destination = key, lastModified, destination
	return a.err
}

// namedArchiver is a destination the test can tell from another.
type namedArchiver struct{ name string }

func (*namedArchiver) Put(string, io.Reader) error { return nil }

// TestNewEncryptedStorage_CapabilitiesFollowWrappedStorage: the wrapper has a
// conditional method exactly when the storage under it has, at every depth,
// and the call and its error pass through unchanged.
func TestNewEncryptedStorage_CapabilitiesFollowWrappedStorage(t *testing.T) {
	ctx := context.Background()
	modified := time.Unix(1700000000, 0)
	destination := &namedArchiver{name: "cold"}

	for name, tt := range map[string]struct{ deletes, archives bool }{
		"neither": {},
		"delete":  {deletes: true},
		"archive": {archives: true},
		"both":    {deletes: true, archives: true},
	} {
		for _, depth := range []int{1, 2} {
			t.Run(name+map[int]string{1: " wrapped once", 2: " wrapped twice"}[depth], func(t *testing.T) {
				del := &deleteRecorder{conditionalCall{err: errors.New("delete answer")}}
				arch := &archiveRecorder{conditionalCall{err: errors.New("archive answer")}}
				plain := newMockUnderlyingStorage()
				var store Storage = plain
				switch {
				case tt.deletes && tt.archives:
					store = &struct {
						Storage
						*deleteRecorder
						*archiveRecorder
					}{plain, del, arch}
				case tt.deletes:
					store = &struct {
						Storage
						*deleteRecorder
					}{plain, del}
				case tt.archives:
					store = &struct {
						Storage
						*archiveRecorder
					}{plain, arch}
				}
				for range depth {
					store = NewEncryptedStorage(store, newKeyedFactory("keyA"))
				}

				cd, deletes := store.(ConditionalDeleter)
				if deletes != tt.deletes {
					t.Fatalf("is a ConditionalDeleter: %v, want %v", deletes, tt.deletes)
				}
				if deletes {
					if err := cd.DeleteIfUnmodified(ctx, "a", modified); err != del.err {
						t.Errorf("DeleteIfUnmodified = %v, want the wrapped storage's own error", err)
					}
					if del.key != "a" || !del.modified.Equal(modified) {
						t.Errorf("the wrapped storage got %q %v", del.key, del.modified)
					}
				}
				ca, archives := store.(ConditionalArchiver)
				if archives != tt.archives {
					t.Fatalf("is a ConditionalArchiver: %v, want %v", archives, tt.archives)
				}
				if archives {
					if err := ca.ArchiveIfUnmodified(ctx, "b", modified, destination); err != arch.err {
						t.Errorf("ArchiveIfUnmodified = %v, want the wrapped storage's own error", err)
					}
					if arch.key != "b" || !arch.modified.Equal(modified) || arch.destination != destination {
						t.Errorf("the wrapped storage got %q %v %v", arch.key, arch.modified, arch.destination)
					}
				}
				if _, ok := store.(BucketManager); ok {
					t.Error("the wrapper is a BucketManager")
				}
			})
		}
	}
}
