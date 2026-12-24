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

package quic

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestHandlePut_UnknownLengthLimit: a PUT without a Content-Length passes the
// length check up front. A body past the limit is refused while it is read and
// stores nothing; a body of exactly the limit is stored whole.
func TestHandlePut_UnknownLengthLimit(t *testing.T) {
	const maxBody = 64
	for _, authz := range []struct {
		name    string
		actions []string
	}{
		{"plain put", []string{adapters.ActionWrite, adapters.ActionOverwrite}},
		{"create", []string{adapters.ActionWrite}},
	} {
		for _, tt := range []struct {
			name string
			size int
			code int
		}{
			{"at the limit", maxBody, http.StatusCreated},
			{"one byte over", maxBody + 1, http.StatusRequestEntityTooLarge},
			{"far over", 10 * maxBody, http.StatusRequestEntityTooLarge},
		} {
			t.Run(authz.name+"/"+tt.name, func(t *testing.T) {
				store := servertest.NewLocal(t, t.TempDir())
				servertest.InitFacade(t, map[string]common.Storage{"main": store})
				handler, err := NewHandler("", maxBody, 30*time.Second, 30*time.Second, adapters.NewNoOpLogger(),
					readerAuthenticator{}, servertest.Authorizer(authz.actions...), nil)
				if err != nil {
					t.Fatalf("NewHandler: %v", err)
				}
				body := strings.Repeat("A", tt.size)
				req := httptest.NewRequest(http.MethodPut, "/objects/key", strings.NewReader(body))
				req.Header.Set("Content-Type", servertest.ContentType)
				req.ContentLength = -1
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				if w.Code != tt.code {
					t.Errorf("PUT of %d bytes = %d, want %d", tt.size, w.Code, tt.code)
				}
				if tt.code == http.StatusCreated {
					conditionaltest.RequireObject(t, store, "key", body, servertest.ContentType)
				} else {
					conditionaltest.RequireAbsent(t, store, "key")
				}
			})
		}
	}
}

// sourceErrStorage records the error that ended the source of the last put.
type sourceErrStorage struct {
	common.Storage
	sourceErr error
}

func (s *sourceErrStorage) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	return s.Storage.PutWithMetadata(ctx, key, &sourceErrReader{Reader: data, err: &s.sourceErr}, metadata)
}

type sourceErrReader struct {
	io.Reader
	err *error
}

func (r *sourceErrReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil {
		*r.err = err
	}
	return n, err
}

// TestHandlePut_UnknownLengthOverLimitKeepsObject: a backend stores what it
// read when the source ends with io.EOF, so a body past the limit must end with
// an error. The object that was there keeps its bytes.
func TestHandlePut_UnknownLengthOverLimitKeepsObject(t *testing.T) {
	const (
		maxBody = 64
		before  = "the old bytes"
	)
	store := &sourceErrStorage{Storage: servertest.NewLocal(t, t.TempDir())}
	if err := store.Storage.PutWithMetadata(context.Background(), "key", strings.NewReader(before),
		&common.Metadata{ContentType: servertest.ContentType}); err != nil {
		t.Fatalf("store the first object: %v", err)
	}
	servertest.InitFacade(t, map[string]common.Storage{"main": store})
	handler, err := NewHandler("", maxBody, 30*time.Second, 30*time.Second, adapters.NewNoOpLogger(),
		readerAuthenticator{}, servertest.Authorizer(adapters.ActionWrite, adapters.ActionOverwrite), nil)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	req := httptest.NewRequest(http.MethodPut, "/objects/key", strings.NewReader(strings.Repeat("A", 10*maxBody)))
	req.Header.Set("Content-Type", servertest.ContentType)
	req.ContentLength = -1
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("PUT over the limit = %d, want %d", w.Code, http.StatusRequestEntityTooLarge)
	}
	var tooLarge *http.MaxBytesError
	if !errors.As(store.sourceErr, &tooLarge) {
		t.Errorf("the source ended with %v, want an http.MaxBytesError", store.sourceErr)
	}
	conditionaltest.RequireObject(t, store, "key", before, servertest.ContentType)
}
