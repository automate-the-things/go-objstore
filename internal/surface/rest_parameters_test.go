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

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

const restSource = "pkg/server/rest"

var (
	errRESTForm = errors.New("the REST server has a form the reader does not know")
	// documentedParameter matches the line of a parameter and the one of a
	// response header.
	documentedParameter = regexp.MustCompile(`^(/\S*\.[a-z]+)(?:\.(query|header):(\S+) (?:required-)?parameter|\.responses\.\w+\.header:(\S+) header)(?: |$)`)
	// restRouteID matches a parameter in the path of a gin route.
	restRouteID = regexp.MustCompile(`[*:](\w+)`)
	// restCalls has the methods of gin.Context that take the name of a
	// parameter, with the location of that name.
	restCalls = map[string]string{
		"Query": "query:", "DefaultQuery": "query:", "GetQuery": "query:", "GetHeader": "header:", "Header": "response:",
	}
	// restUnread has the ways to a parameter that hide its name.
	restUnread = []string{
		"QueryArray", "GetQueryArray", "QueryMap", "GetQueryMap", "Bind", "BindQuery", "BindHeader", "ShouldBind",
		"ShouldBindQuery", "ShouldBindHeader", "ShouldBindWith", "MustBindWith", "BindWith",
	}
)

// restReader finds what each handler of the REST server reads and sets.
type restReader struct {
	// functions holds the functions of the package, and its methods as
	// "Handler.Name".
	functions map[string]*ast.FuncDecl
	// uses holds "query:name", "header:name" and "response:name" by function.
	uses map[string][]string
}

func restFail(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRESTForm, fmt.Sprintf(format, args...))
}

// restParameters lists the parameters that each operation reads and the
// response headers that it sets, as "/objects.get.query:prefix". The routes
// connect a handler with its operations. What a handler calls in the package
// counts for the handler.
func restParameters(fsys fs.FS) ([]string, error) {
	files, err := fs.Glob(fsys, restSource+"/*.go")
	if err != nil {
		return nil, err
	}
	r := &restReader{functions: map[string]*ast.FuncDecl{}, uses: map[string][]string{}}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, source, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range parsed.Decls {
			if f, ok := d.(*ast.FuncDecl); ok && f.Body != nil {
				if receiver := restReceiver(f); receiver != "" {
					r.functions[receiver+"."+f.Name.Name] = f
				} else {
					r.functions[f.Name.Name] = f
				}
			}
		}
	}
	routes, err := r.routes()
	if err != nil {
		return nil, err
	}
	var lines []string
	for operation, handler := range routes {
		found := map[string]bool{}
		if err := r.reach(handler, map[string]bool{}, found); err != nil {
			return nil, err
		}
		for use := range found {
			// The media types of the request body stand for its Content-Type.
			if use != "header:Content-Type" {
				lines = append(lines, operation+"."+use)
			}
		}
	}
	slices.Sort(lines)
	return lines, nil
}

// restReceiver returns the type that f is a method of.
func restReceiver(f *ast.FuncDecl) string {
	if f.Recv == nil {
		return ""
	}
	kind := f.Recv.List[0].Type
	if pointer, ok := kind.(*ast.StarExpr); ok {
		kind = pointer.X
	}
	if name, ok := kind.(*ast.Ident); ok {
		return name.Name
	}
	return "?"
}

func restText(e ast.Expr) (string, bool) {
	literal, ok := e.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(literal.Value)
	return text, err == nil
}

// routes returns the handler of each operation. A route with the prefix of the
// API version and the one without it are the same operation of the document.
func (r *restReader) routes() (map[string]string, error) {
	setup := r.functions["SetupRoutes"]
	if setup == nil {
		return nil, restFail("it has no SetupRoutes")
	}
	routes, groups := map[string]string{}, map[string]string{"router": ""}
	var err error
	ast.Inspect(setup.Body, func(n ast.Node) bool {
		if set, ok := n.(*ast.AssignStmt); ok && len(set.Lhs) == 1 && len(set.Rhs) == 1 {
			name, isName := set.Lhs[0].(*ast.Ident)
			if on, method, args := restCall(set.Rhs[0]); isName && method == "Group" && len(args) == 1 {
				if text, ok := restText(args[0]); ok {
					groups[name.Name] = groups[on] + text
				}
			}
		}
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		on, method, args := restCall(e)
		if !slices.Contains([]string{"GET", "PUT", "POST", "DELETE", "HEAD", "PATCH", "OPTIONS", "Any", "Handle", "Match"}, method) {
			return true
		}
		prefix, known := groups[on]
		if len(args) != 2 || !known || method == "Any" || method == "Handle" || method == "Match" {
			err = errors.Join(err, restFail("a route of %s with %s", on, method))
			return true
		}
		text, isText := restText(args[0])
		if !isText {
			err = errors.Join(err, restFail("a route of %s without a path", on))
			return true
		}
		handler, isHandler := args[1].(*ast.SelectorExpr)
		if !isHandler {
			return true // the documentation and the metrics come from other packages
		}
		route := restRouteID.ReplaceAllString(strings.TrimPrefix(prefix+text, "/api/v1"), "{$1}")
		operation, name := route+"."+strings.ToLower(method), "Handler."+handler.Sel.Name
		if other, twice := routes[operation]; twice && other != name || r.functions[name] == nil {
			err = errors.Join(err, restFail("%s has the handlers %q and %q", operation, other, name))
		}
		routes[operation] = name
		return true
	})
	if err == nil && len(routes) == 0 {
		err = restFail("it has no route")
	}
	return routes, err
}

