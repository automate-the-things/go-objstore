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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/wireprobe"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

// unknownHandle is a handle that registerStorage never issues.
const unknownHandle = -7

// openTestStorage opens a backend through buildStorage, as a C caller does,
// and returns its handle and the storage behind it.
func openTestStorage(t *testing.T, backendType string, settings map[string]string) (int, common.Storage) {
	t.Helper()
	handle := int(buildStorage(backendType, settings, nil, nil))
	if handle < 0 {
		t.Fatalf("buildStorage(%q) failed: %s", backendType, lastError)
	}
	t.Cleanup(func() { unregisterStorage(handle) })
	storage, err := openStorage(handle)
	if err != nil {
		t.Fatalf("openStorage(%d) failed: %v", handle, err)
	}
	return handle, storage
}

// storeObject puts data under key and fails the test on an error.
func storeObject(t *testing.T, storage common.Storage, key, data string) {
	t.Helper()
	if err := storage.Put(key, bytes.NewReader([]byte(data))); err != nil {
		t.Fatalf("Put(%q) failed: %v", key, err)
	}
}

func TestObjectExists(t *testing.T) {
	handle, storage := openTestStorage(t, "memory", map[string]string{})
	storeObject(t, storage, "present.txt", "data")

	tests := []struct {
		name    string
		handle  int
		key     string
		want    int32
		wantErr bool
	}{
		{"stored object", handle, "present.txt", 1, false},
		{"missing object", handle, "missing.txt", 0, false},
		{"unknown handle", unknownHandle, "present.txt", -1, true},
		{"empty key", handle, "", -1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The opposite of what the call must leave behind.
			if tt.wantErr {
				setLastError(nil)
			} else {
				setLastError(common.ErrInvalidArgument)
			}
			if got := objectExists(tt.handle, tt.key); got != tt.want {
				t.Errorf("objectExists = %d, want %d", got, tt.want)
			}
			if (lastError != "") != tt.wantErr {
				t.Errorf("lastError = %q, want an error: %t", lastError, tt.wantErr)
			}
		})
	}
}

// listPage is the JSON that listObjects returns.
type listPage struct {
	Objects        []common.ObjectInfo `json:"objects"`
	CommonPrefixes []string            `json:"common_prefixes"`
}

// mustList reads one page and fails the test on an error.
func mustList(t *testing.T, handle int, opts *common.ListOptions) (page listPage, text, next string) {
	t.Helper()
	text, next, ok := listObjects(handle, opts)
	if !ok {
		t.Fatalf("listObjects failed: %s", lastError)
	}
	if lastError != "" {
		t.Errorf("lastError = %q after a success", lastError)
	}
	if err := json.Unmarshal([]byte(text), &page); err != nil {
		t.Fatalf("page is not JSON: %v: %s", err, text)
	}
	return page, text, next
}

func TestListObjects(t *testing.T) {
	const emptyPage = `{"objects":[],"common_prefixes":[]}`

	for _, backend := range []string{"memory", "local"} {
		t.Run(backend, func(t *testing.T) {
			settings := map[string]string{}
			if backend == "local" {
				settings["path"] = t.TempDir()
			}
			handle, storage := openTestStorage(t, backend, settings)

			if _, text, next := mustList(t, handle, &common.ListOptions{}); text != emptyPage || next != "" {
				t.Errorf("empty store: page %s, token %q", text, next)
			}

			want := []string{"docs/a.txt", "docs/b.txt", "docs/c.txt", "docs/d.txt", "docs/sub/e.txt"}
			for _, key := range want {
				storeObject(t, storage, key, "data")
			}
			storeObject(t, storage, "other/f.txt", "data")

			t.Run("pages", func(t *testing.T) {
				seen := map[string]int{}
				token := ""
				for pages := 0; ; pages++ {
					if pages == 10 {
						t.Fatal("the listing does not end")
					}
					page, _, next := mustList(t, handle, &common.ListOptions{Prefix: "docs/", MaxResults: 2, ContinueFrom: token})
					if len(page.Objects) > 2 {
						t.Errorf("page has %d objects, want at most 2", len(page.Objects))
					}
					for _, object := range page.Objects {
						seen[object.Key]++
						if object.Metadata == nil || object.Metadata.Size != 4 {
							t.Errorf("%s: metadata %+v, want size 4", object.Key, object.Metadata)
						}
					}
					if next == "" {
						break
					}
					token = next
				}
				if len(seen) != len(want) {
					t.Errorf("seen %v, want %v", seen, want)
				}
				for _, key := range want {
					if seen[key] != 1 {
						t.Errorf("%s seen %d times, want once", key, seen[key])
					}
				}
			})

			t.Run("delimiter", func(t *testing.T) {
				page, _, _ := mustList(t, handle, &common.ListOptions{Prefix: "docs/", Delimiter: "/"})
				if len(page.Objects) != 4 {
					t.Errorf("got %d objects, want 4", len(page.Objects))
				}
				for _, object := range page.Objects {
					if object.Key == "docs/sub/e.txt" {
						t.Error("a nested key must not be in objects")
					}
				}
				if !slices.Equal(page.CommonPrefixes, []string{"docs/sub/"}) {
					t.Errorf("common_prefixes = %v, want [docs/sub/]", page.CommonPrefixes)
				}
			})

			t.Run("no match", func(t *testing.T) {
				if _, text, next := mustList(t, handle, &common.ListOptions{Prefix: "none/"}); text != emptyPage || next != "" {
					t.Errorf("page %s, token %q", text, next)
				}
			})
		})
	}

	t.Run("unknown handle", func(t *testing.T) {
		setLastError(nil)
		if text, next, ok := listObjects(unknownHandle, &common.ListOptions{}); ok || text != "" || next != "" {
			t.Errorf("listObjects = %q, %q, %t, want a failure", text, next, ok)
		}
		if lastError == "" {
			t.Error("lastError must be set")
		}
	})
}

