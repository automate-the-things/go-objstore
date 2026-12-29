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
	"fmt"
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

// errExistsQuestion is the answer of a backend that cannot say whether an
// object exists. Its message holds a path, which no client may see.
var errExistsQuestion = fmt.Errorf("stat /srv/objects/obj.bin: %w", common.ErrUnavailable)

// existsFails is a storage whose Exists fails.
type existsFails struct {
	common.Storage
}

func (existsFails) Exists(context.Context, string) (bool, error) {
	return false, errExistsQuestion
}

// keyNotFound is a storage that answers every metadata read with
// common.ErrKeyNotFound, also for an object whose data it holds.
type keyNotFound struct {
	common.Storage
}

func (keyNotFound) GetMetadata(_ context.Context, key string) (*common.Metadata, error) {
	return nil, fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
}

// storageWithoutMetadata returns a local storage that holds the data of
// obj.bin and not its metadata file, as an interrupted write leaves it.
func storageWithoutMetadata(t *testing.T) common.Storage {
	t.Helper()
	dir := t.TempDir()
	storage := local.New()
	if err := storage.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatalf("configure storage: %v", err)
	}
	if err := storage.Put("obj.bin", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "obj.bin"+common.MetadataSuffix)); err != nil {
		t.Fatalf("remove the metadata file: %v", err)
	}
	return storage
}

// TestMissingMetadataIsNotAbsent checks that an object whose metadata file is
// missing is never answered as absent.
func TestMissingMetadataIsNotAbsent(t *testing.T) {
	storage := storageWithoutMetadata(t)

	tests := []struct {
		name    string
		storage common.Storage
		method  string
		path    string
		want    int
	}{
		{"GET data without metadata", storage, http.MethodGet, "/objects/obj.bin", http.StatusInternalServerError},
		{"HEAD data without metadata", storage, http.MethodHead, "/objects/obj.bin", http.StatusOK},
		{"metadata of data without metadata", storage, http.MethodGet, "/metadata/obj.bin", http.StatusInternalServerError},
		{"GET absent", storage, http.MethodGet, "/objects/absent", http.StatusNotFound},
		{"HEAD absent", storage, http.MethodHead, "/objects/absent", http.StatusNotFound},
		{"metadata of absent", storage, http.MethodGet, "/metadata/absent", http.StatusNotFound},
		{"GET data, key not found", keyNotFound{storage}, http.MethodGet, "/objects/obj.bin", http.StatusInternalServerError},
		{"HEAD data, key not found", keyNotFound{storage}, http.MethodHead, "/objects/obj.bin", http.StatusOK},
		{"metadata of data, key not found", keyNotFound{storage}, http.MethodGet, "/metadata/obj.bin", http.StatusInternalServerError},
		{"GET absent, key not found", keyNotFound{storage}, http.MethodGet, "/objects/absent", http.StatusNotFound},
		{"metadata of absent, key not found", keyNotFound{storage}, http.MethodGet, "/metadata/absent", http.StatusNotFound},
		{"GET with a failed question", existsFails{storage}, http.MethodGet, "/objects/obj.bin", http.StatusServiceUnavailable},
		{"HEAD with a failed question", existsFails{storage}, http.MethodHead, "/objects/obj.bin", http.StatusServiceUnavailable},
		{"metadata with a failed question", existsFails{storage}, http.MethodGet, "/metadata/obj.bin", http.StatusServiceUnavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHandler(t, tt.storage)
			gin.SetMode(gin.TestMode)
			handler := gin.New()
			handler.GET("/objects/*key", h.GetObject)
			handler.HEAD("/objects/*key", h.HeadObject)
			handler.GET("/metadata/*key", h.GetObjectMetadata)

			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, http.NoBody))

			if rec.Code != tt.want {
				t.Errorf("%s %s = %d, want %d (body %q)", tt.method, tt.path, rec.Code, tt.want, rec.Body.String())
			}
			if body := rec.Body.String(); strings.Contains(body, "obj.bin") || strings.Contains(body, "/srv") {
				t.Errorf("the answer names a path: %q", body)
			}
		})
	}
}