// restCall splits the call of a method: the name before it, its own name and
// its arguments.
func restCall(e ast.Expr) (on, method string, args []ast.Expr) {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return "", "", nil
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", "", nil
	}
	if name, ok := selector.X.(*ast.Ident); ok {
		on = name.Name
	}
	return on, selector.Sel.Name, call.Args
}

// reach adds to found what the function name uses, and what the functions of
// the package that it names use.
func (r *restReader) reach(name string, seen, found map[string]bool) error {
	f := r.functions[name]
	if f == nil || seen[name] {
		return nil
	}
	seen[name] = true
	receiver := ""
	if f.Recv != nil && len(f.Recv.List[0].Names) == 1 {
		receiver = f.Recv.List[0].Names[0].Name
	}
	var err error
	ast.Inspect(f.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			_, method, args := restCall(n)
			if slices.Contains(restUnread, method) {
				err = errors.Join(err, restFail("%s calls %s", name, method))
			}
			if location := restCalls[method]; location != "" && len(args) > 0 {
				text, ok := restText(args[0])
				if !ok {
					err = errors.Join(err, restFail("%s calls %s without the text of a name", name, method))
				}
				found[location+openAPIName(text)] = true
			}
		case *ast.SelectorExpr:
			if on, ok := n.X.(*ast.Ident); ok && receiver != "" && on.Name == receiver {
				err = errors.Join(err, r.reach(restReceiver(f)+"."+n.Sel.Name, seen, found))
			}
			// The headers and the URL of the request, and the headers of the
			// response, beside the methods of the context.
			on, ok := n.X.(*ast.SelectorExpr)
			if ok && (on.Sel.Name == "Request" && (n.Sel.Name == "Header" || n.Sel.Name == "URL") ||
				on.Sel.Name == "Writer" && n.Sel.Name == "Header") {
				err = errors.Join(err, restFail("%s uses %s.%s", name, on.Sel.Name, n.Sel.Name))
			}
			// The name after the dot is not a function of this package.
			ast.Inspect(n.X, func(inner ast.Node) bool {
				if id, ok := inner.(*ast.Ident); ok {
					err = errors.Join(err, r.reach(id.Name, seen, found))
				}
				return true
			})
		case *ast.Ident:
			err = errors.Join(err, r.reach(n.Name, seen, found))
		}
		return true
	})
	return err
}

// documentedParameters lists the lines of the baseline in the form of
// restParameters.
func documentedParameters(baseline string) []string {
	var lines []string
	for line := range strings.Lines(baseline) {
		m := documentedParameter.FindStringSubmatch(strings.TrimSpace(line))
		switch {
		case m == nil:
		case m[4] != "":
			lines = append(lines, m[1]+".response:"+m[4])
		default:
			lines = append(lines, m[1]+"."+m[2]+":"+m[3])
		}
	}
	slices.Sort(lines)
	return slices.Compact(lines)
}

// compareRESTParameters returns the differences between the parameters of the
// handlers and those of the document, one text each.
func compareRESTParameters(served, documented []string) []string {
	var differences []string
	for _, line := range served {
		if !slices.Contains(documented, line) {
			differences = append(differences, line+" is served and not documented")
		}
	}
	for _, line := range documented {
		if !slices.Contains(served, line) {
			differences = append(differences, line+" is documented and not served")
		}
	}
	return differences
}

