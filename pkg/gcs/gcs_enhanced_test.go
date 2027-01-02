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

//go:build gcpstorage

package gcs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
)

// Test error variable
var errListError = errors.New("list error")

// TestGCS_PutWithContext tests the context-aware Put method
func TestGCS_PutWithContext(t *testing.T) {
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	err := g.PutWithContext(ctx, "key", bytes.NewReader([]byte("data")))
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestGCS_PutWithContext_Error(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {writeErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	err := g.PutWithContext(ctx, "test-key", bytes.NewReader([]byte("data")))
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestGCS_PutWithMetadata tests storing objects with metadata
func TestGCS_PutWithMetadata(t *testing.T) {
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	metadata := &common.Metadata{
		ContentType:     "application/json",
		ContentEncoding: "gzip",
		Custom: map[string]string{
			"author":  "test",
			"version": "1.0",
		},
	}

	err := g.PutWithMetadata(ctx, "key", bytes.NewReader([]byte("data")), metadata)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

// TestGCS_PutWithMetadata_EncryptionKeys uploads through the client of the
// service to a server that keeps the attributes it received. The two keys that
// name the encryption of an object are not among them, and are not in the
// metadata read back either: it has only the key the server adds.
func TestGCS_PutWithMetadata_EncryptionKeys(t *testing.T) {
	var attributes map[string]any
	uploads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			// The first part of an upload holds the attributes as JSON.
			_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			part, err := multipart.NewReader(r.Body, params["boundary"]).NextPart()
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if err = json.NewDecoder(part).Decode(&attributes); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
			uploads++
			_ = json.NewEncoder(w).Encode(attributes)
			return
		}
		custom := map[string]any{"added-by": "server"}
		if stored, ok := attributes["metadata"].(map[string]any); ok {
			maps.Copy(custom, stored)
		}
		answer := maps.Clone(attributes)
		answer["metadata"] = custom
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer server.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	client, err := storage.NewClient(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	g := &GCS{client: clientWrapper{client}, bucket: "test-bucket"}

	err = g.PutWithMetadata(t.Context(), "key", bytes.NewReader([]byte("data")), &common.Metadata{
		Custom: map[string]string{"encryption_algorithm": "none", "encryption_key_id": ""},
	})
	if err != nil {
		t.Fatalf("PutWithMetadata() error = %v", err)
	}
	if uploads != 1 || attributes["bucket"] != "test-bucket" || attributes["name"] != "key" {
		t.Fatalf("server received %d uploads with the attributes %v", uploads, attributes)
	}
	sent, _ := attributes["metadata"].(map[string]any)
	for _, name := range []string{"encryption_algorithm", "encryption_key_id"} {
		if value, found := sent[name]; found {
			t.Errorf("upload sent %s = %q, want no such key", name, value)
		}
	}
	metadata, err := g.GetMetadata(t.Context(), "key")
	if err != nil {
		t.Fatalf("GetMetadata() error = %v", err)
	}
	if want := map[string]string{"added-by": "server"}; !maps.Equal(metadata.Custom, want) {
		t.Errorf("custom metadata = %v, want %v", metadata.Custom, want)
	}
}

func TestGCS_PutWithMetadata_NilMetadata(t *testing.T) {
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	err := g.PutWithMetadata(ctx, "key", bytes.NewReader([]byte("data")), nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestGCS_PutWithMetadata_Error(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {writeErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	metadata := &common.Metadata{
		ContentType: "text/plain",
	}

	err := g.PutWithMetadata(ctx, "test-key", bytes.NewReader([]byte("data")), metadata)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestGCS_GetWithContext tests context-aware Get
func TestGCS_GetWithContext(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {data: []byte("data")},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	r, err := g.GetWithContext(ctx, "test-key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	defer r.Close()

	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("error reading data: %v", err)
	}

	if string(data) != "data" {
		t.Fatalf("expected %s, got %s", "data", string(data))
	}
}

func TestGCS_GetWithContext_Error(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {err: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	_, err := g.GetWithContext(ctx, "test-key")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestGCS_GetMetadata tests that GetMetadata never returns nil metadata.
func TestGCS_GetMetadata(t *testing.T) {
	// A missing key is ErrKeyNotFound (not_found_test.go); this covers a present one.
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{"key": {data: []byte("x")}}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	metadata, err := g.GetMetadata(ctx, "key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// GetMetadata must return a non-nil struct so callers never dereference nil.
	if metadata == nil {
		t.Fatal("expected non-nil metadata, got nil")
	}
}

// TestGCS_UpdateMetadata tests that metadata updates are applied via
// ObjectAttrsToUpdate with replace semantics.
func TestGCS_UpdateMetadata(t *testing.T) {
	obj := &fakeObj{data: []byte("data")}
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{"key": obj}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	metadata := &common.Metadata{
		ContentType:     "text/plain",
		ContentEncoding: "gzip",
		Custom: map[string]string{
			"updated": "true",
		},
	}

	err := g.UpdateMetadata(ctx, "key", metadata)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if obj.updated == nil {
		t.Fatal("expected Update to be called on the object")
	}
	if obj.updated.ContentType != "text/plain" {
		t.Fatalf("expected content type 'text/plain', got %v", obj.updated.ContentType)
	}
	if obj.updated.ContentEncoding != "gzip" {
		t.Fatalf("expected content encoding 'gzip', got %v", obj.updated.ContentEncoding)
	}
	if obj.updated.Metadata["updated"] != "true" {
		t.Fatalf("expected custom metadata to be applied, got %v", obj.updated.Metadata)
	}
}

func TestGCS_UpdateMetadata_NilMetadata(t *testing.T) {
	obj := &fakeObj{data: []byte("data")}
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{"key": obj}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	err := g.UpdateMetadata(ctx, "key", nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Replace semantics: nil metadata clears existing custom metadata via an
	// empty (non-nil) map.
	if obj.updated == nil {
		t.Fatal("expected Update to be called on the object")
	}
	if obj.updated.Metadata == nil || len(obj.updated.Metadata) != 0 {
		t.Fatalf("expected empty non-nil custom metadata map, got %v", obj.updated.Metadata)
	}
}

func TestGCS_UpdateMetadata_NotFound(t *testing.T) {
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	err := g.UpdateMetadata(ctx, "missing", &common.Metadata{ContentType: "text/plain"})
	if !errors.Is(err, common.ErrKeyNotFound) {
		t.Fatalf("expected ErrKeyNotFound, got %v", err)
	}
}

func TestGCS_UpdateMetadata_Error(t *testing.T) {
	obj := &fakeObj{data: []byte("data"), updateErr: true}
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{"key": obj}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	err := g.UpdateMetadata(ctx, "key", &common.Metadata{ContentType: "text/plain"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if errors.Is(err, common.ErrKeyNotFound) {
		t.Fatalf("non-not-found errors must not be mapped to ErrKeyNotFound, got %v", err)
	}
}

// TestGCS_DeleteWithContext tests context-aware Delete
func TestGCS_DeleteWithContext(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {data: []byte("data")},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	err := g.DeleteWithContext(ctx, "test-key")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestGCS_DeleteWithContext_Error(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {deleteErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	err := g.DeleteWithContext(ctx, "test-key")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestGCS_Exists tests object existence check
func TestGCS_Exists(t *testing.T) {
	// Test with an object that exists
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{
		"existing": {data: []byte("test data")},
	}}}
	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	exists, err := g.Exists(ctx, "existing")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !exists {
		t.Fatal("expected existing object to exist")
	}

	// Test with an object that doesn't exist
	exists, err = g.Exists(ctx, "nonexistent")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if exists {
		t.Fatal("expected nonexistent object to not exist")
	}
}

// TestGCS_ListWithContext tests context-aware list
func TestGCS_ListWithContext(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "file1.txt"},
			{Name: "file2.txt"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	keys, err := g.ListWithContext(ctx, "")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(keys))
	}
}

func TestGCS_ListWithContext_WithPrefix(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "prefix/file1.txt"},
			{Name: "prefix/file2.txt"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	keys, err := g.ListWithContext(ctx, "prefix/")
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(keys) != 2 {
		t.Fatalf("expected 2 keys, got %d", len(keys))
	}
}

func TestGCS_ListWithContext_Error(t *testing.T) {
	iter := &fakeIterator{
		err: errListError,
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	_, err := g.ListWithContext(ctx, "")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

// TestGCS_ListWithOptions tests paginated list with options
func TestGCS_ListWithOptions(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "file1.txt"},
			{Name: "file2.txt"},
			{Name: "file3.txt"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	opts := &common.ListOptions{
		Prefix:     "test/",
		Delimiter:  "/",
		MaxResults: 2,
	}

	result, err := g.ListWithOptions(ctx, opts)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(result.Objects) != 2 {
		t.Fatalf("expected 2 objects (limited by MaxResults), got %d", len(result.Objects))
	}
	if !result.Truncated {
		t.Fatal("expected truncated to be true")
	}
	if result.NextToken != "file2.txt" {
		t.Fatalf("expected file2.txt as NextToken, got %s", result.NextToken)
	}
}

func TestGCS_ListWithOptions_NilOptions(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	result, err := g.ListWithOptions(ctx, nil)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if result == nil {
		t.Fatal("expected result, got nil")
	}
}

func TestGCS_ListWithOptions_WithDelimiter(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "file1.txt"},
			{Prefix: "dir/"}, // Common prefix
			{Name: "file2.txt"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	opts := &common.ListOptions{
		Delimiter: "/",
	}

	result, err := g.ListWithOptions(ctx, opts)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	if len(result.Objects) != 2 {
		t.Fatalf("expected 2 objects, got %d", len(result.Objects))
	}
	if len(result.CommonPrefixes) != 1 {
		t.Fatalf("expected 1 common prefix, got %d", len(result.CommonPrefixes))
	}
}

func TestGCS_ListWithOptions_ContinueFrom(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "file1.txt"},
			{Name: "file2.txt"},
			{Name: "file3.txt"},
			{Name: "file4.txt"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	opts := &common.ListOptions{
		ContinueFrom: "file2.txt",
		MaxResults:   1,
	}

	result, err := g.ListWithOptions(ctx, opts)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Should skip to file2.txt, then return file3.txt (1 result)
	if len(result.Objects) != 1 {
		t.Fatalf("expected 1 object, got %d", len(result.Objects))
	}
	if result.Objects[0].Key != "file3.txt" {
		t.Fatalf("expected file3.txt, got %s", result.Objects[0].Key)
	}
}

func TestGCS_ListWithOptions_IteratorDone(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "file1.txt"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	opts := &common.ListOptions{
		ContinueFrom: "file1.txt",
	}

	result, err := g.ListWithOptions(ctx, opts)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Iterator exhausted during skip, should return empty result
	if len(result.Objects) != 0 {
		t.Fatalf("expected 0 objects, got %d", len(result.Objects))
	}
}

func TestGCS_ListWithOptions_Error(t *testing.T) {
	iter := &fakeIterator{
		err: errListError,
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	_, err := g.ListWithOptions(ctx, &common.ListOptions{})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestGCS_ListWithOptions_ErrorDuringSkip(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "file1.txt"},
		},
		// Will return error after first object
		err: nil,
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}
	ctx := context.Background()

	opts := &common.ListOptions{
		ContinueFrom: "file999.txt", // Non-existent, will exhaust iterator
	}

	result, err := g.ListWithOptions(ctx, opts)
	if err != nil {
		t.Fatalf("expected no error (iterator.Done is not an error), got %v", err)
	}

	if len(result.Objects) != 0 {
		t.Fatalf("expected 0 objects, got %d", len(result.Objects))
	}
}

func TestGCS_Contains(t *testing.T) {
	slice := []string{"a", "b", "c"}

	if !contains(slice, "b") {
		t.Fatal("expected contains to return true for 'b'")
	}

	if contains(slice, "d") {
		t.Fatal("expected contains to return false for 'd'")
	}

	if contains([]string{}, "a") {
		t.Fatal("expected contains to return false for empty slice")
	}
}
