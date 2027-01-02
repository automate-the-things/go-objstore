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
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/policyname"
	"github.com/jeremyhahn/go-objstore/internal/policyrev"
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

	// errPolicyNoPrefix reports a stored policy without a prefix.
	errPolicyNoPrefix = errors.New("the policy has no prefix, or a null one; the empty string covers the whole store")
)

// FileSystem defines the minimal interface needed for persistent lifecycle storage.
// This allows users to provide any filesystem-like implementation, including storagefs.StorageFS.
type FileSystem interface {
	// OpenFile opens a file with specified flags and permissions
	OpenFile(name string, flag int, perm os.FileMode) (LifecycleFile, error)
	// Remove removes a file or empty directory. A nil error means that the
	// removal survives a crash as well as the FileSystem can tell: a save that
	// fails once its file is in place takes the file away with it.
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
// The policy file is the only copy of the policies: every call reads it, so a
// change another process saved takes effect at once and is never undone.
type PersistentLifecycleManager struct {
	fs         FileSystem
	policyFile string
	// registered holds, by policy ID, the destinations given to AddPolicy
	// here, which the file cannot hold. Each belongs to the one revision this
	// manager wrote, and to no later add of the policy by another process.
	registered map[string]registeredDestination
	// registry guards registered. It is taken after mutex, and never held
	// during a file operation.
	registry sync.Mutex
	mutex    sync.RWMutex
	// acquiring is the one call of LockPolicyFile that attempts with a context
	// wait for, and nil when none is under way. acquire guards it and its
	// waiters, and is never held during a file operation.
	acquiring *policyLockCall
	acquire   sync.Mutex
	// locking and reading are each held by the one file operation of that kind
	// a pass has under way, also when the pass no longer waits for it. A lock
	// can wait for a pass that reads, so the two are apart.
	locking sync.Mutex
	reading sync.Mutex
}

// registeredDestination is the destination of a policy added here, and the
// revision that add wrote to the policy file.
type registeredDestination struct {
	revision    string
	destination Archiver
}

// persistedPolicy is a policy as the policy file holds it. Every add writes a
// new random Revision, also the add of an equal policy, so a manager can tell
// its own add from another one. A file of an earlier release has none.
type persistedPolicy struct {
	LifecyclePolicy
	Revision string `json:"revision"`
}

// UnmarshalJSON reads a policy of the policy file and refuses one whose Prefix
// is null or missing. Either would read as the empty prefix, a rule for the
// whole store, which is written as "". Every save writes the field.
func (p *persistedPolicy) UnmarshalJSON(data []byte) error {
	type plain persistedPolicy // without this method
	stored := struct {
		*plain
		Prefix *string
	}{plain: (*plain)(p)}
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	if stored.Prefix == nil {
		return fmt.Errorf("policy %q: %w", p.ID, errPolicyNoPrefix)
	}
	p.Prefix = *stored.Prefix
	return nil
}

// persistedPolicies is the structure used for JSON serialization
type persistedPolicies struct {
	Policies []persistedPolicy `json:"policies"`
}

// NewPersistentLifecycleManager creates a new persistent lifecycle manager.
// It uses the provided FileSystem to save and load policies from the specified file.
// If policyFile is empty, it defaults to ".lifecycle-policies.json".
//
// To keep the file on a storage backend, implement FileSystem over it. When a
// written file replaces the old one whole, as it does in an object store, give
// it a method ReplacesInPlace() bool that returns true too. Name the policy file there: the
// default name is one the local store reserves and refuses as an object key.
//
// With the default name, a file whose name differs from it in letter case only
// is an error that wraps ErrInvalidArgument: an earlier release may have kept
// policies there, and they are not dropped in silence.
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
		registered: make(map[string]registeredDestination),
	}

	if err := lm.refuseOtherCase(); err != nil {
		return nil, err
	}

	// A file that cannot be read is reported now, not at the first pass.
	if _, err := lm.committed(); err != nil {
		return nil, err
	}

	return lm, nil
}

// directory is a file of a FileSystem that can list what it holds.
type directory interface {
	ReadDir(n int) ([]os.DirEntry, error)
}

