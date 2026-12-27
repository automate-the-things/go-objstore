package store

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"
)

// pagedClient answers each List with the next of its pages.
type pagedClient struct {
	objstore.Client
	pages []*objstore.ListResult
}

func (c *pagedClient) List(context.Context, *objstore.ListOptions) (*objstore.ListResult, error) {
	if len(c.pages) == 0 {
		return nil, errors.New("asked for a page after the last")
	}
	page := c.pages[0]
	c.pages = c.pages[1:]
	return page, nil
}

func TestSDKListStuck(t *testing.T) {
	t.Parallel()
	page := func(key, token string) *objstore.ListResult {
		return &objstore.ListResult{Objects: []*objstore.ObjectInfo{{Key: key}}, Truncated: true, NextToken: token}
	}
	for name, pages := range map[string][]*objstore.ListResult{
		"an empty token":             {page("p/a", "")},
		"an empty token on page two": {page("p/a", "1"), page("p/b", "")},
		"a repeated token":           {page("p/a", "1"), page("p/b", "1")},
		"a token from earlier":       {page("p/a", "1"), page("p/b", "2"), page("p/c", "1")},
	} {
		s, err := NewSDK(&pagedClient{pages: pages})
		if err != nil {
			t.Fatal(err)
		}
		names, err := s.List(context.Background(), "p/")
		if names != nil || !errors.Is(err, ErrBackend) || !errors.Is(err, errListStuck) {
			t.Errorf("%s: List = %q, %v, want errListStuck", name, names, err)
		}
	}
}

// TestExportedNames keeps the package to its storage seam: a helper of the
// commands belongs in an internal package.
func TestExportedNames(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	add := func(recv string, id *ast.Ident) {
		if id.IsExported() {
			got = append(got, recv+id.Name)
		}
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				recv := ""
				if d.Recv != nil {
					typ := d.Recv.List[0].Type
					if p, ok := typ.(*ast.StarExpr); ok {
						typ = p.X
					}
					recv = typ.(*ast.Ident).Name + "."
				}
				if recv == "" || ast.IsExported(recv) {
					add(recv, d.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						add("", spec.Name)
					case *ast.ValueSpec:
						for _, id := range spec.Names {
							add("", id)
						}
					}
				}
			}
		}
	}
	slices.Sort(got)
	want := []string{
		"ErrBackend", "ErrExists", "ErrInvalidName", "ErrNotFound",
		"Error", "Error.Error", "Error.Unwrap",
		"Memory", "Memory.Delete", "Memory.Each", "Memory.Exists", "Memory.Get", "Memory.List", "Memory.Put",
		"Memory.Remove", "Memory.Replace",
		"NewMemory", "NewSDK", "PruneStore",
		"SDK", "SDK.Exists", "SDK.Get", "SDK.List", "SDK.Put", "SDK.Remove",
		"Store",
	}
	if !slices.Equal(got, want) {
		t.Errorf("exported names\n%q\nwant\n%q", got, want)
	}
}
