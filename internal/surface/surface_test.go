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
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/server/mcp"
)

var (
	errNoFormatEntry = errors.New("backup format without an entry")
	errNoFormat      = errors.New("the backup module has no version constant")
)

func repoRoot() fs.FS { return os.DirFS("../..") }

func mustLoad(t *testing.T) *List {
	t.Helper()
	l, err := Load(repoRoot(), ListFile)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func mustSpecRow(t *testing.T) string {
	t.Helper()
	spec, err := fs.ReadFile(repoRoot(), "docs/SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	row, err := SpecRow(string(spec))
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func mustVersion(t *testing.T) string {
	t.Helper()
	v, err := Source{File: "VERSION"}.Read(repoRoot())
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// wantErr fails unless err is set and its text holds want.
func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one with %q", want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("error %q does not hold %q", err, want)
	}
}

// TestMCPResultFields changes one answer of the real server and compares it
// with the committed baseline.
func TestMCPResultFields(t *testing.T) {
	ask, err := startMCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(objstore.Reset)
	policy := func(answer map[string]any) map[string]any {
		return answer["policies"].([]any)[0].(map[string]any)
	}
	for _, tc := range []struct {
		name, tool, result string
		change             func(answer map[string]any)
		want               error
		line               string
	}{
		{
			"unchanged", "objstore_health", "result",
			func(map[string]any) {}, nil, "",
		},
		{
			"another value", "objstore_health", "result",
			func(a map[string]any) { a["version"] = "9.9.9" }, nil, "",
		},
		{
			"field removed", "objstore_health", "result",
			func(a map[string]any) { delete(a, "version") }, errIncompatible, "objstore_health.result.version field string",
		},
		{
			"another type", "objstore_put", "result",
			func(a map[string]any) { a["size"] = "13" }, errIncompatible, "objstore_put.result.size field string",
		},
		{
			"field of a list element removed", "objstore_get_policies", "result",
			func(a map[string]any) { delete(policy(a), "action") }, errIncompatible, "objstore_get_policies.result.policies[].action field string",
		},
		{
			"field of the second answer removed", "objstore_apply_policies", "result-without-policies",
			func(a map[string]any) { delete(a, "message") }, errIncompatible, "objstore_apply_policies.result-without-policies.message field string",
		},
		{
			"field added", "objstore_health", "result",
			func(a map[string]any) { a["uptime"] = 1 }, errUnrecorded, "objstore_health.result.uptime field number",
		},
		{
			"null", "objstore_health", "result",
			func(a map[string]any) { a["version"] = nil }, errNoType, "objstore_health.result.version",
		},
		{
			"empty list", "objstore_list", "result",
			func(a map[string]any) { a["keys"] = []string{} }, errNoType, "objstore_list.result.keys",
		},
		{
			"elements of two types", "objstore_list", "result",
			func(a map[string]any) { a["keys"] = []any{"a", 1} }, errListedTwice, "objstore_list.result.keys[]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := mcpGuard(func(call mcpCall) (string, error) {
				text, err := ask(call)
				if err != nil || call.tool != tc.tool || call.result != tc.result {
					return text, err
				}
				var answer map[string]any
				if err := json.Unmarshal([]byte(text), &answer); err != nil {
					return "", err
				}
				tc.change(answer)
				changed, err := json.Marshal(answer)
				return string(changed), err
			})
			if err == nil {
				err = g.Run("../..", false)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				wantErr(t, err, tc.line)
			}
		})
	}
}

