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

package rest

import (
	"net/http"
	"regexp"
	"slices"
	"testing"
)

// operation is one HTTP method on one path.
type operation struct {
	method string
	path   string
}

func (o operation) String() string { return o.method + " " + o.path }

// ginParam matches a gin path parameter: "*key" or ":key".
var ginParam = regexp.MustCompile(`/[*:]([^/]+)`)

// normalise writes the path parameters in the OpenAPI form, so "/objects/*key"
// and "/objects/{key}" are the same path.
func (o operation) normalise() operation {
	return operation{method: o.method, path: ginParam.ReplaceAllString(o.path, "/{$1}")}
}

// compareOperations returns the served operations that are not documented and
// the documented operations that are not served, both normalised and sorted.
func compareOperations(served, documented []operation) (undocumented, unserved []string) {
	return missingFrom(documented, served), missingFrom(served, documented)
}

// missingFrom returns the operations of want that have does not contain.
func missingFrom(have, want []operation) []string {
	known := make(map[operation]bool, len(have))
	for _, op := range have {
		known[op.normalise()] = true
	}
	var missing []string
	for _, op := range want {
		if n := op.normalise(); !known[n] {
			missing = append(missing, n.String())
		}
	}
	slices.Sort(missing)
	return missing
}

func TestOpenAPIMismatchIsReported(t *testing.T) {
	served := []operation{
		{http.MethodGet, "/objects"},
		{http.MethodGet, "/objects/*key"},
		{http.MethodDelete, "/policies/*id"},
		{http.MethodPost, "/extra/*id"},
	}
	documented := []operation{
		{http.MethodGet, "/objects"},
		{http.MethodGet, "/objects/{key}"},
		{http.MethodPut, "/objects/{key}"},
		{http.MethodDelete, "/policies/{id}"},
		{http.MethodGet, "/ghost/{key}"},
	}

	undocumented, unserved := compareOperations(served, documented)

	if want := []string{"POST /extra/{id}"}; !slices.Equal(undocumented, want) {
		t.Errorf("undocumented = %q, want %q", undocumented, want)
	}
	// PUT /objects/{key} differs from a served route only by its method.
	if want := []string{"GET /ghost/{key}", "PUT /objects/{key}"}; !slices.Equal(unserved, want) {
		t.Errorf("unserved = %q, want %q", unserved, want)
	}

	undocumented, unserved = compareOperations(served[:3], []operation{documented[0], documented[1], documented[3]})
	if len(undocumented) != 0 || len(unserved) != 0 {
		t.Errorf("equal sets: undocumented = %q, unserved = %q, want none", undocumented, unserved)
	}
}
