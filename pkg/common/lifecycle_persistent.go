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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

var (
	// ErrFileSystemNil is returned when filesystem is nil
	ErrFileSystemNil = errors.New("storage filesystem cannot be nil")
	// ErrNoRead is returned when file doesn't support Read
	ErrNoRead = errors.New("file does not support Read")
	// ErrNoWrite is returned when file doesn't support Write
	ErrNoWrite = errors.New("file does not support Write")
	// ErrNoClose is returned when file doesn't support Close
	ErrNoClose = errors.New("file does not support Close")
	// ErrNoSeek is returned when file doesn't support Seek
	ErrNoSeek = errors.New("file does not support Seek")
	// ErrNoTruncate is returned when file doesn't support Truncate
	ErrNoTruncate = errors.New("file does not support Truncate")
	// ErrNoSync is returned when file doesn't support Sync
	ErrNoSync = errors.New("file does not support Sync")
)

// FileSystem defines the minimal interface needed for persistent lifecycle storage.
// This allows users to provide any filesystem-like implementation, including storagefs.StorageFS.
type FileSystem interface {
	// OpenFile opens a file with specified flags and permissions
	OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error)
	// Remove removes a file or empty directory
	Remove(name string) error
	// Rename atomically replaces dst with src
	Rename(src, dst string) error
}

// LifecycleFile represents a file in the storage filesystem.
// This interface is compatible with storagefs.File.
type LifecycleFile interface {
	io.ReadWriteCloser
	io.Seeker
	// Truncate changes the size of the file
	Truncate(size int64) error
	// Sync commits the current contents of the file to storage
	Sync() error
}

// PersistentLifecycleManager is a persistent lifecycle manager that stores policies
// using a FileSystem interface, allowing policies to survive process restarts.
type PersistentLifecycleManager struct {
	fs         FileSystem
	policyFile string
	policies   map[string]LifecyclePolicy
	mutex      sync.RWMutex
}

// persistedPolicies is the structure used for JSON serialization
type persistedPolicies struct {
	Policies []LifecyclePolicy `json:"policies"`
}

// NewPersistentLifecycleManager creates a new persistent lifecycle manager.
// It uses the provided FileSystem to save and load policies from the specified file.
// If policyFile is empty, it defaults to ".lifecycle-policies.json".
//
// To use with storagefs.StorageFS, wrap it using NewFileSystemAdapter:
//
//	storage := factory.NewStorage("local", config)
//	fs := storagefs.New(storage)
//	adapter := common.NewFileSystemAdapter(fs)
//	manager := common.NewPersistentLifecycleManager(adapter, "")
func NewPersistentLifecycleManager(fs FileSystem, policyFile string) (*PersistentLifecycleManager, error) {
	if fs == nil {
		return nil, ErrFileSystemNil
	}

	if policyFile == "" {
		policyFile = LifecyclePolicyFile
	}

	lm := &PersistentLifecycleManager{
		fs:         fs,
		policyFile: policyFile,
		policies:   make(map[string]LifecyclePolicy),
	}

	// Load existing policies from storage
	if err := lm.load(); err != nil {
		// If the file doesn't exist, that's okay - we'll create it on first save
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}

	return lm, nil
}

// fileSystemAdapter adapts any filesystem interface with standard OpenFile/Remove/Rename
// methods to the FileSystem interface used by PersistentLifecycleManager.
type fileSystemAdapter struct {
	openFile func(name string, flag int, perm os.FileMode) (LifecycleFile, error)
	remove   func(name string) error
	rename   func(src, dst string) error
	// inPlace is the wrapped filesystem's ReplacesInPlace declaration.
	inPlace bool
}

// ReplacesInPlace forwards the wrapped filesystem's declaration (false when
// it makes none), so a StorageFS keeps its in-place policy writes.
func (a *fileSystemAdapter) ReplacesInPlace() bool { return a.inPlace }

func (a *fileSystemAdapter) OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error) {
	return a.openFile(name, flag, perm)
}

func (a *fileSystemAdapter) Remove(name string) error {
	return a.remove(name)
}

func (a *fileSystemAdapter) Rename(src, dst string) error {
	return a.rename(src, dst)
}

