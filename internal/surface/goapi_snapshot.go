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
	"crypto/sha256"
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

	// goAPITags turns on every storage backend.
	goAPITags = "local,awss3,gcpstorage,azureblob,glacier,azurearchive"

	// buildNoTags is the build that a caller gets who names no build tag, and
	// buildAll the one with goAPITags.
	buildNoTags = "no-tags"
	buildAll    = "all-backends"

	// maxLoads is how many builds are loaded at a time. Each one can need the
	// packages of every cloud provider in memory.
	maxLoads = 8

	// maxLoadErrors is how many errors of a failed load are reported.
	maxLoadErrors = 10
)

// goModules are the directories of the modules whose API is listed.
var goModules = []string{".", "api/sdks/go", "backup"}

// releaseTargets are the platforms that release.yml builds for, as GOOS/GOARCH.
var releaseTargets = []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64"}

// goAPIBuilds are the builds whose API is listed: without a build tag, with the
// tag of one backend, and with all of them. So a symbol that moves to a file
// with a build tag is lost from a build that had it.
var goAPIBuilds = slices.Concat([]string{buildNoTags}, strings.Split(goAPITags, ","), []string{buildAll})

// target is what the packages are loaded for.
type target struct {
	platform string // GOOS/GOARCH
	build    string // one of goAPIBuilds
}

// targetsOf returns every build on every platform.
func targetsOf(platforms, builds []string) []target {
	var targets []target
	for _, platform := range platforms {
		for _, build := range builds {
			targets = append(targets, target{platform, build})
		}
	}
	return targets
}

// tags returns the build tags of the target.
func (t target) tags() string {
	switch t.build {
	case buildNoTags:
		return ""
	case buildAll:
		return goAPITags
	default:
		return t.build
	}
}

// GoAPI returns the exported Go API of the modules under root, one sorted
// line per package, symbol, field and method. A line that not every release
// target has in every build ends with those that have it; see markTargets. A
// value equal to version is written as VERSION, so a release changes no line.
//
// The packages are type-checked from source for each release target and build
// without cgo, so the list is the same on every machine. A dependency that is not in
// the module cache is downloaded as in any build, and go.sum fixes its content.
func GoAPI(root, version string) ([]string, error) {
	files := newParsedFiles()
	targets := targetsOf(releaseTargets, goAPIBuilds)
	lists := make([][]string, len(targets))
	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxLoads)
	for i, t := range targets {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			lists[i], errs[i] = targetAPI(root, version, t, files)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			// An error of a file that every target has is the same in all.
			return nil, fmt.Errorf("%s with %s: %w", targets[i].platform, targets[i].build, err)
		}
	}
	return markTargets(targets, lists), nil
}

