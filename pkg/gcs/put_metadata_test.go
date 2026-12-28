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
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// objectServer answers like Cloud Storage for the one object "key" of the
// bucket "b": an upload in one request, its attributes and its bytes.
type objectServer struct {
	mu    sync.Mutex
	attrs map[string]any // nil until the first upload
	data  []byte
}

func (s *objectServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Query().Get("uploadType") == "multipart":
		if err := s.upload(r); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.writeAttrs(w)
	case r.Method == http.MethodGet && s.attrs == nil:
		http.NotFound(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/storage/v1/b/b/o/key" && r.URL.Query().Get("alt") != "media":
		s.writeAttrs(w)
	case r.Method == http.MethodGet:
		if encoding, _ := s.attrs["contentEncoding"].(string); encoding != "" {
			w.Header().Set("Content-Encoding", encoding)
		}
		_, _ = w.Write(s.data)
	default:
		http.Error(w, "unexpected request", http.StatusNotImplemented)
	}
}

func (s *objectServer) upload(r *http.Request) error {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return err
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	head, err := parts.NextPart()
	if err != nil {
		return err
	}
	attrs := map[string]any{}
	if err := json.NewDecoder(head).Decode(&attrs); err != nil {
		return err
	}
	body, err := parts.NextPart()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	s.attrs, s.data = attrs, data
	return nil
}

func (s *objectServer) writeAttrs(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.attrs)
}

func newObjectStore(t *testing.T) (*GCS, *objectServer) {
	t.Helper()
	fake := &objectServer{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client, err := storage.NewClient(context.Background(),
		option.WithEndpoint(srv.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &GCS{client: clientWrapper{client}, bucket: "b"}, fake
}

// TestGCS_PutWithMetadata_StoresMetadata: the metadata of a put comes back, and
// so do the exact bytes, though the content encoding says gzip and the data is
// ciphertext.
func TestGCS_PutWithMetadata_StoresMetadata(t *testing.T) {
	g, _ := newObjectStore(t)
	// A read that decompresses the data can retry without end.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	want := &common.Metadata{
		ContentType:     "text/csv",
		ContentEncoding: "gzip",
		Custom:          map[string]string{"encryption_key_id": "key-1", "Owner-Name": "Zoë"},
	}
	if err := g.PutWithMetadata(ctx, "key", strings.NewReader("ciphertext"), want); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}

	got, err := g.GetMetadata(ctx, "key")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if got.ContentType != want.ContentType || got.ContentEncoding != want.ContentEncoding || !maps.Equal(got.Custom, want.Custom) {
		t.Errorf("metadata = %+v, want %+v", got, want)
	}

	r, err := g.GetWithContext(ctx, "key")
	if err != nil {
		t.Fatalf("GetWithContext: %v", err)
	}
	defer func() { _ = r.Close() }()
	if data, err := io.ReadAll(r); err != nil || string(data) != "ciphertext" {
		t.Errorf("read %q, %v; want the stored bytes", data, err)
	}
}

// TestGCS_PutWithMetadata_RefusesBadName: a name that cannot be stored is an
// error and nothing is written.
func TestGCS_PutWithMetadata_RefusesBadName(t *testing.T) {
	g, fake := newObjectStore(t)
	for _, name := range []string{"", "a\x00b", "a\nb"} {
		err := g.PutWithMetadata(context.Background(), "key", strings.NewReader("data"),
			&common.Metadata{Custom: map[string]string{name: "v"}})
		if err == nil {
			t.Errorf("name %q was accepted", name)
		}
	}
	if fake.attrs != nil {
		t.Error("a refused put wrote the object")
	}
}

// TestGCS_Put_FailedReadPublishesNothing: when the data ends with an error, the
// put returns that error and the object that was there stays.
func TestGCS_Put_FailedReadPublishesNothing(t *testing.T) {
	errRead := errors.New("read failed")
	for name, put := range map[string]func(g *GCS, data io.Reader) error{
		"Put": func(g *GCS, data io.Reader) error { return g.Put("key", data) },
		"PutWithMetadata": func(g *GCS, data io.Reader) error {
			return g.PutWithMetadata(context.Background(), "key", data, &common.Metadata{ContentType: "text/csv"})
		},
	} {
		for _, sent := range []string{"", "part"} {
			t.Run(name+"/"+sent, func(t *testing.T) {
				g, fake := newObjectStore(t)
				if err := g.Put("key", strings.NewReader("complete")); err != nil {
					t.Fatal(err)
				}
				err := put(g, io.MultiReader(strings.NewReader(sent), iotest.ErrReader(errRead)))
				if !errors.Is(err, errRead) {
					t.Errorf("error = %v, want %v", err, errRead)
				}
				fake.mu.Lock()
				defer fake.mu.Unlock()
				if string(fake.data) != "complete" {
					t.Errorf("stored data = %q, want the earlier object", fake.data)
				}
			})
		}
	}
}
