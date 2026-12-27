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
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	// CHeaderFile is the C header baseline's path from the repository root.
	CHeaderFile = "api/surface/c-header.txt"

	cLibraryDir = "cmd/objstorelib"

	headerPreamble = `/* Start of preamble from import "C" comments.  */`
	headerPrologue = "/* Start of boilerplate cgo prologue.  */"
	headerExports  = "/* End of boilerplate cgo prologue.  */"
)

var (
	cFunction = regexp.MustCompile(`^extern (.*[ *])(\w+)\((.*)\);$`)
	cInclude  = regexp.MustCompile(`^#include (<[^<> ]+>|"[^" ]+")$`)
	cArgument = regexp.MustCompile(`^(.*[ *])\w+$`)
)

// CHeaderGuard compares the header of the C library in the repository at
// root with CHeaderFile. It needs the C compiler that building the library
// needs.
func CHeaderGuard(ctx context.Context, root string) (Guard, error) {
	header, err := cHeader(ctx, root)
	if err != nil {
		return Guard{}, err
	}
	lines, err := CHeader(header)
	if err != nil {
		return Guard{}, err
	}
	return LineGuard("C header", CHeaderFile, lines), nil
}

// cHeader returns the header cgo writes for the library, without building it.
func cHeader(ctx context.Context, root string) (_ string, err error) {
	source := filepath.Join(root, cLibraryDir)
	goTool := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "go", args...) // #nosec G204 -- arguments fixed in this function
		cmd.Dir = source
		cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go %s: %w\n%s", args[0], err, stderr.Bytes())
		}
		return out, nil
	}
	files, err := goTool("list", "-tags="+goAPITags, `-f={{join .CgoFiles "\n"}}`)
	if err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(files)) == 0 {
		return "", fmt.Errorf("%s has no cgo file", cLibraryDir)
	}
	dir, err := os.MkdirTemp("", "c-header-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	file := filepath.Join(dir, "lib.h")
	args := append([]string{"tool", "cgo", "-objdir", dir, "-exportheader", file, "--"},
		strings.Fields(string(files))...)
	if _, err := goTool(args...); err != nil {
		return "", err
	}
	data, err := os.ReadFile(file) // #nosec G304 -- a file in the directory made above
	return string(data), err
}

// CHeader returns the functions a header from cgo declares and the files its
// preamble includes, one sorted line each:
//
//	<stdlib.h> include
//	ObjstoreGet function int (int, char*, char*, int)
//
// Names of arguments are left out, and so are the types cgo itself declares,
// which depend on the Go release. Any other declaration is an error, so it
// cannot change unseen.
func CHeader(header string) ([]string, error) {
	_, rest, okPreamble := strings.Cut(header, headerPreamble)
	preamble, rest, okPrologue := strings.Cut(rest, headerPrologue)
	_, exports, okExports := strings.Cut(rest, headerExports)
	if !okPreamble || !okPrologue || !okExports {
		return nil, errors.New("the header does not have the sections cgo writes")
	}
	var lines []string
	for line := range strings.Lines(preamble) {
		line = strings.TrimSpace(line)
		m := cInclude.FindStringSubmatch(line)
		switch {
		case line == "", strings.HasPrefix(line, "#line "), strings.HasPrefix(line, "//"),
			strings.HasPrefix(line, "/* End of preamble"):
		case m != nil:
			lines = append(lines, m[1]+" include")
		default:
			return nil, fmt.Errorf("the header's preamble has a declaration that cannot be listed: %s", line)
		}
	}
	functions := 0
	for line := range strings.Lines(exports) {
		line = strings.TrimSpace(line)
		m := cFunction.FindStringSubmatch(line)
		switch {
		case line == "", line == "#ifdef __cplusplus", line == `extern "C" {`, line == "}", line == "#endif",
			strings.HasPrefix(line, "//"):
		case m != nil:
			functions++
			arguments := strings.Split(m[3], ",")
			for i, a := range arguments {
				arguments[i] = strings.TrimSpace(a)
				if t := cArgument.FindStringSubmatch(arguments[i]); t != nil {
					arguments[i] = strings.TrimSpace(t[1])
				}
			}
			lines = append(lines, fmt.Sprintf("%s function %s (%s)", m[2], strings.TrimSpace(m[1]),
				strings.Join(arguments, ", ")))
		default:
			return nil, fmt.Errorf("the header has a declaration that cannot be listed: %s", line)
		}
	}
	if functions == 0 {
		return nil, errors.New("the header declares no function")
	}
	slices.Sort(lines)
	return lines, nil
}
