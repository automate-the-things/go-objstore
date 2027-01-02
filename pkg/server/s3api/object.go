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
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	metaPrefix         = "X-Amz-Meta-"
	defaultContentType = "binary/octet-stream"

	// The limits of a delete of several keys. The body holds that many of the
	// longest keys, with some characters escaped.
	maxDeleteKeys = 1000
	maxDeleteBody = 2 << 20
)

// markerFields are the custom metadata fields in which an encrypting store
// records how it encrypted an object. The recorded size of such an object is
// that of its ciphertext.
var markerFields = []string{
	"encryption_algorithm", "encryption_key_id",
	"at_rest_encryption_algorithm", "at_rest_encryption_key_id",
}

// isMarker ignores case, because a provider may change that of a field name.
func isMarker(name string) bool {
	return slices.Contains(markerFields, strings.ToLower(name))
}

func isEncrypted(md *common.Metadata) bool {
	for name := range md.Custom {
		if isMarker(name) {
			return true
		}
	}
	return false
}

// opaqueTag returns an entity tag without its quotes and weakness mark.
func opaqueTag(tag string) string {
	return strings.Trim(strings.TrimPrefix(strings.TrimSpace(tag), "W/"), `"`)
}

// matchesTag reports whether a condition header names the object's tag. weak
// says whether a weak tag in the header may match.
func matchesTag(header []string, etag string, weak bool) bool {
	for _, tag := range strings.Split(strings.Join(header, ","), ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" {
			return true
		}
		if etag == "" || !weak && strings.HasPrefix(tag, "W/") {
			continue
		}
		if opaqueTag(tag) == etag {
			return true
		}
	}
	return false
}

// byteRange is the part of an object that is sent.
type byteRange struct{ offset, length int64 }

// parseRange reads a Range header for an object of the given size. It returns
// nil for a header that is to be ignored: one that is malformed, of another
// unit, or that asks for more than one range.
func parseRange(header []string, size int64) (*byteRange, error) {
	if len(header) != 1 {
		return nil, nil
	}
	unit, spec, ok := strings.Cut(header[0], "=")
	if !ok || !strings.EqualFold(strings.TrimSpace(unit), "bytes") {
		return nil, nil
	}
	from, to, ok := strings.Cut(strings.TrimSpace(spec), "-")
	if !ok {
		return nil, nil
	}
	if from == "" {
		suffix, ok := parsePosition(to)
		if !ok {
			return nil, nil
		}
		if suffix == 0 || size == 0 {
			return nil, errInvalidRange
		}
		suffix = min(suffix, size)
		return &byteRange{size - suffix, suffix}, nil
	}
	first, ok := parsePosition(from)
	if !ok {
		return nil, nil
	}
	last := int64(math.MaxInt64)
	if to != "" {
		if last, ok = parsePosition(to); !ok || last < first {
			return nil, nil
		}
	}
	if first >= size {
		return nil, errInvalidRange
	}
	return &byteRange{first, min(last, size-1) - first + 1}, nil
}

// parsePosition reads a decimal number. One too large for an int64 is beyond
// the end of any object, so it counts as the largest.
func parsePosition(s string) (int64, bool) {
	n, err := strconv.ParseUint(s, 10, 63)
	if errors.Is(err, strconv.ErrRange) {
		return math.MaxInt64, true
	}
	return int64(n), err == nil // #nosec G115 -- ParseUint is limited to 63 bits
}

// setObjectHeaders sets what every answer about an object carries.
func setObjectHeaders(header http.Header, md *common.Metadata) {
	if etag := opaqueTag(md.ETag); etag != "" {
		header.Set("ETag", `"`+etag+`"`)
	}
	if !md.LastModified.IsZero() {
		header.Set("Last-Modified", md.LastModified.UTC().Format(http.TimeFormat))
	}
}

