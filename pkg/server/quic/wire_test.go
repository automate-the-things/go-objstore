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

package quic

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jeremyhahn/go-objstore/internal/surface"
	"github.com/jeremyhahn/go-objstore/internal/surface/wire"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

var updateSurface = flag.Bool("update", false, "write the baseline of the QUIC requests instead of comparing with it")

// The headers that tell a browser what a page may send.
const (
	allowMethods = "Access-Control-Allow-Methods"
	allowHeaders = "Access-Control-Allow-Headers"
)

var errWireRequest = errors.New("a request needs a method, a path and string values")

// wireRequests holds at least one request for each route. They are written out
// on purpose: a constant or a type of this package would follow a rename.
var wireRequests = []wire.Request{
	{Name: "put-object", Reaches: []string{"put"}, Document: `{"method":"PUT","path":"/objects/reports/2026.txt",
		"header":{"Content-Type":"text/plain","Content-Encoding":"identity","X-Meta-Owner":"finance"},"body":"annual report"}`},
	{Name: "get-object", Reaches: []string{"get"}, Document: `{"method":"GET","path":"/objects/reports/2026.txt"}`},
	{Name: "get-object-exists", Reaches: []string{"exists"}, Document: `{"method":"GET","path":"/objects/reports/2026.txt","query":{"exists":"true"}}`},
	{Name: "head-object", Reaches: []string{"get_metadata"}, Document: `{"method":"HEAD","path":"/objects/reports/2026.txt"}`},
	{Name: "patch-object", Reaches: []string{"update_metadata"}, Document: `{"method":"PATCH","path":"/objects/reports/2026.txt",
		"body":{"content_type":"text/plain","content_encoding":"identity","custom":{"owner":"finance"}}}`},
	{Name: "delete-object", Reaches: []string{"delete"}, Document: `{"method":"DELETE","path":"/objects/reports/2026.txt"}`},
	{Name: "list-objects", Reaches: []string{"list"}, Document: `{"method":"GET","path":"/objects",
		"query":{"prefix":"reports/","delimiter":"/","continue":"page-2","max":"25"}}`},
	{Name: "get-metadata", Reaches: []string{"get_metadata"}, Document: `{"method":"GET","path":"/metadata/reports/2026.txt"}`},
	{Name: "head-exists", Reaches: []string{"exists"}, Document: `{"method":"HEAD","path":"/exists/reports/2026.txt"}`},
	{Name: "archive", Reaches: []string{"configure", "archive"}, Document: `{"method":"POST","path":"/archive",
		"body":{"key":"reports/2026.txt","destination_type":"wire-destination","destination_settings":{"path":"/srv/archive"}}}`},
	{Name: "list-policies", Reaches: []string{"get_policies"}, Document: `{"method":"GET","path":"/policies","query":{"prefix":"reports/"}}`},
	{Name: "add-policy", Reaches: []string{"add_policy"}, Document: `{"method":"POST","path":"/policies",
		"body":{"id":"expire-reports","prefix":"reports/","retention_seconds":90,"action":"delete"}}`},
	{Name: "add-archive-policy", Reaches: []string{"configure", "add_policy"}, Document: `{"method":"POST","path":"/policies",
		"body":{"id":"archive-reports","prefix":"reports/","retention_seconds":90,"action":"archive",
		"destination_type":"wire-destination","destination_settings":{"path":"/srv/archive"}}}`},
	{Name: "delete-policy", Reaches: []string{"remove_policy"}, Document: `{"method":"DELETE","path":"/policies/expire-reports"}`},
	{Name: "apply-policies", Reaches: []string{"delete"}, Document: `{"method":"POST","path":"/policies/apply"}`},
	{Name: "list-replication-policies", Reaches: []string{"get_replication_policies"}, Document: `{"method":"GET","path":"/replication/policies"}`},
	{Name: "add-replication-policy", Reaches: []string{"add_replication_policy"}, Document: `{"method":"POST","path":"/replication/policies",
		"body":{"id":"copy-reports","source_backend":"local","source_settings":{"path":"/srv/source"},"source_prefix":"reports/",
		"destination_backend":"s3","destination_settings":{"bucket":"copies"},"check_interval":300,"enabled":true,
		"replication_mode":"opaque","encryption":{
		"backend":{"enabled":true,"provider":"noop","default_key":"backend-id"},
		"source":{"enabled":true,"provider":"noop","default_key":"source-id"},
		"destination":{"enabled":true,"provider":"noop","default_key":"destination-id"}}}}`},
	{Name: "get-replication-policy", Reaches: []string{"get_replication_policy"}, Document: `{"method":"GET","path":"/replication/policies/copy-reports"}`},
	{Name: "delete-replication-policy", Reaches: []string{"remove_replication_policy"}, Document: `{"method":"DELETE","path":"/replication/policies/copy-reports"}`},
	{Name: "trigger-replication", Reaches: []string{"sync"}, Document: `{"method":"POST","path":"/replication/trigger",
		"query":{"policy_id":"copy-reports","parallel":"true","worker_count":"4"}}`},
	{Name: "trigger-replication-all", Reaches: []string{"sync"}, Document: `{"method":"POST","path":"/replication/trigger"}`},
	{Name: "get-replication-status", Reaches: []string{"get_replication_status"}, Document: `{"method":"GET","path":"/replication/status/copy-reports"}`},
	{Name: "health", Document: `{"method":"GET","path":"/health"}`},
	// These two routes answer every method.
	{Name: "get-replication-status-head", Reaches: []string{"get_replication_status"}, Document: `{"method":"HEAD","path":"/replication/status/copy-reports"}`},
	{Name: "get-replication-status-post", Reaches: []string{"get_replication_status"}, Document: `{"method":"POST","path":"/replication/status/copy-reports"}`},
	{Name: "get-replication-status-put", Reaches: []string{"get_replication_status"}, Document: `{"method":"PUT","path":"/replication/status/copy-reports"}`},
	{Name: "get-replication-status-patch", Reaches: []string{"get_replication_status"}, Document: `{"method":"PATCH","path":"/replication/status/copy-reports"}`},
	{Name: "get-replication-status-delete", Reaches: []string{"get_replication_status"}, Document: `{"method":"DELETE","path":"/replication/status/copy-reports"}`},
	{Name: "health-head", Document: `{"method":"HEAD","path":"/health"}`},
	{Name: "health-post", Document: `{"method":"POST","path":"/health"}`},
	{Name: "health-put", Document: `{"method":"PUT","path":"/health"}`},
	{Name: "health-patch", Document: `{"method":"PATCH","path":"/health"}`},
	{Name: "health-delete", Document: `{"method":"DELETE","path":"/health"}`},
	{Name: "preflight", Document: `{"method":"OPTIONS","path":"/objects/reports/2026.txt",
		"header":{"Origin":"https://app.example.com","Access-Control-Request-Method":"PATCH","Access-Control-Request-Headers":"authorization"}}`},

	{Name: "refused-object", Document: `{"method":"GET","path":"/objects/missing"}`},
	{Name: "refused-exists", Document: `{"method":"HEAD","path":"/exists/missing"}`},
	{Name: "refused-policy", Document: `{"method":"GET","path":"/replication/policies/missing"}`},
	{Name: "refused-body", Document: `{"method":"POST","path":"/archive","body":"no JSON"}`},
	{Name: "refused-method", Document: `{"method":"DELETE","path":"/archive"}`},
	{Name: "refused-path", Document: `{"method":"GET","path":"/unknown"}`},
}

