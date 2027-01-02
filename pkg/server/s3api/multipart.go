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
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	// maxCompleteBody bounds the document that completes an upload. It has
	// room for common.MaxParts parts, each with a tag and a checksum.
	maxCompleteBody = 4 << 20

	uploadChecksumHeader     = checksumPrefix + "Algorithm"
	uploadChecksumTypeHeader = checksumPrefix + "Type"

	// eventUploadAborted is the audit event of an aborted upload. No object
	// changes, so it is not one of the object events.
	eventUploadAborted auditlog.EventType = "MULTIPART_UPLOAD_ABORTED"
)

// withUploader runs fn on the store of the bucket that req names, if that
// store takes uploads in parts.
func (h *Handler) withUploader(req *request, fn func(common.Storage, common.MultipartUploader) error) error {
	return h.withStore(req, func(store common.Storage) error {
		uploader, ok := store.(common.MultipartUploader)
		if !ok {
			return errNotImplemented
		}
		return fn(store, uploader)
	})
}

type createUploadBody struct {
	XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
	Xmlns    string   `xml:"xmlns,attr"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	UploadID string   `xml:"UploadId"`
}

// checkUploadChecksum checks what a new upload says about the checksums of its
// parts. One over the whole object is refused, since nothing here computes it.
func checkUploadChecksum(header http.Header) error {
	for name, values := range header {
		if !strings.HasPrefix(name, checksumPrefix) {
			continue
		}
		for _, value := range values {
			switch name {
			case uploadChecksumHeader:
				if _, ok := checksums[http.CanonicalHeaderKey(checksumPrefix+value)]; !ok {
					return errNotImplemented
				}
			case uploadChecksumTypeHeader:
				if value != "COMPOSITE" {
					return errNotImplemented
				}
			default:
				return errNotImplemented
			}
		}
	}
	return nil
}

func (h *Handler) createUpload(req *request) error {
	header := req.r.Header
	if err := checkPutHeaders(header); err != nil {
		return err
	}
	if err := checkUploadChecksum(header); err != nil {
		return err
	}
	md, err := putMetadata(header)
	if err != nil {
		return err
	}
	return h.withUploader(req, func(_ common.Storage, uploader common.MultipartUploader) error {
		id, err := uploader.InitiateMultipartUpload(req.r.Context(), req.key, md)
		if err != nil {
			return err
		}
		if algorithm := header.Get(uploadChecksumHeader); algorithm != "" {
			req.w.Header().Set(uploadChecksumHeader, algorithm)
		}
		h.writeXML(req.w, req.r, http.StatusOK, createUploadBody{
			Xmlns: s3Namespace, Bucket: req.bucket, Key: req.key, UploadID: id,
		})
		return nil
	})
}

// checkPartHeaders checks the headers of a request for an upload that exists.
// The properties of the object were given when it began, so any that come now
// are refused.
func checkPartHeaders(header http.Header) error {
	for name := range header {
		if name == storageClassHeader || strings.HasPrefix(name, metaPrefix) {
			return errNotImplemented
		}
	}
	return checkPutHeaders(header)
}

func (h *Handler) uploadPart(req *request) error {
	if err := checkPartHeaders(req.r.Header); err != nil {
		return err
	}
	number, err := strconv.ParseUint(req.query.Get("partNumber"), 10, 31)
	if err != nil || number < 1 || number > common.MaxParts {
		return errInvalidArgument
	}
	body, err := h.newPutBody(req)
	if err != nil {
		return err
	}
	return h.withUploader(req, func(_ common.Storage, uploader common.MultipartUploader) error {
		part, err := uploader.UploadPart(req.r.Context(), req.key, req.query.Get("uploadId"),
			int(number), body, req.length) // #nosec G115 -- at most MaxParts
		if err = body.result(err); err != nil {
			return err
		}
		if etag := opaqueTag(part.ETag); etag != "" {
			req.w.Header().Set("ETag", `"`+etag+`"`)
		}
		body.setChecksum(req.w.Header())
		req.w.WriteHeader(http.StatusOK)
		return nil
	})
}

type completeRequest struct {
	XMLName xml.Name     `xml:"CompleteMultipartUpload"`
	Parts   completeList `xml:"Part"`
	Other   []struct{}   `xml:",any"`
}

// completePart names one part. A client may repeat the checksum of the part.
// It was verified when the part came in, and the tag says which part is meant;
// common.MultipartUploader has no place to compare it again.
type completePart struct {
	Number    *int       `xml:"PartNumber"`
	ETag      string     `xml:"ETag"`
	CRC32     string     `xml:"ChecksumCRC32"`
	CRC32C    string     `xml:"ChecksumCRC32C"`
	CRC64NVME string     `xml:"ChecksumCRC64NVME"`
	SHA256    string     `xml:"ChecksumSHA256"`
	SHA1      *string    `xml:"ChecksumSHA1"`
	MD5       *string    `xml:"ChecksumMD5"`
	Other     []struct{} `xml:",any"`
}

// completeList stops the decoder at the largest number of parts.
type completeList []common.CompletedPart

// UnmarshalXML implements xml.Unmarshaler for one element of the list.
func (l *completeList) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	if len(*l) == common.MaxParts {
		return errMalformedXML
	}
	var part completePart
	if err := d.DecodeElement(&part, &start); err != nil {
		return err
	}
	switch {
	case part.SHA1 != nil:
		return errWeakChecksum("ChecksumSHA1")
	case part.MD5 != nil:
		return errWeakChecksum("ChecksumMD5")
	case len(part.Other) > 0:
		return errNotImplemented
	}
	etag := opaqueTag(part.ETag)
	if part.Number == nil || etag == "" {
		return errMalformedXML
	}
	*l = append(*l, common.CompletedPart{PartNumber: *part.Number, ETag: etag})
	return nil
}

// parseComplete reads the document that completes an upload.
func parseComplete(body io.Reader) ([]common.CompletedPart, error) {
	data, err := io.ReadAll(io.LimitReader(body, maxCompleteBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCompleteBody {
		return nil, errMalformedXML
	}
	var doc completeRequest
	if err := decodeXML(data, &doc); err != nil {
		if api, ok := errors.AsType[*apiError](err); ok {
			return nil, api
		}
		return nil, errMalformedXML
	}
	switch {
	case len(doc.Other) > 0:
		return nil, errNotImplemented
	case len(doc.Parts) == 0:
		return nil, errMalformedXML
	}
	return doc.Parts, nil
}

type completeBody struct {
	XMLName  xml.Name `xml:"CompleteMultipartUploadResult"`
	Xmlns    string   `xml:"xmlns,attr"`
	Location string   `xml:"Location"`
	Bucket   string   `xml:"Bucket"`
	Key      string   `xml:"Key"`
	ETag     string   `xml:"ETag,omitempty"`
}

// completeUpload returns the size of the object, or 0 when it is not known.
func (h *Handler) completeUpload(req *request) (size int64, err error) {
	header := req.r.Header
	if err := checkPartHeaders(header); err != nil {
		return 0, err
	}
	for name := range header {
		if strings.HasPrefix(name, checksumPrefix) {
			return 0, errNotImplemented // over the whole object
		}
	}
	parts, err := parseComplete(req.body)
	if err != nil {
		return 0, err
	}
	err = h.withUploader(req, func(store common.Storage, uploader common.MultipartUploader) error {
		ctx := req.r.Context()
		if err := uploader.CompleteMultipartUpload(ctx, req.key, req.query.Get("uploadId"), parts); err != nil {
			return err
		}
		location := url.URL{Path: "/" + req.bucket + "/" + req.key}
		body := completeBody{Xmlns: s3Namespace, Location: location.EscapedPath(), Bucket: req.bucket, Key: req.key}
		if md := h.storedMetadata(ctx, store, req); md != nil {
			if etag := opaqueTag(md.ETag); etag != "" {
				body.ETag = `"` + etag + `"`
			}
			if !isEncrypted(md) {
				size = md.Size
			}
		}
		h.writeXML(req.w, req.r, http.StatusOK, body)
		return nil
	})
	return size, err
}

// abortConditions are the headers of a conditional abort, besides those of a
// conditional delete.
var abortConditions = append([]string{"X-Amz-If-Match-Initiated-Time"}, deleteConditions...)

func (h *Handler) abortUpload(req *request) error {
	for _, name := range abortConditions {
		if req.r.Header.Get(name) != "" {
			return errNotImplemented
		}
	}
	return h.withUploader(req, func(_ common.Storage, uploader common.MultipartUploader) error {
		err := uploader.AbortMultipartUpload(req.r.Context(), req.key, req.query.Get("uploadId"))
		if err != nil {
			return err
		}
		req.w.WriteHeader(http.StatusNoContent)
		return nil
	})
}

type listUploadsBody struct {
	XMLName      xml.Name       `xml:"ListMultipartUploadsResult"`
	Xmlns        string         `xml:"xmlns,attr"`
	Bucket       string         `xml:"Bucket"`
	Prefix       string         `xml:"Prefix"`
	EncodingType string         `xml:"EncodingType,omitempty"`
	IsTruncated  bool           `xml:"IsTruncated"`
	Uploads      []listedUpload `xml:"Upload"`
}

type listedUpload struct {
	Key       string `xml:"Key"`
	UploadID  string `xml:"UploadId"`
	Initiated string `xml:"Initiated,omitempty"`
}

// checkUploadsQuery refuses the parameters of ListMultipartUploads that are not
// served. The listing has no pages: common.MultipartUploader returns all
// uploads at once.
func checkUploadsQuery(query url.Values) error {
	if query.Has("max-uploads") {
		return errNotImplemented
	}
	for _, name := range []string{"delimiter", "key-marker", "upload-id-marker"} {
		if query.Get(name) != "" {
			return errNotImplemented
		}
	}
	return nil
}

// listUploads serves ListMultipartUploads. As with the objects of a listing,
// who may list the bucket sees the key of each upload in it.
func (h *Handler) listUploads(req *request) error {
	query := req.query
	if err := checkUploadsQuery(query); err != nil {
		return err
	}
	encoding, err := parseEncoding(query)
	if err != nil {
		return err
	}
	name := func(s string) string { return s }
	if encoding != "" {
		name = encodeURL
	}
	prefix := query.Get("prefix")
	body := listUploadsBody{Xmlns: s3Namespace, Bucket: req.bucket, Prefix: name(prefix), EncodingType: encoding}
	return h.withUploader(req, func(_ common.Storage, uploader common.MultipartUploader) error {
		uploads, err := uploader.ListMultipartUploads(req.r.Context(), prefix)
		if err != nil {
			return err
		}
		for _, info := range uploads {
			upload := listedUpload{Key: name(info.Key), UploadID: info.UploadID}
			if !info.Initiated.IsZero() {
				upload.Initiated = formatTime(info.Initiated)
			}
			body.Uploads = append(body.Uploads, upload)
		}
		h.writeXML(req.w, req.r, http.StatusOK, body)
		return nil
	})
}
