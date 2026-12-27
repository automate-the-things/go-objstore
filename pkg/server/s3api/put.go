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
	"slices"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server"
	"github.com/jeremyhahn/go-objstore/pkg/server/s3api/sigv4"
)

const (
	amzPrefix          = "X-Amz-"
	storageClassHeader = "X-Amz-Storage-Class"
	storageClass       = "STANDARD"
)

// errUnreadBody reports a store that took an object without reading it to the
// end, so that nothing verified it.
var errUnreadBody = errors.New("s3api: the store did not read the whole body")

// refusedPutHeaders are the headers without the prefix of S3 that ask for
// something a put does not do: a condition, a part of an object, a digest, or
// a property common.Metadata has no field for.
var refusedPutHeaders = []string{
	"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since", "If-Range",
	"Content-Range", "Content-Md5",
	"Cache-Control", "Content-Disposition", "Content-Language", "Expires",
}

// servedPutHeaders are the headers with the prefix of S3 that a put
// understands. Any other one is refused, since ignoring it would store the
// object in a way the client did not ask for. Metadata and checksums have
// checks of their own.
var servedPutHeaders = []string{
	"X-Amz-Content-Sha256", "X-Amz-Date", "X-Amz-Decoded-Content-Length", "X-Amz-User-Agent",
	storageClassHeader, checksumAlgorithmHeader, trailerHeader,
}

func checkPutHeaders(header http.Header) error {
	for name, values := range header {
		if slices.Contains(refusedPutHeaders, name) || strings.HasPrefix(name, amzPrefix) &&
			!strings.HasPrefix(name, metaPrefix) && !strings.HasPrefix(name, checksumPrefix) &&
			!slices.Contains(servedPutHeaders, name) {
			return errNotImplemented
		}
		if name == storageClassHeader && slices.ContainsFunc(values, func(v string) bool { return v != storageClass }) {
			return errNotImplemented
		}
	}
	return nil
}

// contentEncoding returns the encoding of the object itself: aws-chunked only
// frames the request.
func contentEncoding(header http.Header) string {
	var codings []string
	for coding := range strings.SplitSeq(strings.Join(header.Values("Content-Encoding"), ","), ",") {
		coding = strings.TrimSpace(coding)
		if coding != "" && !strings.EqualFold(coding, "aws-chunked") {
			codings = append(codings, coding)
		}
	}
	return strings.Join(codings, ", ")
}

// putMetadata returns what header says about the object. The names of custom
// fields are kept in lower case, as S3 does.
func putMetadata(header http.Header) (*common.Metadata, error) {
	md := &common.Metadata{
		ContentType:     header.Get("Content-Type"),
		ContentEncoding: contentEncoding(header),
	}
	size := 0
	for name, values := range header {
		field, ok := strings.CutPrefix(name, metaPrefix)
		if !ok {
			continue
		}
		if isMarker(field) {
			return nil, errInvalidArgument
		}
		if md.Custom == nil {
			md.Custom = make(map[string]string)
		}
		field, value := strings.ToLower(field), strings.Join(values, ",")
		md.Custom[field] = value
		size += len(field) + len(value)
	}
	if size > server.MaxMetadataSize {
		return nil, errMetadataTooLarge
	}
	return md, common.ValidateMetadata(md.Custom)
}

func (h *Handler) putObject(req *request) error {
	if err := common.ValidateKey(req.key); err != nil {
		return err
	}
	header := req.r.Header
	if err := checkPutHeaders(header); err != nil {
		return err
	}
	md, err := putMetadata(header)
	if err != nil {
		return err
	}
	sum, err := parseChecksum(req)
	if err != nil {
		return err
	}
	switch {
	case req.length < 0:
		return errMissingContentLength
	case req.length > h.maxUpload:
		return errEntityTooLarge
	}
	return h.withStore(req, func(store common.Storage) error {
		ctx := req.r.Context()
		body := &putBody{src: &contextReader{ctx, req.body}, left: req.length, sum: sum}
		err := store.PutWithMetadata(ctx, req.key, body, md)
		if body.err != nil && !errors.Is(body.err, io.EOF) {
			// The cause, whatever the store made of it.
			return body.err
		}
		if err != nil {
			return err
		}
		if body.err == nil {
			return errUnreadBody
		}
		if etag := h.putETag(ctx, store, req, md); etag != "" {
			req.w.Header().Set("ETag", `"`+etag+`"`)
		}
		if sum != nil {
			req.w.Header().Set(sum.name, sum.value())
		}
		req.w.WriteHeader(http.StatusOK)
		return nil
	})
}

// putETag returns the tag of the object just stored. A store that fills in the
// metadata it is given reports the tag of this write; another one is asked,
// and then a put that came in between is the one described. The object is
// stored in any case, so a tag that cannot be read is left out.
func (h *Handler) putETag(ctx context.Context, store common.Storage, req *request, md *common.Metadata) string {
	if md.ETag == "" {
		stored, err := store.GetMetadata(ctx, req.key)
		if err != nil {
			h.logger.Warn(ctx, "s3api: read the entity tag of a stored object",
				adapters.Field{Key: "bucket", Value: req.bucket},
				adapters.Field{Key: "key", Value: req.key},
				adapters.Field{Key: "error", Value: err.Error()})
			return ""
		}
		md = stored
	}
	return opaqueTag(md.ETag)
}

// putBody is the body a store reads. It returns io.EOF only for a payload that
// is complete and verified, and holds back the last bytes of any other one, so
// a store that stops at the stated length still sees the failure.
type putBody struct {
	src  io.Reader
	left int64     // bytes of the stated length not read yet
	sum  *checksum // nil when the request states none
	err  error     // how the body ended
}

// Read implements io.Reader.
func (b *putBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	n, err := b.src.Read(p)
	b.left -= int64(n)
	if b.sum != nil {
		b.sum.sum.Write(p[:n])
	}
	for b.left == 0 && err == nil {
		// Only the end of the payload tells whether it is verified.
		var extra [1]byte
		var more int
		more, err = b.src.Read(extra[:])
		b.left -= int64(more)
	}
	switch {
	case b.left < 0:
		err = errEntityTooLarge
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF) && b.left > 0:
		err = sigv4.ErrIncompleteBody
	case errors.Is(err, io.EOF) && b.sum != nil:
		if bad := b.sum.verify(); bad != nil {
			err = bad
		}
	}
	b.err = err
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	return n, err
}