func wireHandler(t *testing.T, storage *wire.Storage) *Handler {
	t.Helper()
	return createHandlerWithStorage(t, storage, 1<<20, time.Minute, time.Minute,
		adapters.NewNoOpLogger(), adapters.NewNoOpAuthenticator())
}

// httpRequest builds the request a document describes: a method, a path, and
// optional query values, headers and a body.
func httpRequest(t *testing.T, document map[string]any) (*http.Request, error) {
	t.Helper()
	method, hasMethod := document["method"].(string)
	path, hasPath := document["path"].(string)
	if !hasMethod || !hasPath {
		return nil, errWireRequest
	}
	query, header := url.Values{}, http.Header{}
	for member, add := range map[string]func(name, value string){"query": query.Add, "header": header.Add} {
		values, _ := document[member].(map[string]any)
		for name, value := range values {
			text, ok := value.(string)
			if !ok {
				return nil, errWireRequest
			}
			add(name, text)
		}
	}
	var body string
	switch value := document["body"].(type) {
	case nil:
	case string:
		body = value
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		body = string(data)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header = header
	return r, nil
}

func httpTransport(t *testing.T, handler http.Handler) wire.Transport {
	t.Helper()
	return wire.Transport{
		Fields: []string{"query", "header", "body"},
		Varies: []string{"body.message", "text"},
		Send: func(document map[string]any) (wire.Reply, error) {
			r, err := httpRequest(t, document)
			if err != nil {
				return wire.Reply{}, err
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if r.Method == http.MethodHead {
				// The recorder keeps a body that the server never sends.
				w.Body.Reset()
			}
			return httpReply(w.Result(), isDownload(r))
		},
	}
}

// isDownload reports whether a request asks for the content of an object. That
// is the one answer that is not JSON.
func isDownload(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/objects/") && r.URL.Query().Get("exists") != "true"
}

// httpReply describes a response. The text of a refusal is for people, so it is
// kept apart from the bodies whose content counts. The content of an object can
// look like JSON, so a download is never read as JSON: each byte counts.
func httpReply(response *http.Response, download bool) (wire.Reply, error) {
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return wire.Reply{}, err
	}
	header := map[string]any{}
	for name := range response.Header {
		switch name {
		case allowMethods, allowHeaders:
			header[name] = allowed(name, response.Header.Values(name))
		default:
			header[name] = response.Header.Get(name)
		}
	}
	refused := response.StatusCode >= http.StatusBadRequest
	reply := map[string]any{"status": response.StatusCode, "header": header}
	switch {
	case download && !refused:
		reply["body"] = string(data)
	case len(data) == 0:
	case json.Valid(data) && utf8.Valid(data):
		reply["body"] = json.RawMessage(data)
	case refused:
		reply["text"] = string(data)
	default:
		reply["body"] = string(data)
	}
	return wire.Reply{Document: reply, Refused: refused}, nil
}

// allowed returns the methods or headers a CORS header names. Each one has its
// own line in the baseline, so a new one or another order is compatible and a
// removed one is not.
func allowed(name string, values []string) []string {
	tokens := strings.Split(strings.Join(values, ","), ",")
	for i, token := range tokens {
		tokens[i] = strings.TrimSpace(token)
		if name == allowHeaders {
			// The case of a header name has no meaning.
			tokens[i] = http.CanonicalHeaderKey(tokens[i])
		}
	}
	return tokens
}

func recordWire(t *testing.T, requests []wire.Request, wrap func(http.Handler) http.Handler) []string {
	t.Helper()
	storage := wire.NewStorage()
	lines, err := wire.Record(storage, httpTransport(t, wrap(wireHandler(t, storage))), requests)
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

func unchanged(handler http.Handler) http.Handler { return handler }

// TestWireSurface compares the requests and responses with
// api/surface/quic.txt.
func TestWireSurface(t *testing.T) {
	guard := surface.LineGuard("the QUIC requests", "api/surface/quic.txt", recordWire(t, wireRequests, unchanged))
	if err := guard.Run("../../..", *updateSurface); err != nil {
		t.Error(err)
	}
}

// TestWireRequestsAreComplete holds the requests to the routes in ServeHTTP and
// to the methods each route answers.
func TestWireRequestsAreComplete(t *testing.T) {
	recorded := map[string]bool{}
	var paths []string
	for _, request := range wireRequests {
		var document struct{ Method, Path string }
		if err := json.Unmarshal([]byte(request.Document), &document); err != nil {
			t.Fatal(err)
		}
		recorded[document.Method+" "+document.Path] = true
		if !strings.HasPrefix(request.Name, "refused-") && !slices.Contains(paths, document.Path) {
			paths = append(paths, document.Path)
		}
	}

	routes := servedRoutes(t)
	if len(routes) == 0 {
		t.Error("ServeHTTP names no route")
	}
	for _, route := range routes {
		if !slices.ContainsFunc(paths, func(path string) bool {
			return path == route || strings.HasSuffix(route, "/") && strings.HasPrefix(path, route)
		}) {
			t.Errorf("no request is recorded for the route %s", route)
		}
	}

	handler := wireHandler(t, wire.NewStorage())
	for _, path := range paths {
		for _, method := range []string{
			http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
		} {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody))
			if w.Code != http.StatusMethodNotAllowed && !recorded[method+" "+path] {
				t.Errorf("%s %s is answered with %d, but no request is recorded for it", method, path, w.Code)
			}
		}
		// Every route answers a preflight in the same way, and one is recorded.
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodOptions, path, http.NoBody))
		if w.Code != http.StatusOK {
			t.Errorf("OPTIONS %s is answered with %d, want %d", path, w.Code, http.StatusOK)
		}
	}
}

