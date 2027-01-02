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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server/middleware"
)

// recordingAudit writes each event as one line.
type recordingAudit struct {
	auditlog.AuditLogger
	lines []string
}

func (a *recordingAudit) add(format string, args ...any) {
	a.lines = append(a.lines, fmt.Sprintf(format, args...))
}

func (a *recordingAudit) LogEvent(_ context.Context, e *auditlog.AuditEvent) error {
	a.add("%s %s %s %s %s %s %s %d", e.EventType, e.UserID, e.Principal, e.Resource, e.IPAddress, e.RequestID,
		e.Result, e.StatusCode)
	return nil
}

func (a *recordingAudit) LogAuthFailure(_ context.Context, id, name, ip, requestID, reason string) error {
	a.add("AUTH %q %q %s %s %s", id, name, ip, requestID, reason)
	return nil
}

func (a *recordingAudit) LogObjectAccess(_ context.Context, id, name, bucket, key, ip, requestID string,
	result auditlog.Result, err error,
) error {
	a.add("READ %s %s %s/%s %s %s %s %t", id, name, bucket, key, ip, requestID, result, err != nil)
	return nil
}

func (a *recordingAudit) LogObjectMutation(_ context.Context, event auditlog.EventType, id, name, bucket, key, ip,
	requestID string, size int64, result auditlog.Result, err error,
) error {
	a.add("%s %s %s %s/%s %s %s %d %s %t", event, id, name, bucket, key, ip, requestID, size, result, err != nil)
	return nil
}

// serve runs one signed request on the handler and returns what was audited.
func (a *recordingAudit) serve(t *testing.T, h *Handler, id, method, uri string) string {
	t.Helper()
	a.lines = nil
	ctx := context.WithValue(t.Context(), middleware.RequestIDContextKey, "req-1")
	r := httptest.NewRequestWithContext(ctx, method, uri, nil)
	r.RemoteAddr = "192.0.2.7:1234"
	sign(t, r, id, testSecret, "")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if got := w.Header().Get("X-Amz-Request-Id"); got != "req-1" {
		t.Errorf("%s %s: request ID = %q", method, uri, got)
	}
	got := strings.Join(a.lines, "\n")
	for _, secret := range []string{testSecret, r.Header.Get("Authorization"), "Signature="} {
		if strings.Contains(got, secret) {
			t.Errorf("%s %s: the audit log %q holds a credential", method, uri, got)
		}
	}
	return got
}

func TestAudit(t *testing.T) {
	audit := &recordingAudit{}
	m := memoryManager(t)
	h := newServer(t, m, func(c *Config) { c.Audit = audit }).handler
	const who = "alice-id alice"
	const from = "192.0.2.7 req-1"
	check := func(id, method, uri, want string) {
		t.Helper()
		if got := audit.serve(t, h, id, method, uri); got != want {
			t.Errorf("%s %s audited\n%s, want\n%s", method, uri, got, want)
		}
	}
	check(aliceKey, "PUT", "/bucket", "BUCKET_CREATED "+who+" bucket "+from+" SUCCESS 200")
	check(aliceKey, "PUT", "/bucket", "BUCKET_CREATED "+who+" bucket "+from+" FAILURE 409")
	store, err := m.Bucket(t.Context(), "bucket")
	if err != nil {
		t.Fatal(err)
	}
	put(t, store, "a/b", "x", nil)
	check(aliceKey, "GET", "/bucket/a/b", "READ "+who+" bucket/a/b "+from+" SUCCESS false")
	check(aliceKey, "HEAD", "/bucket/a/b", "READ "+who+" bucket/a/b "+from+" SUCCESS false")
	check(aliceKey, "GET", "/bucket/c", "READ "+who+" bucket/c "+from+" FAILURE true")
	check(aliceKey, "DELETE", "/bucket/a/b", "OBJECT_DELETED "+who+" bucket/a/b "+from+" 0 SUCCESS false")
	check(aliceKey, "DELETE", "/bucket/a//b", "OBJECT_DELETED "+who+" bucket/a//b "+from+" 0 FAILURE true")
	check(aliceKey, "DELETE", "/bucket", "BUCKET_DELETED "+who+" bucket "+from+" SUCCESS 204")
	check(aliceKey, "DELETE", "/bucket", "BUCKET_DELETED "+who+" bucket "+from+" FAILURE 404")
	check("NOBODY", "GET", "/bucket/a", `AUTH "" "" `+from+" InvalidAccessKeyId")

	h = newServer(t, m, func(c *Config) {
		c.Audit = audit
		c.Authorizer = adapters.NewRBACAuthorizer(nil)
	}).handler
	check(aliceKey, "GET", "/bucket/a",
		`AUTH "alice-id" "alice" `+from+" authorization denied: "+adapters.ErrInsufficientPermissions.Error())
}