// forEachBackend runs fn on a new memory store and on a new local store.
func forEachBackend(t *testing.T, fn func(t *testing.T, handle int, storage common.Storage)) {
	t.Helper()
	t.Run("memory", func(t *testing.T) {
		handle, storage := openTestStorage(t, "memory", map[string]string{})
		fn(t, handle, storage)
	})
	t.Run("local", func(t *testing.T) {
		handle, storage := openTestStorage(t, "local", map[string]string{"path": t.TempDir()})
		fn(t, handle, storage)
	})
}

// readObject returns the content of key and fails the test on an error.
func readObject(t *testing.T, storage common.Storage, key string) string {
	t.Helper()
	reader, err := storage.Get(key)
	if err != nil {
		t.Fatalf("Get(%q) failed: %v", key, err)
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	return string(data)
}

// mustMetadata reads the metadata of key through objectMetadata.
func mustMetadata(t *testing.T, handle int, key string) common.Metadata {
	t.Helper()
	text, ok := objectMetadata(handle, key)
	if !ok {
		t.Fatalf("objectMetadata(%q) failed: %s", key, lastError)
	}
	if lastError != "" {
		t.Errorf("lastError = %q after a success", lastError)
	}
	var metadata common.Metadata
	if err := json.Unmarshal([]byte(text), &metadata); err != nil {
		t.Fatalf("metadata is not JSON: %v: %s", err, text)
	}
	return metadata
}

// assertFailed fails the test unless a call returned -1 and set lastError.
// Clear lastError before the call.
func assertFailed(t *testing.T, code int32) {
	t.Helper()
	if code != -1 {
		t.Errorf("code = %d, want -1", code)
	}
	if lastError == "" {
		t.Error("lastError must be set")
	}
}

func TestPutObjectWithMetadata(t *testing.T) {
	forEachBackend(t, func(t *testing.T, handle int, storage common.Storage) {
		custom := map[string]string{"owner": "team-a", "stage": "test"}
		setLastError(common.ErrInvalidArgument)
		code := putObjectWithMetadata(handle, "doc.json", []byte("{\"a\":1}\x00"), &common.Metadata{
			ContentType:     "application/json",
			ContentEncoding: "identity",
			Custom:          custom,
		})
		if code != 0 || lastError != "" {
			t.Fatalf("putObjectWithMetadata = %d, lastError %q", code, lastError)
		}
		got := mustMetadata(t, handle, "doc.json")
		if got.ContentType != "application/json" || got.ContentEncoding != "identity" || !maps.Equal(got.Custom, custom) {
			t.Errorf("metadata = %+v", got)
		}
		if data := readObject(t, storage, "doc.json"); data != "{\"a\":1}\x00" {
			t.Errorf("content = %q", data)
		}
	})

	t.Run("unknown handle", func(t *testing.T) {
		setLastError(nil)
		assertFailed(t, putObjectWithMetadata(unknownHandle, "doc.json", []byte("x"), &common.Metadata{}))
	})
}

func TestObjectMetadata(t *testing.T) {
	forEachBackend(t, func(t *testing.T, handle int, storage common.Storage) {
		storeObject(t, storage, "five.txt", "12345")
		if got := mustMetadata(t, handle, "five.txt"); got.Size != 5 {
			t.Errorf("size = %d, want 5", got.Size)
		}

		for name, id := range map[string]int{"missing.txt": handle, "five.txt": unknownHandle} {
			setLastError(nil)
			if text, ok := objectMetadata(id, name); ok || text != "" {
				t.Errorf("objectMetadata(%d, %q) = %q, %t, want a failure", id, name, text, ok)
			}
			if lastError == "" {
				t.Errorf("objectMetadata(%d, %q): lastError must be set", id, name)
			}
		}
	})
}

func TestUpdateObjectMetadata(t *testing.T) {
	forEachBackend(t, func(t *testing.T, handle int, storage common.Storage) {
		if code := putObjectWithMetadata(handle, "doc.txt", []byte("data"), &common.Metadata{
			ContentType:     "text/plain",
			ContentEncoding: "gzip",
			Custom:          map[string]string{"old": "1", "both": "1"},
		}); code != 0 {
			t.Fatalf("putObjectWithMetadata failed: %s", lastError)
		}

		setLastError(common.ErrInvalidArgument)
		custom := map[string]string{"both": "2", "new": "2"}
		code := updateObjectMetadata(handle, "doc.txt", &common.Metadata{ContentType: "text/csv", Custom: maps.Clone(custom)})
		if code != 0 || lastError != "" {
			t.Fatalf("updateObjectMetadata = %d, lastError %q", code, lastError)
		}
		got := mustMetadata(t, handle, "doc.txt")
		if got.ContentType != "text/csv" || got.ContentEncoding != "" || !maps.Equal(got.Custom, custom) || got.Size != 4 {
			t.Errorf("metadata = %+v, want only the new values", got)
		}
		if data := readObject(t, storage, "doc.txt"); data != "data" {
			t.Errorf("content = %q, want it unchanged", data)
		}

		setLastError(nil)
		assertFailed(t, updateObjectMetadata(handle, "missing.txt", &common.Metadata{}))
		setLastError(nil)
		assertFailed(t, updateObjectMetadata(unknownHandle, "doc.txt", &common.Metadata{}))
	})
}

// closeTrackingArchiver counts its Close calls and fails as it is told to.
type closeTrackingArchiver struct {
	putErr, closeErr error
	closed           int
}

func (a *closeTrackingArchiver) Put(string, io.Reader) error { return a.putErr }

func (a *closeTrackingArchiver) Close() error {
	a.closed++
	return a.closeErr
}

// plainCloseArchiver has the Close method of *local.Local, without a result.
type plainCloseArchiver struct{ closed int }

func (a *plainCloseArchiver) Put(string, io.Reader) error { return nil }
func (a *plainCloseArchiver) Close()                      { a.closed++ }

func TestArchiveObject(t *testing.T) {
	handle, storage := openTestStorage(t, "memory", map[string]string{})
	storeObject(t, storage, "docs/a.txt", "archived data")

	t.Run("to local", func(t *testing.T) {
		dir := t.TempDir()
		setLastError(common.ErrInvalidArgument)
		if code := archiveObject(handle, "docs/a.txt", "local", map[string]string{"path": dir}, nil, nil); code != 0 || lastError != "" {
			t.Fatalf("archiveObject = %d, lastError %q", code, lastError)
		}
		_, archive := openTestStorage(t, "local", map[string]string{"path": dir})
		if data := readObject(t, archive, "docs/a.txt"); data != "archived data" {
			t.Errorf("archived content = %q", data)
		}
	})

	t.Run("failures", func(t *testing.T) {
		tests := []struct {
			name, key, destination string
			handle                 int
		}{
			{"missing key", "missing.txt", "local", handle},
			{"unknown destination type", "docs/a.txt", "no-such-type", handle},
			{"unknown handle", "docs/a.txt", "local", unknownHandle},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				setLastError(nil)
				assertFailed(t, archiveObject(tt.handle, tt.key, tt.destination, map[string]string{"path": t.TempDir()}, nil, nil))
			})
		}
	})

	t.Run("credential", func(t *testing.T) {
		probe := wireprobe.Register(t)
		settings := map[string]string{"region": "eu-1"}
		if code := archiveObject(handle, "docs/a.txt", wireprobe.Backend, settings, []byte("AK-clib"), []byte("SK-clib")); code != 0 {
			t.Fatalf("archiveObject failed: %s", lastError)
		}
		probe.AssertCredential(t, "AK-clib", "SK-clib", settings)
	})

	t.Run("closes the archiver", func(t *testing.T) {
		const archiverType = "close-tracking"
		var built common.Archiver
		factory.RegisterArchiver(archiverType, func(map[string]string, common.Credentials) (common.Archiver, error) {
			return built, nil
		})
		errPut, errClose := errors.New("put failed"), errors.New("close failed")

		for _, tt := range []struct {
			name             string
			putErr, closeErr error
		}{
			{"success", nil, nil},
			{"archive error", errPut, nil},
			{"close error", nil, errClose},
			{"both errors", errPut, errClose},
		} {
			t.Run(tt.name, func(t *testing.T) {
				archiver := &closeTrackingArchiver{putErr: tt.putErr, closeErr: tt.closeErr}
				built = archiver
				want := int32(0)
				if tt.putErr != nil || tt.closeErr != nil {
					want = -1
				}
				if code := archiveObject(handle, "docs/a.txt", archiverType, nil, nil, nil); code != want {
					t.Errorf("archiveObject = %d, want %d", code, want)
				}
				for _, err := range []error{tt.putErr, tt.closeErr} {
					if err != nil && !strings.Contains(lastError, err.Error()) {
						t.Errorf("lastError = %q, want it to contain %q", lastError, err)
					}
				}
				if archiver.closed != 1 {
					t.Errorf("archiver closed %d times, want once", archiver.closed)
				}
			})
		}

		t.Run("Close without a result", func(t *testing.T) {
			archiver := &plainCloseArchiver{}
			built = archiver
			if code := archiveObject(handle, "docs/a.txt", archiverType, nil, nil, nil); code != 0 {
				t.Errorf("archiveObject failed: %s", lastError)
			}
			if archiver.closed != 1 {
				t.Errorf("archiver closed %d times, want once", archiver.closed)
			}
		})
	})
}

