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
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

var update = flag.Bool("update", false, "write the baselines under api/surface instead of comparing with them")

// runGuard compares a surface with its baseline, or records it with -update.
func runGuard(t *testing.T, g Guard, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Run("../..", *update); err != nil {
		t.Error(err)
	}
}

// TestGoAPI compares the exported Go API of the tree with the committed list.
// It uses all processors, and so do TestSDKs and TestSDKChanges: they are not
// parallel, because next to each other they take longer.
func TestGoAPI(t *testing.T) {
	g, err := GoAPIGuard("../..")
	runGuard(t, g, err)
}

// TestGoAPISnapshot lists a small package that has every kind of symbol.
func TestGoAPISnapshot(t *testing.T) {
	const src = `package p

const Version = "1.2.3"
const Limit = 10
const Mode byte = 'a'

var Default *Conf

func Open(name string, opts ...func(o *Conf)) (s Store, err error) { return nil, nil }
func New() *hidden { return nil }
func Map[K comparable, V any](m map[K]V, c <-chan V) [2]K { panic(0) }
func internalOnly() {}

type Store interface {
	reader
	Put(key string, data interface{}) error
}
type reader interface{ Get(key string) error }
type Sealed interface {
	Do()
	seal()
}
type Number interface{ ~int | ~string }

type Conf struct {
	base
	*Other
	Name   string ` + "`json:\"name\"`" + `
	Shared int
	secret int
}
func (c Conf) Load() error { return nil }
func (c *Conf) Save(path string) error { return nil }

type base struct {
	Size   int
	Shared string
}
func (b *base) Reset() {}
func (b base) private() {}

type Other struct{ Anon struct{ A, b int } }
func (o *Other) Close() {}

type Level int
func (l Level) String() string { return "" }

type Pair[T any] struct{ Left, Right T }
type Pairs = Pair[int]
type Hook func(l Level)

type hidden struct{ Field rune }
func (h *hidden) Use() {}

type unused struct{ Field int }

type Runner struct{ run func() }
type Bag[T any] struct{ items []T }
`
	want := []string{
		"P.Bag struct[T any]",
		"P.Conf comparable",
		"P.Conf struct",
		"P.Conf.Anon promoted-field struct{A int; b int}",
		"P.Conf.Close method func()",
		"P.Conf.Load method func() error",
		`P.Conf.Name field string "json:\"name\""`,
		"P.Conf.Other embedded-field *P.Other",
		"P.Conf.Reset pointer-method func()",
		"P.Conf.Save pointer-method func(string) error",
		"P.Conf.Shared field int",
		"P.Conf.Size promoted-field int",
		"P.Default var *P.Conf",
		"P.Hook type func(P.Level)",
		"P.Level type int",
		"P.Level.String method func() string",
		"P.Limit const untyped int = 10",
		"P.Map func[K comparable, V any](map[K]V, <-chan (V)) [2]K",
		"P.Mode const uint8 = 97",
		"P.New func() *P.hidden",
		"P.Number constraint interface{~int | ~string}",
		"P.Open func(string, ...func(*P.Conf)) (P.Store, error)",
		"P.Other comparable",
		"P.Other field-order Anon",
		"P.Other struct",
		"P.Other.Anon field struct{A int; b int}",
		"P.Other.Close pointer-method func()",
		"P.Pair comparable",
		"P.Pair field-order Left, Right",
		"P.Pair struct[T any]",
		"P.Pair.Left field T",
		"P.Pair.Right field T",
		"P.Pairs alias = P.Pair[int]",
		"P.Runner struct",
		"P.Sealed interface",
		"P.Sealed.Do interface-method func()",
		"P.Sealed.seal required-unexported-method func() of " + modulePath + "/p",
		"P.Store interface",
		"P.Store.Get interface-method func(string) error",
		"P.Store.Put interface-method func(string, any) error",
		"P.Version const untyped string = VERSION",
		"P.hidden comparable",
		"P.hidden field-order Field",
		"P.hidden struct",
		"P.hidden.Field field int32",
		"P.hidden.Use pointer-method func()",
		modulePath + "/p package p",
	}
	if d := CompareLines(want, listSource(t, modulePath+"/p", src)); !d.Empty() {
		t.Error("the list differs from the wanted one:\n" + d.String())
	}
}

// listSource lists the package with the source src. The lines have P for the
// package path.
func listSource(t *testing.T, pkgPath, src string) []string {
	t.Helper()
	return listPackage(checkPackage(t, pkgPath, src, nil))
}

