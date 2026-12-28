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

// Package policyrequest holds the checks the servers make on a lifecycle policy
// request before it acts, and the error logger every server gives to a manual
// policy pass.
package policyrequest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// ErrNamesBucket refuses a lifecycle policy request that names a bucket. The
// policy calls reach only the store the server is bound to: a bucket that is
// dropped would put the rule on the objects of another store.
var ErrNamesBucket = fmt.Errorf("%w: a lifecycle policy request cannot name a bucket", common.ErrInvalidArgument)

// ErrMalformed refuses a lifecycle policy request whose body is not one JSON
// object, or is larger than maxBody.
var ErrMalformed = fmt.Errorf("%w: the body of a lifecycle policy request must be one JSON object of at most 1 MiB", common.ErrInvalidArgument)

// ErrQueryMalformed refuses a lifecycle policy request whose query cannot be
// decoded: the part that is lost could name a bucket.
var ErrQueryMalformed = fmt.Errorf("%w: the query of a lifecycle policy request cannot be decoded", common.ErrInvalidArgument)

// maxBody is the largest body of a lifecycle policy request that is accepted,
// 1 MiB, also when the server sets no limit or a higher one. For the Unix socket
// the body is the params of the request, for MCP the arguments of the tool, for
// gRPC the encoded message that adds a policy.
const maxBody = 1 << 20

// RefuseSize refuses a lifecycle policy request whose body has more than maxBody
// bytes, with an error that wraps ErrMalformed and an *http.MaxBytesError.
func RefuseSize(size int) error {
	if size > maxBody {
		return fmt.Errorf("%w: %w", ErrMalformed, &http.MaxBytesError{Limit: maxBody})
	}
	return nil
}

// RefuseBucket returns ErrNamesBucket when the JSON object of a lifecycle policy
// request names a bucket, or has more than one bucket entry. A single null or
// empty name names none. An empty body is accepted. Any other body that is not
// one JSON object, null among them, is refused with ErrMalformed. A body over
// maxBody is refused with the error of RefuseSize before it is decoded.
func RefuseBucket(body []byte) error {
	if err := RefuseSize(len(body)); err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var request *struct {
		Bucket bucketEntry `json:"bucket"`
	}
	// A null body decodes without an error and leaves the pointer nil.
	if err := json.Unmarshal(body, &request); err != nil || request == nil {
		return ErrMalformed
	}
	if request.Bucket.refused {
		return ErrNamesBucket
	}
	return nil
}

// bucketEntry is the bucket entry of a policy request. encoding/json decodes
// each entry of a repeated name in turn, so a later one hides none before it.
type bucketEntry struct {
	seen, refused bool
}

// UnmarshalJSON implements json.Unmarshaler.
func (b *bucketEntry) UnmarshalJSON(data []byte) error {
	var name any
	if err := json.Unmarshal(data, &name); err != nil {
		return err
	}
	b.refused = b.seen || RefuseBucketName(name) != nil
	b.seen = true
	return nil
}

// RefuseBucketName is RefuseBucket for a decoded bucket value.
func RefuseBucketName(bucket any) error {
	if bucket != nil && bucket != "" {
		return ErrNamesBucket
	}
	return nil
}

// RefuseBucketRequest is RefuseBucket for an HTTP request, which can
// name the bucket in its query or in its body, whatever its method is. A query
// that cannot be decoded is refused with ErrQueryMalformed. A body over
// maxBody, or over a lower limit the caller has set with
// http.MaxBytesReader, gives an *http.MaxBytesError. An accepted body can be
// read again.
func RefuseBucketRequest(r *http.Request) error {
	// r.URL.Query() would drop a pair it cannot decode.
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ErrQueryMalformed
	}
	// A repeated parameter is refused whatever its values are.
	if len(query["bucket"]) > 1 {
		return ErrNamesBucket
	}
	if err := RefuseBucketName(query.Get("bucket")); err != nil {
		return err
	}
	if r.Body == nil {
		return nil
	}
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrMalformed, err)
	}
	r.Body = struct {
		io.Reader
		io.Closer
	}{bytes.NewReader(body), r.Body}
	return RefuseBucket(body)
}