// setContentHeaders sets what describes the content that is sent.
func setContentHeaders(header http.Header, md *common.Metadata, encrypted bool) {
	contentType := md.ContentType
	if contentType == "" {
		contentType = defaultContentType
	}
	header.Set("Content-Type", contentType)
	if md.ContentEncoding != "" {
		header.Set("Content-Encoding", md.ContentEncoding)
	}
	if !encrypted {
		header.Set("Accept-Ranges", "bytes")
	}
	for name, value := range md.Custom {
		if !isMarker(name) {
			header.Set(metaPrefix+name, value)
		}
	}
}

// requestedRange returns the part of the object that req asks for, or nil for
// all of it.
func requestedRange(req *request, md *common.Metadata, encrypted bool) (*byteRange, error) {
	header := req.r.Header
	// A range is only wanted of the version If-Range names. A date there is
	// not compared, which sends the whole object.
	if cond := header.Values("If-Range"); len(cond) > 0 && !matchesTag(cond, opaqueTag(md.ETag), false) {
		return nil, nil
	}
	size := md.Size
	if encrypted {
		// The size of the plaintext is not known. The largest size makes every
		// well-formed range one that is refused below.
		size = math.MaxInt64
	}
	part, err := parseRange(header.Values("Range"), size)
	if encrypted && (part != nil || err != nil) {
		return nil, errNotImplemented
	}
	if err != nil {
		req.w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
	}
	return part, err
}

