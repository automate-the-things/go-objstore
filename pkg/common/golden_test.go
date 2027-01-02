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

package common_test

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

const (
	goldenDir         = "testdata/golden/store"
	goldenObject      = "reports/2026.txt"
	goldenBody        = "golden object: this text was encrypted by an earlier version\n"
	goldenContentType = "text/plain"
	goldenAlgorithm   = "test-aes-256-gcm"

	goldenKeyID       = "golden-object-key-1"
	goldenNewKeyID    = "golden-object-key-2"
	goldenAtRestID    = "golden-at-rest-key-1"
	goldenNewAtRestID = "golden-at-rest-key-2"
)

var errGoldenUnknownKey = errors.New("golden test: unknown key ID")

// goldenEncrypter is an AES-256-GCM encrypter whose key is the SHA-256 of
// the key ID. The random nonce is in front of the ciphertext, and the
// construction is one that GODEBUG=fips140=only allows. It protects nothing
// and exists only for the golden files.
type goldenEncrypter struct{ keyID string }

func (e goldenEncrypter) aead() (cipher.AEAD, error) {
	key := sha256.Sum256([]byte("go-objstore golden test data " + e.keyID))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (e goldenEncrypter) Encrypt(_ context.Context, plaintext io.Reader) (io.ReadCloser, error) {
	plain, err := io.ReadAll(plaintext)
	if err != nil {
		return nil, err
	}
	aead, err := e.aead()
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(aead.Seal(nil, nil, plain, nil))), nil
}

func (e goldenEncrypter) Decrypt(_ context.Context, ciphertext io.Reader) (io.ReadCloser, error) {
	sealed, err := io.ReadAll(ciphertext)
	if err != nil {
		return nil, err
	}
	aead, err := e.aead()
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nil, sealed, nil)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(plain)), nil
}

func (e goldenEncrypter) Algorithm() string { return goldenAlgorithm }
func (e goldenEncrypter) KeyID() string     { return e.keyID }

// goldenKeys is an encrypter factory; the first key ID is the default.
type goldenKeys []string