// TestMCPAnswers covers a tool without a call and answers of another form.
func TestMCPAnswers(t *testing.T) {
	health := []mcp.Tool{{Name: "objstore_health"}}
	answer := func(text string, err error) askTool {
		return func(mcpCall) (string, error) { return text, err }
	}
	_, err := mcpResults([]mcp.Tool{{Name: "objstore_new"}}, answer("{}", nil))
	wantErr(t, err, "objstore_new: "+errNoCall.Error())
	_, err = mcpResults(health, answer("", errName))
	wantErr(t, err, "tool objstore_health: "+errName.Error())
	_, err = mcpResults(health, answer("healthy", nil))
	wantErr(t, err, "tool objstore_health: answer")

	item := map[string]any{"type": "text", "text": "{}"}
	if text, err := answerText(map[string]any{"content": []any{item}}); err != nil || text != "{}" {
		t.Errorf("got %q and %v, want the text", text, err)
	}
	for _, content := range [][]any{nil, {item, item}, {map[string]any{"type": "image", "text": "{}"}}} {
		_, err := answerText(map[string]any{"content": content})
		wantErr(t, err, errToolAnswer.Error())
	}
	_, err = answerText(map[string]any{"content": []any{item}, "isError": true})
	wantErr(t, err, "isError")
	_, err = answerText(func() {})
	wantErr(t, err, "unsupported type")
}

func TestSurfacesListed(t *testing.T) {
	row := mustSpecRow(t)
	if err := CheckListed(mustLoad(t), repoRoot(), row); err != nil {
		t.Fatal(err)
	}

	// Each case breaks the real list in one way that must be refused.
	tests := []struct {
		name   string
		change func(l *List)
		row    string
		want   string
	}{
		{"missing source file", func(l *List) { l.Surfaces[0].VersionSource.File = "no/such/file" }, row, "no/such/file"},
		{"missing second source", func(l *List) { l.Surfaces[0].AlsoIn = []Source{{File: "no/such/file"}} }, row, "no/such/file"},
		{"missing constant", func(l *List) {
			l.Surfaces[0].VersionSource = Source{File: "backup/pkg/repo/repo.go", Constant: "noSuchConstant"}
		}, row, "noSuchConstant"},
		{"name used twice", func(l *List) { l.Surfaces[1].Name = l.Surfaces[0].Name }, row, "used twice"},
		{"unknown kind", func(l *List) { l.Surfaces[0].Kind = "other" }, row, "unknown kind"},
		{"no rule", func(l *List) { l.Surfaces[0].AfterFreeze = "" }, row, "compatibility rule"},
		{"implicit version without a note", func(l *List) {
			l.Surfaces[0].VersionSource = Source{File: "VERSION", Pattern: ".", Implicit: "1"}
		}, row, "needs a note"},
		{"baseline outside the repository", func(l *List) { l.Surfaces[0].Baseline = "../x" }, row, "baseline"},
		{"surface the SPEC does not name", func(l *List) { l.Surfaces[0].Spec = "telnet service" }, row, "does not name"},
		{"new surface in the SPEC", func(*List) {}, strings.Replace(row, "the OpenAPI document,", "the OpenAPI document, the GraphQL schema,", 1), "GraphQL"},
		{"row without a list", func(*List) {}, specRowPrefix, specListStart},
		{"list without an end", func(*List) {}, specListStart + " REST", "no end"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := mustLoad(t)
			tt.change(l)
			wantErr(t, CheckListed(l, repoRoot(), tt.row), tt.want)
		})
	}

	for _, spec := range []string{"`Storage` interface", "REST", "MCP", "client SDKs", "replication changelog", backupSpec} {
		t.Run("no entry for "+spec, func(t *testing.T) {
			l := mustLoad(t)
			l.Surfaces = slices.DeleteFunc(l.Surfaces, func(s Surface) bool { return s.Spec == spec })
			wantErr(t, CheckListed(l, repoRoot(), row), "without an entry")
		})
	}
}

// backupSpec is the text of the SPEC row that stands for all backup formats.
const backupSpec = "backup-agent snapshots"

