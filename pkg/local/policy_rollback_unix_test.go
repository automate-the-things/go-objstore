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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var errRenameFlush = errors.New("rename not flushed")

// unflushedRename is the file system of a store whose Rename replaces the file
// and then reports that its directory did not sync.
type unflushedRename struct {
	*localFileSystem
}

func (u unflushedRename) Rename(src, dst string) error {
	if err := u.localFileSystem.Rename(src, dst); err != nil {
		return err
	}
	return errRenameFlush
}

// TestPolicyRollback_RemovalIsFlushed: when the first save fails after its
// rename, the removal of the new policy file is flushed, and the error says when
// that failed too.
func TestPolicyRollback_RemovalIsFlushed(t *testing.T) {
	for name, tc := range map[string]struct {
		flush func(string) error
		want  error // beside errRenameFlush
	}{
		"flushed":     {},
		"not flushed": {flush: failFlush, want: errFlush},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			r := recordDirFlushes(t)
			files := unflushedRename{&localFileSystem{root: openTestRoot(t, dir)}}
			manager, err := common.NewPersistentLifecycleManager(files, policyDir+"/policies.json")
			if err != nil {
				t.Fatal(err)
			}
			// The directory of the policy file is made and durable from here on.
			unlock, err := files.LockPolicyFile(policyDir + "/other.lock")
			if err != nil {
				t.Fatal(err)
			}
			unlock()
			r.take()
			r.next(tc.flush)

			err = manager.AddPolicy(common.LifecyclePolicy{ID: "p", Action: "delete", Retention: time.Hour})
			if !errors.Is(err, errRenameFlush) || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("AddPolicy error = %v, want %v and %v", err, errRenameFlush, tc.want)
			}
			wantFlushes(t, r, "the rollback", policyDir)
			if _, err := os.Stat(filepath.Join(dir, policyDir, "policies.json")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("policy file after the rollback: %v, want none", err)
			}
		})
	}
}
