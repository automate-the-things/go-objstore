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
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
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

	for _, spec := range []string{"`Storage` interface", "REST", "MCP", "client SDKs", "replication changelog", "backup-agent snapshots"} {
		t.Run("no entry for "+spec, func(t *testing.T) {
			l := mustLoad(t)
			l.Surfaces = slices.DeleteFunc(l.Surfaces, func(s Surface) bool { return s.Spec == spec })
			wantErr(t, CheckListed(l, repoRoot(), row), "without an entry")
		})
	}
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
		"a.go":  {Data: []byte("package a\n\nvar x = 1\n\nconst (\n\tmagic, form = \"M\", 7\n\tsum = 1 + 1\n\tfirst = iota\n\tsecond\n)\n")},
		"bad":   {Data: []byte("not go")},
	}
	good := []struct {
		src  Source
		want string
	}{
		{Source{File: "v"}, "1.2.3"},
		{Source{File: "v", Pattern: `^(\d+)\.`}, "1"},
		{Source{File: "v", Pattern: `^1`, Implicit: "4"}, "4"},
		{Source{File: "v", Pattern: `^1`, Unversioned: true}, ""},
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
		{Source{File: "v", Unversioned: true}, "needs a pattern"},
		{Source{File: "v", Pattern: "1", Implicit: "1", Unversioned: true}, "both set"},
		{Source{File: "a.go", Constant: "form", Pattern: "7"}, "another source"},
		{Source{File: "a.go", Constant: "x"}, "no constant x"},
		{Source{File: "a.go", Constant: "sum"}, "not a literal"},
		{Source{File: "a.go", Constant: "second"}, "no value of its own"},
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
	}
	for name, want := range map[string]string{"none": "not exist", "unknown": "nam", "more": "data after"} {
		_, err := Load(tree, name)
		wantErr(t, err, want)
	}
}

func TestSpecRow(t *testing.T) {
	_, err := SpecRow("| other | planned |\n")
	wantErr(t, err, "no public-surface-stability row")
}
