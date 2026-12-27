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
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/go/packages"
)

const (
	// GoAPIFile is the Go API baseline's path from the repository root.
	GoAPIFile = "api/surface/go-api.txt"

	modulePath = "github.com/jeremyhahn/go-objstore"
	protoPath  = modulePath + "/api/proto"

	// goAPITags turns on every storage backend.
	goAPITags = "local,awss3,gcpstorage,azureblob,glacier,azurearchive"

	// maxLoadErrors is how many errors of a failed load are reported.
	maxLoadErrors = 10
)

// goModules are the directories of the modules whose API is listed.
var goModules = []string{".", "api/sdks/go", "backup"}

// releaseTargets are the platforms that release.yml builds for, as GOOS/GOARCH.
var releaseTargets = []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64"}

// GoAPI returns the exported Go API of the modules under root, one sorted
// line per package, symbol, field and method. A line that not every release
// target has ends with the targets that have it; see markTargets. A value equal
// to version is written as VERSION, so a release changes no line.
//
// The packages are type-checked from source for each release target without
// cgo, so the list is the same on every machine. A dependency that is not in
// the module cache is downloaded as in any build, and go.sum fixes its content.
func GoAPI(root, version string) ([]string, error) {
	files := &parsedFiles{fset: token.NewFileSet(), byName: map[string]func() (*ast.File, error){}}
	lists := make([][]string, len(releaseTargets))
	errs := make([]error, len(releaseTargets))
	var wg sync.WaitGroup
	for i, target := range releaseTargets {
		wg.Go(func() { lists[i], errs[i] = targetAPI(root, version, target, files) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			// An error of a file that every target has is the same in all.
			return nil, fmt.Errorf("%s: %w", releaseTargets[i], err)
		}
	}
	return markTargets(releaseTargets, lists), nil
}

// targetAPI returns the exported Go API for one release target.
func targetAPI(root, version, target string, files *parsedFiles) ([]string, error) {
	s := newSnapshot(version)
	for _, module := range goModules {
		pkgs, err := loadPackages(filepath.Join(root, module), target, files)
		if err != nil {
			return nil, err
		}
		for _, p := range pkgs {
			if p.Name != "main" && isPublic(p.PkgPath) {
				s.addPackage(p.Types)
			}
		}
	}
	return s.sorted(), nil
}

// GoAPIGuard compares the exported Go API of the repository at root with
// GoAPIFile.
func GoAPIGuard(root string) (Guard, error) {
	version, err := Source{File: versionFile}.Read(os.DirFS(root))
	if err != nil {
		return Guard{}, err
	}
	lines, err := GoAPI(root, version)
	if err != nil {
		return Guard{}, err
	}
	g := LineGuard("exported Go API", GoAPIFile, lines)
	g.Compare = func(committed []byte) (Difference, error) {
		old, err := parseLines(string(committed))
		if err != nil {
			return nil, err
		}
		return compareTargets(old, lines), nil
	}
	return g, nil
}

// loadPackages loads the packages of the module in dir for one release target,
// with the go.mod of the module alone. A workspace of the modules has a larger
// module graph than any of them, so it needs modules that "go mod download" in
// each of them does not fetch.
func loadPackages(dir, target string, files *parsedFiles) ([]*packages.Package, error) {
	// Without its go.mod, the directory would count as a part of the module
	// above it.
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return nil, err
	}
	goos, goarch, _ := strings.Cut(target, "/")
	pkgs, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedDeps | packages.NeedTypes | packages.NeedTypesSizes,
		Dir: dir,
		Env: append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off",
			"GOPACKAGESDRIVER=off"),
		BuildFlags: []string{"-mod=readonly", "-tags=" + goAPITags},
		Fset:       files.fset,
		ParseFile:  files.parse,
	}, "./...")
	if err == nil {
		err = loadErrors(pkgs)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	return pkgs, nil
}

// parsedFiles holds each source file once for all targets and modules, which
// share most of them. The type checker only reads a parsed file.
type parsedFiles struct {
	fset *token.FileSet

	mu     sync.Mutex // guards byName, and is not held while a file is parsed
	byName map[string]func() (*ast.File, error)
}

func (p *parsedFiles) parse(_ *token.FileSet, name string, src []byte) (*ast.File, error) {
	return p.parseOnce(name, src)()
}