// checkBackupFormats finds the version constants of the backup module. Each one
// versions a stored form of its own, so each needs its own entry in the list.
func checkBackupFormats(l *List, fsys fs.FS) error {
	var errs []error
	found := 0
	err := fs.WalkDir(fsys, "backup", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, constant := range versionConstants(file) {
			found++
			if !slices.ContainsFunc(l.Surfaces, func(s Surface) bool {
				return s.Spec == backupSpec && s.VersionSource.File == name && s.VersionSource.Constant == constant
			}) {
				errs = append(errs, fmt.Errorf("%w: %s in %s", errNoFormatEntry, constant, name))
			}
		}
		return nil
	})
	if found == 0 {
		errs = append(errs, errNoFormat)
	}
	return errors.Join(append(errs, err)...)
}

// versionConstants returns the package-level constants of a file that hold a
// version number.
func versionConstants(file *ast.File) []string {
	var names []string
	for _, declaration := range file.Decls {
		group, ok := declaration.(*ast.GenDecl)
		if !ok || group.Tok != token.CONST {
			continue
		}
		for _, spec := range group.Specs {
			constant, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range constant.Names {
				if !strings.HasSuffix(strings.ToLower(name.Name), "version") || i >= len(constant.Values) {
					continue
				}
				if value, ok := constant.Values[i].(*ast.BasicLit); ok && value.Kind == token.INT {
					names = append(names, name.Name)
				}
			}
		}
	}
	return names
}

// TestBackupFormatsListed removes the entry of one backup format at a time. The
// other entries have the same SPEC text and must not stand in for it.
func TestBackupFormatsListed(t *testing.T) {
	t.Parallel()
	list := mustLoad(t)
	if err := checkBackupFormats(list, repoRoot()); err != nil {
		t.Fatal(err)
	}
	for i, removed := range list.Surfaces {
		if removed.Spec != backupSpec {
			continue
		}
		t.Run("no entry for "+removed.Name, func(t *testing.T) {
			t.Parallel()
			l := mustLoad(t)
			l.Surfaces = slices.Delete(l.Surfaces, i, i+1)
			err := checkBackupFormats(l, repoRoot())
			wantErr(t, err, removed.VersionSource.Constant+" in "+removed.VersionSource.File)
		})
	}
	wantErr(t, checkBackupFormats(list, fstest.MapFS{"backup/a.go": {Data: []byte("package a\n")}}), errNoFormat.Error())
}

// TestSDKsListed proves that every SDK needs its own entry.
func TestSDKsListed(t *testing.T) {
	dirs, err := fs.ReadDir(repoRoot(), sdkDir)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		found++
		name := sdkNamePrefix + dir.Name()
		t.Run("no entry "+name, func(t *testing.T) {
			l := mustLoad(t)
			l.Surfaces = slices.DeleteFunc(l.Surfaces, func(s Surface) bool { return s.Name == name })
			wantErr(t, CheckListed(l, repoRoot(), mustSpecRow(t)), sdkDir+"/"+dir.Name()+" has no entry named")
		})
	}
	if found == 0 {
		t.Fatalf("%s has no directory", sdkDir)
	}

	for _, tc := range []struct {
		name   string
		change func(s *Surface)
		want   string
	}{
		{"no directory", func(s *Surface) { s.Name = "sdk-cobol" }, `"sdk-cobol": an SDK's name`},
		{"source of another SDK", func(s *Surface) { s.VersionSource = Source{File: "api/sdks/go/version.go", Constant: "Version"} }, "not in the SDK's directory " + sdkDir + "/ruby"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := mustLoad(t)
			i := slices.IndexFunc(l.Surfaces, func(s Surface) bool { return s.Name == "sdk-ruby" })
			tc.change(&l.Surfaces[i])
			wantErr(t, CheckListed(l, repoRoot(), mustSpecRow(t)), tc.want)
		})
	}
}

