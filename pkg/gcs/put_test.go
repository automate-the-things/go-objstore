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
	"errors"
	"io"
	"maps"
	"strings"
	"testing"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var errSource = errors.New("the source failed")

// failingSource yields some bytes and then an error, as a body does whose
// checksum does not match.
func failingSource() io.Reader {
	return io.MultiReader(strings.NewReader("half"), errorReader{})
}

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errSource }

// A write whose data fails must leave the object that is there.
func TestGCS_PutFailedSourceKeepsObject(t *testing.T) {
	st := newSvcStore("b")
	g := &GCS{client: st.client(), bucket: "b"}
	if err := g.Put("key", strings.NewReader("old")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	for name, put := range map[string]func() error{
		"Put": func() error { return g.Put("key", failingSource()) },
		"PutWithContext": func() error {
			return g.PutWithContext(t.Context(), "key", failingSource())
		},
		"PutWithMetadata": func() error {
			return g.PutWithMetadata(t.Context(), "key", failingSource(), &common.Metadata{ContentType: "text/plain"})
		},
	} {
		if err := put(); !errors.Is(err, errSource) {
			t.Errorf("%s = %v, want the error of the source", name, err)
		}
		if o, ok := st.object("b", "key"); !ok || string(o.data) != "old" {
			t.Fatalf("%s replaced the object", name)
		}
	}
}

func TestGCS_PutWithMetadataStoresMetadata(t *testing.T) {
	g := &GCS{client: newSvcStore("b").client(), bucket: "b"}
	want := &common.Metadata{
		ContentType: "text/plain", ContentEncoding: "gzip", Custom: map[string]string{"color": "blue"},
	}
	if err := g.PutWithMetadata(t.Context(), "key", strings.NewReader("data"), want); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	got, err := g.GetMetadata(t.Context(), "key")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if got.ContentType != want.ContentType || got.ContentEncoding != want.ContentEncoding ||
		!maps.Equal(got.Custom, want.Custom) {
		t.Errorf("metadata = %+v, want %+v", got, want)
	}
	if got.Size != 4 || got.ETag == "" || got.LastModified.IsZero() {
		t.Errorf("metadata = %+v, want a size, an entity tag and a time", got)
	}
}

// The attributes reach the writer of the SDK.
func TestGCS_WriterAttributes(t *testing.T) {
	client, err := storage.NewClient(t.Context(), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = client.Close() }()
	w, ok := gcsNewWriterFn(client.Bucket("b").Object("key"), t.Context(), &storage.ObjectAttrs{
		ContentType: "text/plain", ContentEncoding: "gzip", Metadata: map[string]string{"color": "blue"},
	}).(*storage.Writer)
	if !ok {
		t.Fatal("the writer is not that of the SDK")
	}
	if w.ContentType != "text/plain" || w.ContentEncoding != "gzip" || w.Metadata["color"] != "blue" {
		t.Errorf("writer attributes = %+v", w.ObjectAttrs)
	}
}

func TestGCS_DeleteErrors(t *testing.T) {
	st := newSvcStore("b")
	g := &GCS{client: st.client(), bucket: "b"}
	deletes := map[string]func() error{
		"Delete":            func() error { return g.Delete("missing") },
		"DeleteWithContext": func() error { return g.DeleteWithContext(t.Context(), "missing") },
	}
	for _, del := range deletes {
		assertGCSKeyNotFound(t, del())
	}
	st.setErr("Delete", errSource)
	for name, del := range deletes {
		if err := del(); !errors.Is(err, errSource) || errors.Is(err, common.ErrKeyNotFound) {
			t.Errorf("%s = %v, want the error of the service", name, err)
		}
	}
}
