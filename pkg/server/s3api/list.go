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
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server"
)

// listTokenEncoding is strict, so that a token has one form only.
var listTokenEncoding = base64.RawURLEncoding.Strict()

// listScope identifies the listing a token belongs to. It is a digest because
// the prefix and the token of a store can each be as long as a key, and
// together they would not fit in server.MaxContinueTokenLength.
func listScope(bucket, prefix, delimiter string) []byte {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %q %q", bucket, prefix, delimiter))
	return sum[:]
}

// wrapListToken makes the token a client gets from that of a store.
func wrapListToken(scope []byte, token string) string {
	return listTokenEncoding.EncodeToString(append(bytes.Clone(scope), token...))
}

// unwrapListToken returns the store's token. It refuses one that was made for
// another listing.
func unwrapListToken(scope []byte, token string) (string, error) {
	if len(token) > server.MaxContinueTokenLength {
		return "", errInvalidArgument
	}
	data, err := listTokenEncoding.DecodeString(token)
	if err != nil {
		return "", errInvalidArgument
	}
	inner, ok := bytes.CutPrefix(data, scope)
	if !ok || len(inner) == 0 {
		return "", errInvalidArgument
	}
	return string(inner), nil
}

// encodingURL is the one encoding of a listing S3 has.
const encodingURL = "url"

// parseEncoding reads the encoding-type of a listing, empty when the request
// has none.
func parseEncoding(query url.Values) (string, error) {
	if query.Has("encoding-type") && query.Get("encoding-type") != encodingURL {
		return "", errInvalidArgument
	}
	return query.Get("encoding-type"), nil
}

// urlEncoding turns the form encoding of net/url into that of S3, which is the
// one of the canonical path of a signature.
var urlEncoding = strings.NewReplacer("+", "%20", "%2F", "/")

// encodeURL encodes a name for a listing with encoding-type=url.
func encodeURL(name string) string {
	return urlEncoding.Replace(url.QueryEscape(name))
}

// listQuery is what a ListObjects or a ListObjectsV2 request asks for.
type listQuery struct {
	version1   bool
	prefix     string
	delimiter  string
	encoding   string
	maxKeys    int
	scope      []byte
	after      string // the marker of version 1, the start-after of version 2
	byKey      bool   // whether the store's tokens must be keys
	token      string // of the store
	fetchOwner bool
}

// from returns where the store starts the page. A token goes on with a listing
// that began after the start-after, so it wins.
func (q *listQuery) from() string { return cmp.Or(q.token, q.after) }

// listBody is the answer of both versions. A nil field is not in the version
// that was asked for.
type listBody struct {
	XMLName        xml.Name     `xml:"ListBucketResult"`
	Xmlns          string       `xml:"xmlns,attr"`
	Name           string       `xml:"Name"`
	Prefix         string       `xml:"Prefix"`
	Delimiter      string       `xml:"Delimiter,omitempty"`
	EncodingType   string       `xml:"EncodingType,omitempty"`
	MaxKeys        int          `xml:"MaxKeys"`
	KeyCount       *int         `xml:"KeyCount"`
	Marker         *string      `xml:"Marker"`
	NextMarker     string       `xml:"NextMarker,omitempty"`
	StartAfter     string       `xml:"StartAfter,omitempty"`
	IsTruncated    bool         `xml:"IsTruncated"`
	Token          string       `xml:"ContinuationToken,omitempty"`
	NextToken      string       `xml:"NextContinuationToken,omitempty"`
	Contents       []listObject `xml:"Contents"`
	CommonPrefixes []listPrefix `xml:"CommonPrefixes"`
}

// listObject describes one object. What the store does not tell is left out.
type listObject struct {
	Key          string     `xml:"Key"`
	LastModified string     `xml:"LastModified,omitempty"`
	ETag         string     `xml:"ETag,omitempty"`
	Size         *int64     `xml:"Size,omitempty"`
	Owner        *ownerBody `xml:"Owner,omitempty"`
}

type listPrefix struct {
	Prefix string `xml:"Prefix"`
}

