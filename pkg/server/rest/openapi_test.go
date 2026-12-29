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
	"context"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.yaml.in/yaml/v3"

	"github.com/jeremyhahn/go-objstore/internal/surface"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const openAPIFile = "../../../api/openapi/objstore.yaml"

var updateSurface = flag.Bool("update", false, "write the list of the served operations instead of comparing with it")

// undocumentedRoutes are the served routes the document leaves out on purpose,
// each with the reason.
var undocumentedRoutes = map[operation]string{
	{http.MethodGet, "/swagger/*any"}: "serves the documentation itself, not part of the API",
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

// openAPIServers is the list of servers that a document, a path or an operation
// can have. The nearest one counts, and an empty one stands for the root.
type openAPIServers struct {
	Servers []openAPIServer `yaml:"servers"`
}

type openAPIServer struct {
	URL string `yaml:"url"`
}

// documentedOperations returns the operations of an OpenAPI document, once for
// each server that offers it. The paths start with the path of the server.
func documentedOperations(data []byte) ([]operation, error) {
	var doc struct {
		openAPIServers `yaml:",inline"`

		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}

	// A path item also holds keys that are not methods, such as parameters.
	methods := []string{
		http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete,
		http.MethodOptions, http.MethodHead, http.MethodPatch, http.MethodTrace,
	}
	var ops []operation
	for path, item := range doc.Paths {
		servers := doc.openAPIServers
		if own, ok := item["servers"]; ok {
			if err := own.Decode(&servers.Servers); err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
		}
		for key, node := range item {
			method := strings.ToUpper(key)
			if !slices.Contains(methods, method) {
				continue
			}
			at := servers
			if err := node.Decode(&at); err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, path, err)
			}
			if len(at.Servers) == 0 {
				at.Servers = []openAPIServer{{URL: "/"}}
			}
			for _, server := range at.Servers {
				base, err := url.Parse(server.URL)
				if err != nil {
					return nil, fmt.Errorf("%s %s: %w", method, path, err)
				}
				ops = append(ops, operation{method, strings.TrimSuffix(base.Path, "/") + path})
			}
		}
	}
	return ops, nil
}

// TestOpenAPIEffectivePaths covers the servers of the document, of a path and
// of an operation.
// TestOpenAPIDefaultServer covers the documents without a server. OpenAPI
// offers their operations at the root.
func TestOpenAPIDefaultServer(t *testing.T) {
	for _, tt := range []struct{ name, document, path, operation string }{
		{name: "omitted"},
		{name: "empty in the document", document: "servers: []"},
		{name: "null in the document", document: "servers:"},
		{name: "empty in the path", document: "servers: [{url: /api/v1}]", path: "servers: []"},
		{name: "empty in the operation", document: "servers: [{url: /api/v1}]", operation: "servers: []"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := documentedOperations(fmt.Appendf(nil, `
%s
paths:
  /objects:
    %s
    get: {%s}
`, tt.document, tt.path, tt.operation))
			if err != nil {
				t.Fatal(err)
			}
			if want := []operation{{http.MethodGet, "/objects"}}; !slices.Equal(got, want) {
				t.Fatalf("got %q, want %q", got, want)
			}
			undocumented, unserved := compareOperations([]operation{{http.MethodGet, "/health"}}, got)
			if !slices.Equal(undocumented, []string{"GET /health"}) || !slices.Equal(unserved, []string{"GET /objects"}) {
				t.Errorf("undocumented = %q, unserved = %q, want GET /health and GET /objects", undocumented, unserved)
			}
		})
	}
}

