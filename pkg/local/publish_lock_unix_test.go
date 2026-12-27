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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// putNamed stores body under key, with body as its content type.
func putNamed(t *testing.T, l *Local, key, body string) error {
	return l.PutWithMetadata(t.Context(), key, strings.NewReader(body), &common.Metadata{ContentType: body})
}

// completeNamed is putNamed as a multipart upload.
func completeNamed(t *testing.T, l *Local, key, body string) error {
	ctx := t.Context()
	upload, err := l.InitiateMultipartUpload(ctx, key, &common.Metadata{ContentType: body})
	if err != nil {
		return err
	}
	part, err := l.UploadPart(ctx, key, upload, 1, strings.NewReader(body), int64(len(body)))
	if err != nil {
		return err
	}
	return l.CompleteMultipartUpload(ctx, key, upload,
		[]common.CompletedPart{{PartNumber: 1, ETag: part.ETag}})
}

// TestPublish_TwoStoresKeepDataAndMetadataTogether: two stores on one directory
// write one key at once, and the sidecar left is always that of the data left.
func TestPublish_TwoStoresKeepDataAndMetadataTogether(t *testing.T) {
	const key, rounds = "logs/a", 300
	remove := func(_ *testing.T, l *Local, key, _ string) error {
		if err := l.Delete(key); !errors.Is(err, common.ErrKeyNotFound) {
			return err
		}
		return nil
	}
	for name, second := range map[string]func(*testing.T, *Local, string, string) error{
		"put and put":       putNamed,
		"put and multipart": completeNamed,
		"put and delete":    remove,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			stores := openStores(t, dir, 2)
			for round := range rounds {
				start := make(chan struct{})
				var writers sync.WaitGroup
				for i, write := range []func(*testing.T, *Local, string, string) error{putNamed, second} {
					writers.Go(func() {
						<-start
						if err := write(t, stores[i], key, fmt.Sprintf("writer%d-%d", i, round)); err != nil {
							t.Errorf("writer %d: %v", i, err)
						}
					})
				}
				close(start)
				writers.Wait()

				data, err := os.ReadFile(filepath.Join(dir, key))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				var contentType string
				metadata, err := stores[0].GetMetadata(t.Context(), key)
				switch {
				case err == nil:
					contentType = metadata.ContentType
				case !errors.Is(err, common.ErrMetadataNotFound):
					t.Fatal(err)
				}
				if string(data) != contentType {
					t.Fatalf("round %d: data of %q beside the metadata of %q", round, data, contentType)
				}
			}
		})
	}
}

