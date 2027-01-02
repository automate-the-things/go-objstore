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
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/keepnewest"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const metadataSuffix = common.MetadataSuffix

// Local is a storage backend that stores files on the local disk.
type Local struct {
	path                   string
	lifecycleManager       common.LifecycleManager
	policyFile             string // of a persistent lifecycleManager, as common.PolicyFileName gives it; or empty
	replicationManager     common.ReplicationManager
	atRestEncrypterFactory common.EncrypterFactory
	changeLog              ChangeLog
	logger                 adapters.Logger
	auditLog               auditlog.AuditLogger
	lifecycleInterval      time.Duration // time between scheduled lifecycle passes

	// workerMu guards the two fields below it. It is never held while the
	// worker is waited for.
	workerMu        sync.Mutex
	lifecycleCancel context.CancelFunc // stops the background lifecycle goroutine; nil before the first
	lifecycleDone   chan struct{}      // closed when that goroutine has ended

	// lifecyclePassHook, when set, is called after each scheduled
	// lifecycle pass completes. It lets tests observe a pass instead of
	// sleeping for one.
	lifecyclePassHook atomic.Pointer[func()]
	// walkVisits and metadataReads count the entries the object walk
	// visits and the metadata objectMetadata reads, so tests can bound the
	// cost of paging through a listing.
	walkVisits      atomic.Int64
	metadataReads   atomic.Int64
	multipartExpiry time.Duration    // age after which an upload in progress is treated as aborted
	now             func() time.Time // time source for upload expiry; nil means time.Now
	buckets         *Buckets         // set when the bucketRoot setting is present

	// pruneMu orders directory pruning against writers. A writer holds the
	// read side from the moment it creates a parent directory until its
	// temporary file exists in it; pruneEmptyDirs holds the write side while
	// it removes directories. Writers never block one another.
	pruneMu sync.RWMutex

	// keyMu holds a lock per object key. A write holds its key's lock while
	// it renames the staged object and its metadata into place; lifecycle
	// expiry holds it while it re-reads an object's age and deletes it, so
	// it never deletes a replacement it did not judge. The store lock (see
	// lockStore) does the same between processes. store_lock.go gives the
	// order of all the locks.
	keyMu keyLocks

	// Hooks for tests; nil otherwise. afterStage runs when a write has
	// staged its files and holds no store lock yet. afterDataRename runs
	// between the two renames of a write, with its locks held. afterJudge runs when
	// lifecycle expiry has judged an object expired and holds no lock yet.
	// underStoreLock runs in lifecycle expiry with the exclusive store lock
	// held, before the object's age is read again. afterArchiveOpen runs when
	// an archive has opened the revision it copies and holds the archive lock
	// alone. betweenArchiveReads runs when a direct archive has opened the data
	// file and has not read the sidecar yet.
	afterStage          func(key string)
	afterDataRename     func(key string)
	afterJudge          func(key string)
	underStoreLock      func(key string)
	afterArchiveOpen    func(key string)
	betweenArchiveReads func(key string)
	// Hooks for tests of a pass with a keep-newest policy; nil otherwise, and
	// called with no lock held. afterList runs once in the pass, when it has
	// listed the store and selected the sets, before the first removal.
	// afterSetRemoval runs after each object expireSet removed.
	afterList       func()
	afterSetRemoval func(key string)
	// unlinkData, when set, removes the data file of an object in the place of
	// root.Remove, so a test can make that fail.
	unlinkData func(root *os.Root, name string) error
	// flushRenamed, when set, takes the place of syncRenamed in publishBoth.
	flushRenamed func(dir *os.Root, names ...string) error
	// flushMarkerDir, when set, takes the place of syncDirectory in checkSetGuard.
	flushMarkerDir func(tree dirTree, name string) error

	// root is the configured directory opened as an os.Root. Every open,
	// create, rename and remove goes through it, so a symlink planted below
	// the root cannot lead a call outside it. rootMu guards the field; the
	// root itself is safe for concurrent use.
	rootMu sync.Mutex
	root   *os.Root
}

// fsRoot returns the store's root, opening it on first use for a Local built
// without Configure.
func (l *Local) fsRoot() (*os.Root, error) {
	l.rootMu.Lock()
	defer l.rootMu.Unlock()
	if l.root != nil {
		return l.root, nil
	}
	if l.path == "" {
		return nil, common.ErrPathNotSet
	}
	r, err := os.OpenRoot(l.path)
	if err != nil {
		return nil, err
	}
	l.root = r
	return r, nil
}

// setRoot installs r as the store's root and closes the one it replaces.
func (l *Local) setRoot(r *os.Root) {
	l.rootMu.Lock()
	old := l.root
	l.root = r
	l.rootMu.Unlock()
	if old != nil && old != r {
		_ = old.Close()
	}
}

// rootName turns a key, or any other store-relative name, into a name below
// the root. Leading separators are dropped and the name is cleaned, so it can
// never be absolute; the root refuses what still tries to leave it.
func rootName(name string) string {
	sep := string(filepath.Separator)
	n := strings.TrimLeft(filepath.Clean(sep+filepath.FromSlash(name)), sep)
	if n == "" {
		return "."
	}
	return n
}

// New creates a new Local storage backend.
func New() common.Storage {
	return &Local{
		lifecycleManager: NewLifecycleManager(),
	}
}

// Configure sets up the backend with the necessary settings. The local
// filesystem needs no credential, so creds is not read; a credential entry in
// settings is an error.
// Settings:
//   - path: The directory path for local storage (required)
//   - runLifecycle: "true" to run lifecycle processing in background with
//     whichever manager is configured, memory or persistent (optional)
//   - lifecycleInterval: Go duration between scheduled lifecycle passes
//     (optional, default "1h"; zero, negative or unparsable is refused)
//   - lifecycleManagerType: "memory" (default) or "persistent" (optional)
//   - lifecyclePolicyFile: Name of the policy file when using persistent manager
//     (optional, default: ".lifecycle-policies.json"); any other name is a file
//     below ".tmp-lifecycle". A name common.PolicyFileName refuses is
//     an error, and so is a policy file that an older release left under the
//     name itself while there is none below that directory. An object that a
//     client stored under that name is only logged
//   - bucketRoot: The directory whose subdirectories are the buckets (optional).
//     It may not be the path or a directory below it, and the path may not be a
//     bucket or a directory below one: such settings are an error
//
// Note: Replication is enabled by calling SetReplicationManager() after Configure().
// This allows the caller to configure replication with custom settings and avoids
// import cycles between packages.
func (l *Local) Configure(settings map[string]string, _ common.Credentials) error {
	return l.configure(settings, nil)
}

// configure is Configure with an optional root already opened on the path,
// which a bucket store gets from its bucket root so that a symlinked bucket
// directory cannot lead it outside. With a nil root the path is created and
// opened here. After an error a root the caller gave is still the caller's to
// close.
func (l *Local) configure(settings map[string]string, root *os.Root) (err error) {
	// Everything that can be refused is checked and built first, in local
	// variables: a call that returns an error leaves the store as it was, with
	// its lifecycle worker still on the directory and the policies it had.
	if err := common.RejectCredentialSettings(settings); err != nil {
		return err
	}
	path := settings["path"]
	if path == "" {
		return common.ErrPathNotSet
	}
	expiry, err := multipart.ParseExpiry(settings)
	if err != nil {
		return err
	}
	interval, err := parseLifecycleInterval(settings)
	if err != nil {
		return err
	}

	// Every instance refuses the policy file's name as a key. A setting that
	// has no such name is refused before anything is opened.
	var policyFile string
	persistent := false
	switch settings["lifecycleManagerType"] {
	case "", "memory": // the default is in memory, for backwards compatibility
	case "persistent":
		persistent = true
		policyFile, err = common.PolicyFileName(settings["lifecyclePolicyFile"])
		if err != nil {
			return err
		}
	default:
		return common.ErrInvalidLifecycleManagerType
	}

	// Checked before anything is created, so a refused call leaves no directory.
	if settings[settingBucketRoot] != "" {
		if err := requireApart(path, settings[settingBucketRoot]); err != nil {
			return err
		}
	}

	if root == nil {
		// Ensure directory exists
		if err := makeRootDir(path); err != nil {
			return err
		}
		root, err = os.OpenRoot(path)
		if err != nil {
			return err
		}
		opened := root
		defer func() {
			if err != nil {
				_ = opened.Close()
			}
		}()
	}

	var manager common.LifecycleManager
	if persistent {
		if err := l.requirePolicyFileMoved(root, policyFile, settings["lifecyclePolicyFile"]); err != nil {
			return err
		}
		fs := &localFileSystem{root: root, pruneMu: &l.pruneMu}
		manager, err = common.NewPersistentLifecycleManager(fs, policyFile)
		if err != nil {
			return err
		}
	} else {
		memManager := NewLifecycleManager()
		memManager.interval = interval
		manager = memManager
	}

	var buckets *Buckets
	if settings[settingBucketRoot] != "" {
		buckets, err = NewBuckets(settings)
		if err != nil {
			return err
		}
		// Again now that both exist: only the file system knows whether two
		// spellings of a name are one directory.
		if err := requireApart(path, settings[settingBucketRoot]); err != nil {
			_ = buckets.dir.Close()
			return err
		}
		buckets.SetAtRestEncrypterFactory(l.atRestEncrypterFactory)
	}

	// Nothing fails from here on. The old worker ends before the new state is
	// in place, so no pass sees the new directory with the old policies.
	l.stopLifecycle()

	l.path = path
	l.setRoot(root)
	l.multipartExpiry = expiry
	l.buckets = buckets
	l.lifecycleManager = manager
	l.policyFile = policyFile
	l.lifecycleInterval = interval
	// Initialize logger and audit log with no-op defaults if not set
	if l.logger == nil {
		l.logger = adapters.NewNoOpLogger()
	}
	if l.auditLog == nil {
		l.auditLog = auditlog.NewNoOpAuditLogger()
	}

	// Start background lifecycle processing if requested. The scheduled
	// pass reads the policies of whichever manager was built above.
	if settings["runLifecycle"] == "true" {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		l.workerMu.Lock()
		l.lifecycleCancel, l.lifecycleDone = cancel, done
		l.workerMu.Unlock()
		go func() {
			defer close(done)
			l.runLifecycle(ctx, interval)
		}()
	}

	return nil
}

