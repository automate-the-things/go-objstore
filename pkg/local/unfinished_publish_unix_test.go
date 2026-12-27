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
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const unfinishedBody = "unfinished"

// stopBetweenRenames leaves key as a process does that ends between the two
// renames of a write, after another process completed a write of the key: the
// data is of the first write, the sidecar of the second. Both are made two days
// old. It returns another store on dir.
func stopBetweenRenames(t *testing.T, dir, key string) *Local {
	t.Helper()
	stores := openStores(t, dir, 3)
	stopped, other := stores[0], stores[1]
	stopped.afterStage = func(string) {
		if err := other.Put(key, strings.NewReader("completed")); err != nil {
			t.Error(err)
		}
	}
	stopped.afterDataRename = func(string) { panic("the process ends here") }
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the write did not stop between its renames")
			}
		}()
		_ = stopped.Put(key, strings.NewReader(unfinishedBody))
	}()
	ageObject(t, other, dir, key, time.Now().Add(-48*time.Hour))
	return stores[2]
}

func wantMarker(t *testing.T, l *Local, key string, want bool) {
	t.Helper()
	_, err := os.Lstat(filepath.Join(l.path, unfinishedName(key)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if there := err == nil; there != want {
		t.Errorf("marker of %s there = %v, want %v", key, there, want)
	}
}

// TestUnfinishedPublish_LifecycleKeepsTheObject: the sidecar beside the data of
// a write that stopped tells the age of other data, so nothing that judges by
// age removes the object. Reads work.
func TestUnfinishedPublish_LifecycleKeepsTheObject(t *testing.T) {
	const key = "logs/a"
	for name, act := range map[string]func(t *testing.T, l *Local, destination *metadataStore){
		"delete pass": func(t *testing.T, l *Local, _ *metadataStore) {
			mustAddPolicy(t, l, expirePolicy)
			l.processLifecycle(t.Context())
		},
		"archive pass": func(t *testing.T, l *Local, destination *metadataStore) {
			mustAddPolicy(t, l, archivePolicy(destination))
			l.processLifecycle(t.Context())
		},
		"conditional delete": func(t *testing.T, l *Local, _ *metadataStore) {
			if err := l.DeleteIfUnmodified(t.Context(), key, ageOf(t, l, key)); !errors.Is(err, errUnfinishedPublish) {
				t.Errorf("DeleteIfUnmodified() = %v, want errUnfinishedPublish", err)
			}
		},
		"conditional archive": func(t *testing.T, l *Local, destination *metadataStore) {
			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errUnfinishedPublish) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errUnfinishedPublish", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			l, destination := stopBetweenRenames(t, t.TempDir(), key), &metadataStore{}
			act(t, l, destination)
			requireSource(t, l, key, true)
			wantContent(t, l, key, unfinishedBody)
			if len(destination.puts) != 0 {
				t.Errorf("copies %v, want none", destination.puts)
			}
		})
	}
}

// TestUnfinishedPublish_SidecarNotPublished: a write whose second rename fails
// returns the error and leaves the marker.
func TestUnfinishedPublish_SidecarNotPublished(t *testing.T) {
	const key = "logs/a"
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	putOldObject(t, l, key)
	l.afterDataRename = func(string) {
		staged, err := filepath.Glob(filepath.Join(dir, "logs", tmpFilePrefix+"*"))
		if err != nil {
			t.Error(err)
		}
		for _, name := range staged {
			if name == filepath.Join(dir, unfinishedName(key)) {
				continue
			}
			if err := os.Remove(name); err != nil {
				t.Error(err)
			}
		}
	}
	if err := l.Put(key, strings.NewReader(unfinishedBody)); err == nil {
		t.Fatal("Put() = nil, want the error of the second rename")
	}
	ageObject(t, l, dir, key, time.Now().Add(-48*time.Hour))
	mustAddPolicy(t, l, expirePolicy)
	l.processLifecycle(t.Context())
	requireSource(t, l, key, true)
	wantContent(t, l, key, unfinishedBody)
}

// TestUnfinishedPublish_MarkerIsReserved: no listing shows the marker, and no
// key reaches it.
func TestUnfinishedPublish_MarkerIsReserved(t *testing.T) {
	const key = "logs/a"
	l := stopBetweenRenames(t, t.TempDir(), key)
	wantMarker(t, l, key, true)

	keys, err := l.List("")
	if err != nil || !slices.Equal(keys, []string{key}) {
		t.Errorf("List() = %v, %v; want only %s", keys, err, key)
	}
	page, err := l.ListWithOptions(t.Context(), &common.ListOptions{Prefix: "logs/"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 1 || page.Objects[0].Key != key {
		t.Errorf("ListWithOptions() = %v, want only %s", page.Objects, key)
	}

	marker := filepath.ToSlash(unfinishedName(key))
	if err := l.Put(marker, strings.NewReader("x")); err == nil {
		t.Error("Put() of the marker's name = nil, want an error")
	}
	if _, err := l.Get(marker); err == nil {
		t.Error("Get() of the marker's name = nil, want an error")
	}
	if err := l.Delete(marker); err == nil {
		t.Error("Delete() of the marker's name = nil, want an error")
	}
	wantMarker(t, l, key, true)
}

// TestUnfinishedPublish_Cleared: the next completed write of the key, and its
// removal, end the state. New metadata alone does not.
func TestUnfinishedPublish_Cleared(t *testing.T) {
	const key = "logs/a"
	t.Run("by a write", func(t *testing.T) {
		l := stopBetweenRenames(t, t.TempDir(), key)
		if err := l.UpdateMetadata(t.Context(), key, &common.Metadata{ContentType: newContentType}); err != nil {
			t.Fatal(err)
		}
		wantMarker(t, l, key, true)

		putOldObject(t, l, key)
		wantMarker(t, l, key, false)
		mustAddPolicy(t, l, expirePolicy)
		l.processLifecycle(t.Context())
		requireSource(t, l, key, false)
	})
	t.Run("by a delete", func(t *testing.T) {
		l := stopBetweenRenames(t, t.TempDir(), key)
		if err := l.Delete(key); err != nil {
			t.Fatal(err)
		}
		requireSource(t, l, key, false)
		wantMarker(t, l, key, false)
	})
}

// TestUnfinishedPublish_FailedFirstRename: a write that replaced nothing leaves
// no marker.
func TestUnfinishedPublish_FailedFirstRename(t *testing.T) {
	const key = "logs/a"
	dir := t.TempDir()
	l := openStores(t, dir, 1)[0]
	l.afterStage = func(string) {
		if err := os.MkdirAll(filepath.Join(dir, key, "b"), 0750); err != nil {
			t.Error(err)
		}
	}
	if err := l.Put(key, strings.NewReader("x")); err == nil {
		t.Fatal("Put() = nil over a directory, want an error")
	}
	requireNoTempFiles(t, dir)
}