// TestWireMethodRemoved refuses one method on a route that answers all of them.
func TestWireMethodRemoved(t *testing.T) {
	recorded := recordWire(t, wireRequests, unchanged)
	for _, path := range []string{"/health", "/replication/status/copy-reports"} {
		for _, method := range []string{
			http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete,
		} {
			t.Run(method+path, func(t *testing.T) {
				requests := slices.Clone(wireRequests)
				for i := range requests {
					// The refused request does not reach the storage.
					if requests[i].Document == fmt.Sprintf(`{"method":%q,"path":%q}`, method, path) {
						requests[i].Reaches = nil
					}
				}
				lines := recordWire(t, requests, func(handler http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.Method == method && r.URL.Path == path {
							http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
							return
						}
						handler.ServeHTTP(w, r)
					})
				})
				if !surface.CompareLines(recorded, lines).Incompatible() {
					t.Errorf("the removal of %s %s is accepted", method, path)
				}
			})
		}
	}
}

// servedRoutes returns the paths ServeHTTP compares the request with.
func servedRoutes(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "handlers.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var routes []string
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != "ServeHTTP" {
			continue
		}
		ast.Inspect(function, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			if text, err := strconv.Unquote(literal.Value); err == nil && strings.HasPrefix(text, "/") {
				routes = append(routes, text)
			}
			return true
		})
	}
	return routes
}

