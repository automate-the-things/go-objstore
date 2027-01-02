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

package local_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// newStorage returns a local store in a fresh directory.
func newStorage(t *testing.T) common.Storage {
	t.Helper()
	s := local.New()
	if err := s.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if c, ok := s.(interface{ Close() }); ok {
		t.Cleanup(c.Close)
	}
	return s
}

func TestStorageContract(t *testing.T) {
	storagetest.Run(t, newStorage)
}

// atRestHeader precedes the content headerEncrypter stores.
const atRestHeader = "at-rest:"

var errNoHeader = errors.New("stored content has no at-rest header")

// headerEncrypter stands for an at-rest encrypter: what it stores differs from
// the plaintext and is longer. It is its own factory.
type headerEncrypter struct{}

func (headerEncrypter) Encrypt(_ context.Context, plaintext io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(atRestHeader), plaintext)), nil
}

func (headerEncrypter) Decrypt(_ context.Context, ciphertext io.Reader) (io.ReadCloser, error) {
	b, err := io.ReadAll(ciphertext)
	if err != nil {
		return nil, err
	}
	plaintext, ok := strings.CutPrefix(string(b), atRestHeader)
	if !ok {
		return nil, errNoHeader
	}
	return io.NopCloser(strings.NewReader(plaintext)), nil
}

func (headerEncrypter) Algorithm() string { return "header" }
func (headerEncrypter) KeyID() string     { return "test" }

func (e headerEncrypter) GetEncrypter(string) (common.Encrypter, error) { return e, nil }
func (headerEncrypter) DefaultKeyID() string                            { return "test" }
func (headerEncrypter) Close() error                                    { return nil }

// TestEncryptedStorageContract runs the suite over a store that encrypts at
// rest, whose metadata size is the length of the encrypted content.
func TestEncryptedStorageContract(t *testing.T) {
	storagetest.Run(t, func(t *testing.T) common.Storage {
		s := newStorage(t)
		l, ok := s.(interface {
			SetAtRestEncrypterFactory(factory common.EncrypterFactory)
		})
		if !ok {
			t.Fatalf("%T takes no at-rest encrypter", s)
		}
		l.SetAtRestEncrypterFactory(headerEncrypter{})
		return s
	}, storagetest.WithStoredSize(func(plaintext int64) int64 {
		return plaintext + int64(len(atRestHeader))
	}), storagetest.WithStoreFields(map[string]string{
		"at_rest_encryption_algorithm": "header",
		"at_rest_encryption_key_id":    "test",
	}))
}

// cancelReader cancels a context when its content is first read.
type cancelReader struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelReader) Read(p []byte) (int, error) {
	r.cancel()
	return r.Reader.Read(p)
}

// TestLocalExpectations covers what local does beyond the contract.
func TestLocalExpectations(t *testing.T) {
	s := newStorage(t)

	if err := s.Delete("missing"); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("Delete of a missing key = %v, want ErrKeyNotFound", err)
	}

	md := &common.Metadata{ContentType: "text/plain", Custom: map[string]string{"owner": "alice"}}
	if err := s.PutWithMetadata(t.Context(), "m", strings.NewReader("x"), md); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	got, err := s.GetMetadata(t.Context(), "m")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if got.ContentType != "text/plain" || !maps.Equal(got.Custom, map[string]string{"owner": "alice"}) {
		t.Errorf("metadata after PutWithMetadata = %+v", got)
	}

	// A context cancelled during the copy does not stop the write.
	ctx, cancel := context.WithCancel(t.Context())
	if err := s.PutWithContext(ctx, "late", cancelReader{strings.NewReader("whole"), cancel}); err != nil {
		t.Errorf("PutWithContext cancelled during the copy = %v, want nil", err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("the context was not cancelled during the copy")
	}
	r, err := s.Get("late")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = r.Close() }()
	if b, err := io.ReadAll(r); err != nil || string(b) != "whole" {
		t.Errorf("content after the cancelled write = %q, %v, want whole", b, err)
	}

	if err := s.PutWithContext(ctx, "early", strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Errorf("PutWithContext with a cancelled context = %v, want context.Canceled", err)
	}
	if ok, err := s.Exists(t.Context(), "early"); err != nil || ok {
		t.Errorf("Exists(early) = %v, %v, want false", ok, err)
	}
}
