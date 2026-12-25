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
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// xorFactory is an encrypter factory with one key. Its cipher keeps the length
// of the data, which the shared suite compares with the stored size.
type xorFactory struct {
	calls atomic.Int32 // calls of GetEncrypter
}

func (f *xorFactory) GetEncrypter(string) (common.Encrypter, error) {
	f.calls.Add(1)
	return xorEncrypter{}, nil
}

func (*xorFactory) DefaultKeyID() string { return "key-1" }
func (*xorFactory) Close() error         { return nil }

type xorEncrypter struct{}

func (xorEncrypter) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(xorReader{r}), nil
}

func (xorEncrypter) Decrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(xorReader{r}), nil
}

func (xorEncrypter) Algorithm() string { return "xor" }
func (xorEncrypter) KeyID() string     { return "key-1" }

type xorReader struct{ r io.Reader }

func (x xorReader) Read(p []byte) (int, error) {
	n, err := x.r.Read(p)
	for i := range p[:n] {
		p[i] ^= 0x5a
	}
	return n, err
}

func putIfAbsent(t *testing.T, store common.Storage, key, body string, md *common.Metadata) error {
	t.Helper()
	cp, ok := store.(common.ConditionalPutter)
	if !ok {
		t.Fatalf("%T does not implement common.ConditionalPutter", store)
	}
	return cp.PutIfAbsent(context.Background(), key, strings.NewReader(body), md)
}

func TestEncryptedPutIfAbsent(t *testing.T) {
	conditionaltest.Run(t, func(*testing.T) common.Storage {
		return common.NewEncryptedStorage(memory.New(), &xorFactory{})
	})

	t.Run("StoresCiphertextAndKeyID", func(t *testing.T) {
		underlying := memory.New()
		store := common.NewEncryptedStorage(underlying, &xorFactory{})
		md := &common.Metadata{ContentType: "text/plain"}
		if err := putIfAbsent(t, store, "key", "plaintext", md); err != nil {
			t.Fatalf("PutIfAbsent: %v", err)
		}
		r, err := underlying.Get("key")
		if err != nil {
			t.Fatalf("Get below the wrapper: %v", err)
		}
		defer func() { _ = r.Close() }()
		sealed, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read below the wrapper: %v", err)
		}
		if len(sealed) == 0 || strings.Contains(string(sealed), "plaintext") {
			t.Errorf("stored bytes = %q, want ciphertext", sealed)
		}
		got, err := underlying.GetMetadata(context.Background(), "key")
		if err != nil {
			t.Fatalf("GetMetadata: %v", err)
		}
		want := map[string]string{"encryption_algorithm": "xor", "encryption_key_id": "key-1"}
		if !reflect.DeepEqual(got.Custom, want) {
			t.Errorf("custom metadata = %v, want %v", got.Custom, want)
		}
		if md.Size != got.Size || md.ETag != got.ETag {
			t.Errorf("metadata of the caller = %+v, want the size and ETag of %+v", md, got)
		}
	})

	t.Run("TakenKeyKeepsCallerMetadata", func(t *testing.T) {
		store := common.NewEncryptedStorage(memory.New(), &xorFactory{})
		if err := putIfAbsent(t, store, "key", "first", nil); err != nil {
			t.Fatalf("PutIfAbsent: %v", err)
		}
		md := &common.Metadata{Custom: map[string]string{"owner": "b"}}
		if err := putIfAbsent(t, store, "key", "second", md); !errors.Is(err, common.ErrAlreadyExists) {
			t.Fatalf("second PutIfAbsent = %v, want %v", err, common.ErrAlreadyExists)
		}
		if want := (&common.Metadata{Custom: map[string]string{"owner": "b"}}); !reflect.DeepEqual(md, want) {
			t.Errorf("metadata of the caller = %+v, want %+v", md, want)
		}
	})
}

func TestEncryptedPutIfAbsentUnsupportedUnderlying(t *testing.T) {
	// The struct hides every optional capability of the memory backend.
	underlying := struct{ common.Storage }{memory.New()}
	factory := &xorFactory{}
	store := common.NewEncryptedStorage(underlying, factory)

	err := store.(common.ConditionalPutter).PutIfAbsent(context.Background(), "key", conditionaltest.UnreadReader(t), nil)
	if !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("PutIfAbsent = %v, want %v", err, common.ErrNotSupported)
	}
	if n := factory.calls.Load(); n != 0 {
		t.Errorf("the encrypter factory was called %d times, want 0", n)
	}
	conditionaltest.RequireAbsent(t, underlying, "key")
}
