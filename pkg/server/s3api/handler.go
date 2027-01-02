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

// Package s3api serves the S3 REST API, path-style, over any
// common.BucketManager. Every request is signed with Signature Version 4;
// there is no anonymous access.
package s3api

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server"
	"github.com/jeremyhahn/go-objstore/pkg/server/middleware"
	"github.com/jeremyhahn/go-objstore/pkg/server/s3api/sigv4"
)

var (
	// ErrKeysRequired is returned by NewHandler for a Config without Keys.
	ErrKeysRequired = errors.New("s3api: a key resolver is required")

	// ErrAuthorizerRequired is returned by NewHandler for a Config without an
	// Authorizer.
	ErrAuthorizerRequired = errors.New("s3api: an authorizer is required")

	// ErrRegionRequired is returned by NewHandler for a Config without a
	// Region.
	ErrRegionRequired = errors.New("s3api: a region is required")

	// ErrBucketsRequired is returned by NewHandler for a Config without
	// Buckets.
	ErrBucketsRequired = errors.New("s3api: a bucket manager function is required")

	// ErrInvalidMaxUploadSize is returned by NewHandler for a Config with a
	// negative MaxUploadSize.
	ErrInvalidMaxUploadSize = errors.New("s3api: the largest upload size is negative")
)

// DefaultOwner is the ID and the name of the owner that listings report when
// the Config has no Owner.
const DefaultOwner = "objstore"

// Owner identifies who owns buckets and the objects in them.
type Owner struct {
	ID          string
	DisplayName string
}

// Config configures a Handler. Keys, Authorizer, Region and Buckets are
// required.
type Config struct {
	// Keys resolves access keys.
	Keys sigv4.KeyResolver

	// Authorizer decides each call after its signature is verified.
	Authorizer adapters.Authorizer

	// Region is the region clients sign for and the only location constraint
	// accepted.
	Region string

	// TLSTerminated states that TLS ends in front of this server; see
	// sigv4.Verifier.
	TLSTerminated bool

	// MaxUploadSize is the largest body accepted, in bytes: that of an object,
	// or that of one part of an upload. An object made of parts can be larger,
	// since common.MultipartUploader does not tell the sizes at completion.
	// Zero means server.MaxUploadSize.
	MaxUploadSize int64

	// Now is the clock; nil means time.Now.
	Now func() time.Time

	// Logger receives the cause of each internal error; nil discards it.
	Logger adapters.Logger

	// Audit receives the audit events; nil discards them.
	Audit auditlog.AuditLogger

	// Buckets returns the manager that serves a principal. It keeps tenants
	// apart: it must return the same, comparable value (such as a pointer) for
	// the same tenant on every call, and different ones for tenants that must
	// not see each other's buckets.
	Buckets func(ctx context.Context, p *adapters.Principal) (common.BucketManager, error)

	// Owner returns the owner of the buckets that Buckets serves a principal.
	// Listings report it, so it must be the same for all principals that share
	// a bucket: it names the tenant and not the caller. Nil means DefaultOwner
	// for everybody.
	Owner func(ctx context.Context, p *adapters.Principal) (Owner, error)
}

// Handler is the S3 API as an http.Handler. It must receive each request with
// the path, query and headers the client signed.
type Handler struct {
	verifier   *sigv4.Verifier
	authorizer adapters.Authorizer
	region     string
	maxUpload  int64
	now        func() time.Time
	logger     adapters.Logger
	audit      auditlog.AuditLogger
	buckets    func(ctx context.Context, p *adapters.Principal) (common.BucketManager, error)
	owner      func(ctx context.Context, p *adapters.Principal) (Owner, error)
	stores     storeCache
}

