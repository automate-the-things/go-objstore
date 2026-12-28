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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// TestMetadataWithoutObjectIsAbsent checks that a metadata file without an
// object, as an earlier version left it for a directory, is answered as absent.
func TestMetadataWithoutObjectIsAbsent(t *testing.T) {
	dir := t.TempDir()
	storage := local.New()
	if err := storage.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatalf("configure storage: %v", err)
	}
	if err := storage.Put("photos/a", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	for _, name := range []string{"photos", "gone"} {
		sidecar := filepath.Join(dir, name+common.MetadataSuffix)
		if err := os.WriteFile(sidecar, []byte(`{"content_type":"text/plain"}`), 0o600); err != nil {
			t.Fatalf("write the metadata file: %v", err)
		}
	}

	h := newTestHandler(t, storage)
	gin.SetMode(gin.TestMode)
	handler := gin.New()
	handler.GET("/metadata/*key", h.GetObjectMetadata)

	for path, want := range map[string]int{
		"/metadata/photos":   http.StatusNotFound,
		"/metadata/gone":     http.StatusNotFound,
		"/metadata/photos/a": http.StatusOK,
	} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))
			if rec.Code != want {
				t.Errorf("GET %s = %d, want %d (body %q)", path, rec.Code, want, rec.Body.String())
			}
		})
	}
}