// checkBaselineFiles compares the files under api/surface with the baselines
// that the entries name. The recorded release data is not a baseline, and the
// checksum of the .proto file belongs to the protobuf baseline.
func checkBaselineFiles(l *List, fsys fs.FS) error {
	dir := path.Dir(ListFile)
	named := map[string]bool{ListFile: true, ProtoSumFile: true}
	var errs []error
	for _, s := range l.Surfaces {
		if !strings.HasPrefix(s.Baseline, dir+"/") {
			continue
		}
		named[s.Baseline] = true
		if _, err := fs.Stat(fsys, s.Baseline); err != nil {
			errs = append(errs, fmt.Errorf("surface %q: baseline: %w", s.Name, err))
		}
	}
	err := fs.WalkDir(fsys, dir, func(file string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && file == path.Join(dir, "upgrade"):
			return fs.SkipDir
		case !d.IsDir() && !named[file]:
			errs = append(errs, fmt.Errorf("%s is named by no entry", file))
		}
		return nil
	})
	return errors.Join(append(errs, err)...)
}

func TestBaselineFiles(t *testing.T) {
	if err := checkBaselineFiles(mustLoad(t), repoRoot()); err != nil {
		t.Fatal(err)
	}

	t.Run("missing file", func(t *testing.T) {
		l := mustLoad(t)
		l.Surfaces[0].Baseline = "api/surface/no-such-file.txt"
		wantErr(t, checkBaselineFiles(l, repoRoot()), "no-such-file.txt")
	})
	t.Run("file without an entry", func(t *testing.T) {
		l := mustLoad(t)
		l.Surfaces = slices.DeleteFunc(l.Surfaces, func(s Surface) bool { return s.Name == "rest" })
		wantErr(t, checkBaselineFiles(l, repoRoot()), RESTFile+" is named by no entry")
	})
}

// checkCommandFixtures fails when a file in commandOutputDir belongs to no case
// of the test that compares the output of the commands, whose source is test.
// Without its case a baseline is compared with nothing.
func checkCommandFixtures(fsys fs.FS, test string) error {
	files, err := fs.ReadDir(fsys, commandOutputDir)
	if err != nil {
		return err
	}
	var errs []error
	if !strings.Contains(test, `"`+commandOutputDir+`/"`) {
		errs = append(errs, fmt.Errorf("the test does not read %s", commandOutputDir))
	}
	for _, file := range files {
		name := strings.TrimSuffix(file.Name(), path.Ext(file.Name()))
		if !strings.Contains(test, `"`+name+`":`) {
			errs = append(errs, fmt.Errorf("%s/%s has no case", commandOutputDir, file.Name()))
		}
	}
	return errors.Join(errs...)
}

// TestCommandFixtures renames a case and leaves its old baseline in the tree.
func TestCommandFixtures(t *testing.T) {
	source, err := fs.ReadFile(repoRoot(), "cmd/objstore/command_test.go")
	if err != nil {
		t.Fatal(err)
	}
	test := string(source)
	if err := checkCommandFixtures(repoRoot(), test); err != nil {
		t.Error(err)
	}
	renamed := strings.Replace(test, `"get-metadata":`, `"metadata":`, 1)
	wantErr(t, checkCommandFixtures(repoRoot(), renamed), commandOutputDir+"/get-metadata.json has no case")
	moved := strings.ReplaceAll(test, commandOutputDir, "cmd/objstore/testdata/other")
	wantErr(t, checkCommandFixtures(repoRoot(), moved), "does not read "+commandOutputDir)
}

// TestStoredFormBaselines fails when a stored form names no directory of
// objects that an earlier version wrote. The golden tests read all of them.

