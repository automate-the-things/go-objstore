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

package surface

import "slices"

// RESTFile is the REST baseline's path from the repository root.
const RESTFile = "api/surface/rest-routes.txt"

// Route is one operation of the REST API. The path is the one that the router
// has: /objects/*key takes a key with slashes, and /objects/:key takes only
// one segment.
type Route struct{ Method, Path string }

// RESTGuard compares the operations that the REST server serves with
// RESTFile. An operation that is gone is an incompatible change, also when the
// OpenAPI document no longer has it either. So is another kind of parameter,
// which the OpenAPI document cannot show.
func RESTGuard(routes []Route) Guard {
	lines := make([]string, 0, len(routes))
	for _, r := range routes {
		lines = append(lines, r.Path+" "+r.Method)
	}
	slices.Sort(lines)
	g := LineGuard("REST API", RESTFile, slices.Compact(lines))
	g.Record = "go test -run TestRESTSurface ./pkg/server/rest -update"
	return g
}
