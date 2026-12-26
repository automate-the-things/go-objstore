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
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	openAPIFile = "../../../api/openapi/objstore.yaml"

	// apiPrefix is the versioned base path. The document names it as a server
	// URL, so its paths do not repeat it.
	apiPrefix = "/api/v1"
)

// Reasons why a served route is not an operation of its own in the document.
const (
	reasonAlias   = "unversioned alias of the /api/v1 route, kept for older clients"
	reasonSwagger = "serves the documentation itself, not part of the API"
)

// undocumentedRoutes are the served routes the document leaves out on purpose.
var undocumentedRoutes = map[operation]string{
	{http.MethodGet, "/swagger/*any"}: reasonSwagger,

	{http.MethodGet, "/metadata/*key"}:               reasonAlias,
	{http.MethodPut, "/metadata/*key"}:               reasonAlias,
	{http.MethodHead, "/exists/*key"}:                reasonAlias,
	{http.MethodGet, "/objects"}:                     reasonAlias,
	{http.MethodPut, "/objects/*key"}:                reasonAlias,
	{http.MethodGet, "/objects/*key"}:                reasonAlias,
	{http.MethodDelete, "/objects/*key"}:             reasonAlias,
	{http.MethodHead, "/objects/*key"}:               reasonAlias,
	{http.MethodPost, "/archive"}:                    reasonAlias,
	{http.MethodGet, "/policies"}:                    reasonAlias,
	{http.MethodPost, "/policies"}:                   reasonAlias,
	{http.MethodDelete, "/policies/*id"}:             reasonAlias,
	{http.MethodPost, "/policies/apply"}:             reasonAlias,
	{http.MethodPost, "/replication/policies"}:       reasonAlias,
	{http.MethodGet, "/replication/policies"}:        reasonAlias,
	{http.MethodGet, "/replication/policies/*id"}:    reasonAlias,
	{http.MethodDelete, "/replication/policies/*id"}: reasonAlias,
	{http.MethodPost, "/replication/trigger"}:        reasonAlias,
	{http.MethodGet, "/replication/status/*id"}:      reasonAlias,
}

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

// documentedOperations reads the operations of the OpenAPI document.
func documentedOperations(t *testing.T) []operation {
	t.Helper()
	data, err := os.ReadFile(openAPIFile)
	if err != nil {
		t.Fatalf("read the OpenAPI document: %v", err)
	}
	var doc struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse %s: %v", openAPIFile, err)
	}

	// A path item also holds keys that are not methods, such as parameters.
	methods := []string{
		http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete,
		http.MethodOptions, http.MethodHead, http.MethodPatch, http.MethodTrace,
	}
	var ops []operation
	for path, item := range doc.Paths {
		for key := range item {
			if method := strings.ToUpper(key); slices.Contains(methods, method) {
				ops = append(ops, operation{method, path})
			}
		}
	}
	if len(ops) == 0 {
		t.Fatalf("%s documents no operation", openAPIFile)
	}
	return ops
}

// TestOpenAPIMatchesRoutes compares the routes the server registers with the
// OpenAPI document. SetupRoutes registers every route, replication and metrics
// too, whatever the configuration is, so the default server has them all.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	routes := make(map[operation]bool)
	for _, r := range newRESTServer(t, DefaultServerConfig()).Router().Routes() {
		routes[operation{r.Method, r.Path}] = true
	}

	for op, reason := range undocumentedRoutes {
		if !routes[op] {
			t.Errorf("%s is in undocumentedRoutes but is not served; remove it from the list", op)
		}
		if reason == reasonAlias && !routes[operation{op.method, apiPrefix + op.path}] {
			t.Errorf("%s is listed as an alias but %s%s is not served", op, apiPrefix, op.path)
		}
	}

	var served []operation
	for op := range routes {
		if _, listed := undocumentedRoutes[op]; !listed {
			served = append(served, operation{op.method, strings.TrimPrefix(op.path, apiPrefix)})
		}
	}

	undocumented, unserved := compareOperations(served, documentedOperations(t))
	for _, op := range undocumented {
		t.Errorf("%s is served but is not in %s", op, openAPIFile)
	}
	for _, op := range unserved {
		t.Errorf("%s is in %s but is not served", op, openAPIFile)
	}
}
