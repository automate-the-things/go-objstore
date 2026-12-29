// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRESTClientGetMetadataMissing answers like a server that stores the
// object but has no metadata for it: HEAD says that the object exists, and
// GET /metadata reports the failure.
func TestRESTClientGetMetadataMissing(t *testing.T) {
	ctx := context.Background()
	c := restServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		writeJSON(w, map[string]any{"error": "Internal Server Error", "code": 500})
	})

	exists, err := c.Exists(ctx, "k")
	require.NoError(t, err)
	assert.True(t, exists)

	md, err := c.GetMetadata(ctx, "k")
	require.Error(t, err)
	assert.Nil(t, md)
	assert.NotErrorIs(t, err, ErrObjectNotFound)
}

// TestRESTClientGetMetadataFields checks the request and that every field of
// the answer reaches the caller.
func TestRESTClientGetMetadataFields(t *testing.T) {
	c := restServer(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/metadata/dir%2Fa%20b.txt", r.URL.EscapedPath())
		writeJSON(w, map[string]any{
			"key":          "dir/a b.txt",
			"size":         42,
			"modified":     "2025-11-05T10:00:00Z",
			"etag":         "e1",
			"content_type": "text/plain",
			"metadata":     map[string]string{"author": "alice"},
		})
	})

	md, err := c.GetMetadata(context.Background(), "dir/a b.txt")
	require.NoError(t, err)
	assert.Equal(t, &Metadata{
		ContentType:  "text/plain",
		Size:         42,
		LastModified: time.Date(2025, 11, 5, 10, 0, 0, 0, time.UTC),
		ETag:         "e1",
		Custom:       map[string]string{"author": "alice"},
	}, md)
}

// TestRESTClientGetMetadataBadAnswer checks that a 200 answer that describes
// no object is an error.
func TestRESTClientGetMetadataBadAnswer(t *testing.T) {
	for name, body := range map[string]string{
		"empty":        "",
		"not json":     "not json",
		"null":         "null",
		"no key":       "{}",
		"empty key":    `{"key":"","size":1}`,
		"no size":      `{"key":"k"}`,
		"null size":    `{"key":"k","size":null}`,
		"size text":    `{"key":"k","size":"1"}`,
		"bad modified": `{"key":"k","size":1,"modified":"yesterday"}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := restServer(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			})
			md, err := c.GetMetadata(context.Background(), "k")
			require.Error(t, err)
			assert.Nil(t, md)
		})
	}
}

// TestRESTClientGetMetadataEmptyObject reads the metadata of an object of size zero.
func TestRESTClientGetMetadataEmptyObject(t *testing.T) {
	md, err := restServer(t, answer(`{"key":"k","size":0}`)).GetMetadata(t.Context(), "k")
	require.NoError(t, err)
	assert.Equal(t, &Metadata{}, md)
}