// parseOnce returns the function that parses the file on its first call and
// returns the same result on each later one.
func (p *parsedFiles) parseOnce(name string, src []byte) func() (*ast.File, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	parse, ok := p.byName[name]
	if !ok {
		parse = sync.OnceValues(func() (*ast.File, error) {
			return parseDeclarations(p.fset, name, src)
		})
		p.byName[name] = parse
	}
	return parse
}

// parseDeclarations parses a file without its function bodies, which are no
// part of an API and take most of the type checker's time.
func parseDeclarations(fset *token.FileSet, name string, src []byte) (*ast.File, error) {
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	for _, decl := range file.Decls {
		if f, ok := decl.(*ast.FuncDecl); ok {
			f.Body = nil
		}
	}
	return file, nil
}

// loadErrors returns the errors of the packages and their dependencies. The
// soft ones are left out: without function bodies, imports are unused.
func loadErrors(pkgs []*packages.Package) error {
	if len(pkgs) == 0 {
		return errNoPackages
	}
	var errs []error
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		for _, e := range p.Errors {
			if e.Kind != packages.TypeError {
				errs = append(errs, fmt.Errorf("%s: %w", p.PkgPath, e))
			}
		}
		for _, e := range p.TypeErrors {
			if !e.Soft {
				errs = append(errs, fmt.Errorf("%s: %w", p.PkgPath, e))
			}
		}
	})
	// The packages come dependencies first, so the first errors are the cause
	// of the rest: one missing module gives thousands.
	return errors.Join(errs[:min(len(errs), maxLoadErrors)]...)
}

// isPublic reports whether the package belongs to the API: other modules can
// import it.
func isPublic(pkgPath string) bool {
	return inRepository(pkgPath) && !slices.Contains(strings.Split(pkgPath, "/"), "internal")
}

func inRepository(pkgPath string) bool {
	return pkgPath == modulePath || strings.HasPrefix(pkgPath, modulePath+"/")
}

// snapshot collects the lines of a Go API list.
type snapshot struct {
	version string
	lines   map[string]bool
	// described holds the types whose members are listed.
	described map[string]bool
}

func newSnapshot(version string) *snapshot {
	return &snapshot{version: version, lines: map[string]bool{}, described: map[string]bool{}}
}

func (s *snapshot) sorted() []string { return slices.Sorted(maps.Keys(s.lines)) }

func (s *snapshot) add(symbol, format string, args ...any) {
	s.lines[symbol+" "+fmt.Sprintf(format, args...)] = true
}

func (s *snapshot) addPackage(p *types.Package) {
	// An importer that gives no name of its own uses the declared one.
	s.add(p.Path(), "package %s", p.Name())
	scope := p.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}
		symbol := symbolName(obj)
		switch obj := obj.(type) {
		case *types.Const:
			value := obj.Val().ExactString()
			if value == strconv.Quote(s.version) {
				value = "VERSION"
			}
			s.add(symbol, "const %s = %s", s.typeText(obj.Type()), value)
		case *types.Var:
			s.add(symbol, "var %s", s.typeText(obj.Type()))
		case *types.Func:
			s.add(symbol, "%s", s.typeText(obj.Type()))
		case *types.TypeName:
			s.addTypeName(obj)
		}
	}
}

func symbolName(obj types.Object) string { return obj.Pkg().Path() + "." + obj.Name() }

func (s *snapshot) addTypeName(obj *types.TypeName) {
	if alias, ok := obj.Type().(*types.Alias); ok {
		s.add(symbolName(obj), "alias%s = %s", s.typeParams(alias.TypeParams()), s.typeText(alias.Rhs()))
		return
	}
	if named, ok := obj.Type().(*types.Named); ok {
		s.addType(named)
	}
}

// addType lists a type and its members.
func (s *snapshot) addType(named *types.Named) {
	symbol := symbolName(named.Obj())
	if s.described[symbol] {
		return
	}
	s.described[symbol] = true
	params := s.typeParams(named.TypeParams())
	switch u := named.Underlying().(type) {
	case *types.Interface:
		s.addInterface(symbol, params, u)
		return
	case *types.Struct:
		s.add(symbol, "struct%s", params)
		if isComparable(named) {
			s.add(symbol, "comparable")
		}
		s.addFields(symbol, named, u, map[*types.Struct]bool{})
		if order := positional(u); len(order) > 0 {
			s.add(symbol, "%s %s", kindFieldOrder, strings.Join(order, fieldSeparator))
		}
	default:
		s.add(symbol, "type%s %s", params, s.typeText(u))
	}
	s.addMethods(symbol, named)
}