// checkKey refuses a key a store may not take, and one with an empty, "." or
// ".." segment: local cleans such a key to that of another object, which the
// authorizer did not decide on. That holds for a key that ends in a slash too,
// and for one with a backslash, which separates segments on Windows. It is
// refused on every system, so that a key means the same object on each.
func checkKey(key string) error {
	if strings.Contains(key, `\`) || runtime.GOOS == "windows" && hasWindowsAlias(key) {
		return errInvalidArgument
	}
	for segment := range strings.SplitSeq(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return errInvalidArgument
		}
	}
	return common.ValidateKey(key)
}

// hasWindowsAlias reports whether Windows would open the file of another key
// for this one: it drops dots and spaces at the end of a name, and a colon
// starts the name of a stream of the file.
func hasWindowsAlias(key string) bool {
	for segment := range strings.SplitSeq(key, "/") {
		if strings.Contains(segment, ":") || strings.TrimRight(segment, ". ") != segment {
			return true
		}
	}
	return false
}

// getObject serves GetObject and HeadObject.
func (h *Handler) getObject(req *request) error {
	return h.withStore(req, func(store common.Storage) error {
		return h.sendObject(req, store)
	})
}

// readAttempts is how often a get starts over when the object is replaced
// while it is opened.
const readAttempts = 5

func (h *Handler) sendObject(req *request, store common.Storage) error {
	for range readAttempts {
		md, err := store.GetMetadata(req.r.Context(), req.key)
		if err != nil {
			return err
		}
		if err := h.sendVersion(req, store, md); !errors.Is(err, errObjectChanged) {
			return err
		}
	}
	return errObjectChanged
}

// openVersion opens the object that md describes. Storage opens whatever is
// current, so the metadata is read again once the object is open: if it is
// still the same, so is the object. Otherwise the error is errObjectChanged.
func openVersion(ctx context.Context, store common.Storage, key string, md *common.Metadata) (_ io.ReadCloser, err error) {
	if md.ETag == "" {
		return nil, errNotImplemented // nothing tells two versions apart
	}
	object, err := store.GetWithContext(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = object.Close()
		}
	}()
	now, err := store.GetMetadata(ctx, key)
	if err != nil {
		return nil, err
	}
	if !sameVersion(md, now) {
		return nil, errObjectChanged
	}
	return object, nil
}

// sameVersion reports whether a and b describe the same version of an object.
func sameVersion(a, b *common.Metadata) bool {
	return a.ETag == b.ETag && a.Size == b.Size && a.LastModified.Equal(b.LastModified) &&
		a.ContentType == b.ContentType && a.ContentEncoding == b.ContentEncoding && maps.Equal(a.Custom, b.Custom)
}

// sendVersion answers with the object that md describes. errObjectChanged
// means that it was replaced before anything was sent.
func (h *Handler) sendVersion(req *request, store common.Storage, md *common.Metadata) error {
	ctx := req.r.Context()
	etag := opaqueTag(md.ETag)
	header := req.w.Header()
	if cond := req.r.Header.Values("If-Match"); len(cond) > 0 && !matchesTag(cond, etag, false) {
		return errPreconditionFailed
	}
	if cond := req.r.Header.Values("If-None-Match"); len(cond) > 0 && matchesTag(cond, etag, true) {
		setObjectHeaders(header, md)
		req.w.WriteHeader(http.StatusNotModified)
		return nil
	}
	encrypted := isEncrypted(md)
	part, err := requestedRange(req, md, encrypted)
	if err != nil {
		return err
	}

	status, length := http.StatusOK, md.Size
	if part != nil {
		status, length = http.StatusPartialContent, part.length
	}
	if encrypted {
		length = -1
	}
	var body io.Reader
	if req.r.Method != http.MethodHead {
		object, err := openVersion(ctx, store, req.key, md)
		if err != nil {
			return err
		}
		defer func() { _ = object.Close() }()
		body = &contextReader{ctx, object}
		if part != nil {
			// Storage has no ranged read.
			if _, err := io.CopyN(io.Discard, body, part.offset); err != nil {
				return fmt.Errorf("s3api: skip to the range: %w", err)
			}
		}
	}

	setObjectHeaders(header, md)
	setContentHeaders(header, md, encrypted)
	if length >= 0 {
		header.Set("Content-Length", strconv.FormatInt(length, 10))
	}
	if part != nil {
		header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", part.offset, part.offset+part.length-1, md.Size))
	}
	req.w.WriteHeader(status)
	if body == nil {
		return nil
	}
	if length < 0 {
		// The flush keeps net/http from adding a length of its own to a short
		// body. A writer that cannot flush sends the same bytes.
		_ = http.NewResponseController(req.w).Flush()
		_, err = io.Copy(req.w, body)
	} else {
		_, err = io.CopyN(req.w, body, length)
	}
	if err != nil {
		h.abort(req, err)
	}
	return nil
}

// abort ends a response whose body cannot be completed. It breaks the
// connection, since the client would otherwise take a body without a length
// for a complete one.
func (h *Handler) abort(req *request, err error) {
	h.logger.Error(req.r.Context(), "s3api: send object",
		adapters.Field{Key: "bucket", Value: req.bucket},
		adapters.Field{Key: "key", Value: req.key},
		errorField(err))
	h.auditRead(req, err)
	panic(http.ErrAbortHandler)
}

// contextReader stops reading once the request is over.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// deleteConditions are the headers of a conditional delete. They are refused:
// Storage has no conditional delete, and ignoring one would delete an object
// the client meant to keep.
var deleteConditions = []string{"If-Match", "X-Amz-If-Match-Last-Modified-Time", "X-Amz-If-Match-Size"}

func (h *Handler) deleteObject(req *request) error {
	for _, name := range deleteConditions {
		if req.r.Header.Get(name) != "" {
			return errNotImplemented
		}
	}
	return h.withStore(req, func(store common.Storage) error {
		if err := deleteKey(req, store); err != nil {
			return err
		}
		req.w.WriteHeader(http.StatusNoContent)
		return nil
	})
}

// deleteKey deletes the object that req names. One that does not exist counts
// as deleted.
func deleteKey(req *request, store common.Storage) error {
	err := store.DeleteWithContext(req.r.Context(), req.key)
	if errors.Is(err, common.ErrKeyNotFound) {
		return nil
	}
	return err
}

type deleteRequest struct {
	XMLName xml.Name   `xml:"Delete"`
	Quiet   bool       `xml:"Quiet"`
	Objects deleteList `xml:"Object"`
	Other   []struct{} `xml:",any"`
}

// deleteEntry names one object to delete. Any field but the key asks for a
// version or states a condition.
type deleteEntry struct {
	Key       *string    `xml:"Key"`
	VersionID *string    `xml:"VersionId"`
	Other     []struct{} `xml:",any"`
}

// deleteList stops the decoder at the largest number of keys.
type deleteList []deleteEntry

// UnmarshalXML implements xml.Unmarshaler for one element of the list.
func (l *deleteList) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	if len(*l) == maxDeleteKeys {
		return errMalformedXML
	}
	var entry deleteEntry
	if err := d.DecodeElement(&entry, &start); err != nil {
		return err
	}
	if entry.Key == nil {
		return errMalformedXML
	}
	*l = append(*l, entry)
	return nil
}

// parseDelete reads the document that names the objects to delete. Its body
// must be verified by the signature or by a checksum: a damaged one could name
// other objects.
func parseDelete(req *request) (*deleteRequest, error) {
	body, err := newVerifiedBody(req)
	switch {
	case err != nil:
		return nil, err
	case !req.signed && body.sum == nil:
		return nil, errInvalidChecksum
	case req.length > maxDeleteBody:
		return nil, errMalformedXML
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	var doc deleteRequest
	if err := decodeXML(data, &doc); err != nil {
		return nil, errMalformedXML
	}
	switch {
	case len(doc.Other) > 0:
		return nil, errNotImplemented
	case len(doc.Objects) == 0:
		return nil, errMalformedXML
	}
	return &doc, nil
}

type deletedKey struct {
	Key string `xml:"Key"`
}

type deleteError struct {
	Key       string  `xml:"Key"`
	VersionID *string `xml:"VersionId"`
	Code      string  `xml:"Code"`
	Message   string  `xml:"Message"`
}

type deleteBody struct {
	XMLName xml.Name      `xml:"DeleteResult"`
	Xmlns   string        `xml:"xmlns,attr"`
	Deleted []deletedKey  `xml:"Deleted"`
	Errors  []deleteError `xml:"Error"`
}

// deleteObjects deletes several objects. One that cannot be deleted is an entry
// of the answer and does not stop the others.
func (h *Handler) deleteObjects(req *request) error {
	if err := checkPartHeaders(req.r.Header); err != nil {
		return err
	}
	doc, err := parseDelete(req)
	if err != nil {
		return err
	}
	return h.withStore(req, func(store common.Storage) error {
		answer := deleteBody{Xmlns: s3Namespace}
		for _, entry := range doc.Objects {
			err := h.deleteEntry(req, store, &entry)
			switch {
			case errors.Is(err, common.ErrBucketNotFound):
				return err
			case err != nil:
				api := h.reportError(req.r, err, adapters.Field{Key: "key", Value: *entry.Key})
				answer.Errors = append(answer.Errors, deleteError{*entry.Key, entry.VersionID, api.code, api.message})
			case !doc.Quiet:
				answer.Deleted = append(answer.Deleted, deletedKey{*entry.Key})
			}
		}
		h.writeXML(req.w, req.r, http.StatusOK, answer)
		return nil
	})
}

// deleteEntry deletes one of several objects with the checks and the audit
// event of a DeleteObject call.
func (h *Handler) deleteEntry(req *request, store common.Storage, entry *deleteEntry) error {
	one := *req
	one.target = target{call: callDeleteObject, level: levelObject, bucket: req.bucket, key: *entry.Key}
	if err := h.authorize(&one); err != nil {
		return err
	}
	err := checkKey(one.key)
	if err == nil && (entry.VersionID != nil || len(entry.Other) > 0) {
		err = errNotImplemented
	}
	if err == nil {
		err = deleteKey(&one, store)
	}
	h.auditDelete(&one, err)
	return err
}