func TestAuditOfPut(t *testing.T) {
	audit := &recordingAudit{}
	m := memoryManager(t)
	openBucket(t, m)
	srv := newServer(t, m, func(c *Config) {
		c.Audit = audit
		c.MaxUploadSize = putLimit
	})
	for _, tc := range []struct{ path, digest, want string }{
		{"/bucket/a/b", putDigest("abc"), "bucket/a/b 192.0.2.1  3 SUCCESS false"},
		{"/bucket/a/b", putDigest("abd"), "bucket/a/b 192.0.2.1  0 FAILURE true"},
		{"/bucket/a//b", putDigest("abc"), "bucket/a//b 192.0.2.1  0 FAILURE true"},
		{"/no-bucket/a", putDigest("abc"), "no-bucket/a 192.0.2.1  0 FAILURE true"},
	} {
		audit.lines = nil
		srv.putDirect(t.Context(), t, tc.path, tc.digest, strings.NewReader("abc"), 3)
		if got, want := strings.Join(audit.lines, "\n"), "OBJECT_CREATED alice-id alice "+tc.want; got != want {
			t.Errorf("PUT %s audited\n%s, want\n%s", tc.path, got, want)
		}
	}
}

// Completing and aborting an upload are audited once each. Its other calls
// change no object and are not.
func TestAuditOfMultipart(t *testing.T) {
	audit := &recordingAudit{}
	m := memoryManager(t)
	openBucket(t, m)
	srv := multipartServer(t, m)
	srv.handler.audit = audit
	const who = " alice-id alice "
	check := func(what, want string) {
		t.Helper()
		if got := strings.Join(audit.lines, "\n"); got != want {
			t.Errorf("%s audited\n%s, want\n%s", what, got, want)
		}
		audit.lines = nil
	}

	upload := srv.createUpload(t, "/bucket/a/b")
	parts := completeXML(srv.uploadPart(t, upload, 1, bigPart), srv.uploadPart(t, upload, 2, "tail"))
	check("create and upload", "")
	srv.do(t, "POST", upload, parts).wantStatus(t, 200)
	check("complete", fmt.Sprintf("OBJECT_CREATED%sbucket/a/b 127.0.0.1  %d SUCCESS false", who, len(bigPart)+4))
	srv.do(t, "POST", upload, parts).wantError(t, 404, "NoSuchUpload")
	check("a second complete", "OBJECT_CREATED"+who+"bucket/a/b 127.0.0.1  0 FAILURE true")
	srv.do(t, "POST", "/bucket/a//b?uploadId=1", parts).wantError(t, 400, "InvalidArgument")
	check("complete of a bad key", "OBJECT_CREATED"+who+"bucket/a//b 127.0.0.1  0 FAILURE true")

	upload = srv.createUpload(t, "/bucket/a/b")
	srv.do(t, "DELETE", upload, "").wantStatus(t, 204)
	check("abort", "MULTIPART_UPLOAD_ABORTED"+who+"bucket/a/b 127.0.0.1  SUCCESS 204")
	srv.do(t, "DELETE", upload, "").wantError(t, 404, "NoSuchUpload")
	check("a second abort", "MULTIPART_UPLOAD_ABORTED"+who+"bucket/a/b 127.0.0.1  FAILURE 404")
}

// A download that breaks off is audited as a failure, once.
func TestAuditOfBrokenDownload(t *testing.T) {
	audit := &recordingAudit{}
	store := &fakeStore{body: "abc", readErr: errors.New("disk"), md: common.Metadata{Size: 10, ETag: "tag"}}
	h := newServer(t, &fakeManager{store: store}, func(c *Config) { c.Audit = audit }).handler
	func() {
		defer func() {
			if got := recover(); got != http.ErrAbortHandler { //nolint:errorlint // the value net/http compares with
				t.Errorf("recovered %v, want ErrAbortHandler", got)
			}
		}()
		audit.serve(t, h, aliceKey, "GET", "/bucket/key")
	}()
	want := "READ alice-id alice bucket/key 192.0.2.7 req-1 FAILURE true"
	if got := strings.Join(audit.lines, "\n"); got != want {
		t.Errorf("audited %q, want %q", got, want)
	}
}
