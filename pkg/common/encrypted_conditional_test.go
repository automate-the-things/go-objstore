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
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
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

// creatorOnly shows the atomic create of a memory backend and no other
// optional capability.
type creatorOnly struct {
	common.Storage
	common.ConditionalPutter
}

// TestEncryptedConditionalPutterFollowsUnderlying: the wrapper is a
// ConditionalPutter exactly when the wrapped storage is one, at every depth.
func TestEncryptedConditionalPutterFollowsUnderlying(t *testing.T) {
	for _, tc := range []struct {
		name string
		wrap func(m common.Storage) common.Storage
		want bool
	}{
		{"with atomic create", func(m common.Storage) common.Storage {
			return creatorOnly{m, m.(common.ConditionalPutter)}
		}, true},
		{"without atomic create", func(m common.Storage) common.Storage {
			return struct{ common.Storage }{m}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			underlying := tc.wrap(memory.New())
			store := underlying
			for depth := 1; depth <= 2; depth++ {
				store = common.NewEncryptedStorage(store, &xorFactory{})
				if _, ok := store.(common.ConditionalPutter); ok != tc.want {
					t.Errorf("%d wrappers: is a ConditionalPutter = %t, want %t", depth, ok, tc.want)
				}
				if !tc.want {
					continue
				}
				key := fmt.Sprintf("key-%d", depth)
				if err := putIfAbsent(t, store, key, "body", nil); err != nil {
					t.Fatalf("%d wrappers: PutIfAbsent: %v", depth, err)
				}
				conditionaltest.RequireObject(t, store, key, "body", "")
				if err := putIfAbsent(t, store, key, "other", nil); !errors.Is(err, common.ErrAlreadyExists) {
					t.Errorf("%d wrappers: second PutIfAbsent = %v, want %v", depth, err, common.ErrAlreadyExists)
				}
			}
		})
	}
}

// readingEncrypter reads the whole body before it returns the ciphertext.
type readingEncrypter struct{ xorEncrypter }

func (e readingEncrypter) Encrypt(ctx context.Context, r io.Reader) (io.ReadCloser, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return e.xorEncrypter.Encrypt(ctx, bytes.NewReader(body))
}

type readingFactory struct{ xorFactory }

func (f *readingFactory) GetEncrypter(string) (common.Encrypter, error) {
	f.calls.Add(1)
	return readingEncrypter{}, nil
}

// TestEncryptedPutIfAbsentUnsupportedUnderlying: through the facade, a create
// on a wrapped backend without the atomic create is refused before a byte is
// read or encrypted.
func TestEncryptedPutIfAbsentUnsupportedUnderlying(t *testing.T) {
	// The struct hides every optional capability of the memory backend.
	underlying := struct{ common.Storage }{memory.New()}
	inner, outer := &readingFactory{}, &readingFactory{}
	once := common.NewEncryptedStorage(underlying, inner)
	twice := common.NewEncryptedStorage(once, outer)

	servertest.InitFacade(t, map[string]common.Storage{"main": once, "twice": twice})
	for _, backend := range []string{"main", "twice"} {
		err := objstore.PutIfAbsent(context.Background(), backend+":key", conditionaltest.UnreadReader(t), nil)
		if !errors.Is(err, common.ErrNotSupported) {
			t.Errorf("%s: PutIfAbsent = %v, want %v", backend, err, common.ErrNotSupported)
		}
	}
	if n := inner.calls.Load() + outer.calls.Load(); n != 0 {
		t.Errorf("the encrypter factories were called %d times, want 0", n)
	}
	conditionaltest.RequireAbsent(t, underlying, "key")
}
