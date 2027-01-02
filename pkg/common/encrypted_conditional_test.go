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
// keyring is an encrypter factory that refuses an ID it does not know. Each ID
// has its own cipher, a XOR with one byte.
type keyring struct {
	defaultID string
	keys      map[string]byte
}

func (k *keyring) GetEncrypter(id string) (common.Encrypter, error) {
	key, ok := k.keys[id]
	if !ok {
		return nil, fmt.Errorf("unknown key %q", id)
	}
	return ringEncrypter{id: id, key: key}, nil
}

func (k *keyring) DefaultKeyID() string { return k.defaultID }
func (*keyring) Close() error           { return nil }

type ringEncrypter struct {
	id  string
	key byte
}

func (e ringEncrypter) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	for i := range body {
		body[i] ^= e.key
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

func (e ringEncrypter) Decrypt(ctx context.Context, r io.Reader) (io.ReadCloser, error) {
	return e.Encrypt(ctx, r)
}

func (e ringEncrypter) Algorithm() string { return "xor-" + e.id }
func (e ringEncrypter) KeyID() string     { return e.id }

// TestEncryptedLayersKeepTheirKeyIDs: each of several encrypted storages around
// one store records its own key ID and algorithm, so an object is read back
// after an update of its metadata and after a change of the default keys.
func TestEncryptedLayersKeepTheirKeyIDs(t *testing.T) {
	ctx := context.Background()
	puts := map[string]func(store common.Storage, key string, md *common.Metadata) error{
		"Put": func(store common.Storage, key string, _ *common.Metadata) error {
			return store.Put(key, strings.NewReader("body"))
		},
		"PutWithMetadata": func(store common.Storage, key string, md *common.Metadata) error {
			return store.PutWithMetadata(ctx, key, strings.NewReader("body"), md)
		},
		"PutIfAbsent": func(store common.Storage, key string, md *common.Metadata) error {
			return putIfAbsent(t, store, key, "body", md)
		},
	}
	for name, put := range puts {
		for _, atomic := range []bool{true, false} {
			if name == "PutIfAbsent" && !atomic {
				continue
			}
			t.Run(fmt.Sprintf("%s/atomic=%t", name, atomic), func(t *testing.T) {
				var underlying common.Storage = memory.New()
				if !atomic {
					underlying = struct{ common.Storage }{underlying}
				}
				rings := []*keyring{
					{"inner", map[string]byte{"inner": 0x11, "inner-new": 0x12}},
					{"middle", map[string]byte{"middle": 0x23, "middle-new": 0x24}},
					{"outer", map[string]byte{"outer": 0x47, "outer-new": 0x48}},
				}
				wrap := func() common.Storage {
					store := underlying
					for _, ring := range rings {
						store = common.NewEncryptedStorage(store, ring)
					}
					return store
				}
				store := wrap()
				want := map[string]string{
					"encryption_algorithm": "xor-inner", "encryption_key_id": "inner",
					"encryption_algorithm_2": "xor-middle", "encryption_key_id_2": "middle",
					"encryption_algorithm_3": "xor-outer", "encryption_key_id_3": "outer",
				}

				if err := put(store, "key", &common.Metadata{}); err != nil {
					t.Fatalf("put: %v", err)
				}
				md, err := store.GetMetadata(ctx, "key")
				if err != nil {
					t.Fatalf("GetMetadata: %v", err)
				}
				if !reflect.DeepEqual(md.Custom, want) {
					t.Errorf("custom metadata = %v, want %v", md.Custom, want)
				}
				conditionaltest.RequireObject(t, store, "key", "body", "")

				if err := store.UpdateMetadata(ctx, "key", &common.Metadata{ContentType: "text/plain"}); err != nil {
					t.Fatalf("UpdateMetadata: %v", err)
				}
				for _, ring := range rings {
					ring.defaultID += "-new"
				}
				store = wrap()
				conditionaltest.RequireObject(t, store, "key", "body", "text/plain")

				// The caller hands back the metadata it read.
				if md, err = store.GetMetadata(ctx, "key"); err != nil {
					t.Fatalf("GetMetadata: %v", err)
				}
				if err := put(store, "copy", md); err != nil {
					t.Fatalf("put with the metadata of another object: %v", err)
				}
				if md, err = store.GetMetadata(ctx, "copy"); err != nil {
					t.Fatalf("GetMetadata: %v", err)
				}
				for field, id := range want {
					if got := md.Custom[field]; got != id+"-new" {
						t.Errorf("%s of the copy = %q, want %q", field, got, id+"-new")
					}
				}
				r, err := store.Get("copy")
				if err != nil {
					t.Fatalf("Get of the copy: %v", err)
				}
				defer func() { _ = r.Close() }()
				if body, err := io.ReadAll(r); err != nil || string(body) != "body" {
					t.Errorf("copy = %q, %v, want %q", body, err, "body")
				}
			})
		}
	}
}

// TestEncryptedLayersReadOlderObject: an object that two layers with one key ID
// stored before each layer had a field of its own is read with that ID, not
// with the default key of the outer layer.
func TestEncryptedLayersReadOlderObject(t *testing.T) {
	underlying := memory.New()
	old := &common.Metadata{Custom: map[string]string{"encryption_algorithm": "xor", "encryption_key_id": "shared"}}
	const inner, outer = 0x11, 0x23
	sealed := []byte("body")
	for i := range sealed {
		sealed[i] ^= inner ^ outer
	}
	if err := underlying.PutWithMetadata(context.Background(), "key", bytes.NewReader(sealed), old); err != nil {
		t.Fatalf("seed: %v", err)
	}
	store := common.NewEncryptedStorage(
		common.NewEncryptedStorage(underlying, &keyring{"new", map[string]byte{"shared": inner, "new": 0x31}}),
		&keyring{"new", map[string]byte{"shared": outer, "new": 0x32}})
	conditionaltest.RequireObject(t, store, "key", "body", "")
}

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
