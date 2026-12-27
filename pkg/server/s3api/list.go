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
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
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

// listQuery is what a ListObjectsV2 request asks for.
type listQuery struct {
	prefix     string
	delimiter  string
	maxKeys    int
	scope      []byte
	token      string // of the store
	fetchOwner bool
}

type listBody struct {
	XMLName        xml.Name     `xml:"ListBucketResult"`
	Xmlns          string       `xml:"xmlns,attr"`
	Name           string       `xml:"Name"`
	Prefix         string       `xml:"Prefix"`
	Delimiter      string       `xml:"Delimiter,omitempty"`
	MaxKeys        int          `xml:"MaxKeys"`
	KeyCount       int          `xml:"KeyCount"`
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

// parseListQuery reads the parameters of ListObjectsV2. One that is not served
// is refused, since ignoring it would give the client another listing than it
// asked for.
func parseListQuery(bucket string, query url.Values) (*listQuery, error) {
	switch {
	case !query.Has("list-type"):
		return nil, errNotImplemented // version 1
	case query.Get("list-type") != "2", query.Has("marker"):
		return nil, errInvalidArgument
	case query.Has("encoding-type"):
		return nil, errNotImplemented
	case query.Get("start-after") != "":
		// Storage does not promise that a listing can start after a key.
		return nil, errNotImplemented
	}
	q := &listQuery{
		prefix:    query.Get("prefix"),
		delimiter: query.Get("delimiter"),
		maxKeys:   server.MaxListLimit,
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
	case "true":
		q.fetchOwner = true
	default:
		return nil, errInvalidArgument
	}
	return q, nil
}

// listObjects serves ListObjectsV2.
func (h *Handler) listObjects(req *request) error {
	query := req.r.URL.Query()
	q, err := parseListQuery(req.bucket, query)
	if err != nil {
		return err
	}
	body := listBody{
		Xmlns: s3Namespace, Name: req.bucket, Prefix: q.prefix, Delimiter: q.delimiter,
		MaxKeys: q.maxKeys, Token: query.Get("continuation-token"),
	}
	err = h.withStore(req, func(store common.Storage) error {
		if q.maxKeys == 0 {
			return nil // to a store, zero means its default
		}
		page, err := store.ListWithOptions(req.r.Context(), &common.ListOptions{
			Prefix: q.prefix, Delimiter: q.delimiter, MaxResults: q.maxKeys, ContinueFrom: q.token,
		})
		if err != nil {
			return err
		}
		return body.add(page, q, req)
	})
	if err != nil {
		return err
	}
	h.writeXML(req.w, req.r, http.StatusOK, body)
	return nil
}

// add puts a page of the store into the answer.
func (b *listBody) add(page *common.ListResult, q *listQuery, req *request) error {
	var owner *ownerBody
	if q.fetchOwner {
		owner = &ownerBody{req.principal.ID, req.principal.Name}
	}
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
	b.KeyCount = len(b.Contents) + len(b.CommonPrefixes)
	b.IsTruncated = page.Truncated
	if page.Truncated {
		b.NextToken = wrapListToken(q.scope, page.NextToken)
	}
	return nil
}
