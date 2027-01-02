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

//go:build azurearchive

package azurearchive

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/Azure/azure-storage-blob-go/azblob"
)

func TestAzureArchive_Wrapper_Coverage(t *testing.T) {
	old := azureArchUploadFn
	azureArchUploadFn = func(_ context.Context, _ io.Reader, _ azblob.BlockBlobURL) error { return nil }
	defer func() { azureArchUploadFn = old }()

	u, _ := url.Parse("http://127.0.0.1:1/container")
	cw := containerWrapper{azblob.NewContainerURL(*u, azblob.NewPipeline(azblob.NewAnonymousCredential(), azblob.PipelineOptions{}))}
	bw := cw.NewBlockBlob("k").(blobWrapper)
	if err := bw.UploadFromReader(nil, bytes.NewBufferString("d")); err != nil {
		t.Fatalf("stubbed upload err: %v", err)
	}
}

// TestAzureArchive_Put_SetsNoAccessTier records the limit that
// docs/configuration/storage-backends.md states: Put asks for no access tier,
// so a blob gets the default tier of the account.
func TestAzureArchive_Put_SetsNoAccessTier(t *testing.T) {
	var (
		mu        sync.Mutex
		committed bool
		tiers     []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		defer mu.Unlock()
		comp := r.URL.Query().Get("comp")
		if comp != "block" {
			committed = true // the blob itself, or the list of its blocks
		}
		if tier := r.Header.Get("x-ms-access-tier"); tier != "" || comp == "tier" {
			tiers = append(tiers, comp+"="+tier)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL + "/container")
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	pipeline := azblob.NewPipeline(azblob.NewAnonymousCredential(), azblob.PipelineOptions{})
	a := &AzureArchive{container: containerWrapper{azblob.NewContainerURL(*u, pipeline)}}
	if err := a.Put("k", bytes.NewBufferString("data")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !committed {
		t.Fatal("Put sent no request that stores the blob")
	}
	if len(tiers) != 0 {
		t.Fatalf("Put set an access tier: %v", tiers)
	}
}
