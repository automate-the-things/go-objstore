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

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

// permission returns the action and the resource an Authorizer decides on for
// a request. This is the only place that maps a call to an action.
func permission(method string, t *target) (action, resource string) {
	resource = t.resource()
	switch t.call {
	case callListBuckets:
		return adapters.ActionList, adapters.ResourceObject
	case callListObjects, callListMultipartUploads, callListParts:
		return adapters.ActionList, resource
	case callHeadBucket, callGetBucketLocation, callGetObject, callHeadObject:
		return adapters.ActionRead, resource
	case callPutObject, callCreateMultipartUpload, callUploadPart, callCompleteMultipartUpload,
		callAbortMultipartUpload:
		return adapters.ActionWrite, resource
	case callDeleteObject, callDeleteObjects:
		return adapters.ActionDelete, resource
	case callCreateBucket, callDeleteBucket:
		return adapters.ActionAdmin, resource
	case callUnknown, callBadMethod:
		// Refused in any case. The action only decides who learns that the
		// function is missing, and who is just denied.
		if method == http.MethodGet || method == http.MethodHead {
			if t.level == levelService {
				resource = adapters.ResourceObject
			}
			return adapters.ActionRead, resource
		}
	}
	return adapters.ActionAdmin, resource
}

// authorize asks the Authorizer about a request. Any error of it is a denial.
func (h *Handler) authorize(req *request) error {
	if req.principal == nil {
		h.auditRefusal(req, "authorization denied: no principal")
		return errAccessDenied
	}
	action, resource := permission(req.r.Method, &req.target)
	if err := h.authorizer.Authorize(req.r.Context(), req.principal, action, resource); err != nil {
		h.auditRefusal(req, "authorization denied: "+err.Error())
		return errAccessDenied
	}
	return nil
}
