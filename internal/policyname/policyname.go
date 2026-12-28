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

// Package policyname names the files that are kept beside a lifecycle policy
// file. The manager in pkg/common writes them, and pkg/local looks for them.
//
// Each name starts with prefix, which is common.TempFilePrefix everywhere, so
// no object key can name the file and no listing shows it. It is a parameter
// because pkg/common imports this package.
package policyname

import (
	"path/filepath"
	"strings"
)

// Dir ends the name of the directory, in the root of a local store, that holds
// the lifecycle policy files with a custom name. The prefix comes before it.
const Dir = "lifecycle"

// The endings of the names. Neither is the end of the other, so the staging
// name of one policy file is never the lock name of another, whatever the two
// are called.
const (
	stagingSuffix = ".staging"
	lockSuffix    = ".lock"
)

// Segments splits key into its path segments the way a file system would
// resolve them: both separators count, and empty and "." segments vanish.
func Segments(key string) []string {
	parts := strings.FieldsFunc(key, func(r rune) bool { return r == '/' || r == '\\' })
	out := parts[:0]
	for _, p := range parts {
		if p != "." {
			out = append(out, p)
		}
	}
	return out
}

// Staging returns the name policyFile is written under before the file is
// renamed over it.
func Staging(prefix, policyFile string) string {
	return beside(prefix, policyFile, stagingSuffix)
}

// Lock returns the name of the lock file of policyFile. It is never a Staging
// name: a save that renamed a lock file away would let two holders lock
// different files.
func Lock(prefix, policyFile string) string {
	return beside(prefix, policyFile, lockSuffix)
}

// beside returns the name of a file in the directory of policyFile: prefix, the
// base name of policyFile and suffix.
func beside(prefix, policyFile, suffix string) string {
	return filepath.Join(filepath.Dir(policyFile), prefix+filepath.Base(policyFile)+suffix)
}
