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
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/pkg/common"

	"google.golang.org/api/googleapi"
)

// recordingObject records the state of the context of its writer at Close.
type recordingObject struct {
	gcsObject
	rec *writeRecord
}

type writeRecord struct {
	ctx        context.Context
	written    int
	closed     bool
	errAtClose error
}

type recordingWriter struct {
	io.WriteCloser
	rec *writeRecord
}

func (o recordingObject) NewWriter(ctx context.Context) io.WriteCloser {
	o.rec.ctx = ctx
	return recordingWriter{o.gcsObject.NewWriter(ctx), o.rec}
}

func (w recordingWriter) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	w.rec.written += n
	return n, err
}

func (w recordingWriter) Close() error {
	w.rec.closed = true
	w.rec.errAtClose = w.rec.ctx.Err()
	return w.WriteCloser.Close()
}

type recordingBucket struct {
	gcsBucket
	rec *writeRecord
}

func (b recordingBucket) Object(name string) gcsObject {
	return recordingObject{b.gcsBucket.Object(name), b.rec}
}

type recordingClient struct {
	inner gcsClient
	rec   *writeRecord
}

func (c recordingClient) Bucket(name string) gcsBucket {
	return recordingBucket{c.inner.Bucket(name), c.rec}
}

// uploads are the methods that store an object.
var uploads = map[string]func(g *GCS, key string, data io.Reader) error{
	"Put": func(g *GCS, key string, data io.Reader) error { return g.Put(key, data) },
	"PutWithContext": func(g *GCS, key string, data io.Reader) error {
		return g.PutWithContext(context.Background(), key, data)
	},
	"PutWithMetadata": func(g *GCS, key string, data io.Reader) error {
		return g.PutWithMetadata(context.Background(), key, data, nil)
	},
}

func TestGCS_Upload_ReaderFailsHalfWay(t *testing.T) {
	errSource := errors.New("source failed")
	for name, put := range uploads {
		t.Run(name, func(t *testing.T) {
			st := newSvcStore("bucket-one")
			rec := &writeRecord{}
			g := &GCS{client: recordingClient{st.client(), rec}, bucket: "bucket-one"}
			if err := put(g, "k", strings.NewReader("old content")); err != nil {
				t.Fatal(err)
			}
			*rec = writeRecord{}

			err := put(g, "k", io.MultiReader(strings.NewReader("new"), iotest.ErrReader(errSource)))
			if !errors.Is(err, errSource) {
				t.Errorf("err = %v, want the error of the reader", err)
			}
			if rec.written != len("new") {
				t.Errorf("%d bytes written before the failure, want %d", rec.written, len("new"))
			}
			if !rec.closed {
				t.Fatal("the writer was not closed")
			}
			if !errors.Is(rec.errAtClose, context.Canceled) {
				t.Errorf("context at Close = %v, want it canceled", rec.errAtClose)
			}
			if got := string(st.buckets["bucket-one"].objects["k"].data); got != "old content" {
				t.Errorf("object = %q, the failed upload replaced it", got)
			}
		})
	}
}

func TestGCS_Upload_ClosesBeforeCancel(t *testing.T) {
	for name, put := range uploads {
		t.Run(name, func(t *testing.T) {
			st := newSvcStore("bucket-one")
			rec := &writeRecord{}
			g := &GCS{client: recordingClient{st.client(), rec}, bucket: "bucket-one"}
			if err := put(g, "k", strings.NewReader("content")); err != nil {
				t.Fatal(err)
			}
			if !rec.closed || rec.errAtClose != nil {
				t.Errorf("closed = %v, context at Close = %v", rec.closed, rec.errAtClose)
			}
			if rec.ctx.Err() == nil {
				t.Error("the context of the writer was not released")
			}
			if got := string(st.buckets["bucket-one"].objects["k"].data); got != "content" {
				t.Errorf("object = %q", got)
			}
		})
	}
}