// TestRESTParameters looks for each query parameter and header that a REST
// handler reads or sets in the baseline of the OpenAPI document. One that is
// missing there could go away without a difference.
func TestRESTParameters(t *testing.T) {
	baseline, err := fs.ReadFile(repoRoot(), OpenAPIFile)
	if err != nil {
		t.Fatal(err)
	}
	const alias = "\n/objects.get.query:max_results parameter "
	if !strings.Contains(string(baseline), alias) {
		t.Errorf("no line %q", strings.TrimSpace(alias))
	}
	files, err := fs.Glob(repoRoot(), "pkg/server/rest/*.go")
	if err != nil {
		t.Fatal(err)
	}
	// The form of the name in the baseline, by the method of gin.Context.
	forms := map[string]string{
		"Query": ".query:%s parameter ", "GetHeader": ".header:%s parameter ", "Header": ".header:%s header ",
	}
	found := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := fs.ReadFile(repoRoot(), file)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			method, isMethod := call.Fun.(*ast.SelectorExpr)
			literal, isLiteral := call.Args[0].(*ast.BasicLit)
			if !isMethod || !isLiteral || forms[method.Sel.Name] == "" {
				return true
			}
			name := strings.Trim(literal.Value, `"`)
			found[method.Sel.Name] = true
			// The media types of the request body stand for its Content-Type.
			if method.Sel.Name == "GetHeader" && name == "Content-Type" {
				return true
			}
			if want := fmt.Sprintf(forms[method.Sel.Name], name); !strings.Contains(string(baseline), want) {
				t.Errorf("%s uses %s(%q), and %s has no line with %q", file, method.Sel.Name, name, OpenAPIFile, want)
			}
			return true
		})
	}
	if len(found) != len(forms) {
		t.Errorf("calls found: %v, want each of %v", found, forms)
	}
}

func TestStoredFormBaselines(t *testing.T) {
	for _, s := range mustLoad(t).Surfaces {
		if s.Kind != "stored-form" {
			continue
		}
		if s.Baseline == "" {
			t.Errorf("surface %q has no baseline", s.Name)
			continue
		}
		if entries, err := fs.ReadDir(repoRoot(), s.Baseline); err != nil || len(entries) == 0 {
			t.Errorf("surface %q: baseline %s has %d entries, %v", s.Name, s.Baseline, len(entries), err)
		}
	}
}

// TestStoredFormVersions reads the version of each stored form. One without a
// version field has the version that the list gives it.
func TestStoredFormVersions(t *testing.T) {
	want := map[string]string{"encrypted-object": "1", "replication-changelog": "1"}
	for _, s := range mustLoad(t).Surfaces {
		if s.Kind != "stored-form" {
			continue
		}
		got, err := s.VersionSource.Read(repoRoot())
		if err != nil || got == "" {
			t.Errorf("surface %q: version %q, %v", s.Name, got, err)
		}
		if version, ok := want[s.Name]; ok && got != version {
			t.Errorf("surface %q: version %q, want %q", s.Name, got, version)
		}
		delete(want, s.Name)
	}
	if len(want) != 0 {
		t.Errorf("no entry for %v", want)
	}
}

func TestSurfaceVersions(t *testing.T) {
	version := mustVersion(t)
	if err := CheckVersions(mustLoad(t), repoRoot(), version); err != nil {
		t.Fatal(err)
	}

	tree := fstest.MapFS{
		"api.yaml":  {Data: []byte("info:\n  version: 1.2.3\n")},
		"sdk.go":    {Data: []byte("package sdk\n\nconst Version = \"1.2.3\"\n")},
		"sdk.toml":  {Data: []byte("version = \"1.2.3\"\n")},
		"stale.txt": {Data: []byte("1.2.2\n")},
	}
	list := func() *List {
		return &List{Surfaces: []Surface{
			{Name: "api", Kind: kindOpenAPI, VersionSource: Source{File: "api.yaml", Pattern: `^  version: (\S+)$`}},
			{
				Name: "sdk", Kind: kindSDK, VersionSource: Source{File: "sdk.go", Constant: "Version"},
				AlsoIn: []Source{{File: "sdk.toml", Pattern: `^version = "([^"]+)"`}},
			},
		}}
	}
	if err := CheckVersions(list(), tree, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		change func(l *List)
		want   string
	}{
		{"wrong OpenAPI version", func(l *List) { l.Surfaces[0].VersionSource = Source{File: "stale.txt"} }, `"api": stale.txt has version "1.2.2"`},
		{"wrong SDK version", func(l *List) { l.Surfaces[1].VersionSource = Source{File: "stale.txt"} }, `"sdk": stale.txt has version "1.2.2"`},
		{"wrong version in a second place", func(l *List) { l.Surfaces[1].AlsoIn[0] = Source{File: "stale.txt"} }, `"sdk": stale.txt has version "1.2.2"`},
		{"missing source", func(l *List) { l.Surfaces[1].VersionSource = Source{File: "none"} }, "none"},
		{"no OpenAPI entry", func(l *List) { l.Surfaces = l.Surfaces[1:] }, "no surface of kind openapi"},
		{"no SDK entry", func(l *List) { l.Surfaces = l.Surfaces[:1] }, "no surface of kind sdk"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := list()
			tt.change(l)
			wantErr(t, CheckVersions(l, tree, "1.2.3"), tt.want)
		})
	}
}