// The parameters and headers of the handlers are the ones of the document, for
// each operation on its own.
func TestRESTParameters(t *testing.T) {
	baseline, err := fs.ReadFile(repoRoot(), OpenAPIFile)
	if err != nil {
		t.Fatal(err)
	}
	served, err := restParameters(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	for _, location := range []string{".query:", ".header:", ".response:"} {
		if !slices.ContainsFunc(served, func(line string) bool { return strings.Contains(line, location) }) {
			t.Errorf("no handler has a line with %q", location)
		}
	}
	for _, difference := range compareRESTParameters(served, documentedParameters(string(baseline))) {
		t.Error(difference)
	}
}

// restWith returns the source of the REST server with a changed file.
func restWith(t *testing.T, file, old, text string) fstest.MapFS {
	t.Helper()
	files, err := fs.Glob(repoRoot(), restSource+"/*.go")
	if err != nil {
		t.Fatal(err)
	}
	changed := fstest.MapFS{}
	for _, name := range files {
		data, err := fs.ReadFile(repoRoot(), name)
		if err != nil {
			t.Fatal(err)
		}
		if path.Base(name) == file {
			if !strings.Contains(string(data), old) {
				t.Fatalf("%s does not hold %q", file, old)
			}
			data = []byte(strings.ReplaceAll(string(data), old, text))
		}
		changed[name] = &fstest.MapFile{Data: data}
	}
	return changed
}

func TestRESTParameterChanges(t *testing.T) {
	data, err := fs.ReadFile(repoRoot(), OpenAPIFile)
	if err != nil {
		t.Fatal(err)
	}
	baseline := string(data)
	const policies = "func (h *Handler) GetPolicies(c *gin.Context) {\n"
	const removal = "func (h *Handler) RemovePolicy(c *gin.Context) {\n"
	for _, tc := range []struct{ name, file, old, text, line, want string }{
		{
			name: "documented for another operation only", line: "/policies.get.query:prefix parameter string\n",
			want: "/policies.get.query:prefix is served and not documented",
		},
		{
			name: "header of another operation only", line: "/objects/{key}.head.responses.200.header:ETag header string\n",
			want: "/objects/{key}.head.response:ETag is served and not documented",
		},
		{
			name: "no longer read", file: "handlers.go", old: `c.Query("delimiter")`, text: `""`,
			want: "/objects.get.query:delimiter is documented and not served",
		},
		{
			name: "read by a handler without it", file: "handlers.go", old: removal, text: removal + "\t_ = c.Query(\"prefix\")\n",
			want: "/policies/{id}.delete.query:prefix is served and not documented",
		},
		{
			name: "read with a default", file: "handlers.go", old: policies, text: policies + "\t_ = c.DefaultQuery(\"limit\", \"1\")\n",
			want: "/policies.get.query:limit is served and not documented",
		},
		{
			name: "header no longer set", file: "handlers.go", old: "\tsetObjectHeaders(c, metadata)\n", text: "",
			want: "/objects/{key}.get.response:Last-Modified is documented and not served",
		},
		{
			name: "handler of another route", file: "routes.go", old: "handler.GetReplicationPolicies)", text: "handler.ListObjects)",
			want: "/replication/policies.get.query:prefix is served and not documented",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(baseline, tc.line) {
				t.Fatalf("the baseline does not hold %q", tc.line)
			}
			served, err := restParameters(restWith(t, tc.file, tc.old, tc.text))
			if err != nil {
				t.Fatal(err)
			}
			differences := compareRESTParameters(served, documentedParameters(strings.Replace(baseline, tc.line, "", 1)))
			if !slices.Contains(differences, tc.want) {
				t.Errorf("differences %q, want %q", differences, tc.want)
			}
		})
	}
}

func TestRESTParametersUnreadable(t *testing.T) {
	const policies = "func (h *Handler) GetPolicies(c *gin.Context) {\n"
	for _, tc := range []struct{ name, file, old, text string }{
		{"name in a variable", "handlers.go", policies, policies + "\t_ = c.Query(name)\n"},
		{"query of the URL", "handlers.go", policies, policies + "\t_ = c.Request.URL.Query().Get(\"prefix\")\n"},
		{"header of the request", "handlers.go", policies, policies + "\t_ = c.Request.Header.Get(\"X-Name\")\n"},
		{"header of the writer", "handlers.go", policies, policies + "\tc.Writer.Header().Set(\"X-Name\", \"\")\n"},
		{"query in a struct", "handlers.go", policies, policies + "\t_ = c.ShouldBindQuery(&v)\n"},
		{"route for every method", "routes.go", `router.GET("/policies", `, `router.Any("/policies", `},
		{"route without a literal path", "routes.go", `router.GET("/policies", `, `router.GET(policies, `},
		{"two handlers of an operation", "routes.go", `router.GET("/policies", handler.GetPolicies)`, `router.GET("/policies", handler.ListObjects)`},
		{"no routes", "routes.go", "func SetupRoutes(", "func Routes("},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lines, err := restParameters(restWith(t, tc.file, tc.old, tc.text))
			if err == nil {
				t.Fatalf("it is read as %q", lines)
			}
			wantErr(t, err, errRESTForm.Error())
		})
	}
}
