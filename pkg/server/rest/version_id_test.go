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

package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// A version_id in the body of a metadata update does not reach the object.
func TestUpdateObjectMetadataDropsVersionID(t *testing.T) {
	for name, storage := range map[string]common.Storage{"local": local.New(), "memory": memory.New()} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if err := storage.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
				t.Fatalf("Configure: %v", err)
			}
			if err := storage.PutWithContext(ctx, "test.txt", strings.NewReader("content")); err != nil {
				t.Fatalf("PutWithContext: %v", err)
			}
			router := gin.New()
			router.PUT("/metadata/:key", newTestHandler(t, storage).UpdateObjectMetadata)

			body := `{"content_type":"text/plain","version_id":"given-by-the-caller"}`
			req := httptest.NewRequest(http.MethodPut, "/metadata/test.txt", strings.NewReader(body))
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body)
			}

			md, err := storage.GetMetadata(ctx, "test.txt")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if md.VersionID != "" || md.ContentType != "text/plain" {
				t.Errorf("metadata = %+v, want the type text/plain and no version ID", md)
			}
		})
	}
}
