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
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

var (
	errDirSync  = errors.New("directory sync failed")
	errLockFile = errors.New("lock failed")
)

// policyLocks is the lock of a policy file that several lockingFS share, as
// processes on one directory do.
type policyLocks struct {
	mutex sync.Mutex
	names []string // the lock files asked for; read once nothing locks
}

// lockingFS is one process's view of a shared directory.
type lockingFS struct {
	*mockFileSystem
	locks *policyLocks
	// onLock and afterRename, when set, run before a lock is waited for and
	// after a file was renamed; their error is the call's.
	onLock      func() error
	afterRename func() error
}

// ReservesStagingNames makes save stage the policy file and rename it.
func (l *lockingFS) ReservesStagingNames() bool { return true }

func (l *lockingFS) LockPolicyFile(name string) (func(), error) {
	if l.onLock != nil {
		if err := l.onLock(); err != nil {
			return nil, err
		}
	}
	l.locks.mutex.Lock()
	l.locks.names = append(l.locks.names, name)
	return l.locks.mutex.Unlock, nil
}

func (l *lockingFS) Rename(src, dst string) error {
	if err := l.mockFileSystem.Rename(src, dst); err != nil {
		return err
	}
	if l.afterRename != nil {
		return l.afterRename()
	}
	return nil
}

func deletePolicy(id string) LifecyclePolicy {
	return LifecyclePolicy{ID: id, Action: "delete", Retention: time.Hour}
}

func mustManager(t *testing.T, fs FileSystem) *PersistentLifecycleManager {
	t.Helper()
	lm, err := NewPersistentLifecycleManager(fs, "rules")
	if err != nil {
		t.Fatal(err)
	}
	return lm
}

// requirePolicyIDs checks which policies lm gives.
func requirePolicyIDs(t *testing.T, lm *PersistentLifecycleManager, want ...string) {
	t.Helper()
	policies, err := lm.GetPolicies()
	if err != nil {
		t.Fatalf("GetPolicies() = %v", err)
	}
	var got []string
	for i := range policies {
		got = append(got, policies[i].ID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("GetPolicies() gives %q, want %q", got, want)
	}
}

// TestPolicyLockName_NeverAStagingName: a save renames its staging file away,
// so a staging name that is also the lock name of another policy file would
// let two writers of that file hold two locks.
func TestPolicyLockName_NeverAStagingName(t *testing.T) {
	names := []string{
		LifecyclePolicyFile, "rules", "rules.lock", "rules.staging", "rules.lock.staging", "rules.staging.lock",
		"conf/rules", "conf/rules.lock", "conf/rules.staging",
		".lock", ".staging", "objstore", "objstore-turn", "objstore-archive", "objstore-archive-id",
	}
	for _, locked := range names {
		for _, saved := range names {
			if lock := policyLockName(locked); SameKey(lock, PolicyStagingName(saved)) {
				t.Errorf("the lock file of %q and the staging file of %q are both %q", locked, saved, lock)
			}
		}
		if ValidateKey(policyLockName(locked)) == nil || ValidateKey(PolicyStagingName(locked)) == nil {
			t.Errorf("%q: an object key can name its lock or staging file", locked)
		}
	}

	// The store's own files, in the directory of the default policy file.
	own := []string{
		StoreLockName, TempFilePrefix + "objstore-turn.lock",
		TempFilePrefix + "objstore-archive.lock", TempFilePrefix + "objstore-archive-id",
	}
	for _, name := range []string{policyLockName(LifecyclePolicyFile), PolicyStagingName(LifecyclePolicyFile)} {
		if slices.Contains(own, name) {
			t.Errorf("the default policy file uses the store's file %q", name)
		}
	}
}

// TestPolicyFileContracts_NotExported: what a FileSystem of this module tells
// the manager by further methods, and the name of the lock file, are no part of
// the public API.
func TestPolicyFileContracts_NotExported(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Recv == nil && n.Name.Name == "PolicyLockName" {
					t.Errorf("%s exports %s", entry.Name(), n.Name.Name)
				}
			case *ast.TypeSpec:
				if n.Name.IsExported() && extendsFileSystem(n.Type) {
					t.Errorf("%s exports %s, an extension of FileSystem", entry.Name(), n.Name.Name)
				}
			}
			return true
		})
	}
}

// extendsFileSystem reports whether typ is an interface that embeds FileSystem.
func extendsFileSystem(typ ast.Expr) bool {
	contract, ok := typ.(*ast.InterfaceType)
	return ok && slices.ContainsFunc(contract.Methods.List, func(f *ast.Field) bool {
		name, ok := f.Type.(*ast.Ident)
		return ok && len(f.Names) == 0 && name.Name == "FileSystem"
	})
}