// targetAPI returns the exported Go API for one target.
func targetAPI(root, version string, t target, files *parsedFiles) ([]string, error) {
	s := newSnapshot(version)
	for _, module := range goModules {
		pkgs, err := loadPackages(filepath.Join(root, module), t, files)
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

// GoAPIGuard compares the exported Go API of the repository at root, and the Go
// versions that its SDK supports, with GoAPIFile.
func GoAPIGuard(root string) (Guard, error) {
	version, err := Source{File: versionFile}.Read(os.DirFS(root))
	if err != nil {
		return Guard{}, err
	}
	lines, err := GoAPI(root, version)
	if err != nil {
		return Guard{}, err
	}
	runtime, err := goRuntime(root)
	if err != nil {
		return Guard{}, err
	}
	lines = append(lines, runtime)
	slices.Sort(lines)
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

// loadPackages loads the packages of the module in dir for one target,
// with the go.mod of the module alone. A workspace of the modules has a larger
// module graph than any of them, so it needs modules that "go mod download" in
// each of them does not fetch.
func loadPackages(dir string, t target, files *parsedFiles) ([]*packages.Package, error) {
	// Without its go.mod, the directory would count as a part of the module
	// above it.
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		return nil, err
	}
	goos, goarch, _ := strings.Cut(t.platform, "/")
	pkgs, err := packages.Load(&packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedDeps | packages.NeedModule,
		Dir: dir,
		Env: append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off",
			"GOPACKAGESDRIVER=off"),
		BuildFlags: []string{"-mod=readonly", "-tags=" + t.tags()},
	}, "./...")
	if err == nil {
		err = loadErrors(pkgs)
	}
	if err == nil {
		files.check(t.platform, pkgs)
		err = loadErrors(pkgs)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	return pkgs, nil
}

// parsedFiles holds each source file and each type-checked package once for all
// targets and modules, which share most of them. Nothing changes them later.
type parsedFiles struct {
	fset *token.FileSet

	mu       sync.Mutex // guards the maps, and is not held while a function in them runs
	byName   map[string]func() (*ast.File, error)
	packages map[string]func() checkedPackage
}

func newParsedFiles() *parsedFiles {
	return &parsedFiles{
		fset:     token.NewFileSet(),
		byName:   map[string]func() (*ast.File, error){},
		packages: map[string]func() checkedPackage{},
	}
}

// checkedPackage is the result of the type checker for one package.
type checkedPackage struct {
	types       *types.Package
	otherErrors []packages.Error
	typeErrors  []types.Error
}

// check sets the types and the errors of the packages and their dependencies.
// Two builds share a package when it has the same files and dependencies in
// both: a build tag of this repository changes few packages.
func (p *parsedFiles) check(platform string, pkgs []*packages.Package) {
	_, goarch, _ := strings.Cut(platform, "/")
	sizes := types.SizesFor("gc", goarch)
	keys := map[*packages.Package]string{}
	// The dependencies come first.
	packages.Visit(pkgs, nil, func(pkg *packages.Package) {
		parts := []string{platform, pkg.PkgPath, goVersion(pkg)}
		parts = append(parts, pkg.CompiledGoFiles...)
		for _, name := range slices.Sorted(maps.Keys(pkg.Imports)) {
			parts = append(parts, name, keys[pkg.Imports[name]])
		}
		sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
		keys[pkg] = string(sum[:])
		checked := p.checkOnce(keys[pkg], pkg, sizes)()
		pkg.Types, pkg.TypeErrors = checked.types, checked.typeErrors
		pkg.Errors = append(pkg.Errors, checked.otherErrors...)
	})
}

// goVersion returns the language version of the package. It is empty for the
// standard library, which has that of the toolchain.
func goVersion(pkg *packages.Package) string {
	if pkg.Module == nil || pkg.Module.GoVersion == "" {
		return ""
	}
	return "go" + pkg.Module.GoVersion
}

// checkOnce returns the function that type-checks the package on its first call
// and returns the same result on each later one.
func (p *parsedFiles) checkOnce(key string, pkg *packages.Package, sizes types.Sizes) func() checkedPackage {
	p.mu.Lock()
	defer p.mu.Unlock()
	check, ok := p.packages[key]
	if !ok {
		check = sync.OnceValue(func() checkedPackage { return p.checkPackage(pkg, sizes) })
		p.packages[key] = check
	}
	return check
}

func (p *parsedFiles) checkPackage(pkg *packages.Package, sizes types.Sizes) checkedPackage {
	if pkg.PkgPath == "unsafe" {
		return checkedPackage{types: types.Unsafe}
	}
	var checked checkedPackage
	var syntax []*ast.File
	for _, name := range pkg.CompiledGoFiles {
		file, err := p.parseOnce(name)()
		if err != nil {
			checked.otherErrors = append(checked.otherErrors, packages.Error{Msg: err.Error(), Kind: packages.ParseError})
			continue
		}
		syntax = append(syntax, file)
	}
	config := &types.Config{
		GoVersion: goVersion(pkg),
		Sizes:     sizes,
		Importer: importerFunc(func(name string) (*types.Package, error) {
			if name == "unsafe" {
				return types.Unsafe, nil
			}
			if dependency := pkg.Imports[name]; dependency != nil && dependency.Types != nil {
				return dependency.Types, nil
			}
			return nil, fmt.Errorf("%s: %w", name, errNoPackages)
		}),
		Error: func(err error) {
			if e, ok := errors.AsType[types.Error](err); ok {
				checked.typeErrors = append(checked.typeErrors, e)
			}
		},
	}
	checked.types = types.NewPackage(pkg.PkgPath, pkg.Name)
	// The function above gets each error of a type.
	err := types.NewChecker(config, p.fset, checked.types, nil).Files(syntax)
	if err != nil && len(checked.typeErrors) == 0 {
		checked.otherErrors = append(checked.otherErrors, packages.Error{Msg: err.Error(), Kind: packages.UnknownError})
	}
	return checked
}

type importerFunc func(name string) (*types.Package, error)

func (f importerFunc) Import(name string) (*types.Package, error) { return f(name) }

// parseOnce returns the function that parses the file on its first call and
// returns the same result on each later one.
func (p *parsedFiles) parseOnce(name string) func() (*ast.File, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	parse, ok := p.byName[name]
	if !ok {
		parse = sync.OnceValues(func() (*ast.File, error) { return parseDeclarations(p.fset, name) })
		p.byName[name] = parse
	}
	return parse
}

// parseDeclarations parses a file without its function bodies, which are no
// part of an API and take most of the type checker's time.
func parseDeclarations(fset *token.FileSet, name string) (*ast.File, error) {
	file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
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
		// The list has the members of a type of this repository under its own
		// name. A type of another module can change with its version, so its
		// members follow the alias.
		target, ok := types.Unalias(deref(alias.Rhs())).(*types.Named)
		if ok && target.Obj().Pkg() != nil && !inRepository(target.Obj().Pkg().Path()) {
			s.addMembers(symbolName(obj), "", target)
		}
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
	s.addMembers(symbol, s.typeParams(named.TypeParams()), named)
}

// addMembers lists what named is and its members under symbol, which is its own
// name or that of an alias. params is the text of its type parameters.
func (s *snapshot) addMembers(symbol, params string, named *types.Named) {
	switch u := named.Underlying().(type) {
	case *types.Interface:
		s.addInterface(symbol, params, named, u)
		return
	case *types.Struct:
		s.add(symbol, "struct%s", params)
		if isComparable(named) {
			s.add(symbol, "comparable")
			for _, param := range freeParams(named) {
				s.add(symbol, "%s %s", kindComparableForAny, param)
			}
		}
		s.addFields(symbol, "", "", named, u, map[*types.Struct]bool{})
		s.addPromotedFields(symbol, named, u, map[*types.Struct]bool{})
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
	return isComparableWith(named, nil)
}

// kindComparableForAny names a type parameter of a generic type that is comparable
// with any argument for it, also with one that is not comparable itself.
const kindComparableForAny = "comparable-for-any"

// freeParams returns the names of the type parameters that do not decide whether a
// comparable generic type is comparable. An unexported field can change that, and
// then == and map keys no longer accept the type with some arguments. A parameter
// whose constraint allows only comparable arguments is not in the list, because no
// argument shows the difference.
func freeParams(named *types.Named) []string {
	if named.TypeArgs().Len() > 0 {
		return nil
	}
	var free []string
	for param := range named.TypeParams().TypeParams() {
		if !types.Comparable(param) && isComparableWith(named, param) {
			free = append(free, param.Obj().Name())
		}
	}
	return free
}

// isComparableWith is isComparable with an argument for the parameter changed that
// is not comparable. A nil changed stands for none.
func isComparableWith(named *types.Named, changed *types.TypeParam) bool {
	if named.TypeParams().Len() == 0 || named.TypeArgs().Len() > 0 {
		return types.Comparable(named)
	}
	var args []types.Type
	for param := range named.TypeParams().TypeParams() {
		if param == changed {
			args = append(args, types.NewSlice(types.Typ[types.Int]))
		} else {
			args = append(args, types.Typ[types.Int])
		}
	}
	// The arguments need not satisfy the constraints: nothing uses the type.
	instance, err := types.Instantiate(nil, named, args, false)
	return err == nil && types.Comparable(instance)
}

// kindUnexportedMethod is the kind of a method without which a type that the package
// gives for embedding no longer satisfies the interface.
const kindUnexportedMethod = requiredPrefix + "unexported-method"

// addInterface lists the interface i, which is the underlying type of named.
func (s *snapshot) addInterface(symbol, params string, named *types.Named, i *types.Interface) {
	if !i.IsMethodSet() {
		s.add(symbol, "constraint%s %s", params, s.typeText(i))
		return
	}
	// A type outside the package can have an unexported method of the interface from an
	// embedded type of the package and write the exported methods itself. A new method
	// then breaks it, so it is incompatible. Only the generated interface of a gRPC
	// server differs: its package gives a type to embed that gets each new exported
	// method. A new unexported method counts as incompatible there too: another embedded
	// type that had all of them, as UnsafeObjectStoreServer, can lack it.
	kind, methodKind := kindInterface, kindInterfaceMethod
	if hasUnimplemented(named, i) {
		kind, methodKind = "sealed-interface", "sealed-interface-method"
	}
	s.add(symbol, "%s%s", kind, params)
	for m := range i.Methods() {
		if m.Exported() {
			s.add(symbol+"."+m.Name(), "%s %s", methodKind, s.typeText(m.Type()))
			continue
		}
		// Unexported methods of two packages are different ones, also with one name.
		s.add(symbol+"."+m.Name(), "%s %s of %s", kindUnexportedMethod, s.typeText(m.Type()), m.Pkg().Path())
	}
}

// hasUnimplemented reports whether the interface i of named has an unexported method and
// its package gives a type with every method of it, as UnimplementedObjectStoreServer is
// for ObjectStoreServer.
func hasUnimplemented(named *types.Named, i *types.Interface) bool {
	sealed := false
	for m := range i.Methods() {
		sealed = sealed || !m.Exported()
	}
	if !sealed {
		return false
	}
	base, ok := named.Obj().Pkg().Scope().Lookup("Unimplemented" + named.Obj().Name()).(*types.TypeName)
	return ok && !types.IsInterface(base.Type()) && types.Implements(types.NewPointer(base.Type()), i)
}

// addFields lists the exported fields that a selector on named reaches. The
// fields of an embedded unexported struct count as the outer type's own.
//
// The line of a field ends with its tag, because the tag decides its name in
// the serialized form. The tag of an embedded unexported struct does that for
// all the fields in it, so within, the text of the tags around u, follows. It
// also says when a pointer leads to the fields: the zero value has none then.
//
// Another package cannot name a field of an embedded unexported struct in a
// composite literal. The kind of such a field starts with promotion, which is
// empty for the fields of named itself.
func (s *snapshot) addFields(symbol, promotion, within string, named *types.Named, u *types.Struct, seen map[*types.Struct]bool) {
	if seen[u] {
		return
	}
	seen[u] = true
	for i := range u.NumFields() {
		f, tag := u.Field(i), tagText(u.Tag(i))
		switch {
		case f.Exported():
			if got, _, _ := types.LookupFieldOrMethod(named, true, f.Pkg(), f.Name()); got != f {
				continue // another field or method hides it
			}
			kind := "field"
			if f.Embedded() {
				kind = "embedded-field"
			}
			s.add(symbol+"."+f.Name(), "%s%s %s%s%s", promotion, kind, s.typeText(f.Type()), tag, within)
		case f.Embedded():
			if inner, ok := deref(f.Type()).Underlying().(*types.Struct); ok {
				around := within
				if tag != "" {
					around = " in" + tag + within
				}
				if _, pointer := types.Unalias(f.Type()).(*types.Pointer); pointer {
					around += " through a pointer"
				}
				s.addFields(symbol, "promoted-", around, named, inner, seen)
			}
		}
	}
}

// tagText returns what the tag of a field adds to its text: nothing when it has
// none.
func tagText(tag string) string {
	if tag == "" {
		return ""
	}
	return " " + strconv.Quote(tag)
}

// addPromotedFields lists the exported fields that a selector on named reaches
// through an exported embedded field in u. A new field or method of the outer
// type can hide one. The line has no tag: the embedded type decides its name in
// the serialized form.
func (s *snapshot) addPromotedFields(symbol string, named *types.Named, u *types.Struct, seen map[*types.Struct]bool) {
	if seen[u] {
		return
	}
	seen[u] = true
	for f := range u.Fields() {
		if f.Exported() {
			got, index, _ := types.LookupFieldOrMethod(named, true, f.Pkg(), f.Name())
			if got == f && throughExportedField(named, index) {
				s.add(symbol+"."+f.Name(), "promoted-field %s", s.typeText(f.Type()))
			}
		}
		if inner, ok := deref(f.Type()).Underlying().(*types.Struct); ok && f.Embedded() {
			s.addPromotedFields(symbol, named, inner, seen)
		}
	}
}

// addMethods lists the exported methods of named, those of its embedded fields
// included: they decide which interfaces the type implements, and a new field or
// method of the outer type can hide one.
func (s *snapshot) addMethods(symbol string, named *types.Named) {
	values := types.NewMethodSet(named)
	for sel := range types.NewMethodSet(types.NewPointer(named)).Methods() {
		m := sel.Obj()
		if !m.Exported() {
			continue
		}
		kind := "pointer-method"
		if values.Lookup(m.Pkg(), m.Name()) != nil {
			kind = "method"
		}
		s.add(symbol+"."+m.Name(), "%s %s", kind, s.typeText(sel.Type()))
	}
}

// throughExportedField reports whether the selection of a field, given by its
// index path, passes an exported embedded field.
func throughExportedField(t types.Type, index []int) bool {
	for _, i := range index[:len(index)-1] {
		outer, ok := deref(t).Underlying().(*types.Struct)
		if !ok {
			// Only a struct has embedded fields.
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
		fields = append(fields, text+tagText(t.Tag(i)))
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
