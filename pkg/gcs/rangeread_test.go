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
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestRangeRead(t *testing.T) {
	storagetest.RunRangeRead(t, func(t *testing.T) common.Storage {
		return &GCS{client: newSvcStore("bucket-one").client(), bucket: "bucket-one"}
	})
}

func TestGetRange_NotConfigured(t *testing.T) {
	manager, err := NewManager(map[string]string{"project": "proj", "skip_client": "true"})
	if err != nil {
		t.Fatal(err)
	}
	// skip_client leaves the manager without the client it has in use.
	manager.client = newSvcStore("bucket-one").client()
	tests := []struct {
		name  string
		store common.Storage
		want  error
	}{
		{"New", New(), common.ErrNotConfigured},
		{"NewManager", manager, common.ErrBucketNotSet},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := common.ReadRange(context.Background(), tt.store, "k", common.ByteRange{}); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestGetRange_PinsGeneration checks the requests the SDK client sends: the
// bytes are asked for under both conditions, and compressed as they are
// stored.
func TestGetRange_PinsGeneration(t *testing.T) {
	var reads []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/b/bucket-one/o/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"bucket":"bucket-one","name":"k","size":"10","etag":"tag-1",`+
				`"generation":"1234","metageneration":"7","contentEncoding":"gzip"}`)
			return
		}
		reads = append(reads, req.Header.Clone())
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("X-Goog-Generation", "1234")
		w.Header().Set("X-Goog-Metageneration", "7")
		w.Header().Set("Content-Range", "bytes 2-5/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "2345")
	}))
	defer srv.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)
	client, err := storage.NewClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	g := &GCS{client: clientWrapper{client}, bucket: "bucket-one"}
	res, err := g.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "2345" {
		t.Errorf("body = %q, want the stored bytes %q", got, "2345")
	}
	if res.Offset != 2 || res.Length != 4 || res.Size != 10 || res.ETag != "tag-1" {
		t.Errorf("result = offset %d length %d size %d ETag %q, want 2, 4, 10 and tag-1", res.Offset, res.Length, res.Size, res.ETag)
	}

	if len(reads) != 1 {
		t.Fatalf("%d reads of the object, want 1", len(reads))
	}
	for name, want := range map[string]string{
		"X-Goog-If-Generation-Match":     "1234",
		"X-Goog-If-Metageneration-Match": "7",
		"Accept-Encoding":                "gzip",
		"Range":                          "bytes=2-5",
	} {
		if got := reads[0].Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// changingClient runs change before each conditional read, which is between
// the read of the attributes and the read of the bytes.
// rangeAttrs are the attributes of the ten-byte object servedGCS serves.
var rangeAttrs = map[string]string{"size": "10", "etag": "tag-1", "generation": "1234", "metageneration": "7"}

// servedGCS returns a backend over the client of the SDK. A read of the
// attributes is answered with attrs, and a read of the bytes by handler.
func servedGCS(t *testing.T, attrs map[string]string, handler http.HandlerFunc) *GCS {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/b/bucket-one/o/") {
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(attrs); err != nil {
				t.Error(err)
			}
			return
		}
		handler(w, req)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)
	client, err := storage.NewClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return &GCS{client: clientWrapper{client}, bucket: "bucket-one"}
}

// rangeAnswer answers a read with status, body and the header fields given as
// name and value in turn. The fields replace the ones of the revision of
// rangeAttrs, and an empty value removes one.
func rangeAnswer(status int, body string, fields ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Goog-Generation", "1234")
		w.Header().Set("X-Goog-Metageneration", "7")
		for i := 0; i < len(fields); i += 2 {
			w.Header().Set(fields[i], fields[i+1])
			if fields[i+1] == "" {
				w.Header().Del(fields[i])
			}
		}
		w.WriteHeader(status)
		// A flush before the first byte makes an answer without a
		// Content-Length a chunked one.
		_ = http.NewResponseController(w).Flush()
		_, _ = io.WriteString(w, body)
	}
}

// TestGetRange_IncompleteAttributes checks that no byte is asked for when the
// attributes do not name the revision.
func TestGetRange_IncompleteAttributes(t *testing.T) {
	tests := []struct{ name, field, value string }{
		{"no generation", "generation", ""},
		{"negative generation", "generation", "-1"},
		{"no metageneration", "metageneration", ""},
		{"negative metageneration", "metageneration", "-1"},
		{"no ETag", "etag", ""},
		{"empty quoted ETag", "etag", `""`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := maps.Clone(rangeAttrs)
			attrs[tt.field] = tt.value
			if tt.value == "" {
				delete(attrs, tt.field)
			}
			reads := 0
			g := servedGCS(t, attrs, func(w http.ResponseWriter, req *http.Request) {
				reads++
				rangeAnswer(http.StatusPartialContent, "2345", "Content-Range", "bytes 2-5/10")(w, req)
			})
			res, err := g.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 4})
			if res != nil {
				_ = res.Body.Close()
				t.Error("a result came with incomplete attributes")
			}
			if !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
			if reads != 0 {
				t.Errorf("%d reads of the object, want none", reads)
			}
		})
	}
}

// TestGetRange_AnswerRefused checks that an answer which is not the range asked
// for, or is of another revision than the attributes, is refused.
func TestGetRange_AnswerRefused(t *testing.T) {
	const object, asked = "0123456789", "bytes 2-5/10"
	tail := common.ByteRange{Offset: 2, Length: 4}
	tests := []struct {
		name   string
		r      common.ByteRange
		answer http.HandlerFunc
	}{
		{"whole object, chunked", common.ByteRange{Length: 4}, rangeAnswer(http.StatusOK, object)},
		{"whole object", common.ByteRange{Length: 4}, rangeAnswer(http.StatusOK, object, "Content-Length", "10")},
		{"whole object with the range named", common.ByteRange{Length: 4}, rangeAnswer(http.StatusOK, object, "Content-Range", "bytes 0-3/10")},
		{"other first byte", tail, rangeAnswer(http.StatusPartialContent, "0123", "Content-Range", "bytes 0-3/10")},
		{"other size", tail, rangeAnswer(http.StatusPartialContent, "2345", "Content-Range", "bytes 2-5/11")},
		{"other length", tail, rangeAnswer(http.StatusPartialContent, "234", "Content-Range", "bytes 2-4/10", "Content-Length", "3")},
		{"other generation", tail, rangeAnswer(http.StatusPartialContent, "2345", "Content-Range", asked, "X-Goog-Generation", "1235")},
		{"no generation", tail, rangeAnswer(http.StatusPartialContent, "2345", "Content-Range", asked, "X-Goog-Generation", "")},
		{"other metageneration", tail, rangeAnswer(http.StatusPartialContent, "2345", "Content-Range", asked, "X-Goog-Metageneration", "8")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := servedGCS(t, rangeAttrs, tt.answer).GetRange(context.Background(), "k", tt.r)
			if res != nil {
				_ = res.Body.Close()
				t.Errorf("result %+v, want none", res)
			}
			if !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
		})
	}
}

// TestGetRange_NoMetagenerationInAnswer checks that an answer which names only
// the generation is taken: not every endpoint sends the metageneration.
func TestGetRange_NoMetagenerationInAnswer(t *testing.T) {
	g := servedGCS(t, rangeAttrs, rangeAnswer(http.StatusPartialContent, "2345",
		"Content-Range", "bytes 2-5/10", "X-Goog-Metageneration", ""))
	res, err := g.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 4})
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}

// TestGetRange_NoContentLength checks the body of a chunked answer.
func TestGetRange_NoContentLength(t *testing.T) {
	tests := []struct {
		name, sent, want string
		wantErr          error
	}{
		{"all bytes", "2345", "2345", nil},
		{"too many bytes", "23456789", "2345", common.ErrNotSupported},
		{"too few bytes", "23", "23", io.ErrUnexpectedEOF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := servedGCS(t, rangeAttrs, rangeAnswer(http.StatusPartialContent, tt.sent, "Content-Range", "bytes 2-5/10"))
			res, err := g.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 4})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			got, err := io.ReadAll(res.Body)
			if string(got) != tt.want || !errors.Is(err, tt.wantErr) {
				t.Errorf("body = %q, %v, want %q, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

// TestGetRange_ExactReadDoesNotWait reads the bytes of the range and closes the
// body while the endpoint holds the answer open.
func TestGetRange_ExactReadDoesNotWait(t *testing.T) {
	g := servedGCS(t, rangeAttrs, func(w http.ResponseWriter, req *http.Request) {
		rangeAnswer(http.StatusPartialContent, "2345", "Content-Range", "bytes 2-5/10")(w, req)
		_ = http.NewResponseController(w).Flush()
		<-req.Context().Done()
	})
	res, err := g.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 4})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	got := make([]byte, res.Length)
	go func() {
		_, err := io.ReadFull(res.Body, got)
		done <- errors.Join(err, res.Body.Close())
	}()
	select {
	case err := <-done:
		if err != nil || string(got) != "2345" {
			t.Errorf("body = %q, %v, want 2345", got, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the read of the range waits for the end of the answer")
	}
}

type changingClient struct {
	gcsClient
	change func()
}

func (c changingClient) Bucket(name string) gcsBucket {
	return changingBucket{c.gcsClient.Bucket(name), c.change}
}

type changingBucket struct {
	gcsBucket
	change func()
}

func (b changingBucket) Object(name string) gcsObject {
	return changingObject{b.gcsBucket.Object(name), b.change}
}

type changingObject struct {
	gcsObject
	change func()
}

func (o changingObject) NewRangeReader(ctx context.Context, generation, metageneration, offset, length int64) (io.ReadCloser, error) {
	o.change()
	return o.gcsObject.NewRangeReader(ctx, generation, metageneration, offset, length)
}

func TestGetRange_RetriesWhenObjectChanged(t *testing.T) {
	tests := []struct {
		name    string
		changes int // the number of reads before which the object is replaced
		reads   int
		wantErr error
	}{
		{"once", 1, 2, nil},
		{"three times", 3, 4, nil},
		{"every time", 100, 4, common.ErrUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := newSvcStore("bucket-one").client()
			plain := &GCS{client: client, bucket: "bucket-one"}
			put := func(n int) []byte {
				data := []byte(fmt.Sprintf("revision %d %s", n, strings.Repeat("x", n)))
				if err := plain.Put("k", bytes.NewReader(data)); err != nil {
					t.Fatal(err)
				}
				return data
			}
			want := put(0)
			reads := 0
			g := &GCS{bucket: "bucket-one", client: changingClient{client, func() {
				reads++
				if reads <= tt.changes {
					want = put(reads)
				}
			}}}

			res, err := g.GetRange(context.Background(), "k", common.ByteRange{})
			if reads != tt.reads {
				t.Errorf("%d reads, want %d", reads, tt.reads)
			}
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("err = %v, want %v", err, tt.wantErr)
				}
				if res != nil {
					t.Error("a result came with the error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			got, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) || res.Size != int64(len(want)) {
				t.Errorf("got %q with size %d, want the last revision %q", got, res.Size, want)
			}
			if wantTag := fmt.Sprintf("etag-%d", tt.changes+1); res.ETag != wantTag {
				t.Errorf("ETag = %q, want %q of the last revision", res.ETag, wantTag)
			}
		})
	}
}

func TestGetRange_ReadErrors(t *testing.T) {
	failed := errors.New("read failed")
	tests := []struct {
		name string
		err  error
		want error
	}{
		{"object deleted after its attributes were read", storage.ErrObjectNotExist, common.ErrKeyNotFound},
		{"other status", &googleapi.Error{Code: http.StatusForbidden}, nil},
		{"other error", failed, failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := newSvcStore("bucket-one")
			g := &GCS{client: st.client(), bucket: "bucket-one"}
			if err := g.Put("k", strings.NewReader("data")); err != nil {
				t.Fatal(err)
			}
			st.setErr("ReadRange", tt.err)
			_, err := g.GetRange(context.Background(), "k", common.ByteRange{})
			want := tt.want
			if want == nil {
				want = tt.err
			}
			if !errors.Is(err, want) {
				t.Errorf("err = %v, want %v", err, want)
			}
			if errors.Is(err, common.ErrUnavailable) {
				t.Errorf("err = %v is taken for a changed object", err)
			}
		})
	}
}