// NewHandler returns a Handler for cfg. Call Close when it is no longer used.
func NewHandler(cfg Config) (*Handler, error) {
	switch {
	case cfg.Keys == nil:
		return nil, ErrKeysRequired
	case cfg.Authorizer == nil:
		return nil, ErrAuthorizerRequired
	case cfg.Region == "":
		return nil, ErrRegionRequired
	case cfg.Buckets == nil:
		return nil, ErrBucketsRequired
	case cfg.MaxUploadSize < 0:
		return nil, ErrInvalidMaxUploadSize
	}
	if cfg.MaxUploadSize == 0 {
		cfg.MaxUploadSize = server.MaxUploadSize
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = adapters.NewNoOpLogger()
	}
	if cfg.Audit == nil {
		cfg.Audit = auditlog.NewNoOpAuditLogger()
	}
	return &Handler{
		verifier: &sigv4.Verifier{
			Keys:          cfg.Keys,
			Region:        cfg.Region,
			Now:           cfg.Now,
			TLSTerminated: cfg.TLSTerminated,
		},
		authorizer: cfg.Authorizer,
		region:     cfg.Region,
		maxUpload:  cfg.MaxUploadSize,
		now:        cfg.Now,
		logger:     cfg.Logger,
		audit:      cfg.Audit,
		buckets:    cfg.Buckets,
		owner:      cfg.Owner,
	}, nil
}

// ServeHTTP verifies, authorizes and serves one request.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if id := middleware.GetRequestIDFromContext(r.Context()); id != "" {
		w.Header().Set("X-Amz-Request-Id", id)
	}
	verified, err := h.verifier.Verify(r)
	if err != nil {
		// The S3 code is the reason: the error could quote the request.
		_ = h.audit.LogAuthFailure(r.Context(), "", "", clientIP(r),
			middleware.GetRequestIDFromContext(r.Context()), toAPIError(r, err).code)
		h.writeError(w, r, err)
		return
	}
	defer func() { _ = verified.Body.Close() }()
	query, err := parseQuery(r)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	req := &request{w: w, r: r, query: query, body: verified.Body, length: verified.ContentLength, trailer: verified.Trailer,
		signed: verified.PayloadSigned, principal: verified.Principal, target: parseTarget(r, query)}
	if err := h.authorize(req); err != nil {
		h.writeError(w, r, err)
		return
	}
	if err := h.serve(req); err != nil {
		h.writeError(w, r, err)
	}
}

// request is a verified request.
type request struct {
	w         http.ResponseWriter
	r         *http.Request
	query     url.Values  // as the signature covers it; not r.URL.Query()
	body      io.Reader   // the verified payload; r.Body is never read
	length    int64       // of body; negative when the request does not state it
	trailer   http.Header // filled in once body has returned io.EOF
	signed    bool        // whether the signature covers body
	principal *adapters.Principal
	target
}

// serve makes the call of an authorized request. An error means that nothing
// was written yet.
func (h *Handler) serve(req *request) error {
	if req.level == levelObject {
		return h.serveObject(req)
	}
	switch req.call {
	case callListBuckets:
		return h.listBuckets(req)
	case callCreateBucket:
		err := h.createBucket(req)
		h.auditCall(req, auditlog.EventBucketCreated, http.StatusOK, err)
		return err
	case callHeadBucket:
		return h.headBucket(req)
	case callGetBucketLocation:
		return h.bucketLocation(req)
	case callDeleteBucket:
		err := h.deleteBucket(req)
		h.auditCall(req, auditlog.EventBucketDeleted, http.StatusNoContent, err)
		return err
	case callListObjects:
		return h.listObjects(req)
	case callListMultipartUploads:
		return h.listUploads(req)
	case callDeleteObjects:
		return h.deleteObjects(req)
	case callBadMethod:
		return errMethodNotAllowed
	default:
		return errNotImplemented
	}
}