// checkPackage compiles one file as far as its types. It can import dep.
func checkPackage(t *testing.T, pkgPath, src string, dep *types.Package) *types.Package {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	config := types.Config{Importer: importOne{dep}}
	pkg, err := config.Check(pkgPath, fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return pkg
}

// importOne gives its package for every import.
type importOne struct{ pkg *types.Package }

func (i importOne) Import(string) (*types.Package, error) { return i.pkg, nil }

func listPackage(pkg *types.Package) []string {
	pkgPath := pkg.Path()
	s := newSnapshot("1.2.3")
	s.addPackage(pkg)
	var lines []string
	for _, line := range s.sorted() {
		lines = append(lines, strings.ReplaceAll(line, pkgPath+".", "P."))
	}
	return lines
}

// TestGoAPIPackageName renames only the package. A caller that imports it
// without a name of its own then has the old name in its code.
func TestGoAPIPackageName(t *testing.T) {
	const body = "\n\nfunc New() {}\n"
	d := CompareLines(listSource(t, modulePath+"/p", "package p"+body), listSource(t, modulePath+"/p", "package q"+body))
	if !d.Incompatible() {
		t.Errorf("another package name is compatible:\n%s", d)
	}
}

// TestGoAPIUnexportedMethod changes the unexported methods of an interface. A type of
// another package has them from a type that it embeds, such as Unsafe.
// TestGoAPIGenericComparable changes the unexported fields of a generic struct. A
// caller can use it with an argument that is not comparable as long as no field needs
// a comparable one.
func TestGoAPIGenericComparable(t *testing.T) {
	const other = "type Other[T any] struct{ value T }\ntype Link[T any] struct{ next *T }\n"
	for _, tc := range []struct {
		name, old, changed string
		want               string // the line that is lost, or empty
		incompatible       bool
	}{
		{"a field of the parameter", "[T any] struct{ hidden int }", "[T any] struct{ hidden int; value T }",
			"P.S comparable-for-any T", true},
		{"an array of the parameter", "[T any] struct{ hidden int }", "[T any] struct{ hidden int; value [2]T }",
			"P.S comparable-for-any T", true},
		{"a struct with the parameter", "[T any] struct{ hidden int }", "[T any] struct{ hidden int; value Other[T] }",
			"P.S comparable-for-any T", true},
		{"the second parameter", "[T, U any] struct{ value T }", "[T, U any] struct{ value T; second U }",
			"P.S comparable-for-any U", true},
		{"a parameter of some kinds", "[T ~int | ~[]int] struct{ hidden int }", "[T ~int | ~[]int] struct{ hidden int; value T }",
			"P.S comparable-for-any T", true},
		{"a pointer to the parameter", "[T any] struct{ hidden int }", "[T any] struct{ hidden int; value *T }", "", false},
		{"a struct with a pointer", "[T any] struct{ hidden int }", "[T any] struct{ hidden int; value Link[T] }", "", false},
		{"a comparable parameter", "[T comparable] struct{ hidden int }", "[T comparable] struct{ hidden int; value T }", "", false},
		{"a parameter of comparable kinds", "[T ~int | ~string] struct{ hidden int }",
			"[T ~int | ~string] struct{ hidden int; value T }", "", false},
		{"a field less", "[T any] struct{ hidden int; value T }", "[T any] struct{ hidden int }", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := func(s string) []string {
				return listSource(t, modulePath+"/p", "package p\n\n"+other+"type S"+s+"\n")
			}
			d := CompareLines(list(tc.old), list(tc.changed))
			if d.Incompatible() != tc.incompatible {
				t.Errorf("incompatible is %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
			if tc.want != "" && !slices.Equal(d.Removed, []string{tc.want}) {
				t.Errorf("the lost lines are %q, want %q", d.Removed, tc.want)
			}
		})
	}
}

func TestGoAPIUnexportedMethod(t *testing.T) {
	const source = "package p\n\ntype Unsafe interface{ seal() }\ntype Sealed interface {\n\tDo()\n\tseal()\n}\n"
	for _, tc := range []struct {
		name, old, text string
		incompatible    bool
	}{
		{"a second unexported method", "\tseal()\n", "\tseal()\n\tother()\n", true},
		{"another signature", "\tseal()\n", "\tseal(int)\n", true},
		{"another name", "\tseal()\n", "\tother()\n", true},
		{"a second exported method", "\tDo()\n", "\tDo()\n\tGo()\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(source, tc.old, tc.text, 1)
			d := CompareLines(listSource(t, modulePath+"/p", source), listSource(t, modulePath+"/p", changed))
			if d.Empty() || d.Incompatible() != tc.incompatible {
				t.Errorf("incompatible is %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
}

// TestGoAPIUnimplemented adds a method to an interface whose package gives a type to
// embed, as the generated code of a gRPC server does.
func TestGoAPIUnimplemented(t *testing.T) {
	const (
		server = "package p\n\ntype Server interface {\n\tDo()\n\tseal()\n}\n"
		base   = "type UnimplementedServer struct{}\nfunc (UnimplementedServer) Do() {}\nfunc (UnimplementedServer) seal() {}\n"
		added  = "func (UnimplementedServer) Go() {}\n"
	)
	wider := strings.Replace(server, "\tDo()\n", "\tDo()\n\tGo()\n", 1)
	further := strings.Replace(server, "\tseal()\n", "\tseal()\n\tother()\n", 1)
	for _, tc := range []struct {
		name, old, current string
		incompatible       bool
	}{
		{"a method that the type to embed gets", server + base, wider + base + added, false},
		{"a method that the type to embed lacks", server + base, wider + base, true},
		{"no type to embed", server, wider, true},
		{"the type to embed is an interface", server + "type UnimplementedServer interface{ Server }\n",
			wider + "type UnimplementedServer interface{ Server }\n", true},
		{"an unexported method", server + base, further + base + "func (UnimplementedServer) other() {}\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := CompareLines(listSource(t, modulePath+"/p", tc.old), listSource(t, modulePath+"/p", tc.current))
			if d.Empty() || d.Incompatible() != tc.incompatible {
				t.Errorf("incompatible is %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
}

// TestGoAPIComparable adds one unexported field to a struct.
func TestGoAPIComparable(t *testing.T) {
	for _, tc := range []struct {
		field        string
		incompatible bool
	}{{"b int", false}, {"b []int", true}, {"b func()", true}} {
		for _, params := range []string{"", "[T any]"} {
			start := "package p\n\ntype S" + params + " struct { a int; "
			d := CompareLines(listSource(t, modulePath+"/p", start+"}"), listSource(t, modulePath+"/p", start+tc.field+" }"))
			if d.Incompatible() != tc.incompatible {
				t.Errorf("S%s with the new field %q: incompatible = %v, want %v:\n%s", params, tc.field, d.Incompatible(), tc.incompatible, d)
			}
		}
	}
}

// TestGoAPIPromoted changes what a struct with an unexported field gets from its
// embedded fields. The embedded types and the lines of the fields stay.
func TestGoAPIPromoted(t *testing.T) {
	const embedded = "id int; *Other"
	for _, tc := range []struct {
		name, old, current string
		incompatible       bool
	}{
		{"a field hides a method", embedded, embedded + "; Close bool", true},
		{"a field hides a method of an embedded interface", "id int; Closer", "id int; Closer; Close bool", true},
		{"a field hides a method at a greater depth", "id int; Outer", "id int; Outer; Close bool", true},
		{"a second embedded field with the same method", embedded, embedded + "; Another", true},
		{"a field hides a field", embedded, embedded + "; Name bool", true},
		{"a field hides a field at a greater depth", "id int; Outer", "id int; Outer; Name bool", true},
		{"a second embedded field with the same field", embedded, embedded + "; Named", true},
		{"an unexported embedded struct hides a field", "id int; Outer", "id int; Outer; hiding", true},
		{"a new field", embedded, embedded + "; Size int", false},
		{"a new embedded field", "id int", embedded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := func(fields string) []string {
				return listSource(t, modulePath+"/p", `package p

type Closer interface{ Close() }

type Other struct{ Name string }

func (o *Other) Close() {}

type Outer struct{ *Other }

type Another struct{ id int }

func (a Another) Close() {}

type Named struct{ Name string }

type hiding struct{ Name bool }

type S struct { `+fields+" }")
			}
			d := CompareLines(list(tc.old), list(tc.current))
			if d.Incompatible() != tc.incompatible || d.Empty() {
				t.Errorf("incompatible = %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
}

// TestGoAPIPromotedMethodSet embeds a type by value, whose pointer methods are
// then no longer methods of the outer value.
func TestGoAPIPromotedMethodSet(t *testing.T) {
	list := func(field, method string) []string {
		return listSource(t, modulePath+"/p", "package p\n\ntype Other struct{ id int }\n\nfunc (o *Other) Close() {}\n\n"+
			"type S struct { id int; "+field+" }\n"+method)
	}
	pointer, value := list("*Other", ""), list("Other", "")
	if want := "P.S.Close method func()"; !slices.Contains(pointer, want) {
		t.Errorf("no line %q in %q", want, pointer)
	}
	if want := "P.S.Close pointer-method func()"; !slices.Contains(value, want) {
		t.Errorf("no line %q in %q", want, value)
	}
	if d := CompareLines(value, list("Other", "\nfunc (s *S) Close() {}\n")); !d.Empty() {
		t.Errorf("a method of the type in place of the same embedded one is a change:\n%s", d)
	}
}

// TestGoAPITags changes only the tags of a struct. They decide the names in its
// serialized form, such as that of replication.FileSystemEvent.
func TestGoAPITags(t *testing.T) {
	const old = "Path string `json:\"path\"`"
	for _, tc := range []struct {
		name, old, current string
		incompatible       bool
	}{
		{"another name", old, "Path string `json:\"file\"`", true},
		{"another option", old, "Path string `json:\"path,omitempty\"`", true},
		{"a tag removed", old, "Path string", true},
		{"a tag added", "Path string", old, true},
		{"an embedded field", "Base `json:\"base\"`", "Base `json:\"root\"`", true},
		{"a tag added to an embedded unexported struct", "inner", "inner `json:\"inner\"`", true},
		{"another tag on an embedded unexported struct", "inner `json:\"a\"`", "inner `json:\"b\"`", true},
		{"a tag around an embedded unexported struct", "outer", "outer `json:\"outer\"`", true},
		{"a tag of a field in an anonymous struct", "Anon struct { " + old + " }", "Anon struct { Path string }", true},
		{"an unexported field", "path string `json:\"a\"`", "path string `json:\"b\"`", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := func(fields string) []string {
				return listSource(t, modulePath+"/p", `package p

type Base struct{ ID int }

type inner struct{ Size int }

type outer struct{ inner }

type S struct { `+fields+" }")
			}
			d := CompareLines(list(tc.old), list(tc.current))
			if d.Incompatible() != tc.incompatible {
				t.Errorf("incompatible = %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
		})
	}
}

// TestGoAPIFieldOrder changes a struct that another package can write without
// field names, such as PutResult{true, message, etag}.
func TestGoAPIFieldOrder(t *testing.T) {
	const old = "Success bool; Message, ETag string"
	for _, tc := range []struct {
		name, old, current string
		incompatible       bool
	}{
		{"two fields of one type swapped", old, "Success bool; ETag, Message string", true},
		{"a field moved to the end", old, "Message, ETag string; Success bool", true},
		{"a field added at the end", old, old + "; Size int", true},
		{"a field added at the start", old, "Size int; " + old, true},
		{"a field added and two swapped", old, "Success bool; ETag, Message string; Size int", true},
		{"a field removed", old, "Success bool; Message string", true},
		{"an embedded field moved", "Base; Name string", "Name string; Base", true},
		// A literal without field names no longer compiles.
		{"an unexported field added", old, old + "; note string", true},
		{"a field added to a struct of one field", "Name string", "Name string; Size int", true},
		{"an unexported field added to a struct of one field", "Name string", "Name string; note string", true},
		{"swapped with an unexported field", old + "; note string", "ETag, Message string; Success bool; note string", false},
		{"an unexported field removed", old + "; note string", old, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := func(fields string) []string {
				return listSource(t, modulePath+"/p", "package p\n\ntype Base struct{ ID int }\n\ntype S struct { "+fields+" }")
			}
			d := CompareLines(list(tc.old), list(tc.current))
			if d.Incompatible() != tc.incompatible {
				t.Errorf("incompatible = %v, want %v:\n%s", d.Incompatible(), tc.incompatible, d)
			}
			if d.Empty() && tc.name != "swapped with an unexported field" {
				t.Error("the change is not reported")
			}
		})
	}
}

// TestGoAPILiteralField moves a field of a struct that another package cannot
// write without field names. A selector still reaches the field, but a
// composite literal with its name no longer compiles.
func TestGoAPILiteralField(t *testing.T) {
	for _, tc := range []struct{ name, old, current, removed string }{
		{"into an unexported struct", "id int; Entries []int", "id int; entries", "P.S.Entries field []int"},
		{"into an unexported struct behind a pointer", "id int; Entries []int", "id int; *entries", "P.S.Entries field []int"},
		{"two unexported structs deep", "id int; Entries []int", "id int; outer", "P.S.Entries field []int"},
		{"an embedded field into an unexported struct", "id int; Base", "id int; based", "P.S.Base embedded-field P.Base"},
		// The zero value of the outer struct has no such field any more.
		{"the unexported struct behind a pointer", "id int; entries", "id int; *entries", "P.S.Entries promoted-field []int"},
		{"into an exported struct", "id int; Entries []int", "id int; Listed", "P.S.Entries field []int"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := func(fields string) []string {
				return listSource(t, modulePath+"/p", `package p

type Base struct{ ID int }

type Listed struct{ Entries []int }

type entries struct{ Entries []int }

type outer struct{ entries }

type based struct{ Base }

type S struct { `+fields+" }")
			}
			d := CompareLines(list(tc.old), list(tc.current))
			if !slices.Contains(d.Removed, tc.removed) {
				t.Errorf("the line %q is not reported as removed:\n%s", tc.removed, d)
			}
		})
	}
}

// protoPath is the package of the generated gRPC code.
const protoPath = modulePath + "/api/proto"

// TestGoAPIGenerated adds an RPC to the generated interfaces and removes one. A
// type of another module can implement the interface of the client and stops
// compiling with the new RPC. One that implements the interface of the server
// through the embedded generated type gets the new method.
func TestGoAPIGenerated(t *testing.T) {
	const (
		client    = "package p\n\ntype Client interface { Get() }\n"
		server    = "package p\n\ntype Server interface { Get(); mustEmbed() }\ntype UnimplementedServer struct{}\nfunc (UnimplementedServer) Get() {}\nfunc (UnimplementedServer) mustEmbed() {}\n"
		stub      = "type stub struct{}\nfunc (stub) Get() {}\nvar _ Client = stub{}\n"
		embedding = "type own struct{ UnimplementedServer }\nfunc (own) Get() {}\nvar _ Server = own{}\n"
	)
	for _, tc := range []struct {
		name, source, user, old, text string
		stops                         bool
	}{
		{"client", client, stub, "Get() }", "Get(); Put() }", true},
		{"server", server, embedding, "mustEmbed() }\n", "mustEmbed(); Put() }\nfunc (UnimplementedServer) Put() {}\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			added := strings.Replace(tc.source, tc.old, tc.text, 1)
			if err := checkSource(t, tc.source+tc.user); err != nil {
				t.Fatal(err)
			}
			if err := checkSource(t, added+tc.user); (err != nil) != tc.stops {
				t.Errorf("an existing implementation with the new method: got the error %v, want one: %t", err, tc.stops)
			}
			one, two := listSource(t, protoPath, tc.source), listSource(t, protoPath, added)
			if d := CompareLines(one, two); d.Empty() || d.Incompatible() != tc.stops {
				t.Errorf("a new RPC:\n%swant an incompatible change: %t", d, tc.stops)
			}
			if d := CompareLines(two, one); !d.Incompatible() {
				t.Errorf("a removed RPC:\n%swant an incompatible change", d)
			}
		})
	}
}

// checkSource compiles one file as far as its types.
// TestGoAPIAlias changes a type of another package, which a public alias names.
// The alias itself stays the same.
func TestGoAPIAlias(t *testing.T) {
	const (
		dependency = "example.com/dep"
		source     = `package dep

type Stream[T any] interface { Send(T) error }
type Conf struct { Name string; note string }
func (c Conf) Load() error { return nil }
func (c *Conf) Save() {}
func (c *Conf) reset() {}
type Level int
func (l Level) String() string { return "" }
`
		user = `package p

import "example.com/dep"

type (
	Stream = dep.Stream[int]
	Conf = dep.Conf
	Pointer = *dep.Conf
	Level = dep.Level
)
`
	)
	list := func(t *testing.T, pkgPath, dep string) []string {
		return listPackage(checkPackage(t, pkgPath, user, checkPackage(t, dependency, dep, nil)))
	}
	want := []string{
		modulePath + "/p package p",
		"P.Conf alias = example.com/dep.Conf",
		"P.Conf comparable",
		"P.Conf struct",
		"P.Conf.Load method func() error",
		"P.Conf.Name field string",
		"P.Conf.Save pointer-method func()",
		"P.Level alias = example.com/dep.Level",
		"P.Level type int",
		"P.Level.String method func() string",
		"P.Pointer alias = *example.com/dep.Conf",
		"P.Pointer comparable",
		"P.Pointer struct",
		"P.Pointer.Load method func() error",
		"P.Pointer.Name field string",
		"P.Pointer.Save pointer-method func()",
		"P.Stream alias = example.com/dep.Stream[int]",
		"P.Stream interface",
		"P.Stream.Send interface-method func(int) error",
	}
	if got := list(t, modulePath+"/p", source); !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, tc := range []struct {
		name, old, text string
		incompatible    bool
	}{
		{"changed method of an interface", "Send(T) error", "Send(T)", true},
		{"removed method of an interface", "Send(T) error", "", true},
		{"new method of an interface", "Send(T) error", "Send(T) error; Close()", true},
		{"changed method", "Load() error { return nil }", "Load() {}", true},
		{"removed method", "func (c *Conf) Save() {}", "", true},
		{"new method", "reset()", "Reset()", false},
		{"changed field", "Name string", "Name []byte", true},
		{"removed field", "Name string;", "", true},
		{"changed type", "Level int", "Level int64", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// An alias in the generated package names a type that is not generated.
			for _, pkgPath := range []string{modulePath + "/p", protoPath} {
				one, two := list(t, pkgPath, source), list(t, pkgPath, strings.Replace(source, tc.old, tc.text, 1))
				if d := CompareLines(one, two); d.Empty() || d.Incompatible() != tc.incompatible {
					t.Errorf("%s:\n%swant an incompatible change: %t", pkgPath, d, tc.incompatible)
				}
			}
		})
	}
	t.Run("type of this module", func(t *testing.T) {
		dep := checkPackage(t, modulePath+"/dep", source, nil)
		for _, line := range listPackage(checkPackage(t, modulePath+"/p", user, dep)) {
			if !strings.Contains(line, " alias = ") && !strings.Contains(line, " package ") {
				t.Errorf("the list has the line %q, which is in the list of the type itself", line)
			}
		}
	})
}

func checkSource(t *testing.T, src string) error {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = new(types.Config).Check("p", fset, []*ast.File{file}, nil)
	return err
}

// writeModules writes the modules of goModules under root. Each has the source
// file and the go.mod text after its module line.
func writeModules(t *testing.T, root, goMod, src string) {
	t.Helper()
	for _, dir := range goModules {
		writeFile(t, filepath.Join(root, dir, "go.mod"), "module "+path.Join(modulePath, dir)+"\n\n"+goMod)
		writeFile(t, filepath.Join(root, dir, "p.go"), src)
	}
}

func writeFile(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestGoAPILoad lists small modules, and proves that a tree that does not
// load is an error and not a shorter list.
func TestGoAPILoad(t *testing.T) {
	t.Parallel()
	const (
		good  = "package p\n\nimport \"io\"\n\nfunc Copy(r io.Reader) error { _, err := io.ReadAll(r); return err }\n"
		goMod = "go 1.27.0\n"
	)
	for _, tc := range []struct {
		name, src, want string
	}{
		{"loads", good, ""},
		{"syntax error", "package p\n\nfunc {\n", "expected"},
		{"type error", "package p\n\nvar V Missing\n", "undefined: Missing"},
		{"missing module", "package p\n\nimport _ \"example.com/missing\"\n", "example.com/missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeModules(t, root, goMod, tc.src)
			got, err := GoAPI(root, "")
			if tc.want != "" {
				wantErr(t, err, tc.want)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := []string{
				modulePath + " package p",
				modulePath + ".Copy func(io.Reader) error",
				modulePath + "/api/sdks/go package p",
				modulePath + "/api/sdks/go.Copy func(io.Reader) error",
				modulePath + "/backup package p",
				modulePath + "/backup.Copy func(io.Reader) error",
			}
			if !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
	for _, dir := range goModules {
		t.Run("no go.mod in "+dir, func(t *testing.T) {
			root := t.TempDir()
			writeModules(t, root, goMod, good)
			if err := os.Remove(filepath.Join(root, dir, "go.mod")); err != nil {
				t.Fatal(err)
			}
			if _, err := GoAPI(root, ""); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("got %v, want %v", err, fs.ErrNotExist)
			}
		})
	}
	wantErr(t, loadErrors(nil), "no Go packages")
}

// TestGoAPILoadOwnModule gives each module its own copy of a dependency. That
// is an error in a workspace, whose module graph also needs modules that no
// module of the repository downloads alone.
func TestGoAPILoadOwnModule(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeModules(t, root,
		"go 1.27.0\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ./dep\n",
		"package p\n\nimport \"example.com/dep\"\n\nconst Name = dep.Name\n")
	var want []string
	for _, dir := range goModules {
		writeFile(t, filepath.Join(root, dir, "dep", "go.mod"), "module example.com/dep\n\ngo 1.27.0\n")
		writeFile(t, filepath.Join(root, dir, "dep", "dep.go"), "package dep\n\nconst Name = \""+dir+"\"\n")
		pkgPath := path.Join(modulePath, dir)
		want = append(want, pkgPath+" package p", pkgPath+".Name const untyped string = \""+dir+"\"")
	}
	got, err := GoAPI(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestGoAPIOneTarget changes a declaration in a Windows file alone. The guard
// must see it and name the target, whatever the machine it runs on.
func TestGoAPIOneTarget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeModules(t, root, "go 1.27.0\n", "package p\n")
	writeFile(t, filepath.Join(root, versionFile), "0.1.0-alpha\n")
	writeFile(t, filepath.Join(root, "dir_unix.go"), "//go:build !windows\n\npackage p\n\nfunc Dir() string { return \"\" }\n")
	windows := filepath.Join(root, "dir_windows.go")
	guard := func(src string) Guard {
		t.Helper()
		writeFile(t, windows, src)
		g, err := GoAPIGuard(root)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}

	before := guard("package p\n\nfunc Dir() string { return \"\" }\n")
	if want := modulePath + ".Dir func() string\n"; !strings.Contains(string(before.Current), want) {
		t.Errorf("a line that all targets share is not written once:\n%s", before.Current)
	}
	after := guard("package p\n\nfunc Dir() (string, error) { return \"\", nil }\n\nfunc Drive() string { return \"\" }\n")
	d, err := after.Compare(before.Current)
	if err != nil {
		t.Fatal(err)
	}
	want := LineDiff{
		Removed: []string{modulePath + ".Dir func() string // windows/amd64"},
		Changed: []string{modulePath + ".Dir func() (string, error) // windows/amd64"},
		Added:   []string{modulePath + ".Drive func() string // windows/amd64"},
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("got:\n%swant:\n%s", d, want)
	}
	if d, err := after.Compare(after.Current); err != nil || !d.Empty() {
		t.Errorf("the guard differs from its own baseline: %v\n%s", err, d)
	}
}

// TestGoAPIOneBuild moves an exported function between files with and without a
// build tag. Every backend together has it before and after.
func TestGoAPIOneBuild(t *testing.T) {
	t.Parallel()
	const (
		open     = modulePath + ".Open func()"
		untagged = "package p\n\nfunc Open() {}\n"
		s3       = "//go:build awss3\n\n" + untagged
		both     = "//go:build awss3 && glacier\n\n" + untagged
		notWin   = "//go:build awss3 || !windows\n\n" + untagged
	)
	for _, tc := range []struct {
		name, old, current string
		want               LineDiff
	}{
		{"untagged to one backend", untagged, s3, LineDiff{Removed: []string{
			open + " // with no-tags, local, gcpstorage, azureblob, glacier, azurearchive",
		}}},
		{"one backend to two", s3, both, LineDiff{Removed: []string{open + " // with awss3"}}},
		{"untagged to one backend on Windows", untagged, notWin, LineDiff{Removed: []string{
			open + " // windows/amd64 with no-tags, local, gcpstorage, azureblob, glacier, azurearchive",
		}}},
		{"one backend to untagged", s3, untagged, LineDiff{Added: []string{
			open + " // with no-tags, local, gcpstorage, azureblob, glacier, azurearchive",
		}}},
		{"one backend to more on some platforms", s3, notWin, LineDiff{Added: []string{
			open + " // darwin/amd64, darwin/arm64, linux/amd64, linux/arm64" +
				" with no-tags, local, gcpstorage, azureblob, glacier, azurearchive",
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeModules(t, root, "go 1.27.0\n", "package p\n")
			writeFile(t, filepath.Join(root, versionFile), "0.1.0-alpha\n")
			guard := func(src string) Guard {
				t.Helper()
				writeFile(t, filepath.Join(root, "open.go"), src)
				g, err := GoAPIGuard(root)
				if err != nil {
					t.Fatal(err)
				}
				return g
			}
			before, after := guard(tc.old), guard(tc.current)
			d, err := after.Compare(before.Current)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(d, tc.want) {
				t.Errorf("got:\n%swant:\n%s", d, tc.want)
			}
			if d, err := after.Compare(after.Current); err != nil || !d.Empty() {
				t.Errorf("the guard differs from its own baseline: %v\n%s", err, d)
			}
		})
	}
}

// TestReleaseTargets keeps the targets of the guard equal to those that the
// release workflow builds the commands for.
func TestReleaseTargets(t *testing.T) {
	text, err := os.ReadFile("../../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct {
					Include []struct{ Goos, Goarch string }
				}
			}
		}
	}
	if err := yaml.Unmarshal(text, &workflow); err != nil {
		t.Fatal(err)
	}
	var built []string
	for _, job := range workflow.Jobs {
		for _, build := range job.Strategy.Matrix.Include {
			if build.Goos != "" {
				built = append(built, build.Goos+"/"+build.Goarch)
			}
		}
	}
	slices.Sort(built)
	if built = slices.Compact(built); !slices.Equal(built, releaseTargets) {
		t.Errorf("release.yml builds %q, and the guard loads %q", built, releaseTargets)
	}
}

// TestSurfaceUpdate proves that `make surface-update` runs every test that the
// table in surfaces.md names, so no baseline stays old while the target
// reports success.
func TestSurfaceUpdate(t *testing.T) {
	makefile, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	_, recipe, _ := strings.Cut(string(makefile), "\nsurface-update:")
	recipe, _, _ = strings.Cut(recipe, "\n\n")
	doc, err := os.ReadFile("../../docs/architecture/surfaces.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := regexp.MustCompile("(?m)\\| `(Test\\w+)` in `([\\w/]+)` \\|$").FindAllStringSubmatch(string(doc), -1)
	if len(rows) == 0 {
		t.Fatal("surfaces.md names no test")
	}
	for _, row := range rows {
		name, dir := regexp.MustCompile(`\b`+row[1]+`\b`), regexp.MustCompile(` \./`+row[2]+` `)
		if !slices.ContainsFunc(strings.Split(recipe, "\n"), func(line string) bool {
			return name.MatchString(line) && dir.MatchString(line) && strings.HasSuffix(line, " -update")
		}) {
			t.Errorf("surface-update does not run %s in %s with -update", row[1], row[2])
		}
	}
}

func TestCompareTargets(t *testing.T) {
	const (
		open    = "m/p.Open func()"
		windows = open + " // windows/amd64"
		linux   = open + " // linux/amd64, linux/arm64"
		text    = `m/p.Text const untyped string = " // windows/amd64"`
	)
	for _, tc := range []struct {
		name         string
		old, current string
		want         LineDiff
	}{
		{"same mark", windows, windows, LineDiff{}},
		{"a text that looks like a mark", text, text, LineDiff{}},
		{"gained by the other targets", windows, open, LineDiff{
			Added: []string{open + " // darwin/amd64, darwin/arm64, linux/amd64, linux/arm64"},
		}},
		{"lost by all targets but one", open, windows, LineDiff{
			Removed: []string{open + " // darwin/amd64, darwin/arm64, linux/amd64, linux/arm64"},
		}},
		{"moved to another target", linux, windows, LineDiff{Removed: []string{linux}, Added: []string{windows}}},
		{"only on a target that is no longer released", open + " // plan9/386", text, LineDiff{
			Removed: []string{open + " // plan9/386"}, Added: []string{text},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := compareTargets([]string{tc.old}, []string{tc.current})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got:\n%swant:\n%s", got, tc.want)
			}
		})
	}
}

func TestGoAPIPublicPackages(t *testing.T) {
	for pkgPath, want := range map[string]bool{
		modulePath + "/pkg/common":       true,
		modulePath + "/backup/pkg/repo":  true,
		modulePath + "/internal/surface": false,
		modulePath + "/backup/internal":  false,
		protoPath:                        true,
		modulePath + "-other/pkg":        false,
		"io":                             false,
	} {
		if got := isPublic(pkgPath); got != want {
			t.Errorf("isPublic(%q) = %v, want %v", pkgPath, got, want)
		}
	}
}

func TestGoAPICompare(t *testing.T) {
	const (
		open     = "m/p.Open func(string) (m/p.Store, error)"
		openCtx  = "m/p.Open func(context.Context, string) (m/p.Store, error)"
		store    = "m/p.Store interface"
		storeGet = "m/p.Store.Get interface-method func(string) error"
		storePut = "m/p.Store.Put interface-method func(string) error"
		conf     = "m/p.Conf struct"
		confName = "m/p.Conf.Name field string"
		confLoad = "m/p.Conf.Load method func() error"
		confMust = "m/p.Conf.--must required-flag string"
		confMay  = "m/p.Conf.--must flag string"
		closeAll = "m/p.CloseAll func()"
		other    = "m/p.Other interface"
		otherGet = "m/p.Other.Get interface-method func()"
	)
	base := []string{open, store, storeGet, conf}
	without := func(line string) []string {
		return slices.DeleteFunc(slices.Clone(base), func(l string) bool { return l == line })
	}
	with := func(lines ...string) []string { return append(slices.Clone(base), lines...) }

	for _, tc := range []struct {
		name         string
		current      []string
		want         LineDiff
		incompatible bool
	}{
		{"same", base, LineDiff{}, false},
		{"same in another order", []string{conf, storeGet, store, open}, LineDiff{}, false},
		{"removed symbol", without(open), LineDiff{Removed: []string{open}}, true},
		{
			"changed signature", append(without(open), openCtx),
			LineDiff{Removed: []string{open}, Changed: []string{openCtx}}, true,
		},
		{"removed interface method", without(storeGet), LineDiff{Removed: []string{storeGet}}, true},
		{"method added to an interface", with(storePut), LineDiff{Required: []string{storePut}}, true},
		{"added function", with(closeAll), LineDiff{Added: []string{closeAll}}, false},
		{"added field and method", with(confName, confLoad), LineDiff{Added: []string{confLoad, confName}}, false},
		{"added interface with its method", with(other, otherGet), LineDiff{Added: []string{other, otherGet}}, false},
		{
			"added function beside a removed one", append(without(open), closeAll),
			LineDiff{Removed: []string{open}, Added: []string{closeAll}}, true,
		},
		{"required flag on an existing symbol", with(confMust), LineDiff{Required: []string{confMust}}, true},
		{"optional flag on an existing symbol", with(confMay), LineDiff{Added: []string{confMay}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CompareLines(base, tc.current)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got:\n%swant:\n%s", got, tc.want)
			}
			if got.Incompatible() != tc.incompatible {
				t.Errorf("Incompatible() = %v, want %v", got.Incompatible(), tc.incompatible)
			}
			if wantEmpty := reflect.DeepEqual(tc.want, LineDiff{}); got.Empty() != wantEmpty {
				t.Errorf("Empty() = %v, want %v", got.Empty(), wantEmpty)
			}
			for _, line := range slices.Concat(tc.want.Removed, tc.want.Changed, tc.want.Required, tc.want.Added) {
				if !strings.Contains(got.String(), line) {
					t.Errorf("the text of the difference does not name %q", line)
				}
			}
		})
	}
}