func TestOpenAPIEffectivePaths(t *testing.T) {
	const doc = `
servers:
  - url: http://localhost:8080
  - url: http://localhost:8080/api/v1
paths:
  /objects:
    parameters: []
    get: {}
    put:
      servers: [{url: /api/v2/}]
  /health:
    servers: [{url: "http://localhost:8080/"}]
    get: {}
`
	got, err := documentedOperations([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	want := []operation{
		{http.MethodGet, "/objects"},
		{http.MethodGet, "/api/v1/objects"},
		{http.MethodPut, "/api/v2/objects"},
		{http.MethodGet, "/health"},
	}
	if undocumented, unserved := compareOperations(want, got); len(got) != len(want) || len(undocumented)+len(unserved) != 0 {
		t.Errorf("got %q, want %q", got, want)
	}

	// Without its own server the root-only path is offered under /api/v1 too.
	got, err = documentedOperations([]byte(strings.Replace(doc, `    servers: [{url: "http://localhost:8080/"}]`, "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if _, unserved := compareOperations(want, got); !slices.Equal(unserved, []string{"GET /api/v1/health"}) {
		t.Errorf("unserved = %q, want GET /api/v1/health", unserved)
	}
}

// servedOperations returns the operations of the server without the
// undocumented ones. SetupRoutes registers every route, replication and
// metrics too, whatever the configuration is, so the default server has them
// all.
func servedOperations(t *testing.T) []operation {
	t.Helper()
	routes := make(map[operation]bool)
	for _, r := range newRESTServer(t, DefaultServerConfig()).Router().Routes() {
		routes[operation{r.Method, r.Path}] = true
	}

	for op := range undocumentedRoutes {
		if !routes[op] {
			t.Errorf("%s is in undocumentedRoutes but is not served; remove it from the list", op)
		}
	}

	var served []operation
	for op := range routes {
		if _, listed := undocumentedRoutes[op]; !listed {
			served = append(served, op)
		}
	}
	return served
}

// TestRESTSurface compares the operations of the server with their committed
// list, and under the freeze with the list of the main branch. The comparison
// with the OpenAPI document cannot see an operation that is removed from both.
func TestRESTSurface(t *testing.T) {
	if err := restGuard(servedOperations(t)).Run("../../..", *updateSurface); err != nil {
		t.Error(err)
	}
}

// restGuard keeps the paths as gin has them. In the OpenAPI form "*key", which
// takes slashes, and ":key", which does not, are the same.
func restGuard(served []operation) surface.Guard {
	routes := make([]surface.Route, 0, len(served))
	for _, op := range served {
		routes = append(routes, surface.Route{Method: op.method, Path: op.path})
	}
	return surface.RESTGuard(routes)
}

// TestRESTSurfaceParameterKind serves the metadata of keys without a slash
// only. The OpenAPI document still matches, so the list must refuse it.
func TestRESTSurfaceParameterKind(t *testing.T) {
	const catchAll, segment = "/metadata/*key", "/metadata/:key"
	served := servedOperations(t)
	i := slices.Index(served, operation{http.MethodGet, catchAll})
	if i < 0 {
		t.Fatalf("GET %s is not served", catchAll)
	}
	served[i].path = segment
	err := restGuard(served).Run("../../..", false)
	if err == nil {
		t.Fatalf("no error for %s instead of %s", segment, catchAll)
	}
	for _, line := range []string{catchAll + " GET", segment + " GET"} {
		if !strings.Contains(err.Error(), line) {
			t.Errorf("got %v, want an error that names %q", err, line)
		}
	}
}

// TestOpenAPIMatchesRoutes compares the routes the server registers with the
// OpenAPI document.
// TestOpenAPIObjectHeaders compares the headers that GET and HEAD send for an
// object with every field set with the headers the document lists for them.
func TestOpenAPIObjectHeaders(t *testing.T) {
	data, err := os.ReadFile(openAPIFile)
	if err != nil {
		t.Fatal(err)
	}
	type answers struct {
		Responses map[string]struct {
			Headers map[string]yaml.Node `yaml:"headers"`
		} `yaml:"responses"`
	}
	var doc struct {
		Paths map[string]struct {
			Get  answers `yaml:"get"`
			Head answers `yaml:"head"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%s: %v", openAPIFile, err)
	}

	storage := NewMockStorage()
	handler := newTestHandler(t, storage)
	if err := storage.PutWithMetadata(t.Context(), "test.txt", strings.NewReader("test content"), &common.Metadata{
		ContentType:     "text/plain",
		ContentEncoding: "gzip",
		Custom:          map[string]string{"author": "me"},
	}); err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.GET("/objects/*key", handler.GetObject)
	router.HEAD("/objects/*key", handler.HeadObject)

	object := doc.Paths["/objects/{key}"]
	for method, listed := range map[string]answers{http.MethodGet: object.Get, http.MethodHead: object.Head} {
		t.Run(method, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(method, "/objects/test.txt", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
			}
			var documented []string
			for name := range listed.Responses["200"].Headers {
				documented = append(documented, http.CanonicalHeaderKey(name))
			}
			slices.Sort(documented)
			if sent := slices.Sorted(maps.Keys(w.Header())); !slices.Equal(sent, documented) {
				t.Errorf("sent headers = %q, documented = %q", sent, documented)
			}
		})
	}
}

// TestOpenAPIListLimits sends values at and beyond the limits of the page size.
// A value that the document allows must be answered, and one that it does not
// allow refused. A higher value than the cap counts as the cap.
func TestOpenAPIListLimits(t *testing.T) {
	data, err := os.ReadFile(openAPIFile)
	if err != nil {
		t.Fatal(err)
	}
	type parameter struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
		Schema      struct {
			Minimum *int `yaml:"minimum"`
			Maximum *int `yaml:"maximum"`
		} `yaml:"schema"`
	}
	var doc struct {
		Paths map[string]struct {
			Get struct {
				Parameters []parameter `yaml:"parameters"`
			} `yaml:"get"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("%s: %v", openAPIFile, err)
	}

	storage := NewMockStorage()
	asked := 0
	storage.listFunc = func(_ context.Context, opts *common.ListOptions) (*common.ListResult, error) {
		asked = opts.MaxResults
		return &common.ListResult{}, nil
	}
	router := gin.New()
	router.GET("/objects", newTestHandler(t, storage).ListObjects)

	for _, name := range []string{"limit", "max_results"} {
		index := slices.IndexFunc(doc.Paths["/objects"].Get.Parameters, func(p parameter) bool { return p.Name == name })
		if index < 0 {
			t.Errorf("no parameter %s", name)
			continue
		}
		documented := doc.Paths["/objects"].Get.Parameters[index]
		if limit := strconv.Itoa(MaxListLimit); !strings.Contains(documented.Description, "counts as "+limit) {
			t.Errorf("the description of %s does not name the cap %s", name, limit)
		}
		for value, want := range map[int]int{
			-1: -1, 0: 0, 1: 1, MaxListLimit: MaxListLimit, MaxListLimit + 1: MaxListLimit, 50 * MaxListLimit: MaxListLimit,
		} {
			t.Run(fmt.Sprintf("%s=%d", name, value), func(t *testing.T) {
				asked = -1
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/objects?%s=%d", name, value), nil))
				low, high := documented.Schema.Minimum, documented.Schema.Maximum
				allowed := (low == nil || value >= *low) && (high == nil || value <= *high)
				if served := w.Code == http.StatusOK; served != allowed {
					t.Errorf("status = %d, but the document allows the value: %t", w.Code, allowed)
				}
				if asked != want {
					t.Errorf("page size = %d, want %d", asked, want)
				}
			})
		}
	}
}

func TestOpenAPIMatchesRoutes(t *testing.T) {
	served := servedOperations(t)
	data, err := os.ReadFile(openAPIFile)
	if err != nil {
		t.Fatal(err)
	}
	documented, err := documentedOperations(data)
	if err != nil {
		t.Fatalf("%s: %v", openAPIFile, err)
	}
	if len(documented) == 0 {
		t.Fatalf("%s documents no operation", openAPIFile)
	}
	undocumented, unserved := compareOperations(served, documented)
	for _, op := range undocumented {
		t.Errorf("%s is served but is not in %s", op, openAPIFile)
	}
	for _, op := range unserved {
		t.Errorf("%s is in %s but is not served", op, openAPIFile)
	}
}
