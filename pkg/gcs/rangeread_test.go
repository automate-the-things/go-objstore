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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
