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
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// TestIsStoreDirectory_ThroughEncryption: a store tells its own directory from
// another one, also below encrypted wrappers and by another name of the
// directory.
func TestIsStoreDirectory_ThroughEncryption(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	store := openStores(t, dir, 1)[0]
	for name, tc := range map[string]struct {
		store common.Storage
		depth int
		dir   string
		want  bool
		err   error
	}{
		"plain":                       {store, 0, dir, true, nil},
		"wrapped":                     {store, 1, dir, true, nil},
		"wrapped twice":               {store, 2, dir, true, nil},
		"wrapped, through a link":     {store, 1, link, true, nil},
		"wrapped, another directory":  {store, 1, t.TempDir(), false, nil},
		"wrapped, no directory set":   {New(), 1, dir, false, common.ErrPathNotSet},
		"wrapped, not a file storage": {memory.New(), 1, dir, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			wrapped := tc.store
			for range tc.depth {
				wrapped = common.NewEncryptedStorage(wrapped, rotatedFactory("first"))
			}
			info, err := os.Stat(tc.dir)
			if err != nil {
				t.Fatal(err)
			}
			got := false
			if inner := localStoreOf(wrapped); inner != nil {
				got, err = inner.isStoreDirectory(info)
			}
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Errorf("isStoreDirectory() = %v, %v; want %v, %v", got, err, tc.want, tc.err)
			}
		})
	}
}

// TestIsStoreInside_NoDirectory: a store without a directory does not say that
// it is outside of another one.
func TestIsStoreInside_NoDirectory(t *testing.T) {
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if inside, err := new(Local).isStoreInside(info); inside || !errors.Is(err, common.ErrPathNotSet) {
		t.Errorf("isStoreInside() = %v, %v; want false, ErrPathNotSet", inside, err)
	}
}

// elsewhereStore is a local store by its type, and keeps what an archive sends
// it in kept.
type elsewhereStore struct {
	*Local
	kept common.Storage
}

func (e *elsewhereStore) Put(key string, r io.Reader) error { return e.kept.Put(key, r) }

func (e *elsewhereStore) PutWithContext(ctx context.Context, key string, r io.Reader) error {
	return e.kept.PutWithContext(ctx, key, r)
}

func (e *elsewhereStore) PutWithMetadata(ctx context.Context, key string, r io.Reader, metadata *common.Metadata) error {
	return e.kept.PutWithMetadata(ctx, key, r, metadata)
}

func (e *elsewhereStore) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	return e.kept.GetWithContext(ctx, key)
}

func (e *elsewhereStore) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	return e.kept.GetMetadata(ctx, key)
}

// removedStore returns a store whose directory was removed after Close.
func removedStore(t *testing.T) *Local {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "archive")
	store := openStores(t, dir, 1)[0]
	store.Close()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestArchive_DestinationWithoutDirectory: nothing is sent to a local store
// whose directory cannot be opened, and the object stays.
func TestArchive_DestinationWithoutDirectory(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		store *Local
		want  error
	}{
		"never configured":  {new(Local), common.ErrPathNotSet},
		"directory removed": {removedStore(t), fs.ErrNotExist},
	} {
		for call, archive := range map[string]func(l *Local, destination common.Archiver) error{
			"Archive": func(l *Local, destination common.Archiver) error { return l.Archive(key, destination) },
			"ArchiveIfUnmodified": func(l *Local, destination common.Archiver) error {
				return l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination)
			},
			"scheduled pass": func(l *Local, destination common.Archiver) error {
				mustAddPolicy(t, l, archivePolicy(destination))
				l.processLifecycle(t.Context())
				return tc.want // a pass returns nothing
			},
		} {
			t.Run(name+", "+call, func(t *testing.T) {
				l, kept := openStores(t, t.TempDir(), 1)[0], memory.New()
				putOldObject(t, l, key)
				if err := archive(l, &elsewhereStore{Local: tc.store, kept: kept}); !errors.Is(err, tc.want) {
					t.Errorf("got %v, want %v", err, tc.want)
				}
				if sent, err := kept.List(""); err != nil || len(sent) != 0 {
					t.Errorf("the destination got %q, %v; want nothing", sent, err)
				}
				wantContent(t, l, key, oldBody)
			})
		}
	}
}

// TestArchive_DestinationDirectoryLater: a policy may name a store that has no
// directory yet. Its objects stay until there is one, and are archived then.
func TestArchive_DestinationDirectoryLater(t *testing.T) {
	const key = "logs/a"
	l, destination := openStores(t, t.TempDir(), 1)[0], removedStore(t)
	putOldObject(t, l, key)
	mustAddPolicy(t, l, archivePolicy(destination))
	l.processLifecycle(t.Context())
	wantKeys(t, l, key)
	if err := os.Mkdir(destination.GetPath(), 0o750); err != nil {
		t.Fatal(err)
	}
	l.processLifecycle(t.Context())
	wantKeys(t, l)
	wantKeys(t, destination, passCopyName(t, l, key))
}

// TestStoreIdentity_NotExported: neither a store nor its encrypted wrapper
// offers a caller a method that asks for the place of the objects or for the
// store below the encryption.
func TestStoreIdentity_NotExported(t *testing.T) {
	store := openStores(t, t.TempDir(), 1)[0]
	for name, v := range map[string]common.Storage{
		"plain":   store,
		"wrapped": common.NewEncryptedStorage(store, rotatedFactory("first")),
	} {
		for _, method := range []string{"IsStoreDirectory", "IsStoreInside"} {
			if _, ok := reflect.TypeOf(v).MethodByName(method); ok {
				t.Errorf("%s store: %s is exported", name, method)
			}
		}
	}
}