// refuseOtherCase returns an error when the directory of the default policy
// file holds a file with that name in another letter case. Earlier releases
// opened the name as configured, so two processes could keep two such files.
// Which of the policies hold is for the operator to say, so neither file is
// read. A FileSystem that has no directories, such as an object store, is not
// looked through, and neither is one that ignores letter case. A directory that
// exists and cannot be opened or listed is an error, since such a file may be in
// it.
func (lm *PersistentLifecycleManager) refuseOtherCase() error {
	if lm.policyFile != LifecyclePolicyFile || lm.writesInPlace() {
		return nil
	}
	root, err := lm.fs.OpenFile(".", os.O_RDONLY, 0)
	switch {
	case hasNoDirectory(err):
		return nil
	case err != nil:
		return fmt.Errorf("looking for the lifecycle policy file: %w", err)
	}
	defer func() { _ = root.Close() }() // read-only
	dir, ok := root.(directory)
	if !ok {
		return nil
	}
	var other string
	listed := false
	for {
		entries, err := dir.ReadDir(1000)
		for _, entry := range entries {
			switch name := entry.Name(); {
			case name == LifecyclePolicyFile:
				listed = true
			case strings.EqualFold(name, LifecyclePolicyFile) && !entry.IsDir():
				other = name
			}
		}
		if errors.Is(err, io.EOF) || (err == nil && len(entries) == 0) {
			break
		}
		if err != nil {
			return fmt.Errorf("looking for the lifecycle policy file: %w", err)
		}
	}
	if other == "" {
		return nil
	}
	if !listed {
		// Where letter case does not count, the default name opens other.
		if _, exists, err := lm.readPolicyFile(); err != nil || exists {
			return err
		}
		return fmt.Errorf("%w: the lifecycle policy file is %q, but only %q exists: rename it",
			ErrInvalidArgument, LifecyclePolicyFile, other)
	}
	return fmt.Errorf("%w: the lifecycle policy file is %q, but %q exists too: keep the policies that hold in the first and remove the second",
		ErrInvalidArgument, LifecyclePolicyFile, other)
}

// hasNoDirectory reports whether err, of opening the directory of the policy
// file, says that there is none: the name does not exist, or the FileSystem
// refuses it or the call.
func hasNoDirectory(err error) bool {
	var refused *ValidationError
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrInvalid) ||
		errors.Is(err, ErrKeyNotFound) || errors.Is(err, ErrInvalidArgument) || errors.As(err, &refused) ||
		errors.Is(err, errors.ErrUnsupported) || errors.Is(err, ErrNotSupported)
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

// policyLocker is the lock of a policyLockFileSystem.
type policyLocker interface {
	// LockPolicyFile takes the exclusive lock on the file name, creating it
	// when needed, and returns the function that releases it. The file stays
	// in place: removing it would let two holders lock different files.
	LockPolicyFile(name string) (unlock func(), err error)
}

// policyContextLocker is the lock of a policyLockFileSystem with a wait that ends
// with ctx.
type policyContextLocker interface {
	LockPolicyFileContext(ctx context.Context, name string) (unlock func(), err error)
}

// lockingFileSystemAdapter is a fileSystemAdapter for a filesystem with
// LockPolicyFile.
type lockingFileSystemAdapter struct {
	*fileSystemAdapter
	policyLocker
}

// contextLockingFileSystemAdapter is a lockingFileSystemAdapter for a filesystem
// with LockPolicyFileContext too.
type contextLockingFileSystemAdapter struct {
	*fileSystemAdapter
	policyLocker
	policyContextLocker
}

