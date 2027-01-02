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

package storagefs_test

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

const openWriteContent = "0123456789"

// newOpenWriteStore returns a local store in a temporary directory.
func newOpenWriteStore(t *testing.T) common.Storage {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return store
}

// putObject writes content to key in the store.
func putObject(t *testing.T, store common.Storage, key, content string) {
	t.Helper()
	if err := store.Put(key, strings.NewReader(content)); err != nil {
		t.Fatalf("Put %s: %v", key, err)
	}
}

// requireObject checks that key holds exactly the wanted content.
func requireObject(t *testing.T, store common.Storage, key, want string) {
	t.Helper()
	rc, err := store.Get(key)
	if err != nil {
		t.Fatalf("Get %s: %v", key, err)
	}
	defer func() { _ = rc.Close() }()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	if string(got) != want {
		t.Fatalf("content of %s = %q, want %q", key, got, want)
	}
}

// getErrorStore returns err from Get for one key.
type getErrorStore struct {
	common.Storage
	key string
	err error
}

func (s *getErrorStore) Get(key string) (io.ReadCloser, error) {
	if key == s.key {
		return nil, s.err
	}
	return s.Storage.Get(key)
}

func TestOpenFile_WriteOnlyKeepsContent(t *testing.T) {
	store := newOpenWriteStore(t)
	putObject(t, store, "f.txt", openWriteContent)

	file, err := storagefs.New(store).OpenFile("f.txt", os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	requireObject(t, store, "f.txt", openWriteContent)
}

func TestOpenFile_WriteOnlyMissing(t *testing.T) {
	tests := []struct {
		name string
		flag int
	}{
		{"write only", os.O_WRONLY},
		{"append", os.O_WRONLY | os.O_APPEND},
		{"truncate", os.O_WRONLY | os.O_TRUNC},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newOpenWriteStore(t)
			file, err := storagefs.New(store).OpenFile("missing.txt", tt.flag, 0o644)
			if err == nil {
				_ = file.Close()
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("OpenFile error = %v, want os.ErrNotExist", err)
			}
			keys, err := store.List("")
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			if len(keys) != 0 {
				t.Errorf("store holds %v, want no objects", keys)
			}
		})
	}
}

func TestOpenFile_ReadErrorKeepsContent(t *testing.T) {
	errRead := errors.New("injected read error")
	tests := []struct {
		name string
		flag int
	}{
		{"write only", os.O_WRONLY},
		{"append", os.O_WRONLY | os.O_APPEND},
		{"create", os.O_WRONLY | os.O_CREATE},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newOpenWriteStore(t)
			putObject(t, store, "f.txt", openWriteContent)

			failing := &getErrorStore{Storage: store, key: "f.txt", err: errRead}
			file, err := storagefs.New(failing).OpenFile("f.txt", tt.flag, 0o644)
			if err == nil {
				_ = file.Close()
			}
			if !errors.Is(err, errRead) {
				t.Errorf("OpenFile error = %v, want %v", err, errRead)
			}
			requireObject(t, store, "f.txt", openWriteContent)
		})
	}
}

func TestCreate_NewFileOnLocal(t *testing.T) {
	store := newOpenWriteStore(t)

	file, err := storagefs.New(store).Create("new.txt")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := file.Write([]byte(openWriteContent)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	requireObject(t, store, "new.txt", openWriteContent)
}

func TestStorageFile_NegativeOffsetAndSize(t *testing.T) {
	tests := []struct {
		name string
		call func(file storagefs.File) (int, error)
		want error
	}{
		{"ReadAt", func(file storagefs.File) (int, error) {
			return file.ReadAt(make([]byte, 4), -1)
		}, storagefs.ErrNegativeOffset},
		{"WriteAt", func(file storagefs.File) (int, error) {
			return file.WriteAt([]byte("ab"), -1)
		}, storagefs.ErrNegativeOffset},
		{"Truncate", func(file storagefs.File) (int, error) {
			return 0, file.Truncate(-1)
		}, os.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newOpenWriteStore(t)
			putObject(t, store, "f.txt", openWriteContent)
			file, err := storagefs.New(store).OpenFile("f.txt", os.O_RDWR, 0o644)
			if err != nil {
				t.Fatalf("OpenFile: %v", err)
			}

			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("%s panicked: %v", tt.name, r)
					}
				}()
				n, err := tt.call(file)
				if n != 0 || !errors.Is(err, tt.want) {
					t.Errorf("%s = %d, %v, want 0, %v", tt.name, n, err, tt.want)
				}
			}()

			if err := file.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			requireObject(t, store, "f.txt", openWriteContent)
		})
	}
}
