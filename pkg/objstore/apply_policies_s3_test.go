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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/s3"
)

// fakeS3 serves one expired object, "logs/a", and one expiration rule. It
// counts the listing and delete requests.
type fakeS3 struct {
	mu       sync.Mutex
	listings int
	deletes  int
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body := ""
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Has("lifecycle"):
		body = `<LifecycleConfiguration><Rule><ID>p</ID><Filter><Prefix>logs/</Prefix></Filter><Status>Enabled</Status>` +
			`<Expiration><Days>1</Days></Expiration></Rule></LifecycleConfiguration>`
	case r.Method == http.MethodGet:
		f.listings++
		body = `<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>logs/a</Key>` +
			`<LastModified>2020-01-01T00:00:00.000Z</LastModified><ETag>"etag"</ETag><Size>3</Size></Contents></ListBucketResult>`
	case r.Method == http.MethodDelete:
		f.deletes++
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

// TestApplyPolicies_S3LeavesDeletesToProvider: S3's ETag names the content and
// not the revision, so a manual pass lists and deletes nothing there and says
// so, bare and behind the encryption wrapper. The bucket's own rules expire the
// objects (#224).
func TestApplyPolicies_S3LeavesDeletesToProvider(t *testing.T) {
	for name, encrypted := range map[string]bool{"bare": false, "encrypted": true} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeS3{}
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
			if encrypted {
				store = common.NewEncryptedStorage(store, stubEncrypterFactory{})
			}
			Reset()
			t.Cleanup(Reset)
			if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"s3": store}, DefaultBackend: "s3"}); err != nil {
				t.Fatal(err)
			}

			result, err := ApplyPolicies(context.Background(), "", func(key, action string, err error) {
				t.Errorf("%s %s: %v", action, key, err)
			})
			if !errors.Is(err, common.ErrNotSupported) || !strings.Contains(err.Error(), `"s3"`) || !strings.Contains(err.Error(), `"p"`) {
				t.Errorf("error = %v, want ErrNotSupported naming the backend and the policy", err)
			}
			if result == nil || result.PoliciesCount != 1 || result.ObjectsProcessed != 0 {
				t.Errorf("result = %+v, want one policy and no object", result)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if fake.listings != 0 || fake.deletes != 0 {
				t.Errorf("%d listings and %d deletes sent, want none", fake.listings, fake.deletes)
			}
		})
	}
}