// NewFileSystemAdapter creates a FileSystem adapter from any object that has
// OpenFile, Remove, and Rename methods, where OpenFile returns its file as any.
// When fs has LockPolicyFile, as a local store's file system does, the adapter has
// it too, and with it LockPolicyFileContext. So managers over different adapters
// do not undo each other's changes.
func NewFileSystemAdapter(fs interface {
	OpenFile(name string, flag int, perm os.FileMode) (any, error)
	Remove(name string) error
	Rename(src, dst string) error
}) FileSystem {
	inPlace := false
	if r, ok := fs.(replacesInPlace); ok {
		inPlace = r.ReplacesInPlace()
	}
	adapter := &fileSystemAdapter{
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
	locker, ok := fs.(policyLocker)
	if !ok {
		return adapter
	}
	if withContext, ok := fs.(policyContextLocker); ok {
		return &contextLockingFileSystemAdapter{adapter, locker, withContext}
	}
	return &lockingFileSystemAdapter{adapter, locker}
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

// AddPolicy adds a new lifecycle policy and persists it to storage. Nothing
// changes when the save fails.
func (lm *PersistentLifecycleManager) AddPolicy(policy LifecyclePolicy) error {
	if policy.ID == "" {
		return ErrInvalidPolicy
	}
	// The file does not hold the mark, so the stored policy would match every
	// object under its prefix.
	if err := policy.ValidateWritable(); err != nil {
		return err
	}

	lm.mutex.Lock()
	defer lm.mutex.Unlock()

	var revision string
	if err := lm.change(func(policies []persistedPolicy) []persistedPolicy {
		revision = rand.Text()
		added := persistedPolicy{LifecyclePolicy: policy, Revision: revision}
		for i := range policies {
			if policies[i].ID == policy.ID {
				policies[i] = added
				return policies
			}
		}
		return append(policies, added)
	}); err != nil {
		return err
	}
	lm.registry.Lock()
	defer lm.registry.Unlock()
	delete(lm.registered, policy.ID)
	if policy.Destination != nil {
		lm.registered[policy.ID] = registeredDestination{revision: revision, destination: policy.Destination}
	}
	return nil
}

// RemovePolicy removes a lifecycle policy and persists the change to storage.
// A removal that failed to persist leaves the policy in force.
func (lm *PersistentLifecycleManager) RemovePolicy(id string) error {
	lm.mutex.Lock()
	defer lm.mutex.Unlock()

	if err := lm.change(func(policies []persistedPolicy) []persistedPolicy {
		return slices.DeleteFunc(policies, func(p persistedPolicy) bool { return p.ID == id })
	}); err != nil {
		return err
	}
	lm.registry.Lock()
	defer lm.registry.Unlock()
	delete(lm.registered, id)
	return nil
}

// GetPolicies returns the policies the policy file holds now: none when there
// is no file, and an error when it cannot be read or parsed. A policy added
// here with a Destination has it while the file holds the revision that add
// wrote; once another process adds the policy again, also an equal one, it has
// none here.
//
// On a policyLockFileSystem it waits for a save under way in another process,
// so it never returns policies that save then takes back.
//
// A process that may not create the lock file, for want of permission or on a
// read-only file system, reads without the lock, and may see such a policy.
// That is enough to show the policies. A pass acts by EnforcedPolicies.
func (lm *PersistentLifecycleManager) GetPolicies() ([]LifecyclePolicy, error) {
	return lm.policies(false)
}

// EnforcedPolicies returns what GetPolicies does, for a caller that deletes or
// archives by it. It never reads without the lock of a policyLockFileSystem:
// when the lock cannot be taken, for whatever reason, it returns the error.
func (lm *PersistentLifecycleManager) EnforcedPolicies() ([]LifecyclePolicy, error) {
	return lm.policies(true)
}

// policies is GetPolicies, or EnforcedPolicies when enforce is set.
func (lm *PersistentLifecycleManager) policies(enforce bool) ([]LifecyclePolicy, error) {
	lm.mutex.RLock()
	defer lm.mutex.RUnlock()

	stored, err := lm.settled(enforce)
	if err != nil {
		return nil, err
	}
	policies := make([]LifecyclePolicy, len(stored))
	for i, held := range lm.withDestinations(stored) {
		policies[i] = held.Policy
	}
	return policies, nil
}

// heldPolicy is a policy with the revision that the policy file gives it.
type heldPolicy = policyrev.Held[LifecyclePolicy]

// withDestinations returns the stored policies with their revisions, and with
// the destinations registered here for those revisions.
// Must be called with mutex locked.
func (lm *PersistentLifecycleManager) withDestinations(stored []persistedPolicy) []heldPolicy {
	lm.registry.Lock()
	defer lm.registry.Unlock()
	policies := make([]heldPolicy, len(stored))
	for i := range stored {
		policies[i] = heldPolicy{Policy: stored[i].LifecyclePolicy, Revision: stored[i].Revision}
		own, ok := lm.registered[stored[i].ID]
		if ok && stored[i].Revision != "" && stored[i].Revision == own.revision {
			policies[i].Policy.Destination = own.destination
		}
	}
	return policies
}

// dropDestinations forgets each registered destination whose policy, at the
// revision added here, is not in stored. No other add writes that revision
// again, so the destination is of no use. stored must come from a read under
// the policy file's lock: without it, a save that fails in another process
// could still bring the revision back.
// Must be called with mutex locked.
func (lm *PersistentLifecycleManager) dropDestinations(stored []persistedPolicy) {
	if _, ok := lm.fs.(policyLockFileSystem); !ok {
		return
	}
	lm.registry.Lock()
	defer lm.registry.Unlock()
	for id, own := range lm.registered {
		if !slices.ContainsFunc(stored, func(p persistedPolicy) bool { return p.ID == id && p.Revision == own.revision }) {
			delete(lm.registered, id)
		}
	}
}

func init() {
	policyrev.Register(func(v any) policyrev.Holder[LifecyclePolicy] {
		// An unexported method is found on a type that embeds the manager too.
		if source, ok := v.(interface {
			revisionHolder() policyrev.Holder[LifecyclePolicy]
		}); ok {
			return source.revisionHolder()
		}
		return nil
	})
}

func (lm *PersistentLifecycleManager) revisionHolder() policyrev.Holder[LifecyclePolicy] {
	return persistentHolder{lm}
}

// persistentHolder gives a lifecycle pass the revisions of the policy file.
type persistentHolder struct{ lm *PersistentLifecycleManager }

// policyLockWait bounds the wait of a pass for the mutex, the lock of the policy
// file and the read of it together. A removal waits with the store locked, so the limit is
// well below the time a writer waits for the store.
var policyLockWait = 3 * time.Second

// errPolicyLockBusy is the answer when that wait was too long.
var errPolicyLockBusy = fmt.Errorf("%w: the lifecycle policies are locked by another call or process, or their file gives no answer", ErrUnavailable)

// awaitCall calls call, a file operation that may not end with ctx, and returns
// at the end of ctx also when call has not. It holds running until call has
// returned, and first waits for an earlier call that does, so a file system that
// gives no answer has one call at a time. An answer that nobody waits for any
// more goes to drop, when that is not nil. A panic of call goes on in the caller.
func awaitCall[T any](ctx context.Context, running *sync.Mutex, call func() (T, error), drop func(T)) (T, error) {
	var none T
	if err := policyrev.Poll(ctx, running.TryLock); err != nil {
		return none, err
	}
	type answer struct {
		value    T
		err      error
		panicked any
	}
	answers := make(chan answer)
	left := make(chan struct{})
	go func() {
		defer running.Unlock()
		var got answer
		func() {
			defer func() { got.panicked = recover() }()
			got.value, got.err = call()
		}()
		select {
		case answers <- got:
		case <-left:
			if drop != nil && got.err == nil && got.panicked == nil {
				drop(got.value)
			}
		}
	}()
	select {
	case got := <-answers:
		if got.panicked != nil {
			panic(got.panicked)
		}
		return got.value, got.err
	case <-ctx.Done():
		close(left)
		return none, context.Cause(ctx)
	}
}

// locked calls read with the committed policies, while neither this manager nor,
// on a policyLockFileSystem, another process can change them. It returns when ctx
// ends or after policyLockWait, also when the file system gives no answer. A
// read that ended later is dropped: read is not called with it, and the locks
// are free by then.
func (h persistentHolder) locked(ctx context.Context, read func(held []heldPolicy)) error {
	ctx, cancel := context.WithTimeoutCause(ctx, policyLockWait, errPolicyLockBusy)
	defer cancel()
	if err := policyrev.Poll(ctx, h.lm.mutex.TryRLock); err != nil {
		return err
	}
	defer h.lm.mutex.RUnlock()
	unlock, err := h.lm.lockPolicyFileContext(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	stored, err := awaitCall(ctx, &h.lm.reading, h.lm.committed, nil)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	h.lm.dropDestinations(stored)
	read(h.lm.withDestinations(stored))
	return nil
}

// Held returns what EnforcedPolicies does, with the revisions.
func (h persistentHolder) Held(ctx context.Context) (policies []policyrev.Held[LifecyclePolicy], err error) {
	err = h.locked(ctx, func(held []heldPolicy) { policies = held })
	return policies, err
}

// WhileHeld implements policyrev.Holder. A call of AddPolicy or RemovePolicy
// waits for act, here and, on a policyLockFileSystem, in every other process.
func (h persistentHolder) WhileHeld(ctx context.Context, want []policyrev.Held[LifecyclePolicy], act func()) (all bool, err error) {
	err = h.locked(ctx, func(held []heldPolicy) {
		for i := range want {
			if _, ok := policyrev.Match(held, &want[i], (*LifecyclePolicy).sameRule); !ok {
				return
			}
		}
		all = true
		act()
	})
	return all, err
}

// lockPolicyFileContext is lockPolicyFile with a wait that ends with ctx.
func (lm *PersistentLifecycleManager) lockPolicyFileContext(ctx context.Context) (unlock func(), err error) {
	if locker, ok := lm.fs.(policyContextLocker); ok {
		// The wait for the lock ends with ctx, but the open of its file may not.
		unlock, err = awaitCall(ctx, &lm.locking, func() (func(), error) {
			return locker.LockPolicyFileContext(ctx, policyLockName(lm.policyFile))
		}, func(late func()) { late() })
		if err != nil {
			return nil, fmt.Errorf("lock lifecycle policy file %s: %w", lm.policyFile, err)
		}
		return unlock, nil
	}
	if _, ok := lm.fs.(policyLockFileSystem); !ok {
		return func() {}, nil
	}
	// The wait of this file system cannot be ended, so the attempts share one
	// call. An attempt that ends leaves the call to the next one.
	for {
		call := lm.joinPolicyLockCall()
		select {
		case got, ok := <-call.answer:
			if ok {
				return got.unlock, got.err
			}
			// Another attempt has the lock of this call.
		case <-ctx.Done():
			lm.leavePolicyLockCall(call)
			return nil, fmt.Errorf("lock lifecycle policy file %s: %w", lm.policyFile, context.Cause(ctx))
		}
	}
}

// policyLockCall is a call of LockPolicyFile that several attempts wait for.
type policyLockCall struct {
	// answer gets what the call returned, for one of the attempts, and is
	// closed then. It gets nothing when no attempt waits any more.
	answer chan policyLockAnswer
	// waiters counts the attempts that have not given up.
	waiters int
}

// policyLockAnswer is what lockPolicyFile returned.
type policyLockAnswer struct {
	unlock func()
	err    error
}

// joinPolicyLockCall returns the call that is under way with one more waiter,
// and starts one when there is none.
func (lm *PersistentLifecycleManager) joinPolicyLockCall() *policyLockCall {
	lm.acquire.Lock()
	defer lm.acquire.Unlock()
	if lm.acquiring == nil {
		lm.acquiring = &policyLockCall{answer: make(chan policyLockAnswer, 1)}
		go lm.runPolicyLockCall(lm.acquiring)
	}
	lm.acquiring.waiters++
	return lm.acquiring
}

// runPolicyLockCall gives the lock to an attempt that waits for call. A lock
// that comes when none does is released at once.
func (lm *PersistentLifecycleManager) runPolicyLockCall(call *policyLockCall) {
	unlock, err := lm.lockPolicyFile()
	lm.acquire.Lock()
	lm.acquiring = nil
	wanted := call.waiters > 0
	if wanted {
		call.answer <- policyLockAnswer{unlock, err}
	}
	close(call.answer)
	lm.acquire.Unlock()
	if !wanted && err == nil {
		unlock()
	}
}

// leavePolicyLockCall is for an attempt that gave up. The last one releases a
// lock that came in the same moment and that nobody took.
func (lm *PersistentLifecycleManager) leavePolicyLockCall(call *policyLockCall) {
	lm.acquire.Lock()
	call.waiters--
	last := call.waiters == 0
	over := lm.acquiring != call
	lm.acquire.Unlock()
	if !last || !over {
		return
	}
	if late, ok := <-call.answer; ok && late.err == nil {
		late.unlock()
	}
}

// change saves what edit makes of the committed policies. On a
// policyLockFileSystem the policy file is locked from the read to the end of
// the save, so two processes never undo each other's change.
// Must be called with mutex locked.
func (lm *PersistentLifecycleManager) change(edit func([]persistedPolicy) []persistedPolicy) error {
	unlock, err := lm.lockPolicyFile()
	if err != nil {
		return err
	}
	defer unlock()
	policies, err := lm.committed()
	if err != nil {
		return err
	}
	lm.dropDestinations(policies)
	return lm.save(edit(policies))
}

// lockPolicyFile takes the policy file's lock on a policyLockFileSystem. On any
// other FileSystem there is none, and unlock does nothing.
func (lm *PersistentLifecycleManager) lockPolicyFile() (unlock func(), err error) {
	locker, ok := lm.fs.(policyLockFileSystem)
	if !ok {
		return func() {}, nil
	}
	unlock, err = locker.LockPolicyFile(policyLockName(lm.policyFile))
	if err != nil {
		return nil, fmt.Errorf("lock lifecycle policy file %s: %w", lm.policyFile, err)
	}
	return unlock, nil
}

// settled reads the policies while no save is under way. The lock is held for
// the read only.
//
// With enforce unset, a process that may not create the lock file, or that runs
// on a platform without file locks, reads without it. With enforce set, that is an error as any other lock error is: the
// process may still be able to delete an object, and another process may be
// about to take the policy back.
// Must be called with mutex locked.
func (lm *PersistentLifecycleManager) settled(enforce bool) ([]persistedPolicy, error) {
	unlock, err := lm.lockPolicyFile()
	switch {
	case err == nil:
		defer unlock()
		stored, err := lm.committed()
		if err == nil {
			lm.dropDestinations(stored)
		}
		return stored, err
	case !enforce && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS) ||
		errors.Is(err, ErrNotSupported)):
	default:
		return nil, err
	}
	return lm.committed()
}

// committed reads the policies from the policy file, in its order. An ID the
// file repeats keeps its last policy.
func (lm *PersistentLifecycleManager) committed() ([]persistedPolicy, error) {
	raw, exists, err := lm.readPolicyFile()
	if err != nil {
		return nil, err
	}
	if !exists {
		return []persistedPolicy{}, nil
	}
	var data persistedPolicies
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("lifecycle policy file %s: %w", lm.policyFile, err)
	}
	policies := make([]persistedPolicy, 0, len(data.Policies))
	at := make(map[string]int, len(data.Policies))
	for i := range data.Policies {
		policy := data.Policies[i]
		if n, repeated := at[policy.ID]; repeated {
			policies[n] = policy
			continue
		}
		at[policy.ID] = len(policies)
		policies = append(policies, policy)
	}
	return policies, nil
}