// TestWireChanges renames a path or a field in the server and in the requests
// at once, as a change of the server together with its clients does.
func TestWireChanges(t *testing.T) {
	recorded := recordWire(t, wireRequests, unchanged)
	for _, tt := range []struct{ name, old, renamed string }{
		{"path", "/policies/apply", "/policies/run"},
		{"body field", `"destination_type":`, `"destination_kind":`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requests := slices.Clone(wireRequests)
			for i := range requests {
				requests[i].Document = strings.ReplaceAll(requests[i].Document, tt.old, tt.renamed)
			}
			lines := recordWire(t, requests, func(handler http.Handler) http.Handler {
				return renamedServer(t, handler, strings.NewReplacer(tt.renamed, tt.old))
			})
			if !surface.CompareLines(recorded, lines).Incompatible() {
				t.Errorf("the rename of %s to %s is accepted", tt.old, tt.renamed)
			}
		})
	}
}

// renamedServer stands in for a server that reads the new name.
func renamedServer(t *testing.T, handler http.Handler, names *strings.Replacer) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		r.URL.Path = names.Replace(r.URL.Path)
		body := names.Replace(string(data))
		r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		handler.ServeHTTP(w, r)
	})
}

// TestWireAllowedByCORS changes the methods and headers the server allows a
// browser to send.
func TestWireAllowedByCORS(t *testing.T) {
	recorded := recordWire(t, wireRequests, unchanged)
	for _, tt := range []struct {
		name, header, value string
		incompatible        bool
	}{
		{"method removed", allowMethods, "GET, PUT, DELETE, HEAD, POST, OPTIONS", true},
		{"header removed", allowHeaders, "Content-Type, Content-Length", true},
		{"method added in another order", allowMethods, "QUERY,OPTIONS,POST,PATCH,HEAD,DELETE,PUT,GET", false},
		{"header added in another order", allowHeaders, "authorization, range, content-length, content-type", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lines := recordWire(t, wireRequests, func(handler http.Handler) http.Handler {
				return headerServer(t, handler, tt.header, tt.value)
			})
			if slices.Equal(recorded, lines) {
				t.Errorf("%s: %s is not recorded", tt.header, tt.value)
			}
			if got := surface.CompareLines(recorded, lines).Incompatible(); got != tt.incompatible {
				t.Errorf("%s: %s is incompatible: %t, want %t", tt.header, tt.value, got, tt.incompatible)
			}
		})
	}
}