// serveObject makes a call on an object. The key is checked here, for every
// such call; a refused one is audited like any other failure.
func (h *Handler) serveObject(req *request) error {
	err := checkKey(req.key)
	switch req.call {
	case callGetObject, callHeadObject:
		if err == nil {
			err = h.getObject(req)
		}
		h.auditRead(req, err)
	case callPutObject:
		if err == nil {
			err = h.putObject(req)
		}
		h.auditPut(req, req.length, err)
	case callDeleteObject:
		if err == nil {
			err = h.deleteObject(req)
		}
		h.auditDelete(req, err)
	case callCreateMultipartUpload:
		if err == nil {
			err = h.createUpload(req)
		}
	case callUploadPart:
		if err == nil {
			err = h.uploadPart(req)
		}
	case callCompleteMultipartUpload:
		var size int64
		if err == nil {
			size, err = h.completeUpload(req)
		}
		h.auditPut(req, size, err)
	case callAbortMultipartUpload:
		if err == nil {
			err = h.abortUpload(req)
		}
		h.auditCall(req, eventUploadAborted, http.StatusNoContent, err)
	case callBadMethod:
		if err == nil {
			err = errMethodNotAllowed
		}
	default:
		if err == nil {
			err = errNotImplemented
		}
	}
	return err
}

// clientIP is the address of the peer. A forwarding header is not trusted.
func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// auditRefusal records a request whose signature is good but whose principal
// may not make the call. An audit logger reports its own failures, here as in
// the calls below, so its error does not stop the request.
func (h *Handler) auditRefusal(req *request, reason string) {
	var id, name string
	if p := req.principal; p != nil {
		id, name = p.ID, p.Name
	}
	ctx := req.r.Context()
	_ = h.audit.LogAuthFailure(ctx, id, name, clientIP(req.r), middleware.GetRequestIDFromContext(ctx), reason)
}

func auditResult(err error) auditlog.Result {
	if err != nil {
		return auditlog.ResultFailure
	}
	return auditlog.ResultSuccess
}

func (h *Handler) auditRead(req *request, err error) {
	ctx := req.r.Context()
	_ = h.audit.LogObjectAccess(ctx, req.principal.ID, req.principal.Name, req.bucket, req.key,
		clientIP(req.r), middleware.GetRequestIDFromContext(ctx), auditResult(err), err)
}

// auditPut records the size of the object, or 0 when nothing was stored.
func (h *Handler) auditPut(req *request, size int64, err error) {
	ctx := req.r.Context()
	if err != nil {
		size = 0
	}
	_ = h.audit.LogObjectMutation(ctx, auditlog.EventObjectCreated, req.principal.ID, req.principal.Name,
		req.bucket, req.key, clientIP(req.r), middleware.GetRequestIDFromContext(ctx), size, auditResult(err), err)
}

func (h *Handler) auditDelete(req *request, err error) {
	ctx := req.r.Context()
	_ = h.audit.LogObjectMutation(ctx, auditlog.EventObjectDeleted, req.principal.ID, req.principal.Name,
		req.bucket, req.key, clientIP(req.r), middleware.GetRequestIDFromContext(ctx), 0, auditResult(err), err)
}

// auditCall records a call that auditlog.AuditLogger has no method for. status
// is that of a success.
func (h *Handler) auditCall(req *request, event auditlog.EventType, status int, err error) {
	ctx := req.r.Context()
	entry := &auditlog.AuditEvent{
		Timestamp:  h.now(),
		EventType:  event,
		UserID:     req.principal.ID,
		Principal:  req.principal.Name,
		Resource:   req.resource(),
		Bucket:     req.bucket,
		Key:        req.key,
		Action:     string(req.call),
		Result:     auditResult(err),
		IPAddress:  clientIP(req.r),
		RequestID:  middleware.GetRequestIDFromContext(ctx),
		Method:     req.r.Method,
		StatusCode: status,
	}
	if err != nil {
		entry.ErrorMessage = err.Error()
		entry.StatusCode = toAPIError(req.r, err).status
	}
	_ = h.audit.LogEvent(ctx, entry)
}

// Close closes the stores the handler opened. Shut the server down first: a
// request that comes later fails.
func (h *Handler) Close() {
	if err := h.stores.close(); err != nil {
		h.logger.Warn(context.Background(), "s3api: close bucket stores",
			errorField(err))
	}
}
