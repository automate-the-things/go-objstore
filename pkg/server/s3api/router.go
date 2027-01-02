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
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jeremyhahn/go-objstore/pkg/server/s3api/sigv4"
)

// call is an S3 API call, by the name S3 gives it.
type call string

const (
	callListBuckets             call = "ListBuckets"
	callCreateBucket            call = "CreateBucket"
	callHeadBucket              call = "HeadBucket"
	callDeleteBucket            call = "DeleteBucket"
	callGetBucketLocation       call = "GetBucketLocation"
	callListObjects             call = "ListObjects"
	callListMultipartUploads    call = "ListMultipartUploads"
	callDeleteObjects           call = "DeleteObjects"
	callGetObject               call = "GetObject"
	callHeadObject              call = "HeadObject"
	callPutObject               call = "PutObject"
	callDeleteObject            call = "DeleteObject"
	callListParts               call = "ListParts"
	callCreateMultipartUpload   call = "CreateMultipartUpload"
	callUploadPart              call = "UploadPart"
	callCompleteMultipartUpload call = "CompleteMultipartUpload"
	callAbortMultipartUpload    call = "AbortMultipartUpload"

	// callUnknown is a request for a function this server does not have, and
	// callBadMethod one with a method its resource does not have.
	callUnknown   call = "Unknown"
	callBadMethod call = "BadMethod"
)

// level says what the path of a request names.
type level int

const (
	levelService level = iota
	levelBucket
	levelObject
)

// target is what a request asks for.
type target struct {
	call   call
	level  level
	bucket string
	key    string
}

// resource is the resource name an Authorizer sees.
func (t *target) resource() string {
	if t.level == levelObject {
		return t.bucket + "/" + t.key
	}
	return t.bucket
}

// route is one call: the method and level it has, the query parameters that
// select it and those it may carry besides.
type route struct {
	call   call
	method string
	level  level
	needs  []string
	allows []string
}

var routes = []route{
	{call: callListBuckets, method: http.MethodGet, level: levelService},

	{call: callCreateBucket, method: http.MethodPut, level: levelBucket},
	{call: callHeadBucket, method: http.MethodHead, level: levelBucket},
	{call: callDeleteBucket, method: http.MethodDelete, level: levelBucket},
	{call: callGetBucketLocation, method: http.MethodGet, level: levelBucket, needs: []string{"location"}},
	{call: callListMultipartUploads, method: http.MethodGet, level: levelBucket, needs: []string{"uploads"},
		allows: []string{"prefix", "delimiter", "encoding-type", "key-marker", "max-uploads", "upload-id-marker"}},
	{call: callListObjects, method: http.MethodGet, level: levelBucket,
		allows: []string{"list-type", "prefix", "delimiter", "encoding-type", "marker", "max-keys",
			"continuation-token", "start-after", "fetch-owner"}},
	{call: callDeleteObjects, method: http.MethodPost, level: levelBucket, needs: []string{"delete"}},

	{call: callListParts, method: http.MethodGet, level: levelObject, needs: []string{"uploadId"},
		allows: []string{"max-parts", "part-number-marker"}},
	{call: callGetObject, method: http.MethodGet, level: levelObject},
	{call: callHeadObject, method: http.MethodHead, level: levelObject},
	{call: callUploadPart, method: http.MethodPut, level: levelObject, needs: []string{"partNumber", "uploadId"}},
	{call: callPutObject, method: http.MethodPut, level: levelObject},
	{call: callCreateMultipartUpload, method: http.MethodPost, level: levelObject, needs: []string{"uploads"}},
	{call: callCompleteMultipartUpload, method: http.MethodPost, level: levelObject, needs: []string{"uploadId"}},
	{call: callAbortMultipartUpload, method: http.MethodDelete, level: levelObject, needs: []string{"uploadId"}},
	{call: callDeleteObject, method: http.MethodDelete, level: levelObject},
}

// commonQuery holds the parameters any call may carry: those of a presigned
// URL, which the verifier has checked, and those that only describe the
// client.
var commonQuery = []string{
	"X-Amz-Algorithm", "X-Amz-Credential", "X-Amz-Date", "X-Amz-Expires", "X-Amz-SignedHeaders",
	"X-Amz-Signature", "X-Amz-Content-Sha256", "X-Amz-Checksum-Mode", "X-Amz-User-Agent",
	"x-amz-user-agent", "x-id",
}

func (rt *route) matches(method string, lv level, query url.Values) bool {
	if rt.method != method || rt.level != lv {
		return false
	}
	for _, name := range rt.needs {
		if !query.Has(name) {
			return false
		}
	}
	for name := range query {
		if !slices.Contains(rt.needs, name) && !slices.Contains(rt.allows, name) &&
			!slices.Contains(commonQuery, name) {
			return false
		}
	}
	return true
}

// parseQuery reads the query of r as the verifier does. Each parameter of S3 has
// one value: of two, the signature does not say which one the client means.
func parseQuery(r *http.Request) (url.Values, error) {
	query, err := sigv4.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	for _, values := range query {
		if len(values) > 1 {
			return nil, errRepeatedParameter
		}
	}
	return query, nil
}

// parseTarget finds the call r makes. The path is used as it was signed,
// without cleaning. A request with a parameter its call does not know is never
// taken for the plain call.
func parseTarget(r *http.Request, query url.Values) target {
	var t target
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	t.bucket, t.key = bucket, key
	switch {
	case key != "":
		t.level = levelObject
	case bucket != "" || strings.HasPrefix(r.URL.Path, "//"):
		t.level = levelBucket
	}

	for i := range routes {
		if routes[i].matches(r.Method, t.level, query) {
			t.call = routes[i].call
			return t
		}
	}
	t.call = callBadMethod
	for name := range query {
		if !slices.Contains(commonQuery, name) {
			t.call = callUnknown
		}
	}
	return t
}