// TestUpdateMetadata_DescribesDataOfAnotherStore: data that another store
// publishes while the sidecar is staged gets a sidecar with its own size.
func TestUpdateMetadata_DescribesDataOfAnotherStore(t *testing.T) {
	const key, body = "logs/a", "longer than before"
	stores := openStores(t, t.TempDir(), 2)
	if err := stores[0].Put(key, strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	stores[0].afterStage = func(string) {
		once.Do(func() {
			if err := stores[1].Put(key, strings.NewReader(body)); err != nil {
				t.Error(err)
			}
		})
	}
	if err := stores[0].UpdateMetadata(t.Context(), key, &common.Metadata{ContentType: newContentType}); err != nil {
		t.Fatal(err)
	}
	metadata, err := stores[1].GetMetadata(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Size != int64(len(body)) || metadata.ContentType != newContentType {
		t.Errorf("metadata = size %d, type %q; want size %d, type %q", metadata.Size, metadata.ContentType, len(body), newContentType)
	}
	requireNoTempFiles(t, stores[0].path)
}

// TestPublishLock_OneForAllNamesOfAnObject: a directory of the store that has a
// second name, a symbolic link, gives its objects a second key. While a store
// writes under one of the keys, another store waits with both.
func TestPublishLock_OneForAllNamesOfAnObject(t *testing.T) {
	for name, link := range map[string]struct{ at, to, key, second string }{
		"link to a directory":     {"alias", "real", "real/a", "alias/a"},
		"link below a directory":  {"other/alias", "../real", "real/a", "other/alias/a"},
		"directory below a link":  {"alias", "real", "real/sub/a", "alias/sub/a"},
		"link through a link":     {"twice", "alias", "real/a", "twice/a"},
		"new directory in a link": {"alias", "real", "real/new/a", "alias/new/a"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for _, sub := range []string{"real/sub", "other"} {
				if err := os.MkdirAll(filepath.Join(dir, sub), 0750); err != nil {
					t.Fatal(err)
				}
			}
			for at, to := range map[string]string{"alias": "real", link.at: link.to} {
				if err := os.Symlink(to, filepath.Join(dir, at)); err != nil {
					t.Fatal(err)
				}
			}
			if publishLockOf(link.key) == publishLockOf(link.second) {
				t.Fatal("the keys share a lock by chance, which proves nothing: choose other names")
			}
			stores := openStores(t, dir, 2)
			setStoreLockWait(t, 50*time.Millisecond)
			for held, wanted := range map[string]string{link.key: link.second, link.second: link.key} {
				if err := stores[1].Put(held, strings.NewReader("old")); err != nil {
					t.Fatal(err)
				}
				release, err := stores[0].lockToPublish(t.Context(), held)
				if err != nil {
					t.Fatal(err)
				}
				if err := putNamed(t, stores[1], wanted, "new"); !errors.Is(err, common.ErrUnavailable) {
					t.Errorf("Put of %s while %s is published = %v, want ErrUnavailable", wanted, held, err)
				}
				if err := stores[1].Delete(wanted); !errors.Is(err, common.ErrUnavailable) {
					t.Errorf("Delete of %s while %s is published = %v, want ErrUnavailable", wanted, held, err)
				}
				wantContent(t, stores[1], held, "old")
				release()
				if err := putNamed(t, stores[1], wanted, "new"); err != nil {
					t.Errorf("Put of %s after the release = %v", wanted, err)
				}
				wantContent(t, stores[1], held, "new")
			}
			requireNoTempFiles(t, dir)
		})
	}
}

// TestPublishLock_FailureReleasesAll: a writer that gets only some of the
// publication locks keeps none of them.
func TestPublishLock_FailureReleasesAll(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	stores := openStores(t, dir, 2)
	setStoreLockWait(t, 50*time.Millisecond)
	last, err := stores[0].lockRootFile(t.Context(), publishLockName(publishLocks-1), true, errPublishBusy)
	if err != nil {
		t.Fatal(err)
	}
	defer last()
	if err := stores[1].Put("alias/a", strings.NewReader("new")); !errors.Is(err, common.ErrUnavailable) {
		t.Fatalf("Put = %v, want ErrUnavailable", err)
	}
	for n := range uint32(publishLocks - 1) {
		release, err := stores[0].lockRootFile(t.Context(), publishLockName(n), true, errPublishBusy)
		if err != nil {
			t.Fatalf("publication lock %d after the failure: %v", n, err)
		}
		release()
	}
	release, err := stores[0].lockStore(t.Context(), true)
	if err != nil {
		t.Fatalf("store lock after the failure: %v", err)
	}
	release()
}

// TestPublishLock_KeepsOnlyItsKeysWaiting: while one store publishes a key,
// another waits with that key and goes on with a key of another lock.
func TestPublishLock_KeepsOnlyItsKeysWaiting(t *testing.T) {
	const key = "logs/a"
	other := key
	for i := 0; publishLockOf(other) == publishLockOf(key); i++ {
		other = fmt.Sprintf("logs/other%d", i)
	}
	stores := openStores(t, t.TempDir(), 2)
	for _, name := range []string{key, other} {
		if err := stores[0].Put(name, strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
	}
	release, err := stores[0].lockToPublish(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	setStoreLockWait(t, 50*time.Millisecond)

	calls := map[string]func(key string) error{
		"Put":            func(key string) error { return stores[1].Put(key, strings.NewReader("new")) },
		"UpdateMetadata": func(key string) error { return stores[1].UpdateMetadata(t.Context(), key, nil) },
		"multipart":      func(key string) error { return completeNamed(t, stores[1], key, "new") },
	}
	for name, call := range calls {
		if err := call(key); !errors.Is(err, common.ErrUnavailable) {
			t.Errorf("%s of the key being published = %v, want ErrUnavailable", name, err)
		}
		if err := call(other); err != nil {
			t.Errorf("%s of another key = %v", name, err)
		}
	}
	if err := stores[1].Delete(key); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("Delete of the key being published = %v, want ErrUnavailable", err)
	}
	wantContent(t, stores[1], key, "old")
	if err := stores[1].Delete(other); err != nil {
		t.Errorf("Delete of another key = %v", err)
	}
	requireNoTempFiles(t, stores[1].path)
}
