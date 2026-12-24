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

package s3

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestS3_DeleteIfMatch sends the listing's ETag, quotes included, in a signed
// If-Match header and maps the service's answers.
func TestS3_DeleteIfMatch(t *testing.T) {
	const etag = `"abc-1"`
	for name, tt := range map[string]struct {
		status int
		code   string
		want   error // nil: any error unless status is 204
	}{
		"deleted":             {status: http.StatusNoContent},
		"replaced":            {status: http.StatusPreconditionFailed, code: "PreconditionFailed", want: common.ErrObjectChanged},
		"replaced meanwhile":  {status: http.StatusConflict, code: "ConditionalRequestConflict", want: common.ErrObjectChanged},
		"missing key":         {status: http.StatusNotFound, code: "NoSuchKey", want: common.ErrKeyNotFound},
		"missing bucket":      {status: http.StatusNotFound, code: "NoSuchBucket", want: common.ErrBucketNotFound},
		"condition not known": {status: http.StatusNotImplemented, code: "NotImplemented"},
	} {
		t.Run(name, func(t *testing.T) {
			var method, path, match, auth string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method, path = r.Method, r.URL.Path
				match, auth = r.Header.Get("If-Match"), r.Header.Get("Authorization")
				w.WriteHeader(tt.status)
				if tt.code != "" {
					if _, err := io.WriteString(w, "<Error><Code>"+tt.code+"</Code></Error>"); err != nil {
						return
					}
				}
			}))
			t.Cleanup(srv.Close)
			s := signingS3(t, &partServer{Server: srv})

			err := s.DeleteIfMatch(context.Background(), "logs/a", etag)
			if (err == nil) != (tt.status == http.StatusNoContent) || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Errorf("DeleteIfMatch = %v, want %v", err, tt.want)
			}
			if method != http.MethodDelete || path != "/bucket-one/logs/a" || match != etag {
				t.Errorf("request = %s %s If-Match %s", method, path, match)
			}
			if !strings.Contains(auth, "if-match") {
				t.Errorf("If-Match is not among the signed headers: %s", auth)
			}
		})
	}
}

// TestS3_DeleteIfMatch_SendsNothing: a bad key, an empty ETag and a cancelled
// context never reach the service.
func TestS3_DeleteIfMatch_SendsNothing(t *testing.T) {
	srv := newPartServer(t, false)
	s := signingS3(t, srv)
	if err := s.DeleteIfMatch(context.Background(), "logs/a", ""); !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("empty ETag: %v, want ErrInvalidArgument", err)
	}
	if err := s.DeleteIfMatch(context.Background(), "", `"x"`); err == nil {
		t.Error("empty key: no error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.DeleteIfMatch(ctx, "logs/a", `"x"`); err == nil {
		t.Error("cancelled context: no error")
	}
	if got := srv.requests(); len(got) != 0 {
		t.Errorf("%d requests sent, want none", len(got))
	}
}