// positional returns the field names of a struct in their order when another
// package can write a literal of it without them, such as Pair{1, 2}, and nil
// when an unexported field prevents that. Two fields that change places
// exchange their values in such a literal, and it can still compile.
func positional(u *types.Struct) []string {
	var names []string
	for f := range u.Fields() {
		if !f.Exported() {
			return nil
		}
		names = append(names, f.Name())
	}
	return names
}

// isComparable reports whether == and map keys accept a value of the type. One
// unexported field can end that. A generic type counts as comparable when it is
// with comparable type arguments.
func isComparable(named *types.Named) bool {
	n := named.TypeParams().Len()
	if n == 0 {
		return types.Comparable(named)
	}
	args := slices.Repeat([]types.Type{types.Typ[types.Int]}, n)
	// The arguments need not satisfy the constraints: nothing uses the type.
	instance, err := types.Instantiate(nil, named, args, false)
	return err == nil && types.Comparable(instance)
}

func (s *snapshot) addInterface(symbol, params string, i *types.Interface) {
	if !i.IsMethodSet() {
		s.add(symbol, "constraint%s %s", params, s.typeText(i))
		return
	}
	// A type outside the package cannot implement an interface that has an
	// unexported method, so a new method breaks nobody.
	kind, methodKind := kindInterface, kindInterfaceMethod
	for m := range i.Methods() {
		if !m.Exported() {
			kind, methodKind = "sealed-interface", "sealed-interface-method"
		}
	}
	// A new RPC adds a method to the generated interfaces. The gRPC contract
	// allows that, and gRPC does not promise that others can implement them.
	if strings.HasPrefix(symbol, protoPath+".") {
		kind, methodKind = "generated-interface", "generated-interface-method"
	}
	s.add(symbol, "%s%s", kind, params)
	for m := range i.Methods() {
		if m.Exported() {
			s.add(symbol+"."+m.Name(), "%s %s", methodKind, s.typeText(m.Type()))
		}
	}
}

// addFields lists the exported fields that a selector on named reaches. The
// fields of an embedded unexported struct count as the outer type's own.
func (s *snapshot) addFields(symbol string, named *types.Named, u *types.Struct, seen map[*types.Struct]bool) {
	if seen[u] {
		return
	}
	seen[u] = true
	for f := range u.Fields() {
		switch {
		case f.Exported():
			if got, _, _ := types.LookupFieldOrMethod(named, true, f.Pkg(), f.Name()); got != f {
				continue // another field or method hides it
			}
			kind := "field"
			if f.Embedded() {
				kind = "embedded-field"
			}
			s.add(symbol+"."+f.Name(), "%s %s", kind, s.typeText(f.Type()))
		case f.Embedded():
			if inner, ok := deref(f.Type()).Underlying().(*types.Struct); ok {
				s.addFields(symbol, named, inner, seen)
			}
		}
	}
}

// addMethods lists the exported methods of named. The line of an exported
// embedded field stands for the methods it brings.
func (s *snapshot) addMethods(symbol string, named *types.Named) {
	values := types.NewMethodSet(named)
	for sel := range types.NewMethodSet(types.NewPointer(named)).Methods() {
		m := sel.Obj()
		if !m.Exported() || throughExportedField(named, sel.Index()) {
			continue
		}
		kind := "pointer-method"
		if values.Lookup(m.Pkg(), m.Name()) != nil {
			kind = "method"
		}
		s.add(symbol+"."+m.Name(), "%s %s", kind, s.typeText(sel.Type()))
	}
}

// throughExportedField reports whether the selection of a method, given by
// its index path, passes an exported embedded field.
func throughExportedField(t types.Type, index []int) bool {
	for _, i := range index[:len(index)-1] {
		outer, ok := deref(t).Underlying().(*types.Struct)
		if !ok {
			// Only a struct has embedded fields. The method is listed then.
			return false
		}
		f := outer.Field(i)
		if f.Exported() {
			return true
		}
		t = f.Type()
	}
	return false
}