// parseListQuery reads the parameters of ListObjects, which has no list-type,
// and of ListObjectsV2. One that belongs to the other version is refused, since
// ignoring it would give the client another listing than it asked for.
func parseListQuery(bucket string, query url.Values) (*listQuery, error) {
	q := &listQuery{
		version1:  !query.Has("list-type"),
		prefix:    query.Get("prefix"),
		delimiter: query.Get("delimiter"),
		maxKeys:   server.MaxListLimit,
	}
	after, foreign := "start-after", []string{"marker"}
	if q.version1 {
		after, foreign = "marker", []string{"continuation-token", "start-after", "fetch-owner"}
	} else if query.Get("list-type") != "2" {
		return nil, errInvalidArgument
	}
	if slices.ContainsFunc(foreign, query.Has) {
		return nil, errInvalidArgument
	}
	if q.after = query.Get(after); len(q.after) > server.MaxKeyLength {
		return nil, errInvalidArgument
	}
	// The client names the key to start after, even if that is empty, or gets
	// one to go on with.
	q.byKey = q.version1 || query.Has(after)
	var err error
	if q.encoding, err = parseEncoding(query); err != nil {
		return nil, err
	}
	q.scope = listScope(bucket, q.prefix, q.delimiter)
	if query.Has("continuation-token") {
		token, err := unwrapListToken(q.scope, query.Get("continuation-token"))
		if err != nil {
			return nil, err
		}
		q.token = token
	}
	if query.Has("max-keys") {
		n, err := strconv.ParseUint(query.Get("max-keys"), 10, 31)
		if err != nil {
			return nil, errInvalidArgument
		}
		q.maxKeys = int(min(n, server.MaxListLimit)) // #nosec G115 -- at most MaxListLimit
	}
	switch query.Get("fetch-owner") {
	case "", "false":
		q.fetchOwner = q.version1 // which always names the owner
	case "true":
		q.fetchOwner = true
	default:
		return nil, errInvalidArgument
	}
	return q, nil
}

// listObjects serves ListObjects and ListObjectsV2.
func (h *Handler) listObjects(req *request) error {
	q, err := parseListQuery(req.bucket, req.query)
	if err != nil {
		return err
	}
	var owner *ownerBody
	if q.fetchOwner {
		if owner, err = h.ownerOf(req); err != nil {
			return err
		}
	}
	body := listBody{
		Xmlns: s3Namespace, Name: req.bucket, Prefix: q.prefix, Delimiter: q.delimiter,
		MaxKeys: q.maxKeys, Token: req.query.Get("continuation-token"),
	}
	err = h.withStore(req, func(store common.Storage) error {
		if q.byKey {
			if lister, ok := store.(common.KeyTokenLister); !ok || !lister.KeyTokens() {
				return errNotImplemented
			}
		}
		if q.maxKeys == 0 {
			return nil // to a store, zero means its default
		}
		page, err := store.ListWithOptions(req.r.Context(), &common.ListOptions{
			Prefix: q.prefix, Delimiter: q.delimiter, MaxResults: q.maxKeys, ContinueFrom: q.from(),
		})
		if err != nil {
			return err
		}
		return body.add(page, q, owner)
	})
	if err != nil {
		return err
	}
	if q.version1 {
		body.Marker = &q.after
	} else {
		count := len(body.Contents) + len(body.CommonPrefixes)
		body.KeyCount, body.StartAfter = &count, q.after
	}
	if q.encoding != "" {
		body.encode(q.encoding)
	}
	h.writeXML(req.w, req.r, http.StatusOK, body)
	return nil
}

// encode encodes each name in the answer. A continuation token is none: its
// form is safe in XML.
func (b *listBody) encode(encoding string) {
	b.EncodingType = encoding
	for _, name := range []*string{&b.Prefix, &b.Delimiter, &b.NextMarker, &b.StartAfter} {
		*name = encodeURL(*name)
	}
	if b.Marker != nil {
		marker := encodeURL(*b.Marker)
		b.Marker = &marker
	}
	for i := range b.Contents {
		b.Contents[i].Key = encodeURL(b.Contents[i].Key)
	}
	for i := range b.CommonPrefixes {
		b.CommonPrefixes[i].Prefix = encodeURL(b.CommonPrefixes[i].Prefix)
	}
}

// add puts a page of the store into the answer. owner is nil when the client
// did not ask for it.
func (b *listBody) add(page *common.ListResult, q *listQuery, owner *ownerBody) error {
	for _, info := range page.Objects {
		// A store that serves the delimiter returns this key as a common
		// prefix; one that does not may ignore it without an error.
		if q.delimiter != "" && strings.Contains(strings.TrimPrefix(info.Key, q.prefix), q.delimiter) {
			return errNotImplemented
		}
		object := listObject{Key: info.Key, Owner: owner}
		if md := info.Metadata; md != nil {
			if !md.LastModified.IsZero() {
				object.LastModified = formatTime(md.LastModified)
			}
			if etag := opaqueTag(md.ETag); etag != "" {
				object.ETag = `"` + etag + `"`
			}
			// The recorded size of an encrypted object is that of its
			// ciphertext, not of what a get returns.
			if !isEncrypted(md) {
				object.Size = &md.Size
			}
		}
		b.Contents = append(b.Contents, object)
	}
	for _, prefix := range page.CommonPrefixes {
		b.CommonPrefixes = append(b.CommonPrefixes, listPrefix{prefix})
	}
	b.IsTruncated = page.Truncated
	switch {
	case !page.Truncated:
	case q.version1:
		b.NextMarker = page.NextToken
	default:
		b.NextToken = wrapListToken(q.scope, page.NextToken)
	}
	return nil
}
