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

package client

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	quicserver "github.com/jeremyhahn/go-objstore/pkg/server/quic"
	"github.com/jeremyhahn/go-objstore/pkg/server/rest"
)

// listFunc is the List method of a client.
type listFunc func(context.Context, *common.ListOptions) (*common.ListResult, error)

// listClients maps each client under test to a function that starts the real
// handler of its server and returns the List method of a client for it.
var listClients = map[string]func(t *testing.T) listFunc{
	"rest": func(t *testing.T) listFunc {
		t.Helper()
		handler, err := rest.NewHandler("")
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		router.GET("/api/v1/objects", handler.ListObjects)
		srv := httptest.NewServer(router)
		t.Cleanup(srv.Close)
		client, err := NewRESTClient(&Config{ServerURL: srv.URL})
		if err != nil {
			t.Fatal(err)
		}
		return client.List
	},
	"quic": func(t *testing.T) listFunc {
		t.Helper()
		handler, err := quicserver.NewHandler("", 1<<20, time.Minute, time.Minute,
			adapters.NewNoOpLogger(), adapters.NewNoOpAuthenticator(), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		srv := newHTTP3TestServer(t, handler)
		t.Cleanup(srv.Close)
		return newQUICTestClient(t, srv.URL).List
	},
}

// useMemoryStorage makes a new memory store the default backend of the
// servers for the duration of the test.
func useMemoryStorage(t *testing.T) common.Storage {
	t.Helper()
	storage := memory.New()
	objstore.Reset()
	t.Cleanup(objstore.Reset)
	if err := objstore.Initialize(&objstore.FacadeConfig{
		Backends:       map[string]common.Storage{"default": storage},
		DefaultBackend: "default",
	}); err != nil {
		t.Fatal(err)
	}
	return storage
}

// TestList_EveryPageFromServer reads a listing of four pages from the real
// handler of each server; every object comes back once and in order.
func TestList_EveryPageFromServer(t *testing.T) {
	storage := useMemoryStorage(t)
	var want []string
	for i := range 10 {
		key := fmt.Sprintf("logs/%02d.txt", i)
		want = append(want, key)
		if err := storage.Put(key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := storage.Put("other.txt", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}

	const pageSize, wantPages = 3, 4
	for name, start := range listClients {
		t.Run(name, func(t *testing.T) {
			list := start(t)
			var got []string
			token := ""
			for page := 1; page <= wantPages; page++ {
				result, err := list(context.Background(), &common.ListOptions{
					Prefix: "logs/", MaxResults: pageSize, ContinueFrom: token,
				})
				if err != nil {
					t.Fatalf("page %d: %v", page, err)
				}
				if len(result.Objects) > pageSize {
					t.Fatalf("page %d has %d objects, want at most %d", page, len(result.Objects), pageSize)
				}
				for _, obj := range result.Objects {
					got = append(got, obj.Key)
				}
				last := page == wantPages
				if result.Truncated == last || (result.NextToken == "") != last {
					t.Fatalf("page %d: truncated %v, next token %q", page, result.Truncated, result.NextToken)
				}
				token = result.NextToken
			}
			if !slices.Equal(got, want) {
				t.Errorf("listed %v, want %v", got, want)
			}
		})
	}
}

// TestList_FieldsFromServer checks that a client keeps the metadata of the
// objects and the common prefixes that its server writes.
func TestList_FieldsFromServer(t *testing.T) {
	storage := useMemoryStorage(t)
	if err := storage.PutWithMetadata(context.Background(), "a.txt", strings.NewReader("hello"), &common.Metadata{
		ContentType: "text/plain",
		Custom:      map[string]string{"size": "large"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := storage.Put("sub/b.txt", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	stored, err := storage.GetMetadata(context.Background(), "a.txt")
	if err != nil {
		t.Fatal(err)
	}

	for name, start := range listClients {
		t.Run(name, func(t *testing.T) {
			result, err := start(t)(context.Background(), &common.ListOptions{Delimiter: "/"})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(result.CommonPrefixes, []string{"sub/"}) {
				t.Errorf("common prefixes %v, want [sub/]", result.CommonPrefixes)
			}
			if len(result.Objects) != 1 || result.Objects[0].Key != "a.txt" || result.Objects[0].Metadata == nil {
				t.Fatalf("objects %+v, want a.txt with metadata", result.Objects)
			}
			got := result.Objects[0].Metadata
			if got.Size != stored.Size || got.ETag != stored.ETag {
				t.Errorf("size %d, etag %q, want %d, %q", got.Size, got.ETag, stored.Size, stored.ETag)
			}
			if got.Custom["size"] != "large" {
				t.Errorf("custom metadata %v, want size=large", got.Custom)
			}
			// The REST server writes the time in whole seconds.
			if got.LastModified.Unix() != stored.LastModified.Unix() {
				t.Errorf("last modified %v, want %v", got.LastModified, stored.LastModified)
			}
			// The REST server does not write the content type.
			if name == "quic" && got.ContentType != "text/plain" {
				t.Errorf("content type %q, want text/plain", got.ContentType)
			}
		})
	}
}
