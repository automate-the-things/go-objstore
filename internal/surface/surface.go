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

// Package surface loads and checks api/surface/surfaces.json, the list of the
// project's public surfaces and where the version of each one is recorded.
// docs/architecture/surfaces.md explains the list.
//
// It also guards the surfaces against an unnoticed change. A Guard compares
// one surface with its committed baseline:
//
//   - GoAPIGuard: the exported Go API of the repository's modules, without
//     internal and main packages and test files;
//   - ProtoGuard: the descriptors in the generated code in api/proto, with
//     CheckProtoSource for the .proto file it was generated from;
//   - MCPGuard: the tools of the MCP server with their input schemas and the
//     fields of their results;
//   - CHeaderGuard: the header of the C library;
//   - LineGuard with Commands: the command tree of objstore. Its test is in
//     cmd/objstore, because no other package can import a main package.
//
// `make surface-update` records an intended change in the baselines. FreezeAt
// says from the VERSION file when it refuses an incompatible one.
package surface

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// ListFile is the list's path from the repository root.
	ListFile = "api/surface/surfaces.json"

	kindOpenAPI = "openapi"
	kindSDK     = "sdk"

	// sdkDir has one directory for each SDK.
	sdkDir        = "api/sdks"
	sdkNamePrefix = "sdk-"

	specRowPrefix = "| public-surface-stability |"
	specListStart = "listed with its version:"
)

var kinds = []string{
	"go-api", "protobuf", "http", "json-rpc", kindOpenAPI, "command", "c-header", kindSDK, "stored-form",
}

// specFiller holds the words of the SPEC row's list that name no surface.
// Any other word left over once the listed surfaces are taken out is a
// surface without an entry.
var specFiller = []string{
	"the", "and", "of", "it", "forms", "semantic", "versioning", "s", "verbs", "flags", "output",
	"stored", "this", "library", "writes",
}

var word = regexp.MustCompile(`[A-Za-z0-9_-]+`)

// Source says where a version is recorded. With only File, the version is
// the file's whole content.
type Source struct {
	File string `json:"file"`
	// Pattern is a regular expression matched line by line. Its one group is
	// the version, unless Implicit or Unversioned is set: then it finds the
	// code that defines the form.
	Pattern string `json:"pattern,omitempty"`
	// Constant is the name of a package-level Go constant in File.
	Constant string `json:"constant,omitempty"`
	// Implicit is the version of a form that has no version field.
	Implicit string `json:"implicit,omitempty"`
	// Unversioned marks a form that has no version at all.
	Unversioned bool `json:"unversioned,omitempty"`
}

// Surface is one entry of the list.
type Surface struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Spec is the text that names the surface in the SPEC row.
	Spec          string `json:"spec"`
	VersionSource Source `json:"version_source"`
	// AlsoIn holds the other places that repeat the version.
	AlsoIn       []Source `json:"also_in,omitempty"`
	Note         string   `json:"note,omitempty"`
	BeforeFreeze string   `json:"before_freeze"`
	AfterFreeze  string   `json:"after_freeze"`
	// Baseline is the file or directory a compatibility guard compares with.
	Baseline string `json:"baseline,omitempty"`
}

// List is the content of ListFile.
type List struct {
	Surfaces []Surface `json:"surfaces"`
}

// Load reads the list in the file name of fsys. A field it does not know is
// an error, so a misspelled field cannot be ignored.
func Load(fsys fs.FS, name string) (*List, error) {
	data, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, err
	}
	var l List
	if err := decodeStrict(data, &l); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &l, nil
}

// decodeStrict decodes one JSON value and refuses a field that v does not
// have and data after the value.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errTrailingData
	}
	return nil
}

// Read returns the version the source records in fsys. It is empty only for
// an unversioned source.
func (s Source) Read(fsys fs.FS) (string, error) {
	if s.Implicit != "" && s.Unversioned {
		return "", fmt.Errorf("%s: %w: implicit and unversioned are both set", s.File, errSourceForm)
	}
	fieldless := s.Implicit != "" || s.Unversioned
	if s.Constant != "" && (s.Pattern != "" || fieldless) {
		return "", fmt.Errorf("%s: %w: constant is set with another source", s.File, errSourceForm)
	}
	if fieldless && s.Pattern == "" {
		return "", fmt.Errorf("%s: %w", s.File, errNoPattern)
	}
	data, err := fs.ReadFile(fsys, s.File)
	if err != nil {
		return "", err
	}
	if s.Constant != "" {
		return readConstant(s.File, data, s.Constant)
	}
	if s.Pattern == "" {
		v := strings.TrimSpace(string(data))
		if v == "" || strings.ContainsAny(v, " \t\n") {
			return "", fmt.Errorf("%s: %w", s.File, errNotOneVersion)
		}
		return v, nil
	}
	re, err := regexp.Compile("(?m)" + s.Pattern)
	if err != nil {
		return "", fmt.Errorf("%s: %w", s.File, err)
	}
	m := re.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("%s: %w %q", s.File, errNoMatch, s.Pattern)
	}
	if fieldless {
		return s.Implicit, nil
	}
	if len(m) != 2 || len(m[1]) == 0 {
		return "", fmt.Errorf("%s: %q %w", s.File, s.Pattern, errCapture)
	}
	return string(m[1]), nil
}

