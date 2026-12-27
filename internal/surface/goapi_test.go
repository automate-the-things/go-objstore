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
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write the baselines under api/surface instead of comparing with them")

// TestGoAPI compares the exported Go API of the tree with the committed list.
func TestGoAPI(t *testing.T) {
	const root = "../.."
	version, err := os.ReadFile(filepath.Join(root, "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	current, err := GoAPI(root, strings.TrimSpace(string(version)))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, GoAPIFile)
	if *update {
		if err := os.WriteFile(file, []byte(strings.Join(current, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkGoAPI(strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"), current); err != nil {
		t.Error(err)
	}
}

func TestGoAPICheck(t *testing.T) {
	const run, stop = "m/p.Run func()", "m/p.Stop func()"
	for _, tc := range []struct {
		name         string
		old, current []string
		want         []string
	}{
		{"same", []string{run}, []string{run}, nil},
		{"incompatible", []string{run, stop}, []string{run}, []string{"incompatible", stop, "make surface-update"}},
		{"additive", []string{run}, []string{run, stop}, []string{"compatible addition", stop, "make surface-update"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkGoAPI(tc.old, tc.current)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("got %v, want no error", err)
				}
				return
			}
			for _, text := range tc.want {
				wantErr(t, err, text)
			}
		})
	}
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
	Name   string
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
`
	want := []string{
		"P.Conf struct",
		"P.Conf.Load method func() error",
		"P.Conf.Name field string",
		"P.Conf.Other embedded-field *P.Other",
		"P.Conf.Reset pointer-method func()",
		"P.Conf.Save pointer-method func(string) error",
		"P.Conf.Shared field int",
		"P.Conf.Size field int",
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
		"P.Other struct",
		"P.Other.Anon field struct{A int; b int}",
		"P.Other.Close pointer-method func()",
		"P.Pair struct[T any]",
		"P.Pair.Left field T",
		"P.Pair.Right field T",
		"P.Pairs alias = P.Pair[int]",
		"P.Sealed sealed-interface",
		"P.Sealed.Do sealed-interface-method func()",
		"P.Store interface",
		"P.Store.Get interface-method func(string) error",
		"P.Store.Put interface-method func(string, any) error",
		"P.Version const untyped string = VERSION",
		"P.hidden struct",
		"P.hidden.Field field int32",
		"P.hidden.Use pointer-method func()",
	}
	const pkgPath = modulePath + "/p"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := new(types.Config).Check(pkgPath, fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := newSnapshot("1.2.3")
	s.addPackage(pkg)
	var got []string
	for _, line := range s.sorted() {
		got = append(got, strings.ReplaceAll(line, pkgPath+".", "P."))
	}
	d := CompareGoAPI(want, got)
	if !d.Empty() {
		t.Error("the list differs from the wanted one:\n" + d.String())
	}
}

// TestGoAPILoad lists small modules, and proves that a tree that does not
// load is an error and not a shorter list.
func TestGoAPILoad(t *testing.T) {
	const (
		good    = "package p\n\nimport \"io\"\n\nfunc Copy(r io.Reader) error { _, err := io.ReadAll(r); return err }\n"
		goodMod = "go 1.27.0\n"
	)
	for _, tc := range []struct {
		name, goLine, src, want string
	}{
		{"loads", goodMod, good, ""},
		{"no go line", "", good, "no go line"},
		{"syntax error", goodMod, "package p\n\nfunc {\n", "expected"},
		{"type error", goodMod, "package p\n\nvar V Missing\n", "undefined: Missing"},
		{"missing module", goodMod, "package p\n\nimport _ \"example.com/missing\"\n", "example.com/missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range goModules {
				name := path.Join(modulePath, dir)
				files := map[string]string{"go.mod": "module " + name + "\n\n" + tc.goLine, "p.go": tc.src}
				for file, text := range files {
					if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(root, dir, file), []byte(text), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, err := GoAPI(root, "")
			if tc.want != "" {
				wantErr(t, err, tc.want)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := []string{
				modulePath + ".Copy func(io.Reader) error",
				modulePath + "/api/sdks/go.Copy func(io.Reader) error",
				modulePath + "/backup.Copy func(io.Reader) error",
			}
			if !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
	if _, err := GoAPI(t.TempDir(), ""); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a directory without a module: got %v, want %v", err, fs.ErrNotExist)
	}
	wantErr(t, loadErrors(nil), "no Go packages")
}

func TestGoAPIPublicPackages(t *testing.T) {
	for pkgPath, want := range map[string]bool{
		modulePath + "/pkg/common":       true,
		modulePath + "/backup/pkg/repo":  true,
		modulePath + "/internal/surface": false,
		modulePath + "/backup/internal":  false,
		protoPath:                        false,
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
		want         APIDiff
		incompatible bool
	}{
		{"same", base, APIDiff{}, false},
		{"same in another order", []string{conf, storeGet, store, open}, APIDiff{}, false},
		{"removed symbol", without(open), APIDiff{Removed: []string{open}}, true},
		{
			"changed signature", append(without(open), openCtx),
			APIDiff{Removed: []string{open}, Changed: []string{openCtx}}, true,
		},
		{"removed interface method", without(storeGet), APIDiff{Removed: []string{storeGet}}, true},
		{"method added to an interface", with(storePut), APIDiff{InterfaceMethods: []string{storePut}}, true},
		{"added function", with(closeAll), APIDiff{Added: []string{closeAll}}, false},
		{"added field and method", with(confName, confLoad), APIDiff{Added: []string{confLoad, confName}}, false},
		{"added interface with its method", with(other, otherGet), APIDiff{Added: []string{other, otherGet}}, false},
		{
			"added function beside a removed one", append(without(open), closeAll),
			APIDiff{Removed: []string{open}, Added: []string{closeAll}}, true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CompareGoAPI(base, tc.current)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got:\n%swant:\n%s", got, tc.want)
			}
			if got.Incompatible() != tc.incompatible {
				t.Errorf("Incompatible() = %v, want %v", got.Incompatible(), tc.incompatible)
			}
			if wantEmpty := reflect.DeepEqual(tc.want, APIDiff{}); got.Empty() != wantEmpty {
				t.Errorf("Empty() = %v, want %v", got.Empty(), wantEmpty)
			}
			for _, line := range slices.Concat(tc.want.Removed, tc.want.Changed, tc.want.InterfaceMethods, tc.want.Added) {
				if !strings.Contains(got.String(), line) {
					t.Errorf("the text of the difference does not name %q", line)
				}
			}
		})
	}
}
