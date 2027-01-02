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

package objstore

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strings"
	"testing"
)

// TestFacade_ExportsNoInternalVariable: no exported variable of the facade is
// one of an internal package under a second name.
func TestFacade_ExportsNoInternalVariable(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "facade.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	internal := make(map[string]bool)
	for _, spec := range file.Imports {
		imported := strings.Trim(spec.Path.Value, `"`)
		if !strings.Contains(imported, "/internal/") {
			continue
		}
		name := path.Base(imported)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		internal[name] = true
	}
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.VAR {
			continue
		}
		for _, spec := range group.Specs {
			vars, ok := spec.(*ast.ValueSpec)
			if !ok || len(vars.Values) != len(vars.Names) {
				continue
			}
			for i, value := range vars.Values {
				selector, ok := value.(*ast.SelectorExpr)
				if !ok || !vars.Names[i].IsExported() {
					continue
				}
				if from, ok := selector.X.(*ast.Ident); ok && internal[from.Name] {
					t.Errorf("%s is %s.%s of an internal package", vars.Names[i].Name, from.Name, selector.Sel.Name)
				}
			}
		}
	}
}
