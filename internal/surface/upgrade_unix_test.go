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

//go:build unix

package surface

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestUpgradeFilesPipes puts a pipe where a release has a file or a directory.
// A pipe without a writer blocks whoever opens it.
func TestUpgradeFilesPipes(t *testing.T) {
	t.Parallel()
	pipe := func(name string) error { return syscall.Mkfifo(name, 0o600) }
	for _, tc := range []struct {
		name, file string
		make       func(name string) error
	}{
		{"pipe", "1.0.0/upgrade/empty", pipe},
		{"link to a pipe", "1.0.0/upgrade/empty", func(name string) error {
			target := filepath.Join(t.TempDir(), "pipe")
			if err := pipe(target); err != nil {
				return err
			}
			return os.Symlink(target, name)
		}},
		{"release that is a pipe", "1.1.0", pipe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantInventoryRefused(t, tc.file, tc.make)
		})
	}
}
