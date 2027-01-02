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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/Azure/azure-storage-blob-go/azblob"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var errSource = errors.New("source failed")

// blobService answers every write with success and keeps the headers of the
// requests that publish a blob. A staged block publishes nothing.
type blobService struct {
	mu        sync.Mutex
	published []http.Header
}

func (s *blobService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	if r.Method == http.MethodPut && r.URL.Query().Get("comp") != "block" {
		s.mu.Lock()
		s.published = append(s.published, r.Header.Clone())
		s.mu.Unlock()
	}
	w.WriteHeader(http.StatusCreated)
}

// serviceAzure returns a backend whose requests go to the returned service.
func serviceAzure(t *testing.T) (*Azure, *blobService) {
	t.Helper()
	svc := &blobService{}
	srv := httptest.NewServer(svc)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL + "/container")
	if err != nil {
		t.Fatal(err)
	}
	pipeline := azblob.NewPipeline(azblob.NewAnonymousCredential(), azblob.PipelineOptions{})
	return &Azure{container: containerWrapper{azblob.NewContainerURL(*u, pipeline)}}, svc
}

func TestAzure_PutFailedSourcePublishesNothing(t *testing.T) {
	// The body is longer than one block, so that a block is staged before the
	// source fails.
	for name, size := range map[string]int{"first block": 3, "later block": 3 << 20} {
		t.Run(name, func(t *testing.T) {
			a, svc := serviceAzure(t)
			body := io.MultiReader(strings.NewReader(strings.Repeat("x", size)), iotest.ErrReader(errSource))
			if err := a.PutWithContext(t.Context(), "key", body); !errors.Is(err, errSource) {
				t.Fatalf("PutWithContext = %v, want the source error", err)
			}
			if len(svc.published) != 0 {
				t.Errorf("a failed source published %d blobs", len(svc.published))
			}
		})
	}
}

func TestAzure_PutWithMetadataStoresMetadata(t *testing.T) {
	a, svc := serviceAzure(t)
	err := a.PutWithMetadata(t.Context(), "key", strings.NewReader("body"), &common.Metadata{
		ContentType:     "text/plain",
		ContentEncoding: "gzip",
		Custom:          map[string]string{"colour": "blue"},
	})
	if err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	if len(svc.published) != 1 {
		t.Fatalf("%d requests published the blob, want one", len(svc.published))
	}
	for name, want := range map[string]string{
		"x-ms-blob-content-type":     "text/plain",
		"x-ms-blob-content-encoding": "gzip",
		"x-ms-meta-colour":           "blue",
	} {
		if got := svc.published[0].Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestAzure_DeleteErrors(t *testing.T) {
	deleting := func(err error) *Azure {
		return &Azure{container: &mockContainerEnhanced{newBlockBlobFn: func(string) BlobAPI {
			return &mockBlob{deleteFn: func(context.Context) error { return err }}
		}}}
	}
	missing := deleting(&fakeStorageError{code: azblob.ServiceCodeBlobNotFound})
	if err := missing.DeleteWithContext(t.Context(), "key"); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("DeleteWithContext of a missing key = %v, want ErrKeyNotFound", err)
	}
	if err := missing.Delete("key"); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("Delete of a missing key = %v, want ErrKeyNotFound", err)
	}
	if err := deleting(errSource).DeleteWithContext(t.Context(), "key"); !errors.Is(err, errSource) || errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("DeleteWithContext with a failed service = %v, want the cause", err)
	}
}
