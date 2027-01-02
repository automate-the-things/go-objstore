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

// Package putauth holds the rule by which the servers choose the storage call of
// a put.
package putauth

import (
	"context"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

// MayOverwrite reports whether a put to resource may replace an object. The
// servers use it to choose the storage call of a put: the plain put when it is
// true, objstore.PutIfAbsent when it is false. It never permits a put by itself;
// the caller must already have authorized adapters.ActionWrite (the transport
// gate does that).
//
// A nil authorizer allows everything, matching the servers' NoOpAuthorizer
// default. An authorizer that fails counts as a refusal, so the put can still
// only create.
func MayOverwrite(ctx context.Context, authz adapters.Authorizer, principal *adapters.Principal, resource string) bool {
	return authz == nil || authz.Authorize(ctx, principal, adapters.ActionOverwrite, resource) == nil
}
