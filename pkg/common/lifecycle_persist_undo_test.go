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

package common

import (
	"errors"
	"os"
	"slices"
	"testing"
	"time"
)

// failedCloseFS is a storeFS written in place whose next Close of a written file
// fails. meanwhile runs just before that Close returns.
type failedCloseFS struct {
	*storeFS
	armed     bool
	stores    bool // whether the failing Close stores the file first
	meanwhile func()
	failReads bool
}

func (f *failedCloseFS) OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error) {
	written := flag&(os.O_WRONLY|os.O_RDWR) != 0
	if !written && f.failReads {
		return nil, errFS
	}
	file, err := f.storeFS.OpenFile(name, flag, perm)
	if err != nil || !written || !f.armed {
		return file, err
	}
	f.armed = false
	return &failedCloseFile{LifecycleFile: file, fs: f}, nil
}

type failedCloseFile struct {
	LifecycleFile
	fs *failedCloseFS
}

func (f *failedCloseFile) Close() error {
	if f.fs.stores {
		if err := f.LifecycleFile.Close(); err != nil {
			return err
		}
	}
	f.fs.meanwhile()
	return errFS
}

// TestPersistentLifecycleManager_FailedSaveKeepsOtherChange: a save that fails
// after another manager changed the policies leaves that change alone and says
// so, whether the failed write stored its document or not.
func TestPersistentLifecycleManager_FailedSaveKeepsOtherChange(t *testing.T) {
	const policyFile = "policies.json"
	policy := func(id string) LifecyclePolicy {
		return LifecyclePolicy{ID: id, Prefix: id + "/", Action: "delete", Retention: time.Hour}
	}
	add := func(t *testing.T, lm *PersistentLifecycleManager, id string) {
		t.Helper()
		if err := lm.AddPolicy(policy(id)); err != nil {
			t.Error(err)
		}
	}
	for name, test := range map[string]struct {
		before    []string
		stores    bool
		meanwhile func(t *testing.T, other *PersistentLifecycleManager, fsys *failedCloseFS)
		want      []string
		notUndone bool
	}{
		"added, nothing stored": {[]string{"keep"}, false, func(t *testing.T, other *PersistentLifecycleManager, _ *failedCloseFS) {
			add(t, other, "other")
		}, []string{"keep", "other"}, true},
		"added, document stored": {[]string{"keep"}, true, func(t *testing.T, other *PersistentLifecycleManager, _ *failedCloseFS) {
			add(t, other, "other")
		}, []string{"keep", "failed", "other"}, true},
		"first policy of another manager": {nil, false, func(t *testing.T, other *PersistentLifecycleManager, _ *failedCloseFS) {
			add(t, other, "other")
		}, []string{"other"}, true},
		"removed": {[]string{"keep"}, false, func(t *testing.T, other *PersistentLifecycleManager, _ *failedCloseFS) {
			if err := other.RemovePolicy("keep"); err != nil {
				t.Error(err)
			}
		}, nil, true},
		"file removed": {[]string{"keep"}, false, func(t *testing.T, _ *PersistentLifecycleManager, fsys *failedCloseFS) {
			if err := fsys.Remove(policyFile); err != nil {
				t.Error(err)
			}
		}, nil, true},
		"file unreadable": {[]string{"keep"}, true, func(_ *testing.T, _ *PersistentLifecycleManager, fsys *failedCloseFS) {
			fsys.failReads = true
		}, []string{"keep", "failed"}, true},
		"no other change, nothing stored":  {[]string{"keep"}, false, func(*testing.T, *PersistentLifecycleManager, *failedCloseFS) {}, []string{"keep"}, false},
		"no other change, document stored": {[]string{"keep"}, true, func(*testing.T, *PersistentLifecycleManager, *failedCloseFS) {}, []string{"keep"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			fsys := &failedCloseFS{storeFS: newStoreFS(true), stores: test.stores}
			lm, err := NewPersistentLifecycleManager(fsys, policyFile)
			if err != nil {
				t.Fatal(err)
			}
			other, err := NewPersistentLifecycleManager(fsys.storeFS, policyFile)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range test.before {
				add(t, lm, id)
			}

			fsys.meanwhile = func() { test.meanwhile(t, other, fsys) }
			fsys.armed = true
			err = lm.AddPolicy(policy("failed"))
			if !errors.Is(err, errFS) {
				t.Errorf("AddPolicy() = %v, want errFS", err)
			}
			if errors.Is(err, errPolicyWriteNotUndone) != test.notUndone {
				t.Errorf("AddPolicy() = %v, want it to say that nothing was put back: %v", err, test.notUndone)
			}

			policies, err := other.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for i := range policies {
				ids = append(ids, policies[i].ID)
			}
			slices.Sort(ids)
			slices.Sort(test.want)
			if !slices.Equal(ids, test.want) {
				t.Errorf("policies after the failed save = %q, want %q", ids, test.want)
			}
		})
	}
}