// stopLifecycle cancels the scheduled lifecycle passes and waits until the one
// under way, if any, has ended. Every caller waits, also one that comes while
// another does.
func (l *Local) stopLifecycle() {
	l.workerMu.Lock()
	cancel, done := l.lifecycleCancel, l.lifecycleDone
	l.workerMu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// errFormerPolicyFileIsObject is logged when an object has the name that
// former releases used for the lifecycle policy file.
var errFormerPolicyFileIsObject = errors.New("the file with the former policy file name is an object and is not read")

// requirePolicyFileMoved returns an error when the lifecycle policy file
// policyFile does not exist but there is a file under the name that releases
// without the directory ".tmp-lifecycle" used for it. Such a file is not read: an
// instance with other settings may have let a client write it. It is not
// passed over in silence either, because the store would then run without the
// policies the operator expects.
//
// A file with a metadata sidecar is an object: this store writes one beside
// every object, and never wrote one beside a policy file. A client may store
// such an object at any time, so it is logged and does not stop the store.
//
// setting is the name as configured. Where a backslash does not separate
// directories, former releases took it as part of the file name, so a setting
// with one has a second former name.
func (l *Local) requirePolicyFileMoved(root *os.Root, policyFile, setting string) error {
	var formerNames []string
	// common.PolicyFileName puts a custom name below one directory. The
	// default name has none and did not change.
	if _, former, ok := strings.Cut(policyFile, "/"); ok {
		formerNames = append(formerNames, former)
	}
	if filepath.Separator != '\\' && strings.Contains(setting, `\`) {
		formerNames = append(formerNames, rootName(setting))
	}
	if len(formerNames) == 0 {
		return nil
	}
	if exists, err := fileExists(root, policyFile); err != nil || exists {
		return err
	}
	for _, former := range formerNames {
		if err := l.refuseFormerPolicyFile(root, policyFile, former); err != nil {
			return err
		}
	}
	return nil
}

// refuseFormerPolicyFile returns an error when a file that is not an object
// has the former name of the lifecycle policy file policyFile, and logs a
// warning when an object has it.
func (l *Local) refuseFormerPolicyFile(root *os.Root, policyFile, former string) error {
	exists, err := fileExists(root, former)
	if err != nil || !exists {
		return err
	}
	isObject, err := fileExists(root, former+metadataSuffix)
	if err != nil {
		return err
	}
	if isObject {
		l.logLifecycle(slog.LevelWarn, "lifecycle: no policy file yet, and an object has its former name",
			fmt.Errorf("%w: the lifecycle policy file is %q now, and %q has metadata, so a client stored it",
				errFormerPolicyFileIsObject, policyFile, former))
		return nil
	}
	return fmt.Errorf("%w: the lifecycle policy file is %q now, but only %q exists: check that no client wrote it and move it there",
		common.ErrInvalidArgument, policyFile, former)
}

// fileExists reports whether name, slash-separated and below root, is
// something other than a directory. A symlink counts and is not followed.
func fileExists(root *os.Root, name string) (bool, error) {
	info, err := root.Lstat(filepath.FromSlash(name))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("looking for the lifecycle policy file: %w", err)
	}
	return !info.IsDir(), nil
}

// SetAtRestEncrypterFactory sets the encryption factory for at-rest encryption.
// When set, all data written to disk will be encrypted, and all data read from
// disk will be decrypted. If not set, data is stored in plaintext (noop).
func (l *Local) SetAtRestEncrypterFactory(factory common.EncrypterFactory) {
	l.atRestEncrypterFactory = factory
	if l.buckets != nil {
		l.buckets.SetAtRestEncrypterFactory(factory)
	}
}

// SetChangeLog sets the change log for tracking Put and Delete operations.
// When set, all mutations will be recorded to the change log for replication.
func (l *Local) SetChangeLog(changeLog ChangeLog) {
	l.changeLog = changeLog
}

// localFileSystem is a simple FileSystem implementation that uses local files
type localFileSystem struct {
	root    *os.Root      // the store's root; every name is resolved below it
	pruneMu *sync.RWMutex // the owning store's pruneMu; nil when no store prunes the tree
}

func (lfs *localFileSystem) OpenFile(name string, flag int, perm os.FileMode) (common.LifecycleFile, error) {
	file, err := lfs.openFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &localFile{File: file}, nil
}

// openFile opens a policy file, its staging file or its lock file, and makes
// the directory it is in. A symlink in the place of the file is refused at every
// open: the file it leads to can be an object, and a client writes those.
func (lfs *localFileSystem) openFile(name string, flag int, perm os.FileMode) (*os.File, error) {
	name = rootName(name)
	for attempt := 1; ; attempt++ {
		release := holdDirs(lfs.pruneMu)
		if err := lfs.makePolicyFileDir(filepath.Dir(name)); err != nil {
			release()
			return nil, err
		}
		file, err := lfs.openNamed(name, flag, perm)
		release()
		if err == nil {
			return file, nil
		}
		// The directory was pruned, or the file was replaced, during the open.
		again := errors.Is(err, errPolicyFileReplaced) || flag&os.O_CREATE != 0 && errors.Is(err, fs.ErrNotExist)
		if !again || attempt == pruneRetryAttempts {
			return nil, err
		}
	}
}

// errPolicyFileReplaced is the answer when a name has another file after the
// open than the one that was opened.
var errPolicyFileReplaced = fmt.Errorf("%w: the lifecycle policy file was replaced while it was opened", common.ErrUnavailable)

// openNamed opens the file that has the name itself. The root follows a symlink
// that stays in it, on every platform, so the name is looked at before the open,
// which creates nothing through a link then, and again after it, which tells
// that the open file is the one with the name. Only then is the file truncated.
func (lfs *localFileSystem) openNamed(name string, flag int, perm os.FileMode) (*os.File, error) {
	if _, err := lfs.lstatNoLink(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	file, err := lfs.root.OpenFile(name, flag&^os.O_TRUNC, perm)
	if err != nil {
		return nil, err
	}
	if err := lfs.requireNamed(name, file); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if flag&os.O_TRUNC != 0 {
		if err := file.Truncate(0); err != nil {
			return nil, errors.Join(err, file.Close())
		}
	}
	return file, nil
}

// requireNamed returns an error when the open file is not the one that has the
// name, or when the name is a symlink.
func (lfs *localFileSystem) requireNamed(name string, file *os.File) error {
	named, err := lfs.lstatNoLink(name)
	if errors.Is(err, fs.ErrNotExist) {
		return errPolicyFileReplaced
	}
	if err != nil {
		return err
	}
	opened, err := file.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(named, opened) {
		return errPolicyFileReplaced
	}
	return nil
}

// lstatNoLink returns the file info of name, and an error when it is a symlink.
func (lfs *localFileSystem) lstatNoLink(name string) (fs.FileInfo, error) {
	info, err := lfs.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: the lifecycle policy file %q is a symbolic link: put the file itself there",
			common.ErrInvalidArgument, filepath.ToSlash(name))
	}
	return info, nil
}

func (lfs *localFileSystem) Remove(name string) error {
	return lfs.root.Remove(rootName(name))
}

// ReservesStagingNames reports that the store refuses object keys under the
// reserved temp prefix, so the policy file can be staged there.
func (lfs *localFileSystem) ReservesStagingNames() bool { return true }

// LockPolicyFile takes the advisory lock two processes on the same directory
// share while they change the policy file. The deletion of a bucket removes the
// lock file, so a call that waited for one without a name takes the next one.
func (lfs *localFileSystem) LockPolicyFile(name string) (func(), error) {
	return lfs.lockPolicyFile(name, lockFile)
}

// LockPolicyFileContext is LockPolicyFile with a wait that ends with ctx, or
// after storeLockWait. A lifecycle pass takes the lock with it, since the pass
// may hold the store lock at that time.
func (lfs *localFileSystem) LockPolicyFileContext(ctx context.Context, name string) (func(), error) {
	deadline := time.Now().Add(storeLockWait)
	return lfs.lockPolicyFile(name, func(file *os.File) error {
		err := waitFileLock(ctx, file, true, deadline, errPolicyFileBusy)
		switch {
		case ctx.Err() != nil && errors.Is(err, ctx.Err()):
			return context.Cause(ctx)
		case errors.Is(err, common.ErrNotSupported):
			return nil // no such lock on this platform, as for lockFile
		}
		return err
	})
}

// errPolicyFileBusy is the answer when another process keeps the lock.
var errPolicyFileBusy = fmt.Errorf("%w: another process keeps the lifecycle policy file locked", common.ErrUnavailable)

// lockPolicyFile opens the lock file and calls lock to lock it.
func (lfs *localFileSystem) lockPolicyFile(name string, lock func(*os.File) error) (func(), error) {
	for {
		file, err := lfs.openFile(name, os.O_RDWR|os.O_CREATE, 0600)
		if err != nil {
			return nil, err
		}
		named := false
		if err = lock(file); err == nil {
			named, err = isNamedFile(lfs.root, rootName(name), file)
		}
		if err == nil && named {
			// Closing the file releases the lock.
			return func() { _ = file.Close() }, nil
		}
		_ = file.Close()
		if err != nil {
			return nil, err
		}
	}
}

// Rename replaces dst with src and flushes the rename, so the change survives a
// crash. When only the sync fails, dst is already replaced.
func (lfs *localFileSystem) Rename(src, dst string) error {
	name := rootName(dst)
	if err := lfs.root.Rename(rootName(src), name); err != nil {
		return err
	}
	return syncPublished(lfs.root, name)
}

// localFile wraps os.File to implement common.LifecycleFile
type localFile struct {
	*os.File
}

// Put stores an object in the backend.
func (l *Local) Put(key string, data io.Reader) error {
	return l.PutWithContext(context.Background(), key, data)
}

// PutWithContext stores an object in the backend with context support.
func (l *Local) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	return l.PutWithMetadata(ctx, key, data, nil)
}

// validateName checks if a key is safe to use (no path traversal attacks) and
// leaves the place of the policy files free. It looks at the spelling alone,
// which is enough for a name that a walk found: a walk follows no link.
func validateName(key string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if belowPolicyFile(key) {
		return &common.ValidationError{
			Field:   fieldKey,
			Message: fmt.Sprintf("key %q is below the name of a policy file", key),
		}
	}
	return nil
}

// validateKey is validateName for a key that a caller gave. Such a key can lead
// to a policy file through a link in the store, which its spelling does not
// tell; see refusePolicyAlias.
func (l *Local) validateKey(key string) error {
	if err := validateName(key); err != nil {
		return err
	}
	return l.refusePolicyAlias(key)
}

// PutWithMetadata stores an object with associated metadata.
func (l *Local) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if err := l.validateKey(key); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	origin, err := l.takeFromArchive(ctx, key, data)
	if err != nil {
		return err
	}
	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	name := rootName(key)
	path := filepath.Join(l.path, name)

	// Get at-rest encrypter if factory is set
	var encrypter common.Encrypter
	if l.atRestEncrypterFactory != nil {
		var err error
		encrypter, err = l.atRestEncrypterFactory.GetEncrypter("")
		if err != nil {
			return fmt.Errorf("failed to get encrypter: %w", err)
		}
	}

	// Encrypt data if encrypter is available
	dataToWrite := data
	if encrypter != nil {
		encryptedData, err := encrypter.Encrypt(ctx, data)
		if err != nil {
			return fmt.Errorf("encryption failed: %w", err)
		}
		defer func() { _ = encryptedData.Close() }()
		dataToWrite = encryptedData
	}

	// The object and then its sidecar are staged with no lock held, however
	// long the reader takes, and published together.
	var size int64
	dataTmp, err := stageFile(root, &l.pruneMu, name, 0644, true, func(w io.Writer) error {
		n, werr := io.Copy(w, dataToWrite)
		size = n
		return werr
	})
	if err != nil {
		log.Printf("[LOCAL] ✗ Failed to write object '%s': %v", key, err)
		return err
	}

	// Create or update metadata
	if metadata == nil {
		metadata = &common.Metadata{}
	}
	metadata.Size = size
	metadata.LastModified = time.Now()

	// Get file info for ETag (using modification time as simple ETag). The
	// rename keeps the staged file's time.
	info, err := root.Stat(dataTmp)
	if err == nil {
		metadata.ETag = fmt.Sprintf("%d-%d", info.ModTime().Unix(), size)
	}

	// Add at-rest encryption metadata if encrypted
	// Use separate field names to avoid conflict with client-side DEK encryption
	if encrypter != nil {
		if metadata.Custom == nil {
			metadata.Custom = make(map[string]string)
		}
		metadata.Custom["at_rest_encryption_algorithm"] = encrypter.Algorithm()
		metadata.Custom["at_rest_encryption_key_id"] = encrypter.KeyID()
	}

	metaTmp, err := l.stageMetadata(key, metadata)
	if err != nil {
		_ = root.Remove(dataTmp)
		log.Printf("[LOCAL] ✗ Failed to save metadata for '%s': %v", key, err)
		return err
	}
	if err := l.publishStaged(ctx, root, key, dataTmp, metaTmp); err != nil {
		log.Printf("[LOCAL] ✗ Failed to publish object '%s': %v", key, err)
		return err
	}

	// Log successful operation with details
	sizeStr := formatBytes(size)
	log.Printf("[LOCAL] ✓ PUT '%s' → %s (%s)", key, path, sizeStr)
	if metadata.ContentType != "" {
		log.Printf("        Content-Type: %s", metadata.ContentType)
	}
	if encrypter != nil {
		log.Printf("        Encrypted with: %s (key: %s)", encrypter.Algorithm(), encrypter.KeyID())
	}
	if len(metadata.Custom) > 0 {
		log.Printf("        Custom metadata: %d fields", len(metadata.Custom))
	}

	// Record change in changelog if enabled
	if l.changeLog != nil {
		_ = l.changeLog.RecordChange(ChangeEvent{
			Key:       key,
			Operation: "put",
			Timestamp: time.Now(),
			ETag:      metadata.ETag,
			Size:      metadata.Size,
		})
	}

	return l.copyLanded(origin, key)
}

// Get retrieves an object from the backend.
func (l *Local) Get(key string) (io.ReadCloser, error) {
	return l.GetWithContext(context.Background(), key)
}

// GetWithContext retrieves an object from the backend with context support.
func (l *Local) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := l.validateKey(key); err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	root, err := l.fsRoot()
	if err != nil {
		return nil, err
	}
	file, err := root.Open(rootName(key))
	if err != nil {
		// Don't log "not found" errors - these are expected during initialization
		// and should be handled by the caller. Only return a wrapped error.
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
		}
		// Log actual unexpected errors
		log.Printf("[LOCAL] ✗ GET '%s' failed: %v", key, err)
		return nil, err
	}

	reader, err := l.objectReader(ctx, key, file)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return reader, nil
}

// objectReader returns the content of key from its open data file, decrypted
// when the store encrypts at rest. Closing the reader closes the file; after
// an error the caller closes it.
func (l *Local) objectReader(ctx context.Context, key string, file fs.File) (io.ReadCloser, error) {
	// Get at-rest encrypter if factory is set
	var encrypter common.Encrypter
	if l.atRestEncrypterFactory != nil {
		var err error
		encrypter, err = l.atRestEncrypterFactory.GetEncrypter("")
		if err != nil {
			return nil, fmt.Errorf("failed to get encrypter: %w", err)
		}
	}
	return l.decryptedReader(ctx, key, file, encrypter)
}

// revisionReader is objectReader for a file whose metadata is known: it decrypts
// with the key the metadata records, not with the current one of the store. The
// error wraps errAtRestKey when the store does not have that key, since the file
// is not the content of the object then.
func (l *Local) revisionReader(ctx context.Context, key string, file fs.File, metadata *common.Metadata) (io.ReadCloser, error) {
	keyID, encrypted := metadata.Custom[atRestKeyID]
	if _, named := metadata.Custom[atRestAlgorithm]; !encrypted && !named {
		return l.objectReader(ctx, key, file)
	}
	if l.atRestEncrypterFactory == nil {
		return nil, fmt.Errorf("%w: %s: key %q, and the store has no encryption at rest", errAtRestKey, key, keyID)
	}
	encrypter, err := l.atRestEncrypterFactory.GetEncrypter(keyID)
	if err != nil {
		// The cause is in the message only: a key store's
		// common.ErrKeyNotFound says nothing about the object.
		return nil, fmt.Errorf("%w: %s: key %q: %v", errAtRestKey, key, keyID, err)
	}
	if encrypter == nil || encrypter.KeyID() != keyID {
		return nil, fmt.Errorf("%w: %s: key %q, and the store got another", errAtRestKey, key, keyID)
	}
	return l.decryptedReader(ctx, key, file, encrypter)
}

// decryptedReader returns the content of key from its open data file, decrypted
// by encrypter unless that is nil.
func (l *Local) decryptedReader(ctx context.Context, key string, file fs.File, encrypter common.Encrypter) (io.ReadCloser, error) {
	path := filepath.Join(l.path, rootName(key))

	if encrypter != nil {
		decryptedData, err := encrypter.Decrypt(ctx, file)
		if err != nil {
			return nil, fmt.Errorf("decryption failed: %w", err)
		}
		// Note: file will be closed when decryptedData is closed
		// Get file size for logging
		info, err := file.Stat()
		if err == nil {
			sizeStr := formatBytes(info.Size())
			log.Printf("[LOCAL] ✓ GET '%s' ← %s (%s, decrypted)", key, path, sizeStr)
		} else {
			log.Printf("[LOCAL] ✓ GET '%s' ← %s (decrypted)", key, path)
		}
		return decryptedData, nil
	}

	// Get file size for logging
	info, err := file.Stat()
	if err == nil {
		sizeStr := formatBytes(info.Size())
		log.Printf("[LOCAL] ✓ GET '%s' ← %s (%s)", key, path, sizeStr)
	} else {
		log.Printf("[LOCAL] ✓ GET '%s' ← %s", key, path)
	}

	return file, nil
}

// GetMetadata retrieves only the metadata for an object.
func (l *Local) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	if err := l.validateKey(key); err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	return l.loadMetadata(key)
}

// UpdateMetadata updates the metadata for an existing object.
func (l *Local) UpdateMetadata(ctx context.Context, key string, metadata *common.Metadata) error {
	if err := l.validateKey(key); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	if err := l.replaceMetadata(ctx, root, key, metadata); err != nil {
		return err
	}
	return syncPublished(root, rootName(key)+metadataSuffix)
}

// replaceMetadata stages the sidecar of an existing object and renames it
// into place.
//
// It holds the key's lock from the existence check through the rename, as the
// expiry pass does from its re-read through the delete: a refreshed
// LastModified is published either before expiry judges the object (which then
// keeps it) or after expiry has finished. The store lock gives the same
// between processes.
//
// The size and the ETag in the sidecar are those of the data file. When another
// process replaces that file before the sidecar is in place, the sidecar is
// staged again for the new one.
func (l *Local) replaceMetadata(ctx context.Context, root *os.Root, key string, metadata *common.Metadata) error {
	unlock, err := l.keyMu.lockCtx(ctx, key)
	if err != nil {
		return err
	}
	defer unlock()

	for {
		info, err := root.Stat(rootName(key))
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
			}
			return err
		}

		// Update size and last modified from file
		if metadata == nil {
			metadata = &common.Metadata{}
		}
		metadata.Size = info.Size()
		metadata.LastModified = time.Now()
		metadata.ETag = fmt.Sprintf("%d-%d", info.ModTime().Unix(), info.Size())

		metaTmp, err := l.stageMetadata(key, metadata)
		if err != nil {
			return err
		}
		if l.afterStage != nil {
			l.afterStage(key)
		}
		err = l.publishLocked(ctx, root, key, "", metaTmp, info)
		if !errors.Is(err, errDataReplaced) {
			return err
		}
	}
}

// errDataReplaced reports a data file that is no longer the one a staged
// sidecar describes.
var errDataReplaced = errors.New("the data file was replaced")

// Delete removes an object from the backend.
func (l *Local) Delete(key string) error {
	return l.DeleteWithContext(context.Background(), key)
}

// DeleteWithContext removes an object from the backend with context support.
func (l *Local) DeleteWithContext(ctx context.Context, key string) error {
	if err := l.validateKey(key); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	unlock, err := l.keyMu.lockCtx(ctx, key)
	if err != nil {
		return err
	}
	defer unlock()
	release, err := l.lockToPublish(ctx, key)
	if err != nil {
		return err
	}
	defer release()
	return l.deleteLocked(key)
}

// DeleteIfUnmodified deletes key only if its LastModified still equals
// lastModified, checking and deleting under the key's lock and the exclusive
// store lock, so a PUT or metadata update cannot land in between, from this
// process or another. When a lifecycle pass calls it, the object goes only while
// the policy the pass acts for is held; see heldPolicy and whileHeld. On a
// platform without the store lock it deletes nothing and returns an error that
// wraps common.ErrNotSupported. It implements common.ConditionalDeleter.
func (l *Local) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	if err := l.validateKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := l.deleteRevision(ctx, key, lastModified, func(remove func() error) error {
		policy := lifecycle.AuthorizedBy(ctx)
		if policy == nil {
			return remove()
		}
		held, err := l.heldPolicy(ctx, policy)
		if err != nil {
			return err
		}
		return l.removeForPass(ctx, l.lifecycleManager, &held, key, remove)
	})
	var unlocked *storeLockError
	if errors.As(err, &unlocked) {
		return unlocked.err
	}
	return err
}

// deleteRevision deletes key if its LastModified still equals lastModified. It
// holds the key's lock and the exclusive store lock for the check and the
// removal. authorize is called with both held, and calls remove when the object
// may go. The error is a storeLockError when the store lock was not obtained.
func (l *Local) deleteRevision(ctx context.Context, key string, lastModified time.Time, authorize func(remove func() error) error) error {
	unlock, err := l.keyMu.lockCtx(ctx, key)
	if err != nil {
		return err
	}
	defer unlock()
	release, err := lockStoreFile(l, ctx, true)
	if err != nil {
		return &storeLockError{key: key, err: err}
	}
	defer release()
	if err := l.checkRevision(key, lastModified); err != nil {
		return err
	}
	return authorize(func() error { return l.deleteLocked(key) })
}

// heldPolicy returns policy with a revision, for whileHeld to look at. A pass
// over a wrapper that hides the revisions of the store names a policy without
// one. It then stands for the equal policy the store holds now, and without such
// a policy the answer is errPolicyChanged.
func (l *Local) heldPolicy(ctx context.Context, policy *lifecycle.Held) (lifecycle.Held, error) {
	if l.lifecycleManager == nil {
		return lifecycle.Held{}, errPolicyChanged
	}
	if policy.Revision != "" {
		return *policy, nil
	}
	policies, err := holderOf(l.lifecycleManager).Held(ctx)
	if err != nil {
		return lifecycle.Held{}, &policyReadError{err: err}
	}
	for i := range policies {
		if lifecycle.SameRule(&policies[i].Policy, &policy.Policy) && !providerrule.Marked(&policies[i].Policy) {
			return policies[i], nil
		}
	}
	return lifecycle.Held{}, errPolicyChanged
}

// checkRevision returns nil when key still is the revision last modified at
// lastModified, an error that wraps common.ErrKeyNotFound when it is gone, and
// one that wraps common.ErrObjectChanged when it is another. While the marker of
// an unfinished write is there the revision is unknown, which is a sidecarError.
// The caller holds the key's lock and the exclusive store lock.
func (l *Local) checkRevision(key string, lastModified time.Time) error {
	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	info, err := root.Stat(rootName(key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	if err := checkFinished(root, key); err != nil {
		return err
	}
	current, err := l.objectMetadata(filepath.FromSlash(key), func() (fs.FileInfo, error) {
		return root.Stat(rootName(key))
	})
	if err != nil {
		return err
	}
	if current == nil || !current.LastModified.Equal(lastModified) {
		return fmt.Errorf("%w: %s", common.ErrObjectChanged, key)
	}
	return nil
}

// checkFinished returns a sidecarError while the marker of an unfinished write of
// key is there: the sidecar can be that of other data then. The caller holds the
// key's lock and, where it can be had, the exclusive store lock.
func checkFinished(root *os.Root, key string) error {
	_, err := root.Lstat(unfinishedName(rootName(key)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return &sidecarError{err: errUnfinishedPublish}
}

// deleteLocked removes key, and then its metadata sidecar and the marker of an
// unfinished write. When the data file cannot be removed, the other two stay
// too. The caller holds the key's lock, and either the exclusive store lock or what lockToPublish takes.
func (l *Local) deleteLocked(key string) error {
	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	name := rootName(key)
	path := filepath.Join(l.path, name)

	// Get file size before deletion for logging. A key that resolves
	// outside the root is refused here rather than unlinked.
	var sizeStr string
	info, err := root.Stat(name)
	switch {
	case err == nil:
		sizeStr = formatBytes(info.Size())
	case !errors.Is(err, fs.ErrNotExist):
		log.Printf("[LOCAL] ✗ DELETE '%s' failed: %v", key, err)
		return err
	}

	// A lifecycle pass and a rollback come here too, so the directory is checked
	// here and not with the key alone.
	dir, err := l.openObjectDir(root, key)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	if err != nil {
		log.Printf("[LOCAL] ✗ DELETE '%s' failed: %v", key, err)
		return err
	}
	base := filepath.Base(name)

	// The data file goes first. When that fails the object stays as it was, with
	// its metadata: without the sidecar a later archive would replace a verified
	// copy with one that lost the metadata.
	unlink := (*os.Root).Remove
	if l.unlinkData != nil {
		unlink = l.unlinkData
	}
	err = unlink(dir, base)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		if serr := dir.Remove(base + metadataSuffix); serr != nil && !errors.Is(serr, fs.ErrNotExist) {
			log.Printf("[LOCAL] ✗ DELETE '%s': its metadata file was not removed: %v", key, serr)
		}
		// Without a data file there is no unfinished object either.
		_ = dir.Remove(unfinishedName(base))
	}
	_ = dir.Close() // before the directory is pruned
	if err != nil {
		// Don't log "not found" errors - these are expected during cleanup
		// and should be handled by the caller
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
		}
		// Log actual unexpected errors
		log.Printf("[LOCAL] ✗ DELETE '%s' failed: %v", key, err)
		return err
	}

	l.pruneEmptyDirs(filepath.Dir(name))

	if sizeStr != "" {
		log.Printf("[LOCAL] ✓ DELETE '%s' ✗ %s (freed %s)", key, path, sizeStr)
	} else {
		log.Printf("[LOCAL] ✓ DELETE '%s' ✗ %s", key, path)
	}

	// Record change in changelog if enabled
	if l.changeLog != nil {
		_ = l.changeLog.RecordChange(ChangeEvent{
			Key:       key,
			Operation: "delete",
			Timestamp: time.Now(),
		})
	}

	return nil
}

// pruneEmptyDirs removes dir and then its parents for as long as they are
// empty, stopping below the store's own directory. A directory that still holds
// an object, a sidecar or an upload is kept, since os.Remove refuses it.
//
// It holds the write side of pruneMu, so it waits for the writers that are
// between creating a directory and creating a file in it.
func (l *Local) pruneEmptyDirs(dir string) {
	root, err := l.fsRoot()
	if err != nil {
		return
	}
	l.pruneMu.Lock()
	defer l.pruneMu.Unlock()
	for dir = rootName(dir); dir != "." && dir != string(filepath.Separator); dir = filepath.Dir(dir) {
		if err := root.Remove(dir); err != nil {
			return
		}
	}
}

// Exists checks if an object exists in the backend.
func (l *Local) Exists(ctx context.Context, key string) (bool, error) {
	if err := l.validateKey(key); err != nil {
		return false, err
	}

	select {
	case <-ctx.Done():
		return false, ctx.Err()
	default:
	}

	root, err := l.fsRoot()
	if err != nil {
		return false, err
	}
	_, err = root.Stat(rootName(key))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

// List returns a list of keys that start with the given prefix.
func (l *Local) List(prefix string) ([]string, error) {
	return l.ListWithContext(context.Background(), prefix)
}

// ListWithContext returns a list of keys with context support.
func (l *Local) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	// Validate prefix if not empty (empty prefix is valid for listing all)
	if prefix != "" {
		if err := l.validateKey(prefix); err != nil {
			return nil, err
		}
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	var keys []string

	// Prefixes are matched byte-wise against keys below, not resolved as
	// filesystem paths, so a prefix ending mid key-component (e.g. "k0" for
	// keys "k01", "k02") must not be short-circuited here. Only guard against
	// a missing base directory, which yields an empty list rather than an
	// error.
	root, err := l.fsRoot()
	if errors.Is(err, fs.ErrNotExist) {
		return keys, nil
	}
	if err != nil {
		return nil, err
	}

	err = l.walkObjects(ctx, root, func(normalizedRel string, _ fs.DirEntry) error {
		normalizedPrefix := filepath.ToSlash(prefix)

		// Check if this path matches the prefix
		if strings.HasPrefix(normalizedRel, normalizedPrefix) {
			keys = append(keys, normalizedRel)
		}

		return nil
	})

	return keys, err
}

// ListWithOptions returns a paginated list of objects with full metadata.
//
// Every page reads the names in the directory it resumes in again and sorts
// them. Paging through N objects that are all in one directory therefore reads
// N names for each page, which grows with the square of N; larger pages, or
// keys spread over directories, keep it low. Without a delimiter the metadata of
// an object is read once, for the page that shows it; with one, every page reads
// the whole listing.
func (l *Local) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	if opts == nil {
		opts = &common.ListOptions{}
	}

	// Validate prefix if not empty (empty prefix is valid for listing all)
	if opts.Prefix != "" {
		if err := l.validateKey(opts.Prefix); err != nil {
			return nil, err
		}
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	result := &common.ListResult{
		Objects:        []*common.ObjectInfo{},
		CommonPrefixes: []string{},
	}

	// Handle delimiter-based hierarchical listing
	prefixMap := make(map[string]bool)
	var allObjects []*common.ObjectInfo

	root, err := l.fsRoot()
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}

	maxResults := opts.MaxResults
	if maxResults <= 0 {
		maxResults = 1000 // Default max results
	}

	// Without a delimiter the walk resumes after the continuation key and
	// stops as soon as the page is full, so a page does not read the
	// directories or the metadata before it. With a delimiter,
	// CommonPrefixes covers the whole listing, so the walk still sees every
	// key and the page is sliced from it below.
	paged := opts.Delimiter == ""
	after := ""
	if paged {
		after = filepath.ToSlash(opts.ContinueFrom)
	}
	more := false
	rules := lifecycle.ListingFor(ctx)

	err = l.walkObjectsAfter(ctx, root, after, func(normalizedRel string, d fs.DirEntry) error {
		if d.Type()&fs.ModeSymlink != 0 {
			if err := lifecycle.CheckLink(rules, normalizedRel); err != nil {
				return err
			}
		}
		normalizedPrefix := filepath.ToSlash(opts.Prefix)

		// Check if this path matches the prefix
		if !strings.HasPrefix(normalizedRel, normalizedPrefix) {
			return nil
		}

		// Handle delimiter
		if opts.Delimiter != "" {
			// Get the remainder after the prefix
			remainder := strings.TrimPrefix(normalizedRel, normalizedPrefix)

			// Check if there's a delimiter in the remainder
			if idx := strings.Index(remainder, opts.Delimiter); idx >= 0 {
				// This is a common prefix (directory)
				commonPrefix := normalizedPrefix + remainder[:idx+len(opts.Delimiter)]
				if !prefixMap[commonPrefix] {
					prefixMap[commonPrefix] = true
					result.CommonPrefixes = append(result.CommonPrefixes, commonPrefix)
				}
				return nil
			}
		}

		if paged && len(allObjects) == maxResults {
			more = true
			return fs.SkipAll
		}

		metadata, err := l.listedMetadata(normalizedRel, d.Info, root, rules)
		if err != nil {
			return err
		}
		if metadata == nil {
			return nil
		}

		objInfo := &common.ObjectInfo{
			Key:      normalizedRel,
			Metadata: metadata,
		}
		allObjects = append(allObjects, objInfo)

		return nil
	})

	if err != nil {
		return nil, err
	}

	if paged {
		result.Objects = allObjects
		if more {
			result.Truncated = true
			result.NextToken = allObjects[len(allObjects)-1].Key
		}
	} else {
		startIdx := 0
		if opts.ContinueFrom != "" {
			// Find the starting index based on continuation token
			for i, obj := range allObjects {
				if obj.Key == opts.ContinueFrom {
					startIdx = i + 1
					break
				}
			}
		}

		endIdx := startIdx + maxResults
		if endIdx > len(allObjects) {
			endIdx = len(allObjects)
		}

		result.Objects = allObjects[startIdx:endIdx]

		// Set pagination info
		if endIdx < len(allObjects) {
			result.Truncated = true
			result.NextToken = allObjects[endIdx-1].Key
		}
	}

	// Log list operation
	prefixStr := "all objects"
	if opts.Prefix != "" {
		prefixStr = fmt.Sprintf("prefix '%s'", opts.Prefix)
	}
	log.Printf("[LOCAL] ✓ LIST %s: found %d objects, %d common prefixes",
		prefixStr, len(result.Objects), len(result.CommonPrefixes))

	return result, nil
}

// Archive copies an object with its metadata to another backend for archival.
// The source stays, and the copy is not read back. A destination that takes no
// metadata gets the bytes alone, but no object with an encryption key ID: that
// ID is needed to decrypt the copy. An object encrypted at rest with a key this
// store does not have is refused, and so is one whose last write stopped before
// it was complete.
//
// The archive lock is held until the destination has returned, so the copy
// cannot end after a later archive of the key. When another archive keeps it
// past storeLockWait the error wraps common.ErrUnavailable and nothing is
// copied. A platform without the lock, and a process that may only read the
// store, copy without it. A destination that is this store, or another Local on
// its directory or on one below it, is refused with an error that wraps
// common.ErrNotSupported.
//
// A destination that forwards to such a store without telling gets the same
// error: the store that is given the copy finds in its context or its body where
// it is from, and writes nothing. When the object was replaced during the copy,
// and no other store is known to have the copy, the error says that the two
// cannot be told apart.
func (l *Local) Archive(key string, destination common.Archiver) error {
	if err := l.validateKey(key); err != nil {
		return err
	}
	if destination == nil {
		return common.ErrArchiveDestinationNil
	}
	if err := l.checkArchiveToSelf(destination); err != nil {
		return err
	}
	ctx := context.Background()
	release, err := lockArchiveFile(l, ctx)
	switch {
	case err == nil:
		defer release()
	case !lockCannotBeHad(err):
		return err
	}
	file, metadata, err := l.openToArchive(ctx, key)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	writer, writes := destination.(metadataWriter)
	if metadata.Custom[encryptionKeyID] != "" && !writes {
		return fmt.Errorf("%w: %s: destination %T has no call that stores metadata",
			errArchiveMetadata, key, destination)
	}
	apart, err := l.directApart(ctx, key, destination)
	if err != nil {
		return err
	}
	reader, err := l.revisionReader(ctx, key, keptOpen{file}, metadata)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	// A Local behind the destination compares the directories before it writes
	// over the object.
	origin, copying := l.newArchiveOrigin(ctx, key)
	body, err := newCopyBody(copying, reader, sha256.New())
	if err != nil {
		return err
	}
	if writes {
		err = writer.PutWithMetadata(copying, key, body, archivedMetadata(metadata))
	} else {
		err = destination.Put(key, body)
	}
	stored, refused := origin.result()
	if refused != nil {
		return refused
	}
	if !apart && !stored {
		// Also after an error: the copy may be there all the same.
		if self := l.checkNotReplaced(ctx, key, file, metadata, destination); self != nil {
			return errors.Join(err, self)
		}
	}
	return err
}

// directApart is called before a direct archive writes key to destination. It
// reports true when destination is known to be another store. The error is
// errArchiveToSelf when destination tells the time of change of this store's own
// object for key, so that nothing is written over the source. False without an
// error means that only the copy can tell: the store that gets it refuses it or
// reports it, or else checkNotReplaced looks after the copy.
func (l *Local) directApart(ctx context.Context, key string, destination common.Archiver) (bool, error) {
	if localStoreOf(destination) != nil {
		return true, nil // checkArchiveToSelf compared the directories
	}
	if l.tellsOwnTime(ctx, key, destination) {
		return false, errArchiveToSelf
	}
	readBack, ok := destination.(archiveReadBack)
	if !ok {
		return false, nil
	}
	// An error says that the destination has the key too, as after an earlier
	// archive.
	apart, err := l.knownApart(ctx, key, key, readBack)
	return apart && err == nil, nil
}

// tellsOwnTime reports whether destination tells for key the time of change of
// the object this store has.
func (l *Local) tellsOwnTime(ctx context.Context, key string, destination common.Archiver) bool {
	times, ok := destination.(metadataReader)
	if !ok {
		return false
	}
	told, err := times.GetMetadata(ctx, key)
	if err != nil || told == nil || told.LastModified.IsZero() {
		return false
	}
	own, err := l.GetMetadata(ctx, key)
	return err == nil && own.LastModified.Equal(told.LastModified)
}

// checkNotReplaced is called after a direct archive wrote key to a destination
// that may forward to this store without telling. A copy that went to this store
// took the place of the open file, the revision of key that was sent. The error
// is errArchiveToSelf when the object that is there now is that copy: the
// destination tells the same time of change for it, or it has the content that
// was sent. Another object may be of a user, or a copy that the destination
// changed, and the error wraps errArchiveNotApart. Nothing is removed, since the
// object is the only one for key.
func (l *Local) checkNotReplaced(ctx context.Context, key string, file *os.File, metadata *common.Metadata, destination common.Archiver) error {
	notApart := func(err error) error { return fmt.Errorf("%w: %s: %v", errArchiveNotApart, key, err) }
	sent, err := file.Stat()
	if err != nil {
		return notApart(err)
	}
	root, err := l.fsRoot()
	if err != nil {
		return notApart(err)
	}
	now, err := root.Stat(rootName(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return notApart(err)
	}
	if os.SameFile(sent, now) {
		return nil
	}
	if l.tellsOwnTime(ctx, key, destination) {
		return errArchiveToSelf
	}
	same, err := l.sameContent(ctx, key, file, metadata, key, l)
	if err != nil {
		return notApart(err)
	}
	if same {
		return errArchiveToSelf
	}
	return fmt.Errorf("%w: the object %s was replaced during the copy", errArchiveNotApart, key)
}

// lockCannotBeHad reports whether err, from taking a lock of the store, says
// that this process can never have it: the platform has no such lock, or the
// store is read-only for the process. A copy that leaves the store as it is
// goes on without the lock then.
func lockCannotBeHad(err error) bool {
	return errors.Is(err, common.ErrNotSupported) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
}

// openToArchive opens the data file of key and returns its metadata, with the
// at-rest entries that tell how to read the file. Both are taken under the key's
// lock and the exclusive store lock, so no write lands in between and lends its
// key ID to other data. While the marker of an unfinished write is there the two
// may not belong together, and the error is a sidecarError. A store that cannot have the store lock, because of its
// platform or because it is read-only, is read under the key's lock alone, which
// keeps out the writers in this Local.
func (l *Local) openToArchive(ctx context.Context, key string) (*os.File, *common.Metadata, error) {
	unlock, err := l.keyMu.lockCtx(ctx, key)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	release, err := lockStoreFile(l, ctx, true)
	switch {
	case err == nil:
		defer release()
	case !lockCannotBeHad(err):
		return nil, nil, &storeLockError{key: key, err: err}
	}

	root, err := l.fsRoot()
	if err != nil {
		return nil, nil, err
	}
	file, err := root.Open(rootName(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := checkFinished(root, key); err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	if l.betweenArchiveReads != nil {
		l.betweenArchiveReads(key)
	}
	metadata, err := l.loadMetadata(key)
	if errors.Is(err, common.ErrMetadataNotFound) {
		// An object without a sidecar has no metadata to lose.
		return file, &common.Metadata{}, nil
	}
	if err != nil {
		_ = file.Close()
		return nil, nil, &sidecarError{err: err}
	}
	return file, metadata, nil
}

// AddPolicy adds a new lifecycle policy. A keep-newest policy whose prefix goes
// through a symbolic link is refused with an error that wraps
// common.ErrNotSupported.
func (l *Local) AddPolicy(policy common.LifecyclePolicy) error {
	if rules := lifecycle.KeepNewestRules([]common.LifecyclePolicy{policy}); len(rules) > 0 {
		root, err := l.fsRoot()
		if err != nil {
			return err
		}
		if err := checkPrefixLinks(root, rules); err != nil {
			return err
		}
	}
	return l.lifecycleManager.AddPolicy(policy)
}

// RemovePolicy removes a lifecycle policy.
func (l *Local) RemovePolicy(id string) error {
	return l.lifecycleManager.RemovePolicy(id)
}

// GetPolicies returns all the lifecycle policies.
func (l *Local) GetPolicies() ([]common.LifecyclePolicy, error) {
	return l.lifecycleManager.GetPolicies()
}

// CurrentPolicy returns the store's own copy of policy, and false when it was
// removed or changed. objstore.ApplyPolicies calls it before each action.
func (l *Local) CurrentPolicy(policy *common.LifecyclePolicy) (common.LifecyclePolicy, bool, error) {
	return common.CurrentPolicy(l.lifecycleManager, policy)
}

// stageMetadata writes metadata to a temporary file beside key's sidecar and
// returns its name, for publishStaged to rename into place.
func (l *Local) stageMetadata(key string, metadata *common.Metadata) (tmpName string, err error) {
	if err := l.validateKey(key); err != nil {
		return "", err
	}

	// Validate custom metadata if present
	if metadata.Custom != nil {
		if err := common.ValidateMetadata(metadata.Custom); err != nil {
			return "", err
		}
	}

	root, err := l.fsRoot()
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		return "", err
	}
	return stageFile(root, &l.pruneMu, rootName(key)+metadataSuffix, 0600, true, func(w io.Writer) error {
		_, werr := w.Write(data)
		return werr
	})
}

// publishStaged renames the staged data file of key and its staged sidecar
// into place, and makes the renames durable. The temporary files are gone when
// it returns.
//
// The key's lock, the shared store lock and the key's publication lock are held
// for publishBoth only, so lifecycle expiry and every other writer of key, in
// this process or another, see the object either as it was or as it is now. The
// files were flushed when they were staged. Under the locks publishBoth flushes
// only their directory. After the release it is flushed again, which makes the
// removal of the marker durable, with the directories above it.
func (l *Local) publishStaged(ctx context.Context, root *os.Root, key, dataTmp, metaTmp string) error {
	if l.afterStage != nil {
		l.afterStage(key)
	}
	unlock, err := l.keyMu.lockCtx(ctx, key)
	if err != nil {
		removeStaged(root, dataTmp, metaTmp)
		return err
	}
	err = l.publishLocked(ctx, root, key, dataTmp, metaTmp, nil)
	unlock()
	if err != nil {
		return err
	}
	return syncPublished(root, rootName(key), rootName(key)+metadataSuffix)
}

// publishLocked is the part of publishStaged under the locks. The caller holds
// the key's lock. An empty dataTmp publishes the sidecar alone, and only while
// the data file is the one described tells of: another process may have removed
// the object since, or replaced it, which is errDataReplaced.
func (l *Local) publishLocked(ctx context.Context, root *os.Root, key, dataTmp, metaTmp string, described fs.FileInfo) (err error) {
	defer func() {
		if err != nil {
			removeStaged(root, dataTmp, metaTmp)
		}
	}()
	release, err := l.lockToPublish(ctx, key)
	if err != nil {
		return err
	}
	defer release()

	dir, err := l.openObjectDir(root, key)
	if dataTmp == "" && errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	name := rootName(key)
	if dataTmp != "" {
		return l.publishBoth(dir, key, filepath.Base(dataTmp), filepath.Base(metaTmp))
	}
	info, err := root.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	if err != nil {
		return err
	}
	if !os.SameFile(info, described) || !info.ModTime().Equal(described.ModTime()) || info.Size() != described.Size() {
		return errDataReplaced
	}
	return dir.Rename(filepath.Base(metaTmp), filepath.Base(name)+metadataSuffix)
}

// removeStaged removes the temporary files of a write that failed. One that
// was renamed already is not there any more.
// unfinishedPrefix starts the base name of the marker of an unfinished
// publication; the base name of the object's data file follows. TempFilePrefix
// reserves the name, so it is in no listing and no key reaches it. It is no
// longer than metadataSuffix, so every object that can have a sidecar can have
// a marker, and the file system folds the case of both alike.
const unfinishedPrefix = common.TempFilePrefix + "partial-"

// unfinishedName returns the name of the marker for the data file name.
func unfinishedName(name string) string {
	return filepath.Join(filepath.Dir(name), unfinishedPrefix+filepath.Base(name))
}

// errUnfinishedPublish is why the age of an object is unknown while its marker
// is there: a write stopped between its data and its sidecar, so the sidecar
// can be that of another write.
var errUnfinishedPublish = errors.New("a write of the object stopped before it was complete")

// publishBoth renames the staged data file of key and then its staged sidecar
// into place. The marker unfinishedName is there from before the first rename
// until after the second. When the process stops in between, or the second
// rename fails, it stays, and checkFinished refuses the object, for a delete by age
// and for every archive, until a later write of the key is complete. Reads and listings take no notice of it.
//
// The caller holds what publishLocked takes, so whoever has the exclusive store
// lock sees the marker of a write that stopped, and never one under way.
//
// The same holds after a power failure, on a file system that writes the changes
// to a directory in any order: the marker is durable before the first rename,
// and both renames are before the marker goes. On Windows, where a directory
// cannot be flushed, syncRenamed flushes the files instead, and NTFS keeps the
// order of the changes.
//
// dir is what openObjectDir returned for key, and holds both staged files.
func (l *Local) publishBoth(dir *os.Root, key, dataTmp, metaTmp string) error {
	name := filepath.Base(rootName(key))
	marker := unfinishedName(name)
	file, err := dir.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	// An earlier write may have left the marker. It says the same for this one.
	left := errors.Is(err, fs.ErrExist)
	if err != nil && !left {
		return fmt.Errorf("marking the write as unfinished: %w", err)
	}
	unmark := func() {
		if !left {
			// The object is as it was before this write.
			_ = dir.Remove(marker)
		}
	}
	flush := syncRenamed
	if l.flushRenamed != nil {
		flush = l.flushRenamed
	}
	err = nil
	if !left {
		err = errors.Join(file.Sync(), file.Close())
	}
	if err == nil {
		// Also for a marker that was left: the process that made it may have
		// stopped before this.
		err = flush(dir, marker)
	}
	if err != nil {
		unmark()
		return fmt.Errorf("marking the write as unfinished: %w", err)
	}
	if err := dir.Rename(dataTmp, name); err != nil {
		unmark()
		return err
	}
	if l.afterDataRename != nil {
		l.afterDataRename(key)
	}
	if err := dir.Rename(metaTmp, name+metadataSuffix); err != nil {
		return err
	}
	if err := flush(dir, name, name+metadataSuffix); err != nil {
		return err
	}
	if err := dir.Remove(marker); err != nil && !errors.Is(err, fs.ErrNotExist) {
		// The object is complete. With the marker it only stays longer.
		l.logLifecycle(slog.LevelWarn, "the object is stored, and no lifecycle policy and no archive acts on it until its next write", err,
			adapters.Field{Key: fieldKey, Value: key})
	}
	return nil
}

func removeStaged(root *os.Root, names ...string) {
	for _, name := range names {
		if name != "" {
			_ = root.Remove(name)
		}
	}
}

// loadMetadata loads metadata from a sidecar file.
func (l *Local) loadMetadata(key string) (*common.Metadata, error) {
	metadata, _, err := l.loadSidecar(key)
	return metadata, err
}

// loadSidecar loads key's metadata and the modification time of the sidecar
// file it came from. Both are read from one open file, so a sidecar replaced
// meanwhile never lends its time to the older contents.
func (l *Local) loadSidecar(key string) (*common.Metadata, time.Time, error) {
	if err := validateName(key); err != nil {
		return nil, time.Time{}, err
	}

	root, err := l.fsRoot()
	if err != nil {
		return nil, time.Time{}, err
	}
	f, err := root.Open(rootName(key) + metadataSuffix)
	if err != nil {
		if os.IsNotExist(err) {
			// If metadata file doesn't exist, return error
			return nil, time.Time{}, fmt.Errorf("%w: %s", common.ErrMetadataNotFound, key)
		}
		return nil, time.Time{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, time.Time{}, err
	}

	var metadata common.Metadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, time.Time{}, err
	}

	return &metadata, info.ModTime(), nil
}

// tmpFilePrefix is the name prefix of the in-flight files writeFileAtomic
// creates before renaming them into place. They are never objects, and
// ValidateKey refuses keys that would name one.
const tmpFilePrefix = common.TempFilePrefix

// walkObjects walks root and calls fn with the slash-separated name of every
// object file, skipping directories, metadata sidecars and in-flight
// temporary files. The walk reads the tree through the root and never
// follows a symlink. Entries that vanish while the walk is in progress (a
// concurrent Put renaming its temp file, a concurrent Delete) are treated as
// absent rather than failing the whole walk; any other error aborts it.
// objectMetadata returns the metadata of the object the walk found at name:
// its sidecar, or, when it has none, one built from the data file. A sidecar
// that cannot be read, does not parse or has no LastModified is a
// sidecarError: the object's age is unknown, and the data file's time must not
// stand in for it. A nil result with no error means the object was removed
// since its directory was read. Listing and the scheduled lifecycle pass both age an object by the
// LastModified this returns, so they agree on which objects are expired.
//
// A PUT writes the data file first and its sidecar after it, so a data file
// newer than the sidecar file holds data the sidecar does not describe: the
// save failed, or another process has not reached it yet. LastModified is
// then the data file's modification time; the other fields stay the
// sidecar's. stat reports the data file and is called after the sidecar is
// read, so data published in between is seen as newer.
func (l *Local) objectMetadata(name string, stat func() (fs.FileInfo, error)) (*common.Metadata, error) {
	l.metadataReads.Add(1)
	metadata, saved, err := l.loadSidecar(name)
	info, ierr := stat()
	if ierr != nil {
		if errors.Is(ierr, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, ierr
	}
	if errors.Is(err, common.ErrMetadataNotFound) {
		return fileMetadata(info), nil
	}
	if err == nil && metadata.LastModified.IsZero() {
		err = errNoLastModified
	}
	if err != nil {
		return nil, &sidecarError{err: err}
	}
	if info.ModTime().After(saved) {
		metadata.LastModified = info.ModTime()
	}
	return metadata, nil
}

// errNoLastModified marks a sidecar that parses but holds no LastModified.
var errNoLastModified = errors.New("no last modified time")

// sidecarError reports a sidecar that does not give the object's age: it cannot
// be read, or a write stopped before it had put its own in place.
type sidecarError struct{ err error }

func (e *sidecarError) Error() string { return "unusable metadata sidecar: " + e.err.Error() }
func (e *sidecarError) Unwrap() error { return e.err }

// fileMetadata describes an object by its data file alone.
func fileMetadata(info fs.FileInfo) *common.Metadata {
	return &common.Metadata{
		Size:         info.Size(),
		LastModified: info.ModTime(),
		ETag:         fmt.Sprintf("%d-%d", info.ModTime().Unix(), info.Size()),
	}
}

// listedMetadata is objectMetadata for a listing. One unreadable sidecar does
// not fail the listing: the object is shown as its data file describes it, and
// a warning names it. That time is not the object's age, so whoever deletes
// from a listing goes through DeleteIfUnmodified, which refuses such an object.
//
// rules are those of the keep-newest pass the listing is for. An object under one
// of their prefixes then has a zero LastModified when its sidecar is unreadable or its
// last write stopped part way: a wrong age would expire the wrong set.
func (l *Local) listedMetadata(key string, stat func() (fs.FileInfo, error), root *os.Root, rules []keepnewest.Rule) (*common.Metadata, error) {
	metadata, err := l.objectMetadata(key, stat)
	ruled := slices.ContainsFunc(rules, func(rule keepnewest.Rule) bool { return strings.HasPrefix(key, rule.Prefix) })
	if err == nil && metadata != nil && ruled {
		err = checkFinished(root, key)
	}
	var unreadable *sidecarError
	if !errors.As(err, &unreadable) {
		return metadata, err
	}
	l.logLifecycle(slog.LevelWarn, "list: the metadata of an object is unreadable", err, adapters.Field{Key: fieldKey, Value: key})
	info, err := stat()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	metadata = fileMetadata(info)
	if ruled {
		metadata.LastModified = time.Time{}
	}
	return metadata, nil
}

func (l *Local) walkObjects(ctx context.Context, root *os.Root, fn func(name string, d fs.DirEntry) error) error {
	return l.walkObjectsAfter(ctx, root, "", fn)
}

// walkObjectsAfter is walkObjects starting after the key after (all keys
// when after is empty). The walk visits keys in walk order (see
// compareWalkOrder); a directory whose whole subtree comes before after is
// skipped without being read, and so is every object up to and including
// after. The directory that holds after is read and sorted whole each time, so
// resuming in a flat directory costs the names of all keys in it. A key that
// was deleted since it was handed out still resumes at the first key after it.
func (l *Local) walkObjectsAfter(ctx context.Context, root *os.Root, after string, fn func(name string, d fs.DirEntry) error) error {
	return l.walkEntries(ctx, root, after, func(_ string, err error) error { return err }, fn)
}

// walkEntries is walkObjectsAfter with the answer to a directory that cannot be
// read left to unread: an error it returns ends the walk. It is the one place
// that says which files are objects, for a listing and for a pass.
func (l *Local) walkEntries(ctx context.Context, root *os.Root, after string, unread func(dir string, err error) error, fn func(name string, d fs.DirEntry) error) error {
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		l.walkVisits.Add(1)
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return unread(name, err)
		}

		// Staged multipart state is never an object.
		if d.IsDir() && name == stagingDir {
			return fs.SkipDir
		}

		if after != "" && name != "." {
			if d.IsDir() {
				if !strings.HasPrefix(after, name+"/") && compareWalkOrder(name, after) < 0 {
					return fs.SkipDir
				}
			} else if compareWalkOrder(name, after) <= 0 {
				return nil
			}
		}

		if d.IsDir() || strings.HasSuffix(name, metadataSuffix) || strings.HasPrefix(d.Name(), tmpFilePrefix) {
			return nil
		}

		// A name Get, Put and Delete refuse (a policy file) is never listed
		// either.
		if validateName(filepath.ToSlash(name)) != nil {
			return nil
		}

		return fn(name, d)
	})
}

// compareWalkOrder compares two slash-separated keys in the order
// fs.WalkDir visits them: segment by segment, each segment by bytes, a
// directory before its contents. It differs from plain string order
// ("a-b" sorts before "a/b" as strings but after it in the walk).
func compareWalkOrder(a, b string) int {
	sa, sb := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(sa) && i < len(sb); i++ {
		if c := strings.Compare(sa[i], sb[i]); c != 0 {
			return c
		}
	}
	return len(sa) - len(sb)
}

// writeFileAtomic writes the file name below root durably and atomically. It
// streams the payload into a temporary file created in filepath.Dir(name) —
// the same directory as name, so the final rename stays on a single
// filesystem and the temp location can never diverge from the rename target
// — fsyncs it, then renames it over name. A crash or concurrent reader
// therefore never observes a truncated or partial file: the target either
// contains the previous contents or the fully written new ones. On any error
// the temporary file is removed and name is left untouched.
//
// write is invoked with the open temporary file. The final file is given the
// supplied mode.
func writeFileAtomic(root *os.Root, name string, mode os.FileMode, write func(io.Writer) error) error {
	tmpName, err := stageFile(root, nil, name, mode, false, write)
	if err != nil {
		return err
	}
	if err := root.Rename(tmpName, name); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	return syncPublished(root, name)
}

// holdDirs takes the read side of mu, which keeps pruneEmptyDirs from removing
// directories until the returned function is called. A nil mu holds nothing.
// Callers hold it only across a mkdir, its flush and the create that follows, never
// across a read of a caller-supplied io.Reader: a Delete queued behind the
// read lock would otherwise block every later writer, and a reader that
// itself waits on that Delete would deadlock.
func holdDirs(mu *sync.RWMutex) (release func()) {
	if mu == nil {
		return func() {}
	}
	mu.RLock()
	return mu.RUnlock
}

// tempNameAttempts bounds the retries of a temp name that already exists.
const tempNameAttempts = 100

// tempName returns a fresh, unpredictable name for an in-flight file or
// directory in dir.
func tempName(dir string) string {
	return filepath.Join(dir, tmpFilePrefix+rand.Text())
}

// createTemp is os.CreateTemp below root: os.Root has none, so the file is
// made with O_EXCL under a random name, and a name that is taken is retried.
func createTemp(root *os.Root, dir string) (*os.File, string, error) {
	for attempt := 1; ; attempt++ {
		name := tempName(dir)
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			return f, name, nil
		}
		if !errors.Is(err, fs.ErrExist) || attempt == tempNameAttempts {
			return nil, "", err
		}
	}
}

// mkdirTemp is os.MkdirTemp below root.
func mkdirTemp(root *os.Root, dir string) (string, error) {
	for attempt := 1; ; attempt++ {
		name := tempName(dir)
		err := root.Mkdir(name, 0700)
		if err == nil {
			return name, nil
		}
		if !errors.Is(err, fs.ErrExist) || attempt == tempNameAttempts {
			return "", err
		}
	}
}

// createObjectTemp creates the temp file for a write to dir and returns it
// with its name. With makeDirs it also creates dir. mu is held from the mkdir
// until the temp file exists, and a file in dir keeps a remove from pruning
// it, so within one store no prune can land in that window.
//
// Pruning by another process sharing the root takes no part in mu, so the
// ENOENT retry stays as a second line of defense. It is bounded by
// pruneRetryAttempts and so only makes losing the race unlikely: a writer
// that loses every round still fails. The store-level lock, not the retry, is
// what makes writers within one process safe.
func createObjectTemp(root *os.Root, mu *sync.RWMutex, dir string, makeDirs bool) (*os.File, string, error) {
	for attempt := 1; ; attempt++ {
		release := holdDirs(mu)
		if makeDirs {
			if err := mkdirAllPruneSafe(root, dir); err != nil {
				release()
				return nil, "", err
			}
		}
		tmp, name, err := createTemp(root, dir)
		release()
		if err == nil || !makeDirs || !errors.Is(err, fs.ErrNotExist) || attempt == pruneRetryAttempts {
			return tmp, name, err
		}
	}
}

// pruneRetryAttempts bounds how often a writer repeats a mkdir-then-create
// sequence that a prune by another process interrupted.
const pruneRetryAttempts = 100

// mkdirAllPruneSafe is makeDirs that survives a prune removing the
// directory, or one of its parents, while the path is being created. Within
// a store the caller excludes pruneEmptyDirs with holdDirs; this retry covers
// a prune by another process sharing the same root, which no in-process lock
// can order. Each retry follows a prune that has already completed, and the
// number of prunes is bounded by the deletes in flight, but the bound is not
// a guarantee. A caller still has to retry its own create step after this
// returns, since a prune can land between the two.
func mkdirAllPruneSafe(root *os.Root, dir string) error {
	if dir == "." || dir == "" {
		return nil
	}
	for attempt := 1; ; attempt++ {
		err := makeDirs(root, dir)
		if err == nil || !errors.Is(err, fs.ErrNotExist) || attempt == pruneRetryAttempts {
			return err
		}
	}
}

// stageFile writes the temporary file that a rename will turn into name, in
// name's own directory, flushes it to stable storage and returns its name.
// Nothing is visible under name yet, and the caller renames or removes the
// file. On an error the temporary file is removed.
//
// With makeDirs the directory is created when it is missing. Deleting an
// object prunes the directories it leaves empty, so the directory is created,
// and the temporary file made in it, while holding off the prune of mu's store
// (see createObjectTemp).
func stageFile(root *os.Root, mu *sync.RWMutex, name string, mode os.FileMode, makeDirs bool, write func(io.Writer) error) (string, error) {
	// A target that is a symlink leading out of the root is refused. The
	// rename would only replace the link, but the caller asked to write
	// through it, which the root forbids.
	if _, err := root.Stat(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}

	tmp, tmpName, err := createObjectTemp(root, mu, filepath.Dir(name), makeDirs)
	if err != nil {
		return "", err
	}
	staged := false
	defer func() {
		if !staged {
			_ = tmp.Close()
			_ = root.Remove(tmpName)
		}
	}()

	if err := write(tmp); err != nil {
		return "", err
	}

	// Match the requested final permissions before publishing the file.
	if err := tmp.Chmod(mode); err != nil {
		return "", err
	}

	// Flush file contents to stable storage before the rename so the data is
	// durable, not just the directory entry.
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	staged = true
	return tmpName, nil
}

// formatBytes formats a byte count as a human-readable string
func formatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

// GetReplicationManager returns the replication manager for this backend.
// This method implements the common.ReplicationCapable interface.
func (l *Local) GetReplicationManager() (common.ReplicationManager, error) {
	if l.replicationManager == nil {
		return nil, common.ErrReplicationNotSupported
	}
	return l.replicationManager, nil
}

// SetLogger sets the logger for replication operations.
func (l *Local) SetLogger(logger adapters.Logger) {
	l.logger = logger
}

// SetAuditLogger sets the audit logger for replication operations.
func (l *Local) SetAuditLogger(auditLog auditlog.AuditLogger) {
	l.auditLog = auditLog
}

// SetReplicationManager allows manually setting a replication manager.
// This is useful for testing or when you want to share a replication manager
// across multiple backends.
func (l *Local) SetReplicationManager(rm common.ReplicationManager) {
	l.replicationManager = rm
}

// GetPath returns the base path of the local storage.
// This is useful for creating a replication filesystem that can be passed
// to the replication manager.
func (l *Local) GetPath() string {
	return l.path
}

// GetLogger returns the configured logger.
func (l *Local) GetLogger() adapters.Logger {
	return l.logger
}

// GetAuditLogger returns the configured audit logger.
func (l *Local) GetAuditLogger() auditlog.AuditLogger {
	return l.auditLog
}

// Close stops the scheduled lifecycle passes that Configure started, waits until
// the one under way has ended, and then releases the store's directory. It is
// safe to call more than once and from several goroutines, and each call returns
// only when the pass has stopped. The pass waits for its current call of an
// archive destination, a logger or a change log, so none of those may call Close.
func (l *Local) Close() {
	l.stopLifecycle()
	// A later call reopens the root on the configured path.
	l.setRoot(nil)
}
