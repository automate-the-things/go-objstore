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

//go:build azureblob

package azure

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Azure/azure-storage-blob-go/azblob"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestRangeRead(t *testing.T) {
	storagetest.RunRangeRead(t, func(t *testing.T) common.Storage {
		a, _ := newSvcAzure(t)
		return a
	})
}

// newServedAzure returns a backend whose SDK client talks to handler.
func newServedAzure(t *testing.T, handler http.HandlerFunc) *Azure {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL + "/account/data")
	if err != nil {
		t.Fatal(err)
	}
	pipeline := azblob.NewPipeline(azblob.NewAnonymousCredential(), azblob.PipelineOptions{})
	return &Azure{container: containerWrapper{azblob.NewContainerURL(*u, pipeline)}}
}

// TestGetRange_SendsIfMatch checks the requests the SDK client sends: each
// download asks for the range on the condition of the ETag that was read just
// before it, also after the service answered that the blob changed.
func TestGetRange_SendsIfMatch(t *testing.T) {
	lookups := 0
	var reads []http.Header
	a := newServedAzure(t, func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodHead {
			lookups++
			w.Header().Set("ETag", fmt.Sprintf(`"tag-%d"`, lookups))
			w.Header().Set("Content-Length", "10")
			return
		}
		reads = append(reads, req.Header.Clone())
		if len(reads) == 1 {
			w.Header().Set("x-ms-error-code", "ConditionNotMet")
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		w.Header().Set("Content-Range", "bytes 2-5/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "2345")
	})

	res, err := a.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "2345" {
		t.Errorf("body = %q, want %q", got, "2345")
	}
	if res.Offset != 2 || res.Length != 4 || res.Size != 10 || res.ETag != `"tag-2"` {
		t.Errorf("result = offset %d length %d size %d ETag %s, want 2, 4, 10 and \"tag-2\"", res.Offset, res.Length, res.Size, res.ETag)
	}

	if len(reads) != 2 {
		t.Fatalf("%d reads of the blob, want 2", len(reads))
	}
	for i, header := range reads {
		if got, want := header.Get("If-Match"), fmt.Sprintf(`"tag-%d"`, i+1); got != want {
			t.Errorf("read %d: If-Match = %s, want %s", i+1, got, want)
		}
		if got := header.Get("x-ms-range"); got != "bytes=2-5" {
			t.Errorf("read %d: x-ms-range = %q, want %q", i+1, got, "bytes=2-5")
		}
	}
}

// TestGetRange_GzipEncodedBlob checks that a blob with the content encoding
// gzip is refused whatever the HTTP client does with the answer: its
// decompressed bytes are not the ones the range counts.
func TestGetRange_GzipEncodedBlob(t *testing.T) {
	tests := []struct {
		name       string
		properties string // the content encoding in the blob's properties
		answer     string // the content encoding the HTTP client sees in the answer
		wantReads  int
	}{
		{"decompressed on the way", "gzip", "gzip", 0},
		// Without the header the client hands the body on as it is, as one
		// with decompression disabled does.
		{"decompression disabled", "gzip", "", 0},
		{"other case", "GZIP", "", 0},
		{"named by the answer only", "", "gzip", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reads := 0
			a := newServedAzure(t, func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("ETag", `"tag-1"`)
				if req.Method == http.MethodHead {
					w.Header().Set("Content-Encoding", tt.properties)
					w.Header().Set("Content-Length", "10")
					return
				}
				reads++
				if tt.answer != "" {
					w.Header().Set("Content-Encoding", tt.answer)
				}
				w.Header().Set("Content-Range", "bytes 2-5/10")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = io.WriteString(w, "2345")
			})

			res, err := a.GetRange(context.Background(), "k", common.ByteRange{Offset: 2, Length: 4})
			if !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			}
			if res != nil {
				_ = res.Body.Close()
				t.Error("a result came for a gzip-encoded blob")
			}
			if reads != tt.wantReads {
				t.Errorf("%d reads of the blob, want %d", reads, tt.wantReads)
			}
		})
	}
}

// changingContainer runs change before each conditional read, which is between
// the read of the properties and the read of the bytes.
type changingContainer struct {
	ContainerAPI
	change func()
}

func (c changingContainer) NewBlockBlob(name string) BlobAPI {
	return changingBlob{c.ContainerAPI.NewBlockBlob(name), c.change}
}

type changingBlob struct {
	BlobAPI
	change func()
}

func (b changingBlob) NewRangeReader(ctx context.Context, offset, count int64, ifMatch string) (io.ReadCloser, error) {
	b.change()
	return b.BlobAPI.NewRangeReader(ctx, offset, count, ifMatch)
}

func TestGetRange_RetriesWhenBlobChanged(t *testing.T) {
	tests := []struct {
		name    string
		changes int // the number of reads before which the blob is replaced
		reads   int
		wantErr error
	}{
		{"once", 1, 2, nil},
		{"three times", 3, 4, nil},
		{"every time", 100, 4, common.ErrUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plain, _ := newSvcAzure(t)
			// The fake account derives the ETag from the size, so each
			// revision has another length.
			put := func(n int) []byte {
				data := []byte(fmt.Sprintf("revision %d %s", n, strings.Repeat("x", n)))
				if err := plain.Put("k", bytes.NewReader(data)); err != nil {
					t.Fatal(err)
				}
				return data
			}
			want := put(0)
			reads := 0
			a := &Azure{container: changingContainer{plain.container, func() {
				reads++
				if reads <= tt.changes {
					want = put(reads)
				}
			}}}

			res, err := a.GetRange(context.Background(), "k", common.ByteRange{})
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
			if wantTag := (&svcObject{data: want}).etag(); res.ETag != wantTag {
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
		{"blob deleted after its properties were read", &svcError{azblob.ServiceCodeBlobNotFound}, common.ErrKeyNotFound},
		{"other error", failed, failed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, acct := newSvcAzure(t)
			if err := a.Put("k", strings.NewReader("data")); err != nil {
				t.Fatal(err)
			}
			acct.fail = func(op string) error {
				if op == "readRange" {
					return tt.err
				}
				return nil
			}
			_, err := a.GetRange(context.Background(), "k", common.ByteRange{})
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if errors.Is(err, common.ErrUnavailable) {
				t.Errorf("err = %v is taken for a changed blob", err)
			}
		})
	}
}

func TestGetRange_NotConfigured(t *testing.T) {
	tests := []struct {
		name  string
		store common.Storage
		want  error
	}{
		{"New", New(), common.ErrNotConfigured},
		{"manager without a container", &Azure{account: newSvcAccount()}, common.ErrBucketNotSet},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := common.ReadRange(context.Background(), tt.store, "k", common.ByteRange{}); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}