func TestGCS_GetMetadata_FailedRequest(t *testing.T) {
	for name, cause := range map[string]error{
		"forbidden": &googleapi.Error{Code: http.StatusForbidden, Message: "denied"},
		"network":   &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
	} {
		t.Run(name, func(t *testing.T) {
			st := newSvcStore("bucket-one")
			g := &GCS{client: st.client(), bucket: "bucket-one"}
			if err := g.Put("k", strings.NewReader("content")); err != nil {
				t.Fatal(err)
			}
			st.setErr("ObjectAttrs", cause)

			meta, err := g.GetMetadata(context.Background(), "k")
			if !errors.Is(err, cause) {
				t.Errorf("err = %v, want it to wrap %v", err, cause)
			}
			if errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("err = %v, a failed request is not a missing key", err)
			}
			if meta != nil {
				t.Errorf("metadata = %+v, want nil", meta)
			}
		})
	}
}

// TestGCS_WithoutConfigure calls every method that needs the client on a
// backend that has none.
func TestGCS_WithoutConfigure(t *testing.T) {
	ctx := context.Background()
	id, err := multipart.NewUploadID()
	if err != nil {
		t.Fatal(err)
	}
	policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete"}
	data := func() io.Reader { return strings.NewReader("content") }

	for name, call := range map[string]func(g *GCS) error{
		"Put":             func(g *GCS) error { return g.Put("k", data()) },
		"PutWithContext":  func(g *GCS) error { return g.PutWithContext(ctx, "k", data()) },
		"PutWithMetadata": func(g *GCS) error { return g.PutWithMetadata(ctx, "k", data(), &common.Metadata{}) },
		"Get":             func(g *GCS) error { _, err := g.Get("k"); return err },
		"GetWithContext":  func(g *GCS) error { _, err := g.GetWithContext(ctx, "k"); return err },
		"GetMetadata":     func(g *GCS) error { _, err := g.GetMetadata(ctx, "k"); return err },
		"UpdateMetadata":  func(g *GCS) error { return g.UpdateMetadata(ctx, "k", nil) },
		"Delete":          func(g *GCS) error { return g.Delete("k") },
		"DeleteWithContext": func(g *GCS) error {
			return g.DeleteWithContext(ctx, "k")
		},
		"Exists":          func(g *GCS) error { _, err := g.Exists(ctx, "k"); return err },
		"List":            func(g *GCS) error { _, err := g.List(""); return err },
		"ListWithContext": func(g *GCS) error { _, err := g.ListWithContext(ctx, ""); return err },
		"ListWithOptions": func(g *GCS) error { _, err := g.ListWithOptions(ctx, nil); return err },
		"Archive":         func(g *GCS) error { return g.Archive("k", New()) },
		"AddPolicy":       func(g *GCS) error { return g.AddPolicy(policy) },
		"RemovePolicy":    func(g *GCS) error { return g.RemovePolicy("rule-0") },
		"GetPolicies":     func(g *GCS) error { _, err := g.GetPolicies(); return err },
		"CreateBucket":    func(g *GCS) error { return g.CreateBucket(ctx, "bucket-one") },
		"DeleteBucket":    func(g *GCS) error { return g.DeleteBucket(ctx, "bucket-one") },
		"ListBuckets":     func(g *GCS) error { _, err := g.ListBuckets(ctx); return err },
		"Bucket":          func(g *GCS) error { _, err := g.Bucket(ctx, "bucket-one"); return err },
		"InitiateMultipartUpload": func(g *GCS) error {
			_, err := g.InitiateMultipartUpload(ctx, "k", nil)
			return err
		},
		"UploadPart": func(g *GCS) error {
			_, err := g.UploadPart(ctx, "k", id, 1, data(), int64(len("content")))
			return err
		},
		"CompleteMultipartUpload": func(g *GCS) error {
			return g.CompleteMultipartUpload(ctx, "k", id, []common.CompletedPart{{PartNumber: 1, ETag: "e"}})
		},
		"AbortMultipartUpload": func(g *GCS) error { return g.AbortMultipartUpload(ctx, "k", id) },
		"ListMultipartUploads": func(g *GCS) error { _, err := g.ListMultipartUploads(ctx, ""); return err },
	} {
		t.Run(name, func(t *testing.T) {
			// With the names set, the client is the only thing missing.
			for state, g := range map[string]*GCS{
				"zero value":     {},
				"without client": {bucket: "bucket-one", project: "proj"},
			} {
				if err := call(g); !errors.Is(err, common.ErrNotConfigured) {
					t.Errorf("%s: err = %v, want ErrNotConfigured", state, err)
				}
			}
		})
	}
}