// readConstant returns the literal value of the package-level constant name.
// It parses the file instead of importing the package, because some of the
// surfaces are in other modules or are unexported.
func readConstant(file string, src []byte, name string) (string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, src, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	for _, d := range f.Decls {
		gen, ok := d.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, sp := range gen.Specs {
			vs, ok := sp.(*ast.ValueSpec)
			if !ok {
				continue
			}
			i := slices.IndexFunc(vs.Names, func(id *ast.Ident) bool { return id.Name == name })
			if i < 0 {
				continue
			}
			if i >= len(vs.Values) {
				return "", fmt.Errorf("%s: %w: constant %s has no value of its own", file, errConstant, name)
			}
			lit, ok := vs.Values[i].(*ast.BasicLit)
			if !ok {
				return "", fmt.Errorf("%s: %w: constant %s is not a literal", file, errConstant, name)
			}
			if lit.Kind == token.STRING {
				return strconv.Unquote(lit.Value)
			}
			return lit.Value, nil
		}
	}
	return "", fmt.Errorf("%s: %w: no constant %s", file, errConstant, name)
}

// SpecRow returns the public-surface-stability row of the SPEC document.
func SpecRow(spec string) (string, error) {
	for line := range strings.Lines(spec) {
		if strings.HasPrefix(line, specRowPrefix) {
			return line, nil
		}
	}
	return "", errNoSpecRow
}

// CheckListed reports every incomplete entry, every version source that
// cannot be read in fsys, and every difference between the list and the
// surfaces the SPEC row names or the SDKs in fsys.
func CheckListed(l *List, fsys fs.FS, specRow string) error {
	var errs []error
	seen := map[string]bool{}
	for i := range l.Surfaces {
		s := &l.Surfaces[i]
		fail := func(err error) {
			errs = append(errs, fmt.Errorf("surface %q: %w", s.Name, err))
		}
		if s.Name == "" || seen[s.Name] {
			fail(errName)
		}
		seen[s.Name] = true
		if !slices.Contains(kinds, s.Kind) {
			fail(fmt.Errorf("%w %q", errKind, s.Kind))
		}
		if s.BeforeFreeze == "" || s.AfterFreeze == "" {
			fail(errNoRule)
		}
		if (s.VersionSource.Implicit != "" || s.VersionSource.Unversioned) && s.Note == "" {
			fail(errNoNote)
		}
		if s.Baseline != "" && !fs.ValidPath(s.Baseline) {
			fail(fmt.Errorf("baseline %q %w", s.Baseline, errBaselinePath))
		}
		for _, src := range append([]Source{s.VersionSource}, s.AlsoIn...) {
			if _, err := src.Read(fsys); err != nil {
				fail(fmt.Errorf("version source: %w", err))
			}
		}
	}
	return errors.Join(append(errs, checkSpec(l, specRow), checkSDKs(l, fsys))...)
}

// checkSDKs compares the SDK entries with the directories in sdkDir. The SPEC
// row names all SDKs with one text, so it does not show that one is missing.
func checkSDKs(l *List, fsys fs.FS) error {
	entries, err := fs.ReadDir(fsys, sdkDir)
	if err != nil {
		return err
	}
	var errs []error
	missing := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			missing[sdkNamePrefix+e.Name()] = true
		}
	}
	for i := range l.Surfaces {
		s := &l.Surfaces[i]
		if s.Kind != kindSDK {
			continue
		}
		dir := path.Join(sdkDir, strings.TrimPrefix(s.Name, sdkNamePrefix))
		if !missing[s.Name] {
			errs = append(errs, fmt.Errorf("surface %q: %w %s", s.Name, errSDKName, sdkDir))
		} else if !strings.HasPrefix(s.VersionSource.File, dir+"/") {
			errs = append(errs, fmt.Errorf("surface %q: %w %s", s.Name, errSDKSource, dir))
		}
		delete(missing, s.Name)
	}
	for _, name := range slices.Sorted(maps.Keys(missing)) {
		errs = append(errs, fmt.Errorf("%s/%s %w %q", sdkDir, strings.TrimPrefix(name, sdkNamePrefix), errNoSDK, name))
	}
	return errors.Join(errs...)
}

func checkSpec(l *List, row string) error {
	_, rest, ok := strings.Cut(row, specListStart)
	if !ok {
		return fmt.Errorf("%w: the SPEC row does not say %q", errSpecList, specListStart)
	}
	named, _, ok := strings.Cut(rest, ". ")
	if !ok {
		return fmt.Errorf("%w: the SPEC row's list of surfaces has no end", errSpecList)
	}
	var errs []error
	left := named
	for i := range l.Surfaces {
		s := &l.Surfaces[i]
		if s.Spec == "" || !strings.Contains(named, s.Spec) {
			errs = append(errs, fmt.Errorf("surface %q: %w %q", s.Name, errNotInSpec, s.Spec))
			continue
		}
		left = strings.ReplaceAll(left, s.Spec, " ")
	}
	for _, w := range word.FindAllString(left, -1) {
		if !slices.Contains(specFiller, w) {
			errs = append(errs, fmt.Errorf("%w, at %q", errNotInList, w))
		}
	}
	return errors.Join(errs...)
}

// CheckVersions reports every place where the OpenAPI document or an SDK
// records a version other than want.
func CheckVersions(l *List, fsys fs.FS, want string) error {
	var errs []error
	found := map[string]bool{}
	for i := range l.Surfaces {
		s := &l.Surfaces[i]
		if s.Kind != kindOpenAPI && s.Kind != kindSDK {
			continue
		}
		found[s.Kind] = true
		for _, src := range append([]Source{s.VersionSource}, s.AlsoIn...) {
			got, err := src.Read(fsys)
			if err != nil {
				errs = append(errs, fmt.Errorf("surface %q: %w", s.Name, err))
			} else if got != want {
				errs = append(errs, fmt.Errorf("surface %q: %s has version %q, %w %q", s.Name, src.File, got, errVersionMismatch, want))
			}
		}
	}
	for _, k := range []string{kindOpenAPI, kindSDK} {
		if !found[k] {
			errs = append(errs, fmt.Errorf("%w %s", errNoKind, k))
		}
	}
	return errors.Join(errs...)
}