// NewFileSystemAdapter creates a FileSystem adapter from any object that has
// OpenFile, Remove, and Rename methods. This is useful for adapting storagefs.StorageFS
// or other filesystem implementations.
func NewFileSystemAdapter(fs interface {
	OpenFile(name string, flag int, perm os.FileMode) (any, error)
	Remove(name string) error
	Rename(src, dst string) error
}) FileSystem {
	inPlace := false
	if r, ok := fs.(replacesInPlace); ok {
		inPlace = r.ReplacesInPlace()
	}
	return &fileSystemAdapter{
		inPlace: inPlace,
		openFile: func(name string, flag int, perm os.FileMode) (LifecycleFile, error) {
			file, err := fs.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			// Type assert to LifecycleFile (should work if the file implements the interface)
			if lf, ok := file.(LifecycleFile); ok {
				return lf, nil
			}
			// If not, try to wrap it
			return &fileAdapter{file: file}, nil
		},
		remove: fs.Remove,
		rename: fs.Rename,
	}
}

// fileAdapter wraps any object that has Read/Write/Close/Seek/Truncate/Sync methods
type fileAdapter struct {
	file any
}

func (f *fileAdapter) Read(p []byte) (n int, err error) {
	if r, ok := f.file.(io.Reader); ok {
		return r.Read(p)
	}
	return 0, ErrNoRead
}

func (f *fileAdapter) Write(p []byte) (n int, err error) {
	if w, ok := f.file.(io.Writer); ok {
		return w.Write(p)
	}
	return 0, ErrNoWrite
}

func (f *fileAdapter) Close() error {
	if c, ok := f.file.(io.Closer); ok {
		return c.Close()
	}
	return ErrNoClose
}

func (f *fileAdapter) Seek(offset int64, whence int) (int64, error) {
	if s, ok := f.file.(io.Seeker); ok {
		return s.Seek(offset, whence)
	}
	return 0, ErrNoSeek
}

func (f *fileAdapter) Truncate(size int64) error {
	if t, ok := f.file.(interface{ Truncate(int64) error }); ok {
		return t.Truncate(size)
	}
	return ErrNoTruncate
}

func (f *fileAdapter) Sync() error {
	if s, ok := f.file.(interface{ Sync() error }); ok {
		return s.Sync()
	}
	return ErrNoSync
}

// AddPolicy adds a new lifecycle policy and persists it to storage.
func (lm *PersistentLifecycleManager) AddPolicy(policy LifecyclePolicy) error {
	if policy.ID == "" {
		return ErrInvalidPolicy
	}
	if policy.ProviderOnly {
		// The file does not hold the mark, so the stored policy would match
		// every object under its prefix.
		return fmt.Errorf("%w: only the storage provider can apply policy %q", ErrInvalidPolicy, policy.ID)
	}
	if err := policy.ValidateRetention(); err != nil {
		return err
	}

	lm.mutex.Lock()
	defer lm.mutex.Unlock()

	// The live map only keeps the policy once it is on disk: a policy that
	// failed to persist must never run.
	prev, had := lm.policies[policy.ID]
	lm.policies[policy.ID] = policy
	if err := lm.save(); err != nil {
		if had {
			lm.policies[policy.ID] = prev
		} else {
			delete(lm.policies, policy.ID)
		}
		return err
	}
	return nil
}

// RemovePolicy removes a lifecycle policy and persists the change to storage.
func (lm *PersistentLifecycleManager) RemovePolicy(id string) error {
	lm.mutex.Lock()
	defer lm.mutex.Unlock()

	prev, had := lm.policies[id]
	delete(lm.policies, id)
	if err := lm.save(); err != nil {
		// A removal that failed to persist leaves the policy in force, as
		// it will be after a restart.
		if had {
			lm.policies[id] = prev
		}
		return err
	}
	return nil
}

// GetPolicies returns all the lifecycle policies.
func (lm *PersistentLifecycleManager) GetPolicies() ([]LifecyclePolicy, error) {
	lm.mutex.RLock()
	defer lm.mutex.RUnlock()

	policies := make([]LifecyclePolicy, 0, len(lm.policies))
	for _, policy := range lm.policies {
		policies = append(policies, policy)
	}

	return policies, nil
}

