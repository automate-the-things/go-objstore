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

package s3api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestParseTargetAndPermission(t *testing.T) {
	for _, tc := range []struct {
		method, uri      string
		call             call
		bucket, key      string
		action, resource string
	}{
		{"GET", "/", callListBuckets, "", "", "list", "object"},
		{"GET", "/?x-id=ListBuckets", callListBuckets, "", "", "list", "object"},
		{"GET", "/?max-buckets=1", callUnknown, "", "", "read", "object"},
		{"PUT", "/", callBadMethod, "", "", "admin", ""},
		{"PUT", "/b", callCreateBucket, "b", "", "admin", "b"},
		{"PUT", "/b/", callCreateBucket, "b", "", "admin", "b"},
		{"HEAD", "/b", callHeadBucket, "b", "", "read", "b"},
		{"DELETE", "/b", callDeleteBucket, "b", "", "admin", "b"},
		{"DELETE", "/b?policy", callUnknown, "b", "", "admin", "b"},
		{"GET", "/b", callListObjects, "b", "", "list", "b"},
		{"GET", "/b?list-type=2&prefix=a%2F", callListObjects, "b", "", "list", "b"},
		{"GET", "/b?location", callGetBucketLocation, "b", "", "read", "b"},
		{"GET", "/b?uploads", callListMultipartUploads, "b", "", "list", "b"},
		{"GET", "/b?acl", callUnknown, "b", "", "read", "b"},
		{"POST", "/b?delete", callDeleteObjects, "b", "", "delete", "b"},
		{"POST", "/b", callBadMethod, "b", "", "admin", "b"},
		{"GET", "/b/k", callGetObject, "b", "k", "read", "b/k"},
		{"GET", "/b/k?X-Amz-Signature=0&X-Amz-Date=1&x-id=GetObject", callGetObject, "b", "k", "read", "b/k"},
		{"GET", "/b/k?acl", callUnknown, "b", "k", "read", "b/k"},
		{"GET", "/b/k?acl;x", callUnknown, "b", "k", "read", "b/k"},
		{"GET", "/b/k?versionId=1", callUnknown, "b", "k", "read", "b/k"},
		{"GET", "/b/k?response-content-type=a", callUnknown, "b", "k", "read", "b/k"},
		{"GET", "/b/k?uploadId=1", callListParts, "b", "k", "list", "b/k"},
		{"HEAD", "/b/k", callHeadObject, "b", "k", "read", "b/k"},
		{"PUT", "/b/k", callPutObject, "b", "k", "write", "b/k"},
		{"PUT", "/b/k?tagging", callUnknown, "b", "k", "admin", "b/k"},
		{"PUT", "/b/k?partNumber=1&uploadId=2", callUploadPart, "b", "k", "write", "b/k"},
		{"POST", "/b/k?uploads", callCreateMultipartUpload, "b", "k", "write", "b/k"},
		{"POST", "/b/k?uploadId=2", callCompleteMultipartUpload, "b", "k", "write", "b/k"},
		{"DELETE", "/b/k?uploadId=2", callAbortMultipartUpload, "b", "k", "write", "b/k"},
		{"DELETE", "/b/k", callDeleteObject, "b", "k", "delete", "b/k"},
		{"PATCH", "/b/k", callBadMethod, "b", "k", "admin", "b/k"},
		{"GET", "/b/x/../y//z%2F", callGetObject, "b", "x/../y//z/", "read", "b/x/../y//z/"},
		{"GET", "//k", callGetObject, "", "k", "read", "/k"},
	} {
		t.Run(tc.method+" "+tc.uri, func(t *testing.T) {
			got := parseTarget(httptest.NewRequestWithContext(t.Context(), tc.method, tc.uri, nil))
			if got.call != tc.call || got.bucket != tc.bucket || got.key != tc.key {
				t.Errorf("parseTarget = %+v, want %s of %q %q", got, tc.call, tc.bucket, tc.key)
			}
			if action, resource := permission(tc.method, &got); action != tc.action || resource != tc.resource {
				t.Errorf("permission = %s on %q, want %s on %q", action, resource, tc.action, tc.resource)
			}
		})
	}
}

// watchedBody counts the reads of a request body.
type watchedBody struct{ reads int }

func (b *watchedBody) Read([]byte) (int, error) {
	b.reads++
	return 0, io.EOF
}

func (b *watchedBody) Close() error { return nil }

func TestUnauthorizedReadsNoBody(t *testing.T) {
	refuseAll := adapters.NewRBACAuthorizer(map[string][]string{})
	for _, tc := range []struct {
		name, id, code string
		authorizer     adapters.Authorizer
	}{
		{"unknown key", "NOBODY", "InvalidAccessKeyId", adapters.NewNoOpAuthorizer()},
		{"denied", aliceKey, "AccessDenied", refuseAll},
	} {
		for _, call := range [][2]string{
			{"PUT", "/bucket"}, {"PUT", "/bucket/key"}, {"POST", "/bucket?delete"}, {"GET", "/bucket/key?acl"},
		} {
			t.Run(tc.name+" "+call[0]+" "+call[1], func(t *testing.T) {
				managers := 0
				srv := newServer(t, nil, func(c *Config) {
					c.Authorizer = tc.authorizer
					c.Buckets = func(context.Context, *adapters.Principal) (common.BucketManager, error) {
						managers++
						return nil, errors.New("not reached")
					}
				})
				body := &watchedBody{}
				r := httptest.NewRequestWithContext(t.Context(), call[0], call[1], body)
				r.ContentLength = 5
				sign(t, r, tc.id, testSecret, "hello")
				w := httptest.NewRecorder()
				srv.handler.ServeHTTP(w, r)
				response{status: w.Code, body: w.Body.String()}.wantError(t, 403, tc.code)
				if body.reads != 0 || managers != 0 {
					t.Errorf("a refused request read the body %d times and asked for %d managers", body.reads, managers)
				}
			})
		}
	}
}

func TestNotImplementedCalls(t *testing.T) {
	srv := newServer(t, memoryManager(t), nil)
	for _, call := range [][2]string{
		{"GET", "/bucket"}, {"GET", "/bucket?location"}, {"GET", "/bucket?uploads"}, {"POST", "/bucket?delete"},
		{"GET", "/bucket?acl"}, {"GET", "/bucket/key?acl"}, {"GET", "/bucket/key?uploadId=1"},
		{"PUT", "/bucket/key"}, {"PUT", "/bucket/key?tagging"}, {"POST", "/bucket/key?uploads"},
		{"DELETE", "/bucket/key?tagging"},
	} {
		srv.do(t, call[0], call[1], "").wantError(t, 501, "NotImplemented")
	}
	srv.do(t, http.MethodPost, "/bucket/key", "").wantError(t, 405, "MethodNotAllowed")
}
