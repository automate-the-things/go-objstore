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
