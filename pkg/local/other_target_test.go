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

package local

import (
	"errors"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// noImports is an importer that has no package. The type checker then accepts every
// name of an import, so an undefined name is one that this package lacks.
type noImports struct{}

var errNoImport = errors.New("no package here")

func (noImports) Import(string) (*types.Package, error) { return nil, errNoImport }

// Each target that is neither Unix nor Windows has every function that the package
// calls. A build of these targets stops in go-enclave, which does not support them, so
// the test checks the files of this package alone.
func TestIsCompleteOnOtherTargets(t *testing.T) {
	for _, target := range []struct{ os, arch string }{
		{"js", "wasm"},
		{"wasip1", "wasm"},
		{"plan9", "amd64"},
	} {
		t.Run(target.os, func(t *testing.T) {
			platform := build.Default
			platform.GOOS, platform.GOARCH, platform.CgoEnabled = target.os, target.arch, false
			pkg, err := platform.ImportDir(".", 0)
			require.NoError(t, err)

			fset := token.NewFileSet()
			files := make([]*ast.File, 0, len(pkg.GoFiles))
			for _, name := range pkg.GoFiles {
				file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
				require.NoError(t, err)
				files = append(files, file)
			}

			check := types.Config{Importer: noImports{}, Error: func(err error) {
				var problem types.Error
				if errors.As(err, &problem) && strings.HasPrefix(problem.Msg, "undefined: ") {
					t.Error(err)
				}
			}}
			_, _ = check.Check(pkg.Name, fset, files, nil) // Error gets every error
		})
	}
}

// The package builds for a Unix without the file locks of internal/filelock, where a
// store needs the singleProcess setting.
func TestBuildsWithoutFileLocks(t *testing.T) {
	compile := exec.CommandContext(t.Context(), "go", "build", "-o", os.DevNull, ".")
	compile.Env = append(os.Environ(), "GOOS=solaris", "GOARCH=amd64", "CGO_ENABLED=0")
	out, err := compile.CombinedOutput()
	require.NoError(t, err, "%s", out)
}