// save writes policies to the policy file.
// Must be called with mutex locked.
func (lm *PersistentLifecycleManager) save(policies []persistedPolicy) error {
	// Don't serialize the Destination Archiver since it's not serializable.
	// Users will need to re-register archive policies after restart.
	for i := range policies {
		policies[i].Destination = nil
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
	prev, existed, err := lm.readPolicyFile()
	if err != nil {
		return err
	}
	if err := lm.stagePolicyFile(jsonData); err != nil {
		// A Rename can fail after it replaced the file, when the directory
		// does not sync. The caller is told that nothing changed, so the
		// previous document goes back, also when nobody can tell which one is
		// there now.
		holds, unread := lm.policyFileHolds(jsonData)
		if unread == nil && !holds {
			return err
		}
		if rerr := lm.unstagePolicyFile(prev, existed); rerr != nil {
			return errors.Join(err, fmt.Errorf("%w: %w", errPolicyWriteNotUndone, errors.Join(rerr, unread)))
		}
		return err
	}
	return nil
}

// unstagePolicyFile puts the previous policy document back after a staged
// save that failed once the new one was in place, or removes the policy file
// when there was none. It is an error too when the change is made and does not
// sync: after a crash the document of the failed save may then be there again.
func (lm *PersistentLifecycleManager) unstagePolicyFile(prev []byte, existed bool) error {
	if !existed {
		return lm.restorePolicyFile(nil, false)
	}
	return lm.stagePolicyFile(prev)
}

// policyFileHolds reports whether the policy file holds data. The error says that
// it cannot be read, so that the answer is not known.
func (lm *PersistentLifecycleManager) policyFileHolds(data []byte) (bool, error) {
	now, exists, err := lm.readPolicyFile()
	return err == nil && exists && bytes.Equal(now, data), err
}

// stagePolicyFile writes data to the staging file, syncs it and renames it
// onto the policy file.
func (lm *PersistentLifecycleManager) stagePolicyFile(data []byte) error {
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

	if _, err := tmp.Write(data); err != nil {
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
// inPlaceFileSystem, and takes the write back if it fails.
func (lm *PersistentLifecycleManager) writeInPlace(data []byte) error {
	prev, existed, err := lm.readPolicyFile()
	if err != nil {
		return err
	}
	if err := lm.replacePolicyFile(data); err != nil {
		if rerr := lm.undoWriteInPlace(data, prev, existed); rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	return nil
}

// errPolicyWriteNotUndone is beside the error of a failed save that may have
// left the policy file other than it was before.
var errPolicyWriteNotUndone = errors.New("the previous lifecycle policies were not put back")

// undoWriteInPlace puts the previous policy document back after the write of
// data failed, so that the error matches what is persisted. That write may have
// stored nothing, a part of data or all of it, since Close stores the buffer
// before its metadata write can fail. Any other document, and a file that is
// gone, is the change of another manager, which is left alone. A document that
// another manager wrote and that equals data cannot be told from data.
func (lm *PersistentLifecycleManager) undoWriteInPlace(data, prev []byte, existed bool) error {
	now, exists, err := lm.readPolicyFile()
	switch {
	case err != nil:
		return fmt.Errorf("%w: policy file %s cannot be read after the failed write: %w", errPolicyWriteNotUndone, lm.policyFile, err)
	case exists == existed && bytes.Equal(now, prev):
		return nil
	case !exists || !bytes.HasPrefix(data, now):
		return fmt.Errorf("%w: another manager changed policy file %s since, and its change stays", errPolicyWriteNotUndone, lm.policyFile)
	}
	if err := lm.restorePolicyFile(prev, existed); err != nil {
		return fmt.Errorf("%w: %w", errPolicyWriteNotUndone, err)
	}
	return nil
}

// writesInPlace reports whether save writes the policy file in place: only
// when the FileSystem declares whole-object replacement on Close and does not
// reserve the staging names. Every other FileSystem gets temp file → fsync →
// rename.
func (lm *PersistentLifecycleManager) writesInPlace() bool {
	if sfs, ok := lm.fs.(stagingFileSystem); ok && sfs.ReservesStagingNames() {
		return false
	}
	ifs, ok := lm.fs.(inPlaceFileSystem)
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
// which on an inPlaceFileSystem would store the document a second time.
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

// stagingFileSystem is a FileSystem whose names under PolicyStagingName are
// unreachable by object keys (the local backend's own filesystem). Such a
// FileSystem always has the policy file staged and renamed into place.
type stagingFileSystem interface {
	FileSystem
	// ReservesStagingNames reports that staging names are protected.
	ReservesStagingNames() bool
}

// inPlaceFileSystem is a FileSystem whose written files replace the stored
// file whole, in a single store, when closed (a StorageFS over an object
// store, whose providers refuse the reserved staging names). Only such a
// FileSystem, when it does not also reserve the staging names, has the policy
// file written in place; every other FileSystem gets temp file → fsync →
// rename.
type inPlaceFileSystem interface {
	FileSystem
	// ReplacesInPlace reports that closing a written file replaces it whole.
	ReplacesInPlace() bool
}

// replacesInPlace is the optional declaration NewFileSystemAdapter forwards.
type replacesInPlace interface {
	ReplacesInPlace() bool
}

// policyLockFileSystem is a FileSystem whose policy file several processes may
// change. The manager holds the lock while it reads the file, while it reads,
// changes and saves it, and while a lifecycle pass removes an object; on any other
// FileSystem only changes made through one manager are safe from each other.
type policyLockFileSystem interface {
	FileSystem
	policyLocker
}

// policyLockName returns the name of the lock file of policyFile.
func policyLockName(policyFile string) string {
	return policyname.Lock(TempFilePrefix, policyFile)
}
