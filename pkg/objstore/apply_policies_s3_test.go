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

//go:build awss3

package objstore

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/s3"
)

const (
	s3OldETag = `"etag-old"`
	s3NewETag = `"etag-new"`
)

// fakeS3 serves one expired object, "logs/a", and one expiration rule. It
// evaluates If-Match on a delete as S3 does. With replace set, a new object
// takes the key just before the delete: after a HEAD has shown the old one, or
// when the DELETE arrives.
type fakeS3 struct {
	mu         sync.Mutex
	etag       string // the stored object's ETag, "" when there is no object
	listedETag string
	replace    bool
	deletes    int
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	const modified = "Wed, 01 Jan 2020 00:00:00 GMT"
	body := ""
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Has("lifecycle"):
		body = `<LifecycleConfiguration><Rule><ID>p</ID><Filter><Prefix>logs/</Prefix></Filter><Status>Enabled</Status>` +
			`<Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`
	case r.Method == http.MethodGet:
		body = `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>logs/a</Key>` +
			`<LastModified>2020-01-01T00:00:00.000Z</LastModified><ETag>` + f.listedETag + `</ETag><Size>3</Size></Contents></ListBucketResult>`
	case r.Method == http.MethodHead:
		w.Header().Set("ETag", f.etag)
		w.Header().Set("Last-Modified", modified)
		if f.replace {
			f.etag = s3NewETag
		}
	case r.Method == http.MethodDelete:
		f.deletes++
		if f.replace {
			f.etag = s3NewETag
		}
		if match := r.Header.Get("If-Match"); match != "" && match != f.etag {
			w.WriteHeader(http.StatusPreconditionFailed)
			body = `<Error><Code>PreconditionFailed</Code><Message>no match</Message></Error>`
			break
		}
		f.etag = ""
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotImplemented)
	}
	if body != "" {
		if _, err := io.WriteString(w, body); err != nil {
			return
		}
	}
}

// TestApplyPolicies_S3DeletesByETag: on S3 the service itself refuses the
// delete of an object replaced since the listing, and an object listed without
// an ETag is not deleted (#224).
func TestApplyPolicies_S3DeletesByETag(t *testing.T) {
	for name, tt := range map[string]struct {
		listed    string
		replace   bool
		want      string // the ETag left in the store
		processed int
		failures  int
		deletes   int
	}{
		"unchanged": {listed: s3OldETag, want: "", processed: 1, deletes: 1},
		"replaced":  {listed: s3OldETag, replace: true, want: s3NewETag, deletes: 1},
		"no ETag":   {listed: "", want: s3OldETag, failures: 1},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeS3{etag: s3OldETag, listedETag: tt.listed, replace: tt.replace}
			srv := httptest.NewServer(fake)
			t.Cleanup(srv.Close)

			handle := func(material string) enclave.ByteAccess {
				h, err := enclave.NewMemory([]byte(material))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := h.Destroy(); err != nil {
						t.Error(err)
					}
				})
				return h
			}
			store := s3.New()
			if err := store.Configure(map[string]string{
				"bucket": "bucket-one", "region": "us-east-1", "endpoint": srv.URL, "forcePathStyle": "true",
			}, common.Credentials{Key: handle("AKIDEXAMPLE"), Secret: handle("example-secret")}); err != nil {
				t.Fatal(err)
			}
			Reset()
			t.Cleanup(Reset)
			if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"s3": store}, DefaultBackend: "s3"}); err != nil {
				t.Fatal(err)
			}

			var failures []string
			result, err := ApplyPolicies(context.Background(), "", func(key, action string, err error) {
				failures = append(failures, fmt.Sprintf("%s %s: %v", action, key, err))
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.ObjectsProcessed != tt.processed {
				t.Errorf("ObjectsProcessed = %d, want %d", result.ObjectsProcessed, tt.processed)
			}
			if len(failures) != tt.failures {
				t.Errorf("failures = %v, want %d", failures, tt.failures)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if fake.etag != tt.want {
				t.Errorf("stored ETag = %q, want %q", fake.etag, tt.want)
			}
			if fake.deletes != tt.deletes {
				t.Errorf("%d delete requests, want %d", fake.deletes, tt.deletes)
			}
		})
	}
}