// unsupportedStorage refuses the six operations, as a limited backend does.
type unsupportedStorage struct{ common.Storage }

func (unsupportedStorage) Exists(context.Context, string) (bool, error) {
	return false, common.ErrNotSupported
}

func (unsupportedStorage) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	return nil, common.ErrNotSupported
}

func (unsupportedStorage) GetMetadata(context.Context, string) (*common.Metadata, error) {
	return nil, common.ErrNotSupported
}

func (unsupportedStorage) UpdateMetadata(context.Context, string, *common.Metadata) error {
	return common.ErrNotSupported
}

func (unsupportedStorage) PutWithMetadata(context.Context, string, io.Reader, *common.Metadata) error {
	return common.ErrNotSupported
}

func (unsupportedStorage) Archive(string, common.Archiver) error {
	return common.ErrNotSupported
}

func TestUnsupportedStorage(t *testing.T) {
	// failed turns the ok of a text call into the code of the other calls.
	failed := func(ok bool) int32 {
		if ok {
			return 0
		}
		return -1
	}
	calls := map[string]func(handle int) int32{
		"exists": func(handle int) int32 { return objectExists(handle, "a.txt") },
		"list": func(handle int) int32 {
			_, _, ok := listObjects(handle, &common.ListOptions{})
			return failed(ok)
		},
		"get metadata": func(handle int) int32 {
			_, ok := objectMetadata(handle, "a.txt")
			return failed(ok)
		},
		"update metadata": func(handle int) int32 {
			return updateObjectMetadata(handle, "a.txt", &common.Metadata{})
		},
		"put with metadata": func(handle int) int32 {
			return putObjectWithMetadata(handle, "a.txt", []byte("x"), &common.Metadata{})
		},
		"archive": func(handle int) int32 {
			return archiveObject(handle, "a.txt", "local", map[string]string{"path": t.TempDir()}, nil, nil)
		},
	}

	for name, storage := range map[string]any{"not a storage": struct{}{}, "refuses the calls": unsupportedStorage{}} {
		handle, err := registerStorage(storage)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { unregisterStorage(int(handle)) })
		for call, run := range calls {
			t.Run(name+"/"+call, func(t *testing.T) {
				setLastError(nil)
				assertFailed(t, run(int(handle)))
				if !strings.Contains(lastError, common.ErrNotSupported.Error()) {
					t.Errorf("lastError = %q, want it to contain %q", lastError, common.ErrNotSupported)
				}
			})
		}
	}
}
