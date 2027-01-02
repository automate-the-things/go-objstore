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

//go:build azureblob

package azure

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// keyRing has the keys "a" and "b". Each key turns the bytes into others.
type keyRing struct{ current string }

func (k *keyRing) DefaultKeyID() string { return k.current }
func (k *keyRing) Close() error         { return nil }
func (k *keyRing) GetEncrypter(id string) (common.Encrypter, error) {
	if id == "" {
		id = k.current
	}
	return ringKey(id), nil
}

type ringKey string

func (k ringKey) Algorithm() string { return "XOR" }
func (k ringKey) KeyID() string     { return string(k) }
func (k ringKey) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	data, err := io.ReadAll(r)
	for i := range data {
		data[i] ^= k[0]
	}
	return io.NopCloser(bytes.NewReader(data)), err
}
func (k ringKey) Decrypt(ctx context.Context, r io.Reader) (io.ReadCloser, error) {
	return k.Encrypt(ctx, r)
}

// readAll returns the content of an object. The deadline ends the retries of an
// SDK that cannot read the object.
func readAll(t *testing.T, store common.Storage, key string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	r, err := store.GetWithContext(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// An object names the key that it was encrypted with, so it can be read after
// another key became the default one.
func TestAzure_ReadAfterKeyRotation(t *testing.T) {
	a, acct := newSvcAzure(t)
	acct.fail = func(op string) error {
		if op == "metadata" || op == "headers" {
			t.Errorf("the request %q follows the upload", op)
		}
		return nil
	}
	before := common.NewEncryptedStorage(a, &keyRing{current: "a"})
	md := &common.Metadata{ContentType: "text/x-test", ContentEncoding: "br", Custom: map[string]string{"owner": "alice"}}
	if err := before.PutWithMetadata(t.Context(), "described", strings.NewReader("first"), md); err != nil {
		t.Fatal(err)
	}
	if err := before.PutWithContext(t.Context(), "plain", strings.NewReader("second")); err != nil {
		t.Fatal(err)
	}

	after := common.NewEncryptedStorage(a, &keyRing{current: "b"})
	if got := readAll(t, after, "described"); got != "first" {
		t.Errorf("content = %q, want %q", got, "first")
	}
	if got := readAll(t, after, "plain"); got != "second" {
		t.Errorf("content = %q, want %q", got, "second")
	}
	got, err := a.GetMetadata(t.Context(), "described")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"owner": "alice", "encryption_algorithm": "XOR", "encryption_key_id": "a"}
	if got.ContentType != "text/x-test" || got.ContentEncoding != "br" || !maps.Equal(got.Custom, want) {
		t.Errorf("metadata = %+v, want the content fields of the put and %v", got, want)
	}
}

// The service takes a C# identifier as a name and does not tell names apart by
// case. Any other name is refused before something is sent.
func TestAzure_PutWithMetadata_Names(t *testing.T) {
	for name, tc := range map[string]struct {
		custom map[string]string
		want   map[string]string // nil when the put is refused
	}{
		"lower case":      {map[string]string{"owner_1": "a", "_x": "b"}, map[string]string{"owner_1": "a", "_x": "b"}},
		"mixed case":      {map[string]string{"OwnerName": "a"}, map[string]string{"ownername": "a"}},
		"hyphen":          {map[string]string{"owner-name": "a"}, nil},
		"digit first":     {map[string]string{"1owner": "a"}, nil},
		"not ASCII":       {map[string]string{"größe": "a"}, nil},
		"empty":           {map[string]string{"": "a"}, nil},
		"differs in case": {map[string]string{"owner": "a", "Owner": "b"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			a, acct := newSvcAzure(t)
			err := a.PutWithMetadata(t.Context(), "key", strings.NewReader("data"), &common.Metadata{Custom: tc.custom})
			stored := acct.buckets[svcTestBucket].objects["key"]
			if tc.want == nil {
				if !errors.Is(err, common.ErrInvalidArgument) {
					t.Errorf("error = %v, want one that wraps ErrInvalidArgument", err)
				}
				if stored != nil {
					t.Error("the refused object is stored")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(stored.metadata, tc.want) {
				t.Errorf("stored metadata = %v, want %v", stored.metadata, tc.want)
			}
		})
	}
}

// plainBlob is a blob that cannot store metadata with its content.
type plainBlob struct{ BlobAPI }

func TestAzure_PutWithMetadata_PlainBlob(t *testing.T) {
	uploads := 0
	blob := &mockBlob{uploadFn: func(context.Context, io.Reader) error { uploads++; return nil }}
	a := &Azure{container: &mockContainerEnhanced{newBlockBlobFn: func(string) BlobAPI { return plainBlob{blob} }}}
	err := a.PutWithMetadata(t.Context(), "key", strings.NewReader("data"), &common.Metadata{ContentType: "text/plain"})
	if !errors.Is(err, common.ErrNotSupported) || uploads != 0 {
		t.Errorf("error = %v after %d uploads, want one that wraps ErrNotSupported and no upload", err, uploads)
	}
	if err := a.PutWithMetadata(t.Context(), "key", strings.NewReader("data"), &common.Metadata{Size: 4}); err != nil || uploads != 1 {
		t.Errorf("error = %v after %d uploads, want one upload", err, uploads)
	}
}

// blobServer answers the requests of the SDK for one blob, and records the
// requests that change it.
type blobServer struct {
	mu      sync.Mutex
	staged  []byte
	body    []byte
	header  http.Header
	changes []string
}

func (b *blobServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if r.Method == http.MethodPut {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		comp := r.URL.Query().Get("comp")
		if comp != "block" {
			b.changes = append(b.changes, comp)
		}
		switch comp {
		case "block":
			b.staged = append(b.staged, data...)
		case "", "blocklist":
			b.body = data
			if comp == "blocklist" {
				b.body = b.staged
			}
			b.header = http.Header{}
			for name, values := range r.Header {
				if strings.HasPrefix(strings.ToLower(name), "x-ms-meta-") {
					b.header[name] = values
				}
			}
			b.header.Set("Content-Type", r.Header.Get("x-ms-blob-content-type"))
			b.header.Set("Content-Encoding", r.Header.Get("x-ms-blob-content-encoding"))
		}
		w.WriteHeader(http.StatusCreated)
		return
	}
	maps.Copy(w.Header(), b.header)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(b.body)
	}
}

// Through the SDK, one request stores the content with its metadata, and a read
// gives back the stored bytes whatever their content encoding is.
func TestAzure_PutWithMetadata_Service(t *testing.T) {
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write([]byte("content")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"packed": packed.String(), "encrypted": "not gzip"} {
		t.Run(name, func(t *testing.T) {
			service := &blobServer{}
			srv := httptest.NewServer(service)
			t.Cleanup(srv.Close)
			settings := map[string]string{
				"accountName": "acct", "accountKey": base64.StdEncoding.EncodeToString([]byte("key")),
				"containerName": "c", "endpoint": srv.URL,
			}
			a := &Azure{}
			if err := a.Configure(splitKey(t, settings)); err != nil {
				t.Fatal(err)
			}
			md := &common.Metadata{
				ContentType: "text/x-test", ContentEncoding: "gzip",
				Custom: map[string]string{"encryption_key_id": "a", "Owner": "alice"},
			}
			if err := a.PutWithMetadata(t.Context(), "key", strings.NewReader(content), md); err != nil {
				t.Fatal(err)
			}
			if len(service.changes) != 1 {
				t.Errorf("requests that commit or change the blob = %q, want one", service.changes)
			}
			got, err := a.GetMetadata(t.Context(), "key")
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"encryption_key_id": "a", "owner": "alice"}
			if got.ContentType != "text/x-test" || got.ContentEncoding != "gzip" || !maps.Equal(got.Custom, want) {
				t.Errorf("metadata = %+v, want the content fields of the put and %v", got, want)
			}
			if got := readAll(t, a, "key"); got != content {
				t.Errorf("content = %q, want %q", got, content)
			}
		})
	}
}
