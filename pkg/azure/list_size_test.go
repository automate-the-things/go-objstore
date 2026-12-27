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
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// blobListing is the answer of Blob Storage to List Blobs for an object of five
// bytes, staged multipart state, an empty object, and one without a length.
const blobListing = `<?xml version="1.0" encoding="utf-8"?>
<EnumerationResults ServiceEndpoint="http://localhost/" ContainerName="container"><Blobs>
<Blob><Name>a-full</Name><Properties><Last-Modified>Wed, 23 Dec 2026 10:00:00 GMT</Last-Modified><Etag>0x1</Etag><Content-Length>5</Content-Length><BlobType>BlockBlob</BlobType></Properties></Blob>
<Blob><Name>` + common.MultipartPrefix + `state</Name><Properties><Last-Modified>Wed, 23 Dec 2026 10:00:00 GMT</Last-Modified><Etag>0x2</Etag><Content-Length>9</Content-Length><BlobType>BlockBlob</BlobType></Properties></Blob>
<Blob><Name>b-empty</Name><Properties><Last-Modified>Wed, 23 Dec 2026 11:00:00 GMT</Last-Modified><Etag>0x3</Etag><Content-Length>0</Content-Length><BlobType>BlockBlob</BlobType></Properties></Blob>
<Blob><Name>c-unknown</Name><Properties><Last-Modified>Wed, 23 Dec 2026 12:00:00 GMT</Last-Modified><Etag>0x4</Etag><BlobType>BlockBlob</BlobType></Properties></Blob>
</Blobs><NextMarker /></EnumerationResults>`

// TestAzure_ListWithOptions_Size: a listing tells the size and the time of an
// object as the service gives them, on every page. An object whose size the
// service does not tell has no metadata, so it does not look empty.
func TestAzure_ListWithOptions_Size(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, blobListing)
	}))
	defer srv.Close()
	a := New()
	err := a.Configure(map[string]string{
		"accountName":   "account",
		"containerName": "container",
		"endpoint":      srv.URL,
	}, common.Credentials{Secret: credHandle(t, "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")})
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}

	var objects []*common.ObjectInfo
	opts := &common.ListOptions{MaxResults: 1}
	for {
		page, err := a.ListWithOptions(context.Background(), opts)
		if err != nil {
			t.Fatalf("ListWithOptions: %v", err)
		}
		objects = append(objects, page.Objects...)
		if !page.Truncated {
			break
		}
		opts.ContinueFrom = page.NextToken
	}
	if len(objects) != 3 {
		t.Fatalf("%d objects listed, want 3", len(objects))
	}
	for i, want := range []struct {
		key  string
		size int64
		hour int
	}{{"a-full", 5, 10}, {"b-empty", 0, 11}} {
		got := objects[i]
		if got.Key != want.key || got.Metadata == nil {
			t.Errorf("object %d = %+v, want %s with metadata", i, got, want.key)
			continue
		}
		modified := time.Date(2026, 12, 23, want.hour, 0, 0, 0, time.UTC)
		if got.Metadata.Size != want.size || !got.Metadata.LastModified.Equal(modified) {
			t.Errorf("%s = %+v, want size %d and time %v", want.key, got.Metadata, want.size, modified)
		}
	}
	if got := objects[2]; got.Key != "c-unknown" || got.Metadata != nil {
		t.Errorf("object 2 = %+v, want c-unknown without metadata", got)
	}
}
