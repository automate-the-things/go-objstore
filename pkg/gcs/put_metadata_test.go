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

//go:build gcpstorage

package gcs

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
	raw "google.golang.org/api/storage/v1"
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
// another key became the default one. The fake service refuses each request that
// updates an object, so the metadata is part of the upload.
func TestGCS_ReadAfterKeyRotation(t *testing.T) {
	g := &GCS{client: newSvcStore("bucket-one").client(), bucket: "bucket-one"}
	before := common.NewEncryptedStorage(g, &keyRing{current: "a"})
	md := &common.Metadata{ContentType: "text/x-test", ContentEncoding: "br", Custom: map[string]string{"Owner-Name": "alice"}}
	if err := before.PutWithMetadata(t.Context(), "described", strings.NewReader("first"), md); err != nil {
		t.Fatal(err)
	}
	if err := before.PutWithContext(t.Context(), "plain", strings.NewReader("second")); err != nil {
		t.Fatal(err)
	}

	after := common.NewEncryptedStorage(g, &keyRing{current: "b"})
	if got := readAll(t, after, "described"); got != "first" {
		t.Errorf("content = %q, want %q", got, "first")
	}
	if got := readAll(t, after, "plain"); got != "second" {
		t.Errorf("content = %q, want %q", got, "second")
	}
	got, err := g.GetMetadata(t.Context(), "described")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"Owner-Name": "alice", "encryption_algorithm": "XOR", "encryption_key_id": "a"}
	if got.ContentType != "text/x-test" || got.ContentEncoding != "br" || !maps.Equal(got.Custom, want) {
		t.Errorf("metadata = %+v, want the content fields of the put and %v", got, want)
	}
}

// objectServer answers the requests of the SDK for one object. Like the service,
// it unpacks a gzip object for a client that does not ask for gzip.
type objectServer struct {
	t       *testing.T
	mu      sync.Mutex
	object  raw.Object
	body    []byte
	changes []string
}

func (s *objectServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method != http.MethodGet:
		s.changes = append(s.changes, r.Method+" "+r.URL.Query().Get("uploadType"))
		if err := s.store(r); err != nil {
			s.t.Errorf("unreadable upload: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.answer(w)
	case r.URL.Query().Get("alt") == "json":
		s.answer(w)
	default:
		w.Header().Set("Content-Type", s.object.ContentType)
		w.Header().Set("Content-Encoding", s.object.ContentEncoding)
		_, _ = w.Write(s.body)
	}
}

// store reads an upload of two parts: the attributes and the content.
func (s *objectServer) store(r *http.Request) error {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return err
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	attrs, err := parts.NextPart()
	if err != nil {
		return err
	}
	s.object = raw.Object{}
	if err := json.NewDecoder(attrs).Decode(&s.object); err != nil {
		return err
	}
	content, err := parts.NextPart()
	if err != nil {
		return err
	}
	s.body, err = io.ReadAll(content)
	return err
}

func (s *objectServer) answer(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	object := s.object
	object.Size = uint64(len(s.body))
	if err := json.NewEncoder(w).Encode(&object); err != nil {
		s.t.Error(err)
	}
}

// Through the SDK, one request stores the content with its metadata, and a read
// gives back the stored bytes whatever their content encoding is.
func TestGCS_PutWithMetadata_Service(t *testing.T) {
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
			service := &objectServer{t: t}
			srv := httptest.NewServer(service)
			t.Cleanup(srv.Close)
			// The emulator variable makes the SDK send reads to the server too.
			t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)
			client, err := storage.NewClient(t.Context(), option.WithoutAuthentication())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			g := &GCS{client: clientWrapper{client}, bucket: "b"}
			custom := map[string]string{"encryption_key_id": "a", "Owner-Name": "alice"}
			md := &common.Metadata{ContentType: "text/x-test", ContentEncoding: "gzip", Custom: custom}
			if err := g.PutWithMetadata(t.Context(), "key", strings.NewReader(content), md); err != nil {
				t.Fatal(err)
			}
			if len(service.changes) != 1 {
				t.Errorf("requests that change the object = %q, want one", service.changes)
			}
			got, err := g.GetMetadata(t.Context(), "key")
			if err != nil {
				t.Fatal(err)
			}
			if got.ContentType != "text/x-test" || got.ContentEncoding != "gzip" || !maps.Equal(got.Custom, custom) {
				t.Errorf("metadata = %+v, want the content fields of the put and %v", got, custom)
			}
			if got := readAll(t, g, "key"); got != content {
				t.Errorf("content = %q, want %q", got, content)
			}
		})
	}
}