// save persists the current policies to storage.
// Must be called with mutex locked.
func (lm *PersistentLifecycleManager) save() error {
	// Convert policies map to slice for serialization
	policies := make([]LifecyclePolicy, 0, len(lm.policies))
	for _, policy := range lm.policies {
		// Don't serialize the Destination Archiver since it's not serializable
		// Users will need to re-register archive policies after restart
		policyCopy := policy
		policyCopy.Destination = nil
		policies = append(policies, policyCopy)
	}

	data := persistedPolicies{
		Policies: policies,
	}

	jsonData, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}

	// The policy file is staged under a reserved name, fsynced and renamed
	// onto the policy file, so a failed or interrupted save leaves the
	// previous document whole. Only a FileSystem that declares whole-object
	// replacement on Close (a StorageFS over an object store, whose providers
	// refuse ".tmp-" keys) and does not reserve the staging names gets the
	// file written in place.
	if lm.writesInPlace() {
		return lm.writeInPlace(jsonData)
	}
	tmpName := PolicyStagingName(lm.policyFile)
	tmp, err := lm.fs.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			// Best-effort rollback cleanup; we are already on an error path and
			// have no better recourse than to drop the partial temp file.
			_ = tmp.Close()           //nolint:errcheck // best-effort cleanup on rollback
			_ = lm.fs.Remove(tmpName) //nolint:errcheck // best-effort cleanup on rollback
		}
	}()

	if _, err := tmp.Write(jsonData); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := lm.fs.Rename(tmpName, lm.policyFile); err != nil {
		return err
	}
	committed = true
	return nil
}

// writeInPlace writes data over the policy file itself, for an
// InPlaceFileSystem, and restores the previous document if the write fails.
func (lm *PersistentLifecycleManager) writeInPlace(data []byte) error {
	prev, existed, err := lm.readPolicyFile()
	if err != nil {
		return err
	}
	if err := lm.replacePolicyFile(data); err != nil {
		// The failed write may have stored part or all of the new document
		// (Close stores the buffer before its metadata write can fail), so
		// put the previous document back: the error then matches what is
		// persisted.
		if rerr := lm.restorePolicyFile(prev, existed); rerr != nil {
			return errors.Join(err, fmt.Errorf("restore previous policy file: %w", rerr))
		}
		return err
	}
	return nil
}

// writesInPlace reports whether save writes the policy file in place: only
// when the FileSystem declares whole-object replacement on Close and does not
// reserve the staging names. Every other FileSystem gets temp file → fsync →
// rename.
func (lm *PersistentLifecycleManager) writesInPlace() bool {
	if sfs, ok := lm.fs.(StagingFileSystem); ok && sfs.ReservesStagingNames() {
		return false
	}
	ifs, ok := lm.fs.(InPlaceFileSystem)
	return ok && ifs.ReplacesInPlace()
}

// readPolicyFile returns the stored policy document and whether it exists.
func (lm *PersistentLifecycleManager) readPolicyFile() ([]byte, bool, error) {
	f, err := lm.fs.OpenFile(lm.policyFile, os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer func() { _ = f.Close() }() // read-only file
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// replacePolicyFile writes data over the policy file with a single store:
// Write fills the file's buffer and Close stores it whole. There is no Sync,
// which on an InPlaceFileSystem would store the document a second time.
func (lm *PersistentLifecycleManager) replacePolicyFile(data []byte) error {
	f, err := lm.fs.OpenFile(lm.policyFile, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close() // already failing; the caller restores
		return err
	}
	return f.Close()
}

// restorePolicyFile puts the previous policy document back after a failed
// in-place write, or removes the policy file when there was none.
func (lm *PersistentLifecycleManager) restorePolicyFile(prev []byte, existed bool) error {
	if !existed {
		if err := lm.fs.Remove(lm.policyFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return lm.replacePolicyFile(prev)
}

// StagingFileSystem is a FileSystem whose names under PolicyStagingName are
// unreachable by object keys (the local backend's own filesystem). Such a
// FileSystem always has the policy file staged and renamed into place.
type StagingFileSystem interface {
	FileSystem
	// ReservesStagingNames reports that staging names are protected.
	ReservesStagingNames() bool
}

// InPlaceFileSystem is a FileSystem whose written files replace the stored
// file whole, in a single store, when closed (a StorageFS over an object
// store, whose providers refuse the reserved staging names). Only such a
// FileSystem, when it does not also reserve the staging names, has the policy
// file written in place; every other FileSystem gets temp file → fsync →
// rename.
type InPlaceFileSystem interface {
	FileSystem
	// ReplacesInPlace reports that closing a written file replaces it whole.
	ReplacesInPlace() bool
}

// replacesInPlace is the optional declaration NewFileSystemAdapter forwards.
type replacesInPlace interface {
	ReplacesInPlace() bool
}

// load reads policies from storage.
func (lm *PersistentLifecycleManager) load() error {
	file, err := lm.fs.OpenFile(lm.policyFile, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	jsonData, err := io.ReadAll(file)
	if err != nil {
		return err
	}

	var data persistedPolicies
	if err := json.Unmarshal(jsonData, &data); err != nil {
		return err
	}

	// Load policies into the map
	for _, policy := range data.Policies {
		lm.policies[policy.ID] = policy
	}

	return nil
}