func deref(t types.Type) types.Type {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

func (s *snapshot) typeParams(list *types.TypeParamList) string {
	if list.Len() == 0 {
		return ""
	}
	var params []string
	for p := range list.TypeParams() {
		params = append(params, p.Obj().Name()+" "+s.typeText(p.Constraint()))
	}
	return "[" + strings.Join(params, ", ") + "]"
}

// typeText writes a type with full import paths. Unlike types.TypeString it
// leaves out parameter names and resolves aliases, because neither a renamed
// parameter nor an alias breaks a caller.
//
// A type of this repository that is not public itself (unexported, or of an
// internal package) is listed too once a public symbol uses it.
func (s *snapshot) typeText(t types.Type) string {
	switch t := types.Unalias(t).(type) {
	case *types.Basic:
		if t.Kind() == types.UnsafePointer {
			return "unsafe.Pointer"
		}
		return types.Typ[t.Kind()].Name() // uint8 for byte, int32 for rune
	case *types.Pointer:
		return "*" + s.typeText(t.Elem())
	case *types.Slice:
		return "[]" + s.typeText(t.Elem())
	case *types.Array:
		return fmt.Sprintf("[%d]%s", t.Len(), s.typeText(t.Elem()))
	case *types.Map:
		return "map[" + s.typeText(t.Key()) + "]" + s.typeText(t.Elem())
	case *types.Chan:
		return map[types.ChanDir]string{
			types.SendRecv: "chan ", types.SendOnly: "chan<- ", types.RecvOnly: "<-chan ",
		}[t.Dir()] + "(" + s.typeText(t.Elem()) + ")"
	case *types.TypeParam:
		return t.Obj().Name()
	case *types.Signature:
		return "func" + s.typeParams(t.TypeParams()) + s.signatureText(t)
	case *types.Struct:
		return s.structText(t)
	case *types.Interface:
		return s.interfaceText(t)
	case *types.Union:
		var terms []string
		for term := range t.Terms() {
			tilde := ""
			if term.Tilde() {
				tilde = "~"
			}
			terms = append(terms, tilde+s.typeText(term.Type()))
		}
		return strings.Join(terms, " | ")
	case *types.Named:
		return s.namedText(t)
	default:
		return t.String()
	}
}

func (s *snapshot) namedText(t *types.Named) string {
	obj := t.Obj()
	if obj.Pkg() == nil {
		return obj.Name() // error, comparable
	}
	pkgPath := obj.Pkg().Path()
	if inRepository(pkgPath) && !(isPublic(pkgPath) && obj.Exported()) {
		s.addType(t.Origin())
	}
	var args []string
	for arg := range t.TypeArgs().Types() {
		args = append(args, s.typeText(arg))
	}
	if len(args) == 0 {
		return symbolName(obj)
	}
	return symbolName(obj) + "[" + strings.Join(args, ", ") + "]"
}

func (s *snapshot) signatureText(t *types.Signature) string {
	var params, results []string
	for v := range t.Params().Variables() {
		params = append(params, s.typeText(v.Type()))
	}
	if t.Variadic() {
		params[len(params)-1] = "..." + strings.TrimPrefix(params[len(params)-1], "[]")
	}
	for v := range t.Results().Variables() {
		results = append(results, s.typeText(v.Type()))
	}
	text := "(" + strings.Join(params, ", ") + ")"
	switch len(results) {
	case 0:
		return text
	case 1:
		return text + " " + results[0]
	default:
		return text + " (" + strings.Join(results, ", ") + ")"
	}
}

func (s *snapshot) structText(t *types.Struct) string {
	var fields []string
	for i := range t.NumFields() {
		f := t.Field(i)
		text := s.typeText(f.Type())
		if !f.Embedded() {
			text = f.Name() + " " + text
		}
		if tag := t.Tag(i); tag != "" {
			text += " " + strconv.Quote(tag)
		}
		fields = append(fields, text)
	}
	return "struct{" + strings.Join(fields, "; ") + "}"
}

func (s *snapshot) interfaceText(t *types.Interface) string {
	if t.Empty() {
		return "any"
	}
	var parts []string
	for m := range t.Methods() {
		parts = append(parts, m.Name()+strings.TrimPrefix(s.typeText(m.Type()), "func"))
	}
	if !t.IsMethodSet() {
		for e := range t.EmbeddedTypes() {
			parts = append(parts, s.typeText(e))
		}
	}
	slices.Sort(parts)
	return "interface{" + strings.Join(parts, "; ") + "}"
}