func TestSourceRead(t *testing.T) {
	tree := fstest.MapFS{
		"v":     {Data: []byte("1.2.3\n")},
		"empty": {Data: []byte("\n")},
		"two":   {Data: []byte("1 2\n")},
		"a.go":  {Data: []byte("package a\n\nvar x = 1\n\nconst (\n\tmagic, form = \"M\", 7\n\tsum = 1 + 1\n\tfirst = iota\n\tsecond\n\tnone = \"\"\n)\n")},
		"bad":   {Data: []byte("not go")},
	}
	good := []struct {
		src  Source
		want string
	}{
		{Source{File: "v"}, "1.2.3"},
		{Source{File: "v", Pattern: `^(\d+)\.`}, "1"},
		{Source{File: "v", Pattern: `^1`, Implicit: "4"}, "4"},
		{Source{File: "a.go", Constant: "magic"}, "M"},
		{Source{File: "a.go", Constant: "form"}, "7"},
	}
	for _, tt := range good {
		got, err := tt.src.Read(tree)
		if err != nil || got != tt.want {
			t.Errorf("%+v: got %q, %v; want %q", tt.src, got, err, tt.want)
		}
	}
	bad := []struct {
		src  Source
		want string
	}{
		{Source{}, "not exist"},
		{Source{File: "../v"}, "not exist"},
		{Source{File: "empty"}, "not one version"},
		{Source{File: "two"}, "not one version"},
		{Source{File: "v", Pattern: "("}, "missing closing"},
		{Source{File: "v", Pattern: "x"}, "nothing matches"},
		{Source{File: "v", Pattern: "1"}, "must capture"},
		{Source{File: "v", Implicit: "1"}, "needs a pattern"},
		{Source{File: "v", Implicit: "1", Constant: "x"}, "another source"},
		{Source{File: "a.go", Constant: "form", Pattern: "7"}, "another source"},
		{Source{File: "a.go", Constant: "x"}, "no constant x"},
		{Source{File: "a.go", Constant: "sum"}, "not a literal"},
		{Source{File: "a.go", Constant: "second"}, "no value of its own"},
		{Source{File: "a.go", Constant: "none"}, "not one version"},
		{Source{File: "bad", Constant: "x"}, "expected 'package'"},
	}
	for _, tt := range bad {
		_, err := tt.src.Read(tree)
		wantErr(t, err, tt.want)
	}
}

func TestLoad(t *testing.T) {
	tree := fstest.MapFS{
		"unknown": {Data: []byte(`{"surfaces": [{"nam": "x"}]}`)},
		"more":    {Data: []byte(`{"surfaces": []} {}`)},
		"without": {Data: []byte(`{"surfaces": [{"version_source": {"file": "v", "pattern": "1", "unversioned": true}}]}`)},
	}
	for name, want := range map[string]string{
		"none": "not exist", "unknown": "nam", "more": "data after", "without": "unversioned",
	} {
		_, err := Load(tree, name)
		wantErr(t, err, want)
	}
}

func TestSpecRow(t *testing.T) {
	_, err := SpecRow("| other | planned |\n")
	wantErr(t, err, "no public-surface-stability row")
}