func (k goldenKeys) GetEncrypter(keyID string) (common.Encrypter, error) {
	if keyID == "" {
		keyID = k.DefaultKeyID()
	}
	for _, id := range k {
		if id == keyID {
			return goldenEncrypter{keyID: id}, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", errGoldenUnknownKey, keyID)
}

func (k goldenKeys) DefaultKeyID() string { return k[0] }
func (k goldenKeys) Close() error         { return nil }

// goldenStore opens dir as an encrypted store over a local store that also
// encrypts at rest, so an object carries all four encryption fields.
func goldenStore(t *testing.T, dir string, keys, atRest goldenKeys) common.Storage {
	t.Helper()
	backend := local.New()
	if err := backend.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	backend.(*local.Local).SetAtRestEncrypterFactory(atRest)
	return common.NewEncryptedStorage(backend, keys)
}

// writeGoldenObjects writes the golden object into dir.
// scripts/golden-objects.sh calls it with the code of a release.
func writeGoldenObjects(t *testing.T, dir string) {
	t.Helper()
	store := goldenStore(t, dir, goldenKeys{goldenKeyID}, goldenKeys{goldenAtRestID})
	err := store.PutWithMetadata(context.Background(), goldenObject,
		strings.NewReader(goldenBody), &common.Metadata{
			ContentType: goldenContentType,
			Custom:      map[string]string{"author": "golden"},
		})
	if err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
}

// readGoldenObject reads the golden object in dir with a store whose default
// keys of both layers have changed since, so the recorded key IDs must be used.
func readGoldenObject(t *testing.T, dir string) (string, error) {
	t.Helper()
	store := goldenStore(t, dir, goldenKeys{goldenNewKeyID, goldenKeyID}, goldenKeys{goldenNewAtRestID, goldenAtRestID})
	r, err := store.Get(goldenObject)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	body, err := io.ReadAll(r)
	return string(body), err
}

// copyGolden returns a copy of the golden store that a test can change.
func copyGolden(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(goldenDir)); err != nil {
		t.Fatalf("copy the golden store: %v", err)
	}
	return dir
}

// TestGoldenObjects reads an encrypted object that an earlier version wrote
// (see testdata/golden/README.md). When it fails, the change under test
// breaks the reading of stored objects: fix the change, not the files.
func TestGoldenObjects(t *testing.T) {
	written := t.TempDir()
	writeGoldenObjects(t, written)
	for name, dir := range map[string]string{"golden": copyGolden(t), "written now": written} {
		t.Run(name, func(t *testing.T) {
			body, err := readGoldenObject(t, dir)
			if err != nil || body != goldenBody {
				t.Fatalf("Get = %q, %v; want %q", body, err, goldenBody)
			}
			md, err := goldenStore(t, dir, goldenKeys{goldenKeyID}, goldenKeys{goldenAtRestID}).GetMetadata(context.Background(), goldenObject)
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if md.ContentType != goldenContentType || md.Size == 0 || md.ETag == "" || md.LastModified.IsZero() {
				t.Errorf("metadata = %+v", md)
			}
			for field, want := range map[string]string{
				"author":                       "golden",
				"encryption_algorithm":         goldenAlgorithm,
				"encryption_key_id":            goldenKeyID,
				"at_rest_encryption_algorithm": goldenAlgorithm,
				"at_rest_encryption_key_id":    goldenAtRestID,
			} {
				if got := md.Custom[field]; got != want {
					t.Errorf("custom field %s = %q, want %q", field, got, want)
				}
			}
		})
	}
}

// TestGoldenRelease checks that each README beside golden files names the
// release tag and the commit that wrote them, and that the changelog has a
// section for that release.
func TestGoldenRelease(t *testing.T) {
	const root = "../.."
	changelog, err := os.ReadFile(filepath.Join(root, "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	origin := regexp.MustCompile("^# Golden [a-z ]+, written by v(\\S+)\n\n[^`]+`v(\\S+)`, commit\n`[0-9a-f]{40}`\\.\n")
	for _, pkg := range []string{"pkg/common", "pkg/replication", "backup/pkg/repo"} {
		t.Run(pkg, func(t *testing.T) {
			readme, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(pkg), "testdata", "golden", "README.md"))
			if err != nil {
				t.Fatal(err)
			}
			m := origin.FindSubmatch(readme)
			if m == nil || !bytes.Equal(m[1], m[2]) {
				t.Fatal("the README does not name one release tag and its commit")
			}
			if heading := fmt.Sprintf("\n## [%s] - ", m[1]); !bytes.Contains(changelog, []byte(heading)) {
				t.Errorf("CHANGELOG.md has no section for release %s", m[1])
			}
		})
	}
}

// TestGoldenObjectsDamaged checks that a damaged copy gives an error and
// never wrong data.
func TestGoldenObjectsDamaged(t *testing.T) {
	flip := func(b []byte) []byte { b[len(b)/2] ^= 1; return b }
	for name, tc := range map[string]struct {
		file   string
		damage func(t *testing.T, b []byte) []byte
	}{
		"changed byte": {goldenObject, func(_ *testing.T, b []byte) []byte { return flip(b) }},
		"cut body":     {goldenObject, func(_ *testing.T, b []byte) []byte { return b[:len(b)-1] }},
		// The at-rest layer is intact here, so the encrypted storage itself
		// must refuse the object.
		"changed byte below the at-rest layer": {goldenObject, func(t *testing.T, b []byte) []byte {
			atRest := goldenEncrypter{keyID: goldenAtRestID}
			inner := readAllGolden(t)(atRest.Decrypt(context.Background(), bytes.NewReader(b)))
			return readAllGolden(t)(atRest.Encrypt(context.Background(), bytes.NewReader(flip(inner))))
		}},
		"other key ID": {goldenObject + common.MetadataSuffix, func(_ *testing.T, b []byte) []byte {
			return bytes.ReplaceAll(b, []byte(goldenKeyID), []byte(goldenNewKeyID))
		}},
		"other at-rest key ID": {goldenObject + common.MetadataSuffix, func(_ *testing.T, b []byte) []byte {
			return bytes.ReplaceAll(b, []byte(goldenAtRestID), []byte(goldenNewAtRestID))
		}},
		"cut metadata": {goldenObject + common.MetadataSuffix, func(_ *testing.T, b []byte) []byte { return b[:len(b)/2] }},
	} {
		t.Run(name, func(t *testing.T) {
			dir := copyGolden(t)
			path := filepath.Join(dir, filepath.FromSlash(tc.file))
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, tc.damage(t, data), 0o600); err != nil {
				t.Fatal(err)
			}
			if body, err := readGoldenObject(t, dir); err == nil {
				t.Fatalf("Get of a damaged object = %q, want an error", body)
			}
		})
	}
}

// readAllGolden returns a function that reads the result of an encrypter call.
func readAllGolden(t *testing.T) func(io.ReadCloser, error) []byte {
	return func(r io.ReadCloser, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
}