// headerServer stands in for a server that sends another value of a header.
func headerServer(t *testing.T, handler http.Handler, name, value string) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, r)
		maps.Copy(w.Header(), answer.Header())
		w.Header().Set(name, value)
		w.WriteHeader(answer.Code)
		// A status such as 204 allows no body, not even an empty one.
		if answer.Body.Len() == 0 {
			return
		}
		if _, err := w.Write(answer.Body.Bytes()); err != nil {
			t.Error(err)
		}
	})
}

// TestWireBodies answers a request with two bodies, or stores two. The baseline
// must tell a download from another one by each byte, and JSON by its content.
func TestWireBodies(t *testing.T) {
	const (
		object   = "/objects/reports/2026.txt"
		metadata = "/metadata/reports/2026.txt"
	)
	for _, tt := range []struct {
		name, method, path, one, other string
		same                           bool
	}{
		{"download in JSON quotes", http.MethodGet, object, `annual report`, `"annual report"`, false},
		{"download of JSON with a space", http.MethodGet, object, `{"a":1}`, `{"a": 1}`, false},
		{"download with a line end", http.MethodGet, object, "1", "1\n", false},
		{"download of bytes that are no text", http.MethodGet, object, "a\xff", "a\xfe", false},
		{"download of a replacement character", http.MethodGet, object, "a\xff", "a\ufffd", false},
		{"download without content", http.MethodGet, object, "annual report", "", false},
		{"upload of bytes that are no text", http.MethodPut, object, "a\xff", "a\xfe", false},
		{"JSON with a space", http.MethodGet, metadata, `{"size":1}`, `{ "size": 1 }`, true},
		{"JSON with a large number", http.MethodGet, metadata, `{"size":9007199254740993}`, `{"size":9007199254740992}`, false},
		{"JSON text that is no UTF-8", http.MethodGet, metadata, "{\"etag\":\"\xff\"}", "{\"etag\":\"\xfe\"}", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			record := func(body string) []string {
				replaced := false
				lines := recordWire(t, wireRequests, func(handler http.Handler) http.Handler {
					return bodyServer(t, handler, tt.method, tt.path, body, &replaced)
				})
				if !replaced {
					t.Fatalf("no request is recorded for %s %s", tt.method, tt.path)
				}
				return lines
			}
			one, other := record(tt.one), record(tt.other)
			if got := slices.Equal(one, other); got != tt.same {
				t.Errorf("the bodies %q and %q are recorded as the same: %t, want %t", tt.one, tt.other, got, tt.same)
			}
			if got := surface.CompareLines(one, other).Incompatible(); got == tt.same {
				t.Errorf("the change of %q to %q is incompatible: %t, want %t", tt.one, tt.other, got, !tt.same)
			}
		})
	}
}

// bodyServer stands in for a server that sends another body in its answers to
// one request, or that stores another body than an upload has.
func bodyServer(
	t *testing.T, handler http.Handler, method, path, body string, replaced *bool,
) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method || r.URL.Path != path || r.URL.RawQuery != "" {
			handler.ServeHTTP(w, r)
			return
		}
		*replaced = true
		if method == http.MethodPut {
			r.Body, r.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
			handler.ServeHTTP(w, r)
			return
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, r)
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		if _, err := io.WriteString(w, body); err != nil {
			t.Error(err)
		}
	})
}
