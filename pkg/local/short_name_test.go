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
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	longKey  = "dir/long object.text"
	shortKey = "dir/LONGOB~1.TEX"
)

// shortNameDisk is a disk that opens a file by its short name too, but lists only the
// long one.
type shortNameDisk struct{ fs.FS }

func (d shortNameDisk) Lstat(name string) (fs.FileInfo, error) { return fs.Lstat(d.FS, name) }

func (d shortNameDisk) ReadLink(name string) (string, error) { return fs.ReadLink(d.FS, name) }

func (d shortNameDisk) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(d.FS, name)
	var long []fs.DirEntry
	for _, entry := range entries {
		if !strings.Contains(entry.Name(), "~") {
			long = append(long, entry)
		}
	}
	return long, err
}

// newShortNameStorage returns a store with an object that has a short name as well. The
// object is encrypted with the key "old", and the store now encrypts with "new".
func newShortNameStorage(t *testing.T) (*Local, string) {
	t.Helper()
	storage, dir := newKeyedStorage(t)
	storage.names = func(root *os.Root) fs.FS { return shortNameDisk{root.FS()} }
	if err := storage.Put(longKey, strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, longKey), filepath.Join(dir, shortKey)); err != nil {
		t.Skipf("no hard links: %v", err)
	}
	storage.SetAtRestEncrypterFactory(keyedFactory("new", "old"))
	return storage, dir
}

// A read by the short name after a rotation uses the key of the object.
func TestShortNameReadsAfterRotation(t *testing.T) {
	storage, _ := newShortNameStorage(t)
	checkBody(t, storage, shortKey, "body")
	checkAtRestKey(t, storage, shortKey, "old")
}

// A change by the short name changes the object of the long name, and leaves no sidecar
// of its own.
func TestShortNameChangesObject(t *testing.T) {
	changes := map[string]struct {
		change func(*Local) error
		body   string
		key    string
	}{
		"metadata": {func(l *Local) error {
			return l.UpdateMetadata(t.Context(), shortKey, &common.Metadata{Custom: map[string]string{"a": "b"}})
		}, "body", "old"},
		"put": {func(l *Local) error { return l.Put(shortKey, strings.NewReader("next")) }, "next", "new"},
	}
	for name, tt := range changes {
		t.Run(name, func(t *testing.T) {
			storage, dir := newShortNameStorage(t)
			if err := tt.change(storage); err != nil {
				t.Fatal(err)
			}
			checkBody(t, storage, longKey, tt.body)
			checkAtRestKey(t, storage, longKey, tt.key)
			requireNoSidecar(t, dir)
		})
	}
	t.Run("delete", func(t *testing.T) {
		storage, dir := newShortNameStorage(t)
		if err := storage.Delete(shortKey); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, longKey)); !os.IsNotExist(err) {
			t.Errorf("the object is still there: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, longKey+".metadata.json")); !os.IsNotExist(err) {
			t.Errorf("the sidecar is still there: %v", err)
		}
	})
}

func requireNoSidecar(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, shortKey+".metadata.json")); !os.IsNotExist(err) {
		t.Errorf("the short name has a sidecar of its own: %v", err)
	}
}

// A key that only looks like a short name is stored as it is.
func TestKeyLikeShortName(t *testing.T) {
	storage, _ := newKeyedStorage(t)
	if err := storage.Put(shortKey, strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	checkBody(t, storage, shortKey, "body")
	if keys, err := storage.List(""); err != nil || len(keys) != 1 || keys[0] != shortKey {
		t.Errorf("List = %v, %v; want the key as it was given", keys, err)
	}
}

// noopFor answers the lookup of one key with an encrypter that does not decrypt.
type noopFor struct {
	*mockEncrypterFactory
	keyID string
}

func (f noopFor) GetEncrypter(keyID string) (common.Encrypter, error) {
	if keyID == "" {
		keyID = f.DefaultKeyID()
	}
	if keyID == f.keyID {
		return noEncryption{keyedEncrypter{keyID: keyID}}, nil
	}
	return f.mockEncrypterFactory.GetEncrypter(keyID)
}

type noEncryption struct{ keyedEncrypter }

func (noEncryption) Algorithm() string { return "none" }

// A read of encrypted data fails when its key resolves to an encrypter that does not
// decrypt. An object that such an encrypter stored can still be read.
func TestReadRefusesNoopForEncryptedData(t *testing.T) {
	lost := noopFor{keyedFactory("new"), "old"}
	t.Run("object", func(t *testing.T) {
		storage, _ := newKeyedStorage(t)
		if err := storage.Put("obj", strings.NewReader("body")); err != nil {
			t.Fatal(err)
		}
		storage.SetAtRestEncrypterFactory(lost)
		if body, err := storage.Get("obj"); err == nil {
			data, _ := io.ReadAll(body)
			_ = body.Close()
			t.Errorf("Get returned %q; want an error", data)
		}
	})
	t.Run("part", func(t *testing.T) {
		storage, dir := newKeyedStorage(t)
		upload, err := storage.InitiateMultipartUpload(t.Context(), "obj", nil)
		if err != nil {
			t.Fatal(err)
		}
		part, err := storage.UploadPart(t.Context(), "obj", upload, 1, strings.NewReader("body"), 4)
		if err != nil {
			t.Fatal(err)
		}
		storage.SetAtRestEncrypterFactory(lost)
		if err := storage.CompleteMultipartUpload(t.Context(), "obj", upload,
			[]common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}); err == nil {
			t.Error("the upload of a part that cannot be decrypted was completed")
		}
		if _, err := os.Stat(filepath.Join(dir, "obj")); !os.IsNotExist(err) {
			t.Errorf("the refused upload left an object: %v", err)
		}
	})
	t.Run("stored without encryption", func(t *testing.T) {
		storage, _ := newKeyedStorage(t)
		storage.SetAtRestEncrypterFactory(noopFor{keyedFactory("old"), "old"})
		if err := storage.Put("obj", strings.NewReader("body")); err != nil {
			t.Fatal(err)
		}
		checkBody(t, storage, "obj", "body")
	})
}
