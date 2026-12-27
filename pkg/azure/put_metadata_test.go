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
	"context"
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

// blobServer answers like Blob Storage for one blob of one block: Put Block,
// Put Block List, its properties and its bytes.
type blobServer struct {
	mu     sync.Mutex
	header http.Header // nil until the first commit
	data   []byte
}

func (s *blobServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodPut && r.URL.Query().Get("comp") == "block":
		data, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.data = data
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodPut && r.URL.Query().Get("comp") == "blocklist":
		s.header = http.Header{}
		for name, values := range r.Header {
			switch {
			case name == "X-Ms-Blob-Content-Type":
				s.header["Content-Type"] = values
			case name == "X-Ms-Blob-Content-Encoding":
				s.header["Content-Encoding"] = values
			case strings.HasPrefix(name, "X-Ms-Meta-"):
				s.header[name] = values
			}
		}
		w.WriteHeader(http.StatusCreated)
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && s.header != nil:
		maps.Copy(w.Header(), s.header)
		_, _ = w.Write(s.data)
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
}

func newBlobStore(t *testing.T) (common.Storage, *blobServer) {
	t.Helper()
	fake := &blobServer{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	a := New()
	err := a.Configure(map[string]string{
		"accountName":   "account",
		"containerName": "container",
		"endpoint":      srv.URL,
	}, common.Credentials{Secret: credHandle(t, "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")})
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return a, fake
}

// TestAzure_PutWithMetadata_StoresMetadata: the metadata of a put comes back,
// and so do the exact bytes, though the content encoding says gzip and the data
// is ciphertext.
func TestAzure_PutWithMetadata_StoresMetadata(t *testing.T) {
	a, _ := newBlobStore(t)
	// A read that decompresses the data can retry without end.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := a.PutWithMetadata(ctx, "key", strings.NewReader("ciphertext"), &common.Metadata{
		ContentType:     "text/csv",
		ContentEncoding: "gzip",
		Custom:          map[string]string{"encryption_key_id": "key-1", "OwnerName": "a b", "_empty": ""},
	})
	if err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}

	got, err := a.GetMetadata(ctx, "key")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	custom := map[string]string{"encryption_key_id": "key-1", "ownername": "a b", "_empty": ""}
	if got.ContentType != "text/csv" || got.ContentEncoding != "gzip" || !maps.Equal(got.Custom, custom) {
		t.Errorf("metadata = %+v, want text/csv, gzip and %v", got, custom)
	}

	r, err := a.GetWithContext(ctx, "key")
	if err != nil {
		t.Fatalf("GetWithContext: %v", err)
	}
	defer func() { _ = r.Close() }()
	if data, err := io.ReadAll(r); err != nil || string(data) != "ciphertext" {
		t.Errorf("read %q, %v; want the stored bytes", data, err)
	}
}

// TestAzure_PutWithMetadata_RefusesUnstorable: an entry that Azure would refuse
// or give back changed is an error, and nothing is written.
func TestAzure_PutWithMetadata_RefusesUnstorable(t *testing.T) {
	a, fake := newBlobStore(t)
	for name, custom := range map[string]map[string]string{
		"hyphen in name":      {"key-id": "v"},
		"digit first":         {"1key": "v"},
		"space in name":       {"key id": "v"},
		"newline in name":     {"key\n": "v"},
		"letter not ASCII":    {"clé": "v"},
		"names equal in case": {"KeyID": "a", "keyid": "b"},
		"value not ASCII":     {"owner": "Zoë"},
		"space ends value":    {"owner": "v "},
		"space starts value":  {"owner": " v"},
	} {
		t.Run(name, func(t *testing.T) {
			err := a.PutWithMetadata(context.Background(), "key", strings.NewReader("data"), &common.Metadata{Custom: custom})
			if err == nil {
				t.Fatal("the metadata was accepted")
			}
			if name != "newline in name" && !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("error %v does not wrap ErrInvalidArgument", err)
			}
		})
	}
	if fake.header != nil || fake.data != nil {
		t.Error("a refused put wrote the blob")
	}
}