// TestPersistentLifecycleManager_ReaderWaitsForFailedSave: a save whose
// directory does not sync is taken back. Another process that reads meanwhile
// must not act on the policy that never came into force.
func TestPersistentLifecycleManager_ReaderWaitsForFailedSave(t *testing.T) {
	files, locks := newMockFileSystem(), &policyLocks{}
	writerFS := &lockingFS{mockFileSystem: files, locks: locks}
	readerFS := &lockingFS{mockFileSystem: files, locks: locks}
	writer, reader := mustManager(t, writerFS), mustManager(t, readerFS)
	if err := writer.AddPolicy(deletePolicy("before")); err != nil {
		t.Fatal(err)
	}

	renamed, syncEnds := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(syncEnds) })
	t.Cleanup(letGo)
	failedSync := sync.OnceValue(func() error {
		close(renamed)
		<-syncEnds
		return errDirSync
	})
	writerFS.afterRename = failedSync
	saved := make(chan error, 1)
	go func() { saved <- writer.AddPolicy(deletePolicy("never")) }()
	<-renamed

	waits := make(chan struct{})
	readerFS.onLock = func() error {
		close(waits)
		return nil
	}
	type answer struct {
		policies []LifecyclePolicy
		err      error
	}
	read := make(chan answer, 1)
	go func() {
		policies, err := reader.GetPolicies()
		read <- answer{policies, err}
	}()
	select {
	case <-waits:
	case got := <-read:
		t.Fatalf("GetPolicies() during the save = %+v, %v, want it to wait", got.policies, got.err)
	}
	letGo()

	if err := <-saved; !errors.Is(err, errDirSync) {
		t.Errorf("AddPolicy() = %v, want %v", err, errDirSync)
	}
	got := <-read
	if got.err != nil || len(got.policies) != 1 || got.policies[0].ID != "before" {
		t.Errorf("GetPolicies() = %+v, %v, want only the policy before the failed save", got.policies, got.err)
	}
	for _, name := range locks.names {
		if name != policyLockName("rules") {
			t.Errorf("locked %q, want %q", name, policyLockName("rules"))
		}
	}
}

// TestPersistentLifecycleManager_ReadOnlyStoreStillReads: a process that may
// not create the lock file, or has no file locks, still reads the policies. Every other lock error is
// an answer, and no error lets a change through.
func TestPersistentLifecycleManager_ReadOnlyStoreStillReads(t *testing.T) {
	tests := map[string]struct {
		lockErr error
		reads   bool
	}{
		"no permission":         {&os.PathError{Op: "openat", Path: "x", Err: syscall.EACCES}, true},
		"read-only file system": {&os.PathError{Op: "openat", Path: "x", Err: syscall.EROFS}, true},
		"no lock on platform":   {fmt.Errorf("%w: no file lock", ErrNotSupported), true},
		"another error":         {errLockFile, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			fs := &lockingFS{mockFileSystem: newMockFileSystem(), locks: &policyLocks{}}
			lm := mustManager(t, fs)
			if err := lm.AddPolicy(deletePolicy("kept")); err != nil {
				t.Fatal(err)
			}
			fs.onLock = func() error { return tt.lockErr }

			// A pass must not act by a policy read without the lock.
			if policies, err := PoliciesToEnforce(lm); !errors.Is(err, tt.lockErr) {
				t.Errorf("PoliciesToEnforce() = %+v, %v, want %v", policies, err, tt.lockErr)
			}
			kept := deletePolicy("kept")
			if _, held, err := CurrentPolicy(lm, &kept); held || !errors.Is(err, tt.lockErr) {
				t.Errorf("CurrentPolicy() = %v, %v, want %v", held, err, tt.lockErr)
			}
			if tt.reads {
				requirePolicyIDs(t, lm, "kept")
			} else if policies, err := lm.GetPolicies(); !errors.Is(err, tt.lockErr) {
				t.Errorf("GetPolicies() = %+v, %v, want %v", policies, err, tt.lockErr)
			}
			if err := lm.AddPolicy(deletePolicy("new")); !errors.Is(err, tt.lockErr) {
				t.Errorf("AddPolicy() = %v, want %v", err, tt.lockErr)
			}
			if err := lm.RemovePolicy("kept"); !errors.Is(err, tt.lockErr) {
				t.Errorf("RemovePolicy() = %v, want %v", err, tt.lockErr)
			}

			fs.onLock = nil
			requirePolicyIDs(t, lm, "kept")
		})
	}
}
