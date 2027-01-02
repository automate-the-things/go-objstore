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
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const metadataSuffix = common.MetadataSuffix

// The custom metadata entries that name the at-rest cipher and key of an
// object. The backend writes them and reads the object with the key they name.
// They differ from the entries of the client-side encryption, which can wrap
// this backend.
const (
	atRestAlgorithmEntry = "at_rest_encryption_algorithm"
	atRestKeyIDEntry     = "at_rest_encryption_key_id"
)

// noAlgorithm is the algorithm of an encrypter that does not encrypt.
const noAlgorithm = "none"

// Local is a storage backend that stores files on the local disk.
//
// A write flushes the contents of the object and of its metadata to disk, and
// then the directory that holds the two files. Before that, it flushes the parent
// of each directory that it creates below the root. Windows cannot flush a directory.
// There the contents are flushed, and the file system decides when the names are
// on disk: a power loss right after a write can bring back the previous object,
// or none for a new key.
//
// A delete flushes the directory that held the object before it returns. On
// Windows a power loss right after a delete can bring back the object.
type Local struct {
	path                   string
	policyFile             string // a non-default lifecyclePolicyFile, refused as a key
	lifecycleManager       common.LifecycleManager
	replicationManager     common.ReplicationManager
	atRestEncrypterFactory common.EncrypterFactory
	changeLog              ChangeLog
	logger                 adapters.Logger
	auditLog               auditlog.AuditLogger
	lifecycleCancel        context.CancelFunc   // stops the background lifecycle goroutine
	multipartExpiry        time.Duration        // age after which an upload in progress is treated as aborted
	now                    func() time.Time     // time source for upload expiry; nil means time.Now
	names                  func(*os.Root) fs.FS // the files as the disk names them; nil means Root.FS
	singleProcess          bool                 // the singleProcess setting: changes take no lock file
	buckets                *Buckets             // set when the bucketRoot setting is present

	// pruneMu orders directory pruning against writers. A writer holds the
	// read side from the moment it creates a parent directory until its
	// temporary file exists in it; pruneEmptyDirs holds the write side while
	// it removes directories. Writers never block one another.
	pruneMu sync.RWMutex

	// root is the configured directory opened as an os.Root. Every open,
	// create, rename and remove goes through it, so a symlink planted below
	// the root cannot lead a call outside it. rootMu guards the field; the
	// root itself is safe for concurrent use.
	rootMu sync.Mutex
	root   *os.Root
}

// objectLocks hold an object body and its sidecar together. The sidecar names
// the key the body is encrypted with, so a body must never be read with, or
// left beside, the sidecar of another body. publishObject and removeBody hold
// the write side while they change the two files, UpdateMetadata while it reads
// the sidecar and writes it back. openObject holds the read side while it reads the
// key ID, and loadMetadata holds it.
//
// The locks belong to the process and not to a Local, because several handles
// can be open on one directory: Buckets.Bucket returns a new one for each call.
// The root of one handle can also be below the root of another, so a lock
// belongs to the directory that holds the object and not to the key. A read takes no
// lock file, so openObject makes sure that the sidecar belongs to the body it has opened.
// Keys that share a lock only wait for each other. No lock is held across a
// caller-supplied io.Reader, an encrypter or a change log, and no call holds two of them.
//
// A call that changes an object holds the object with lockChange as well. The order is
// always the same:
//
//  1. the turn of the object in this process, see takeTurn,
//  2. the lock file of the object, which orders the processes. A delete on a full disk
//     holds the directory of the object in its place,
//  3. the lock of the object from objectLocks.
//
// The first two stay held until the change is in the change log, so the log has the
// changes of an object in the order in which they were made. The third one does not,
// so a change log can read the store.
var (
	objectLocks    [1024]sync.RWMutex
	objectLockSeed = maphash.MakeSeed()
)

// directoryID identifies a directory within the process, whatever path leads to
// it, for as long as the directory exists. The types of the two values differ
// between platforms. The zero value stands for a directory whose identity is not
// known: objects with the same file name then share a lock.
type directoryID struct{ volume, file any }

// objectID identifies an object within the process. Names that a file system can take
// for one have the same base: those that differ in letter case, in the Unicode form of
// a letter, or in an invisible character. The disk is not asked, because the object may
// not be there yet.
type objectID struct {
	dir  directoryID
	base string // the folded file name
}

// objectLock returns the lock of the object.
func objectLock(id objectID) *sync.RWMutex {
	return &objectLocks[maphash.Comparable(objectLockSeed, id)%uint64(len(objectLocks))]
}

// foldedName returns one spelling for all names that a file system can take for
// name. It sets more aside than any one of them, so different files can share it.
func foldedName(name string) string {
	visible := strings.Map(func(letter rune) rune {
		if unicode.In(letter, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) {
			return -1
		}
		return letter
	}, name)
	// Folding can bring back a composed letter.
	return norm.NFKD.String(cases.Fold().String(norm.NFKD.String(visible)))
}

// objectDir is the open directory of an object. While it is open, no other
// directory gets its identity.
type objectDir struct {
	*os.Root
	store *os.Root // the root that name is below
	name  string
	id    objectID
	lock  *sync.RWMutex // of the object

	// recordedIn is the root of the store when its change log records the changes of
	// the object. lockObject sets it.
	recordedIn os.FileInfo
}

// openObjectDir opens the directory of an object. The error is fs.ErrNotExist
// when there is none, and then there is no object either.
func openObjectDir(root *os.Root, key string) (*objectDir, error) {
	name, base := filepath.Dir(rootName(key)), filepath.Base(rootName(key))
	dir, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	id, err := identifyDirectory(dir)
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	object := objectID{dir: id, base: foldedName(base)}
	return &objectDir{Root: dir, store: root, name: name, id: object, lock: objectLock(object)}, nil
}

// errDirectoryReplaced reports that the path of an object leads to another
// directory than the one whose lock the call holds.
var errDirectoryReplaced = errors.New("the directory of the object was replaced during the call")

// errObjectReplaced reports that another process replaced the body of an object
// while the call read its sidecar.
var errObjectReplaced = errors.New("the object was replaced during the call")

// checked returns the result of a call that used the path of the object, or
// errDirectoryReplaced when that path no longer leads to the directory. A delete
// removes an empty directory, and a put makes a new one, which has other locks.
func (d *objectDir) checked(result error) error {
	opened, err := d.Stat(".")
	if err != nil {
		return err
	}
	named, err := d.store.Stat(d.name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err != nil || !os.SameFile(opened, named) {
		return errDirectoryReplaced
	}
	return result
}

// retryReplaced calls use with the directory of the object, and again when use
// returns errDirectoryReplaced or errObjectReplaced. use takes the lock.
func retryReplaced(root *os.Root, key string, use func(dir *objectDir) error) error {
	for attempt := 1; ; attempt++ {
		dir, err := openObjectDir(root, key)
		if err != nil {
			return err
		}
		err = use(dir)
		_ = dir.Close()
		again := errors.Is(err, errDirectoryReplaced) || errors.Is(err, errObjectReplaced)
		if !again || attempt == pruneRetryAttempts {
			return err
		}
	}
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
//   - runLifecycle: "true" to run lifecycle processing in background (optional)
//   - lifecycleManagerType: "memory" (default) or "persistent" (optional)
//   - lifecyclePolicyFile: Path to policy file when using persistent manager (optional, default: ".lifecycle-policies.json")
//   - singleProcess: "true" when no other process changes the store, so that it needs no file locks (optional)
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
// opened here.
func (l *Local) configure(settings map[string]string, root *os.Root) error {
	if err := common.RejectCredentialSettings(settings); err != nil {
		return err
	}
	l.path = settings["path"]
	if l.path == "" {
		return common.ErrPathNotSet
	}

	expiry, err := multipart.ParseExpiry(settings)
	if err != nil {
		return err
	}
	l.multipartExpiry = expiry
	l.singleProcess = settings[settingSingleProcess] == "true"

	if root == nil {
		// Ensure directory exists
		if err := os.MkdirAll(l.path, 0750); err != nil {
			return err
		}
		root, err = os.OpenRoot(l.path)
		if err != nil {
			return err
		}
	}
	l.setRoot(root)

	l.buckets = nil
	if settings[settingBucketRoot] != "" {
		buckets, err := NewBuckets(settings)
		if err != nil {
			return err
		}
		buckets.SetAtRestEncrypterFactory(l.atRestEncrypterFactory)
		l.buckets = buckets
	}

	// Initialize logger and audit log with no-op defaults if not set
	if l.logger == nil {
		l.logger = adapters.NewNoOpLogger()
	}
	if l.auditLog == nil {
		l.auditLog = auditlog.NewNoOpAuditLogger()
	}

	// Configure lifecycle manager type
	managerType := settings["lifecycleManagerType"]
	if managerType == "" {
		managerType = "memory" // Default to in-memory for backwards compatibility
	}

	l.policyFile = ""
	switch managerType {
	case "memory":
		// Use in-memory lifecycle manager (default)
		l.lifecycleManager = NewLifecycleManager()
	case "persistent":
		// Use persistent lifecycle manager with storagefs
		policyFile := settings["lifecyclePolicyFile"]
		if policyFile == "" {
			policyFile = common.LifecyclePolicyFile
		}
		if !common.SameKey(policyFile, common.LifecyclePolicyFile) {
			// The default name is refused by ValidateKey; a custom one
			// is refused by this store's validateKey.
			l.policyFile = policyFile
		}

		fs := &localFileSystem{root: root, pruneMu: &l.pruneMu}
		persistentManager, err := common.NewPersistentLifecycleManager(fs, policyFile)
		if err != nil {
			return err
		}
		l.lifecycleManager = persistentManager
	default:
		return common.ErrInvalidLifecycleManagerType
	}

	// Start background lifecycle processing if requested
	if settings["runLifecycle"] == "true" {
		// Only in-memory manager supports Run method
		if memManager, ok := l.lifecycleManager.(*LifecycleManager); ok {
			ctx, cancel := context.WithCancel(context.Background())
			l.lifecycleCancel = cancel
			go memManager.Run(ctx, l)
		}
	}

	return nil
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
// The changes of one object are recorded in the order in which they are made, so
// RecordChange runs before the call that made the change returns. ChangeLog says
// what RecordChange must not do.
func (l *Local) SetChangeLog(changeLog ChangeLog) {
	l.changeLog = changeLog
}

// localFileSystem is a simple FileSystem implementation that uses local files
type localFileSystem struct {
	root    *os.Root      // the store's root; every name is resolved below it
	pruneMu *sync.RWMutex // the owning store's pruneMu; nil when no store prunes the tree
}

func (lfs *localFileSystem) OpenFile(name string, flag int, perm os.FileMode) (common.LifecycleFile, error) {
	name = rootName(name)
	// Ensure parent directory exists
	var file *os.File
	for attempt := 1; ; attempt++ {
		release := holdDirs(lfs.pruneMu)
		if err := mkdirAllPruneSafe(lfs.root, filepath.Dir(name)); err != nil {
			release()
			return nil, err
		}
		var err error
		file, err = lfs.root.OpenFile(name, flag, perm)
		release()
		if err == nil && flag&os.O_CREATE != 0 {
			if err := flushNames(lfs.root, filepath.Dir(name)); err != nil {
				_ = file.Close()
				return nil, err
			}
		}
		if err == nil {
			break
		}
		if flag&os.O_CREATE == 0 || !errors.Is(err, fs.ErrNotExist) || attempt == pruneRetryAttempts {
			return nil, err
		}
	}
	return &localFile{File: file}, nil
}

func (lfs *localFileSystem) Remove(name string) error {
	return lfs.root.Remove(rootName(name))
}

func (lfs *localFileSystem) Rename(src, dst string) error {
	return lfs.root.Rename(rootName(src), rootName(dst))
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

// validateKey checks if a key is safe to use (no path traversal attacks)
func (l *Local) validateKey(key string) error {
	if err := common.ValidateKey(key); err != nil {
		return err
	}
	if l.policyFile != "" && common.SameKey(key, l.policyFile) {
		return &common.ValidationError{
			Field:   "key",
			Message: fmt.Sprintf("key %q is the store's lifecycle policy file", key),
		}
	}
	return nil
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

	if metadata == nil {
		metadata = &common.Metadata{}
	}
	err = l.replaceObject(ctx, root, key, metadata, encrypter, func(w io.Writer) error {
		_, werr := io.Copy(w, dataToWrite)
		return werr
	})
	if err != nil {
		log.Printf("[LOCAL] ✗ Failed to write object '%s': %v", key, err)
		return err
	}

	// Log successful operation with details
	sizeStr := formatBytes(metadata.Size)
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

	return nil
}

// recordChange records a change that readers already see, and returns the error
// of the call that made it. That error does not stop the record. A change that
// cannot be recorded is an error too, because replication would never see it.
func (l *Local) recordChange(result error, event ChangeEvent) error {
	if l.changeLog == nil {
		return result
	}
	if err := l.changeLog.RecordChange(event); err != nil {
		err = fmt.Errorf("the %s of %q is done, but the change log did not record it: %w", event.Operation, event.Key, err)
		return errors.Join(result, lifecycle.Unrecorded(err))
	}
	return result
}

// replaceObject writes the body and the sidecar of an object and puts them in
// place together, under the lock of the object. Both files are complete before
// either replaces the stored one, so an error while they are written, metadata
// that is not valid included, leaves the stored object as it is. It sets the
// size, the times, the ETag and the at-rest entries of metadata; encrypter is
// the one that write's data is encrypted with, or nil.
//
// When the new object is in place, the change is recorded, also when the call
// returns an error.
func (l *Local) replaceObject(ctx context.Context, root *os.Root, key string, metadata *common.Metadata, encrypter common.Encrypter, write func(io.Writer) error) error {
	key, err := l.storedKey(root, key)
	if err != nil {
		return err
	}
	name := rootName(key)
	digest := sha256.New()
	body, err := stageFile(root, &l.pruneMu, name, 0644, true, func(w io.Writer) error {
		return write(io.MultiWriter(w, digest))
	})
	if err != nil {
		return err
	}
	defer body.discard()

	metadata.Size = body.info.Size()
	metadata.LastModified = time.Now()
	// The rename keeps the modification time that the ETag names.
	metadata.ETag = bodyETag(body.info)
	if encrypter != nil {
		if metadata.Custom == nil {
			metadata.Custom = make(map[string]string)
		}
		metadata.Custom[atRestAlgorithmEntry] = encrypter.Algorithm()
		metadata.Custom[atRestKeyIDEntry] = encrypter.KeyID()
	}
	sidecar, err := l.stageMetadata(root, key, storedMetadata{
		Metadata:   metadata,
		BodySHA256: hex.EncodeToString(digest.Sum(nil)),
	})
	if err != nil {
		return err
	}
	defer sidecar.discard()

	// The new body keeps the directory, and with it the lock, until the change
	// is recorded.
	dir, err := openObjectDir(root, key)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	// The staged files keep the directory from being removed.
	release, err := l.lockChange(ctx, dir, key)
	if err != nil {
		return err
	}
	defer release()
	recorded, err := l.publishObject(ctx, dir, key, body, sidecar)
	if recorded == "" {
		return err
	}
	if err == nil {
		err = flushObject(root, filepath.Dir(name))
	}
	return l.recordChange(err, ChangeEvent{
		Key:       recorded,
		Operation: "put",
		Timestamp: time.Now(),
		ETag:      metadata.ETag,
		Size:      metadata.Size,
	})
}

// publishObject renames a staged body and its staged sidecar into place under
// the lock of the object. Two renames cannot be one step, so both files first
// get their waiting names, and the rename of the body is the commit point:
//
//   - Before it, the waiting body exists. The waiting sidecar then counts for
//     nothing, and the stored object is as it was.
//   - After it, the waiting body is gone and the waiting sidecar belongs to the
//     stored body, until it replaces the stored sidecar.
//
// A flush of the directory after each step keeps this order across a power loss.
//
// readMetadata follows this rule, and settleObject brings an object that was
// left between two steps to its normal form.
//
// It returns the key for the change log. An error before the commit point comes
// with an empty key. An error after it leaves the new object in place and comes
// with the key, because the change has to be recorded. The caller holds the object
// with lockChange.
func (l *Local) publishObject(ctx context.Context, dir *objectDir, key string, body, sidecar *stagedFile) (string, error) {
	root, name := body.root, rootName(key)
	dir.lock.Lock()
	defer dir.lock.Unlock()
	if err := settleObject(root, key); err != nil {
		return "", err
	}
	recorded, err := l.recordedKey(root, key)
	if err != nil {
		return "", err
	}
	waitingBody, waitingSidecar := waitingNames(key)
	err = body.publishAs(waitingBody)
	if err == nil {
		err = sidecar.publishAs(waitingSidecar)
	}
	if err == nil {
		err = flushObject(root, filepath.Dir(name))
	}
	if err == nil {
		err = ctx.Err() // it can have ended while the call waited for its turn
	}
	if err == nil {
		err = root.Rename(waitingBody, name)
	}
	if err != nil {
		// A file that cannot be removed now does no harm: the waiting sidecar
		// goes first, and the next writer tries again.
		if serr := settleObject(root, key); serr != nil {
			return "", errors.Join(err, serr)
		}
		return "", err
	}
	// The rename can have changed the case of the listed name. When the name can
	// no longer be looked up, the one from before the commit point stands.
	if listed, lerr := l.recordedKey(root, key); lerr == nil {
		recorded = listed
	}
	// The new body is durable before the stored sidecar changes. After a flush that
	// fails, the waiting sidecar stays and belongs to the stored body.
	if err := flushObject(root, filepath.Dir(name)); err != nil {
		return recorded, err
	}
	return recorded, root.Rename(waitingSidecar, sidecar.name)
}

// flushObject flushes the directory of an object whose files were renamed. Tests
// replace it.
var flushObject = syncDir

// recordedKey returns the key under which the change log records a change of an
// object: the name that List returns for it. That name differs from the key when
// the disk ignores case or the Unicode form of a name and the caller has spelled
// the object, or one of its directories, in another way. An object that is not
// there yet gets the name that a put gives it. The caller holds the write side of
// the lock of the object. Without a change log it returns the key.
func (l *Local) recordedKey(root *os.Root, key string) (string, error) {
	if l.changeLog == nil {
		return key, nil
	}
	recorded, err := listedKey(l.diskNames(root), key)
	if err != nil {
		return "", fmt.Errorf("failed to find the listed name of %q: %w", key, err)
	}
	return recorded, nil
}

// removedKey is recordedKey for a delete, which removes the body below the open directory
// and not below the path of the key. A link in that path can lead to another directory
// since the call has opened this one. The name then is the one of another object, and the
// error is errDirectoryReplaced. The last part of the name comes from the open directory.
func (l *Local) removedKey(dir *objectDir, key string) (string, error) {
	recorded, err := l.recordedKey(dir.store, key)
	if err != nil || l.changeLog == nil {
		return recorded, err
	}
	parent := path.Dir(filepath.ToSlash(rootName(recorded)))
	opened, err := dir.Stat(".")
	if err != nil {
		return "", err
	}
	// The listed name has no links, so a link that is there now is a change too.
	named, err := fs.Lstat(l.diskNames(dir.store), parent)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err != nil || !os.SameFile(opened, named) {
		return "", errDirectoryReplaced
	}
	base := filepath.Base(rootName(key))
	entry, err := listedEntry(l.diskNames(dir.Root), ".", base)
	if errors.Is(err, fs.ErrNotExist) {
		entry, err = base, nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to find the listed name of %q: %w", key, err)
	}
	if name := path.Join(parent, entry); name != filepath.ToSlash(rootName(recorded)) {
		return name, nil
	}
	return recorded, nil
}

// listedKey returns the name under which a walk of names finds the object of a
// key. A key that differs from it only in what rootName cleans is returned as it
// is. A part of the key that is not there keeps its spelling. A walk follows no
// link to a directory, so the name has the directory that the link leads to. The
// last part can be a link itself: a put replaces it, and a delete removes it.
func listedKey(names fs.FS, key string) (string, error) {
	spelled := filepath.ToSlash(rootName(key))
	listed := "."
	pending, links := strings.Split(spelled, "/"), 0
	for len(pending) > 0 {
		base := pending[0]
		pending = pending[1:]
		if base == ".." { // only a link has it, and listed has no links
			if listed == "." {
				return "", fmt.Errorf("%w: %q", errLinkOutside, listed)
			}
			listed = path.Dir(listed)
			continue
		}
		entry, err := listedEntry(names, listed, base)
		if errors.Is(err, fs.ErrNotExist) {
			entry, err = base, nil
		}
		if err != nil {
			return "", err
		}
		found := path.Join(listed, entry)
		if len(pending) > 0 {
			target, err := linkTarget(names, found)
			if err != nil {
				return "", err
			}
			if target != "" {
				if links++; links > maxLinks {
					return "", fmt.Errorf("%w: %q", errTooManyLinks, key)
				}
				pending = append(strings.Split(target, "/"), pending...)
				continue
			}
		}
		listed = found
	}
	if listed == spelled {
		return key, nil
	}
	return listed, nil
}

// maxLinks bounds the symbolic links in the path of a key, which can form a loop.
const maxLinks = 255

var (
	errLinkOutside  = errors.New("a symbolic link leads out of the store")
	errTooManyLinks = errors.New("too many symbolic links in the path")
)

// linkTarget returns the cleaned target of a symbolic link, and an empty string for
// a name that is no link or is not there.
func linkTarget(names fs.FS, name string) (string, error) {
	info, err := fs.Lstat(names, name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return "", nil
	}
	target, err := fs.ReadLink(names, name)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(target) || path.IsAbs(filepath.ToSlash(target)) {
		return "", fmt.Errorf("%w: %q", errLinkOutside, name)
	}
	return filepath.ToSlash(target), nil
}

// listedEntry returns the name that the directory dir lists for its entry base.
// It reads the directory only when base in another spelling can lead to the same
// file. On a disk that keeps all spellings apart that is so only for two links to
// one file, and for a name whose other spelling is too long to look up.
func listedEntry(names fs.FS, dir, base string) (string, error) {
	var named fs.FileInfo
	for _, other := range otherSpellings(base) {
		info, err := fs.Lstat(names, path.Join(dir, other))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if named == nil {
			var nerr error
			if named, nerr = fs.Lstat(names, path.Join(dir, base)); nerr != nil {
				return "", nerr
			}
		}
		if err != nil || os.SameFile(info, named) {
			return findEntry(names, dir, base, named)
		}
	}
	return base, nil
}

// findEntry reads the directory dir and returns the name that it lists for the
// file named, which base leads to.
func findEntry(names fs.FS, dir, base string, named fs.FileInfo) (string, error) {
	entries, err := fs.ReadDir(names, dir)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == base }) {
		return base, nil
	}
	// A file can have more links in the directory, so the closest spelling comes
	// first. The last round finds a name that differs in more than the spelling,
	// such as the long form of a short name on Windows.
	form := norm.NFD.String(base)
	for _, matches := range []func(string) bool{
		func(name string) bool { return norm.NFD.String(name) == form },
		func(name string) bool { return strings.EqualFold(norm.NFD.String(name), form) },
		func(string) bool { return true },
	} {
		for _, entry := range entries {
			if !matches(entry.Name()) {
				continue
			}
			info, err := entry.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			if os.SameFile(info, named) {
				return entry.Name(), nil
			}
		}
	}
	return base, nil
}

// otherSpellings returns other names that lead to the file of name on a disk that
// ignores case or the Unicode form of a name.
func otherSpellings(name string) []string {
	var others []string
	if other := otherCase(name); other != name {
		others = append(others, other)
	}
	if strings.IndexFunc(name, func(letter rune) bool { return letter > unicode.MaxASCII }) < 0 {
		return others
	}
	normal := true
	for _, form := range []norm.Form{norm.NFC, norm.NFD} {
		if other := form.String(name); other != name {
			others, normal = append(others, other), false
		}
	}
	if !normal {
		return others
	}
	for i, letter := range name {
		if other, ok := unicodeAliases()[letter]; ok {
			return append(others, name[:i]+string(other)+name[i+utf8.RuneLen(letter):])
		}
	}
	return others
}

// lastAlias is the end of the Unicode planes that have such letters as
// unicodeAliases returns.
const lastAlias = 0x2FFFF

// unicodeAliases returns, for each letter that Unicode also encodes a second time,
// such as an ideograph with a compatibility form, one of its other encodings. Both
// normal forms replace that one, so they do not lead to it.
var unicodeAliases = sync.OnceValue(func() map[rune]rune {
	aliases := make(map[rune]rune)
	for alias := rune(unicode.MaxASCII + 1); alias <= lastAlias; alias++ {
		decomposed := norm.NFD.PropertiesString(string(alias)).Decomposition()
		if letter, size := utf8.DecodeRune(decomposed); size > 0 && size == len(decomposed) {
			aliases[letter] = alias
		}
	}
	return aliases
})

// otherCase returns name with the case of one letter changed, or name when it has
// no letter with two cases. It prefers an ASCII letter, because a file system can
// ignore the case of those only.
func otherCase(name string) string {
	for _, limit := range []rune{unicode.MaxASCII, unicode.MaxRune} {
		for i, letter := range name {
			other := unicode.ToUpper(letter)
			if other == letter {
				other = unicode.ToLower(letter)
			}
			size := utf8.RuneLen(letter)
			// A letter of another size could make the name too long.
			if letter <= limit && other != letter && utf8.RuneLen(other) == size {
				return name[:i] + string(other) + name[i+size:]
			}
		}
	}
	return name
}

// waitingNames returns the names that the new body and the new sidecar of an
// object have while publishObject replaces the stored ones. ValidateKey refuses
// both as keys, a listing leaves them out, and they are shorter than the name of
// the sidecar, so every key that can have a sidecar can have them.
func waitingNames(key string) (body, sidecar string) {
	dir, base := filepath.Split(rootName(key))
	return dir + tmpFilePrefix + base + ".body", dir + tmpFilePrefix + base + ".meta"
}

// storedMetadata is the content of a sidecar.
type storedMetadata struct {
	*common.Metadata

	// BodySHA256 is the SHA-256 of the stored body, in hexadecimal. It ties the
	// waiting sidecar of an overwrite to its body. After a metadata update, and
	// in the sidecars of earlier versions, it is absent.
	BodySHA256 string `json:"body_sha256,omitempty"`
}

// waitingMetadata returns the metadata of the waiting sidecar when it belongs to
// the stored body, and nil when there is none or it does not. To tell, it reads
// the whole body, which happens only until the next change of the object after an
// overwrite that stopped. The caller holds the lock of the object.
func waitingMetadata(root *os.Root, key string) (*common.Metadata, error) {
	waitingBody, waitingSidecar := waitingNames(key)
	data, err := root.ReadFile(waitingSidecar)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := root.Lstat(waitingBody); !errors.Is(err, fs.ErrNotExist) {
		return nil, err // the body was not committed, or nobody can tell
	}
	info, err := root.Stat(rootName(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	waiting := storedMetadata{Metadata: &common.Metadata{}}
	if err := json.Unmarshal(data, &waiting); err != nil {
		return nil, err
	}
	// A program that does not know the waiting names can have replaced the body
	// since then, also by one of the same size in the same second.
	if waiting.Size != info.Size() || waiting.ETag != bodyETag(info) {
		return nil, nil
	}
	sum, err := bodySHA256(root, key)
	if err != nil {
		return nil, err
	}
	if waiting.BodySHA256 != sum {
		return nil, nil
	}
	return waiting.Metadata, nil
}

// bodySHA256 returns the SHA-256 of the stored body in hexadecimal.
func bodySHA256(root *os.Root, key string) (string, error) {
	body, err := root.Open(rootName(key))
	if err != nil {
		return "", err
	}
	defer func() { _ = body.Close() }()
	digest := sha256.New()
	if _, err := io.Copy(digest, body); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// settleObject finishes an overwrite that stopped after its commit point and
// removes what is left of one that stopped before it. The caller holds the write
// side of the lock of the object.
func settleObject(root *os.Root, key string) error {
	name := rootName(key)
	waitingBody, waitingSidecar := waitingNames(key)
	metadata, err := waitingMetadata(root, key)
	if err != nil {
		return err
	}
	if metadata != nil {
		// Whoever stored the body can have stopped before it was durable.
		if err := flushObject(root, filepath.Dir(name)); err != nil {
			return err
		}
		if err := root.Rename(waitingSidecar, name+metadataSuffix); err != nil {
			return err
		}
		return flushObject(root, filepath.Dir(name))
	}
	// The sidecar goes first: without the waiting body it would count.
	for _, leftover := range []string{waitingSidecar, waitingBody} {
		if err := root.Remove(leftover); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// bodyETag returns the ETag of a body: its modification time and its size.
func bodyETag(info fs.FileInfo) string {
	return fmt.Sprintf("%d-%d", info.ModTime().Unix(), info.Size())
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
	if key, err = l.storedKey(root, key); err != nil {
		return nil, err
	}
	name := rootName(key)
	path := filepath.Join(l.path, name)
	file, stored, err := l.openObject(root, key)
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

	var encrypter common.Encrypter
	if stored.encrypted() {
		encrypter, err = l.decrypterFor(stored)
	} else {
		encrypter, err = l.encrypterFor(stored.keyID)
	}
	if err != nil {
		_ = file.Close()
		return nil, err
	}

	// Decrypt data if encrypter is available
	if encrypter != nil {
		decryptedData, err := encrypter.Decrypt(ctx, file)
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("decryption failed: %w", err)
		}
		// Note: file will be closed when decryptedData is closed
		// Get file size for logging
		info, err := root.Stat(name)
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

// UpdateMetadata updates the metadata for an existing object. The object keeps
// the at-rest key ID of its body. That holds against every other call, also through
// another handle on the same directory and in another process.
func (l *Local) UpdateMetadata(ctx context.Context, key string, metadata *common.Metadata) error {
	if err := l.validateKey(key); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	// Verify object exists
	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	if key, err = l.storedKey(root, key); err != nil {
		return err
	}
	if metadata == nil {
		metadata = &common.Metadata{}
	}
	err = retryReplaced(root, key, func(dir *objectDir) error {
		return l.updateStored(ctx, dir, key, metadata)
	})
	if os.IsNotExist(err) {
		return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	return err
}

// updateStored replaces the metadata of the stored object in the directory.
func (l *Local) updateStored(ctx context.Context, dir *objectDir, key string, metadata *common.Metadata) error {
	root := dir.store
	release, err := l.lockChange(ctx, dir, key)
	if err != nil {
		return err
	}
	defer release()
	dir.lock.Lock()
	defer dir.lock.Unlock()
	info, statErr := root.Stat(rootName(key))
	// An object that is there keeps its directory from being removed.
	if err := dir.checked(statErr); err != nil {
		return err
	}

	// Update size and last modified from file
	metadata.Size = info.Size()
	metadata.LastModified = time.Now()
	metadata.ETag = bodyETag(info)
	if err := settleObject(root, key); err != nil {
		return fmt.Errorf("failed to finish the last overwrite: %w", err)
	}
	if err := keepAtRestEntries(root, key, metadata); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err // it can have ended while the call waited for its turn
	}
	return l.writeMetadata(root, key, metadata)
}

// storedCustom returns the custom metadata stored for the key. An object
// without a sidecar has none. The caller holds the lock of the object.
func storedCustom(root *os.Root, key string) (map[string]string, error) {
	stored, err := readMetadata(root, key)
	if errors.Is(err, common.ErrMetadataNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return stored.Custom, nil
}

// atRestRecord is what the sidecar of an object or the record of a part says about its
// encryption. The record of a part from an earlier version marks it as encrypted and
// names neither an algorithm nor a key.
type atRestRecord struct {
	algorithm, keyID string
	marked           bool
}

// encrypted reports whether the record names an encryption. The algorithm
// "none" is the one of an encrypter that does not encrypt.
func (r atRestRecord) encrypted() bool {
	return r.keyID != "" || (r.algorithm != "" && r.algorithm != noAlgorithm) || (r.marked && r.algorithm == "")
}

// openObject opens the body of an object and returns the at-rest entries that
// its sidecar records. They are empty when no encrypter is configured, and for
// an object that records no key, which uses the default key.
func (l *Local) openObject(root *os.Root, key string) (*os.File, atRestRecord, error) {
	if l.atRestEncrypterFactory == nil {
		file, err := root.Open(rootName(key))
		return file, atRestRecord{}, err
	}
	var file *os.File
	var stored atRestRecord
	err := retryReplaced(root, key, func(dir *objectDir) error {
		dir.lock.RLock()
		defer dir.lock.RUnlock()
		opened, err := root.Open(rootName(key))
		if err != nil {
			return dir.checked(err)
		}
		custom, err := storedCustom(root, key)
		if err != nil {
			err = fmt.Errorf("failed to read the at-rest key ID: %w", err)
		}
		if err == nil {
			var current bool
			if current, err = isNamed(root, opened, rootName(key)); err == nil && !current {
				err = errObjectReplaced
			}
		}
		if err = dir.checked(err); err != nil {
			_ = opened.Close()
			return err
		}
		file = opened
		stored = atRestRecord{algorithm: custom[atRestAlgorithmEntry], keyID: custom[atRestKeyIDEntry]}
		return nil
	})
	return file, stored, err
}

// keepAtRestEntries gives metadata the at-rest entries of the stored object in
// place of the caller's. A metadata update does not encrypt the object again,
// so any other value would make it unreadable.
func keepAtRestEntries(root *os.Root, key string, metadata *common.Metadata) error {
	stored, err := storedCustom(root, key)
	if err != nil {
		return fmt.Errorf("failed to read the at-rest key ID: %w", err)
	}
	custom := maps.Clone(metadata.Custom)
	for _, entry := range []string{atRestAlgorithmEntry, atRestKeyIDEntry} {
		value, ok := stored[entry]
		if !ok {
			delete(custom, entry)
			continue
		}
		if custom == nil {
			custom = make(map[string]string)
		}
		custom[entry] = value
	}
	metadata.Custom = custom
	return nil
}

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

	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	if key, err = l.storedKey(root, key); err != nil {
		return err
	}
	name := rootName(key)
	path := filepath.Join(l.path, name)

	size, removed, flushed, err := l.removeObject(ctx, root, key)
	if err != nil && !removed {
		// Don't log "not found" errors - these are expected during cleanup
		// and should be handled by the caller
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
		}
		// Log actual unexpected errors
		log.Printf("[LOCAL] ✗ DELETE '%s' failed: %v", key, err)
		return err
	}

	if flushed {
		l.pruneEmptyDirs(filepath.Dir(name))
	}
	if err != nil {
		log.Printf("[LOCAL] ✗ DELETE '%s' failed after the object was removed: %v", key, err)
		return err
	}

	log.Printf("[LOCAL] ✓ DELETE '%s' ✗ %s (freed %s)", key, path, formatBytes(size))
	return nil
}

// removeObject removes the body of an object, records the change and then removes
// the sidecar, if there is one. It returns the size of the body, whether the body
// was removed, and whether that is on disk. The body goes first: when it cannot
// be removed, the object keeps the sidecar that names its key.
//
// The directory is flushed before the sidecar goes, so a power loss cannot bring
// back the body without it. When the flush fails, the sidecar stays, and the change
// is recorded all the same, because the body is gone.
//
// The change is recorded before the last file of the object goes. An empty
// directory can be removed by any other delete, and a put then makes a new one,
// which has other locks: its change could be recorded before this one.
func (l *Local) removeObject(ctx context.Context, root *os.Root, key string) (size int64, removed, flushed bool, err error) {
	err = retryReplaced(root, key, func(dir *objectDir) error {
		var err error
		size, removed, flushed, err = l.removeFrom(ctx, dir, key)
		return err
	})
	return size, removed, flushed, err
}

// removeFrom removes the object from the directory. The error is errDirectoryReplaced
// when that is not the directory of the object any more.
func (l *Local) removeFrom(ctx context.Context, dir *objectDir, key string) (size int64, removed, flushed bool, err error) {
	release, err := l.lockDelete(ctx, dir, key)
	if err != nil {
		return 0, false, false, err
	}
	defer release()
	// From here on the names are below the directory that the locks belong to.
	// Its path can lead to a new directory as soon as the body is gone.
	name := filepath.Base(rootName(key))
	if l.changeLog != nil {
		defer keepDir(dir.Root, name)()
	}
	recorded, size, flushed, err := l.removeBody(ctx, dir, key)
	removed = recorded != ""
	if removed {
		err = l.recordChange(err, ChangeEvent{
			Key:       recorded,
			Operation: "delete",
			Timestamp: time.Now(),
		})
	}
	// Without its body a sidecar counts for nothing, so one that cannot be
	// removed does no harm: the next put replaces it.
	if flushed {
		l.removeLeftovers(dir, name)
	}
	return size, removed, flushed, err
}

// removeBody removes the body of an object and flushes the directory. It returns
// the key for the change log, which is empty when it removed nothing, the size of
// the body, and whether the flush was made. That is also made when the body was
// gone already: the flush of the delete that removed it can have failed. A key
// that resolves outside the root is refused here rather than unlinked. The caller holds
// the object with lockDelete.
func (l *Local) removeBody(ctx context.Context, dir *objectDir, key string) (recorded string, size int64, flushed bool, err error) {
	dir.lock.Lock()
	defer dir.lock.Unlock()
	info, err := dir.store.Stat(rootName(key))
	switch {
	case err == nil:
		size = info.Size()
	case !errors.Is(err, fs.ErrNotExist):
		return "", 0, false, err
	}
	// Nothing lists the name after the delete.
	recorded, err = l.removedKey(dir, key)
	if err != nil {
		return "", 0, false, err
	}
	name := filepath.Base(rootName(key))
	if err := ctx.Err(); err != nil {
		return "", size, false, err // it can have ended while the call waited for its turn
	}
	// When this fails, one of the two sidecars still belongs to the body.
	unsettled := settleObject(dir.Root, name)
	err = removeEntry(dir.Root, name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", size, false, errors.Join(err, unsettled)
	}
	if err != nil {
		recorded = ""
	}
	// The path of the directory is not used: it can lead to a new one by now.
	if ferr := flushObject(dir.Root, "."); ferr != nil {
		return recorded, size, false, ferr
	}
	return recorded, size, true, err
}

// removeEntry removes the body of an object. A key can also name an empty directory. A
// delete that has no room for its lock file holds that until its change is recorded, so
// it goes only as removeEmptyDir allows it. The caller holds locks that the other delete
// can wait for, so this one does not wait and returns filelock.ErrLocked.
func removeEntry(dir *os.Root, name string) error {
	info, err := dir.Lstat(name)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return removeEmptyDir(dir, name)
	}
	return dir.Remove(name)
}

// keepDir keeps the directory of an object from being removed as empty until the
// returned function is called. A sidecar does that already. When the file for it
// cannot be created, the delete goes on: a full disk must not stop it. The lock that
// lockDelete takes against other processes keeps the directory too.
func keepDir(dir *os.Root, name string) (release func()) {
	if _, err := dir.Lstat(name + metadataSuffix); err == nil {
		return func() {}
	}
	file, held, err := createTemp(dir, ".")
	if err != nil {
		return func() {}
	}
	_ = file.Close()
	return func() { _ = dir.Remove(held) }
}

// removeLeftovers removes what a deleted object leaves beside its body. The caller holds
// the object with lockDelete. The files of an object that is there stay.
func (l *Local) removeLeftovers(dir *objectDir, name string) {
	dir.lock.Lock()
	defer dir.lock.Unlock()
	if _, err := dir.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	waitingBody, waitingSidecar := waitingNames(name)
	for _, leftover := range []string{waitingSidecar, waitingBody, name + metadataSuffix} {
		_ = dir.Remove(leftover)
	}
}

// pruneEmptyDirs removes dir and then its parents for as long as they are
// empty and nobody holds them, stopping below the store's own directory. A directory that still holds
// an object, a sidecar or an upload is kept, since os.Remove refuses it. It stops
// at a symbolic link too, which os.Remove would unlink whatever it leads to. The delete
// is complete before this, so a directory that has to stay is no error of the delete.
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
		if info, err := root.Lstat(dir); err != nil || !info.IsDir() {
			return
		}
		if err := removeEmptyDir(root, dir); err != nil {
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
	if key, err = l.storedKey(root, key); err != nil {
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

	err = l.walkObjects(ctx, root, func(normalizedRel string, d fs.DirEntry) error {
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

		// Load metadata
		metadata, err := l.loadMetadata(normalizedRel)
		if err != nil {
			// Create basic metadata if not found. The entry may have been
			// removed since the directory was read; treat that as absent.
			info, ierr := d.Info()
			if ierr != nil {
				if errors.Is(ierr, fs.ErrNotExist) {
					return nil
				}
				return ierr
			}
			metadata = &common.Metadata{
				Size:         info.Size(),
				LastModified: info.ModTime(),
				ETag:         fmt.Sprintf("%d-%d", info.ModTime().Unix(), info.Size()),
			}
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

	// Handle pagination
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

	maxResults := opts.MaxResults
	if maxResults <= 0 {
		maxResults = 1000 // Default max results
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

	// Log list operation
	prefixStr := "all objects"
	if opts.Prefix != "" {
		prefixStr = fmt.Sprintf("prefix '%s'", opts.Prefix)
	}
	log.Printf("[LOCAL] ✓ LIST %s: found %d objects, %d common prefixes",
		prefixStr, len(result.Objects), len(result.CommonPrefixes))

	return result, nil
}

// Archive copies an object to another backend for archival.
func (l *Local) Archive(key string, destination common.Archiver) error {
	if err := l.validateKey(key); err != nil {
		return err
	}
	if destination == nil {
		return common.ErrArchiveDestinationNil
	}
	r, err := l.Get(key)
	if err != nil {
		return err
	}
	defer func() { _ = r.Close() }()
	return destination.Put(key, r)
}

// AddPolicy adds a new lifecycle policy.
func (l *Local) AddPolicy(policy common.LifecyclePolicy) error {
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

// writeMetadata replaces the sidecar of an object. The caller holds the write
// side of the lock of the object.
func (l *Local) writeMetadata(root *os.Root, key string, metadata *common.Metadata) error {
	sidecar, err := l.stageMetadata(root, key, storedMetadata{Metadata: metadata})
	if err != nil {
		return err
	}
	defer sidecar.discard()
	if err := sidecar.publish(); err != nil {
		return err
	}
	return syncDir(root, filepath.Dir(sidecar.name))
}

// stageMetadata checks metadata and writes it to a temporary file next to the
// sidecar of the object. The rename that follows is atomic, so a crash cannot
// leave a truncated sidecar. The sidecar is the last file of a write, so the names of the
// directories are flushed here: another process can have moved one while the body came in.
func (l *Local) stageMetadata(root *os.Root, key string, metadata storedMetadata) (*stagedFile, error) {
	if metadata.Custom != nil {
		if err := common.ValidateMetadata(metadata.Custom); err != nil {
			return nil, err
		}
	}
	data, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	name := rootName(key) + metadataSuffix
	sidecar, err := stageFile(root, &l.pruneMu, name, 0600, true, func(w io.Writer) error {
		_, werr := w.Write(data)
		return werr
	})
	if err != nil {
		return nil, err
	}
	if err := flushNames(root, filepath.Dir(name)); err != nil {
		sidecar.discard()
		return nil, err
	}
	return sidecar, nil
}

// loadMetadata returns the metadata of an object.
func (l *Local) loadMetadata(key string) (*common.Metadata, error) {
	if err := l.validateKey(key); err != nil {
		return nil, err
	}

	root, err := l.fsRoot()
	if err != nil {
		return nil, err
	}
	if key, err = l.storedKey(root, key); err != nil {
		return nil, err
	}
	var metadata *common.Metadata
	err = retryReplaced(root, key, func(dir *objectDir) error {
		dir.lock.RLock()
		defer dir.lock.RUnlock()
		// A delete that stopped after it removed the body leaves the sidecar.
		// The sidecar of a body that cannot be looked up tells nothing either.
		_, err := root.Stat(rootName(key))
		if err == nil {
			metadata, err = readMetadata(root, key)
		}
		return dir.checked(err)
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", common.ErrMetadataNotFound, key)
	}
	if err != nil {
		return nil, err
	}
	return metadata, nil
}

// readMetadata reads the metadata that belongs to the stored body: the waiting
// sidecar of an overwrite that stopped after its commit point, or else the
// stored sidecar. The caller holds the lock of the object.
func readMetadata(root *os.Root, key string) (*common.Metadata, error) {
	waiting, err := waitingMetadata(root, key)
	if waiting != nil || err != nil {
		return waiting, err
	}
	data, err := root.ReadFile(rootName(key) + metadataSuffix)
	if err != nil {
		if os.IsNotExist(err) {
			// If metadata file doesn't exist, return error
			return nil, fmt.Errorf("%w: %s", common.ErrMetadataNotFound, key)
		}
		return nil, err
	}

	var metadata common.Metadata
	if err := json.Unmarshal(data, &metadata); err != nil {
		return nil, err
	}

	return &metadata, nil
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
func (l *Local) walkObjects(ctx context.Context, root *os.Root, fn func(name string, d fs.DirEntry) error) error {
	return fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}

		// Staged multipart state is never an object.
		if d.IsDir() && name == stagingDir {
			return fs.SkipDir
		}

		if d.IsDir() || strings.HasSuffix(name, metadataSuffix) || strings.HasPrefix(d.Name(), tmpFilePrefix) {
			return nil
		}

		// A name Get, Put and Delete refuse (a reserved policy file, the
		// store's custom lifecycle policy file) is never listed either.
		if l.validateKey(filepath.ToSlash(name)) != nil {
			return nil
		}

		return fn(name, d)
	})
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
	staged, err := stageFile(root, nil, name, mode, false, write)
	if err != nil {
		return err
	}
	defer staged.discard()
	if err := staged.publish(); err != nil {
		return err
	}
	return syncDir(root, filepath.Dir(name))
}

// holdDirs takes the read side of mu, which keeps pruneEmptyDirs from removing
// directories until the returned function is called. A nil mu holds nothing.
// Callers hold it only across a mkdir and the create that follows it, never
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
// with its name. With makeDirs it also creates dir, and flushes the names of the
// directories that it creates. mu is held from the mkdir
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

// mkdirAllPruneSafe is Root.MkdirAll that survives a prune removing the
// directory, or one of its parents, while the path is being created. Within
// a store the caller excludes pruneEmptyDirs with holdDirs; this retry covers
// a prune by another process sharing the same root, which no in-process lock
// can order. Each retry follows a prune that has already completed, and the
// number of prunes is bounded by the deletes in flight, but the bound is not
// a guarantee. EEXIST is retried too: createDir reports it when the directory
// it found was pruned again before its follow-up stat. A caller still has to
// retry its own create step after this returns, since a prune can land
// between the two.
//
// It flushes the parent of each directory that it creates, so that the new
// names are durable. No other call in the process sees a directory before that: it
// waits, and when the flush fails, the directory is gone and it makes its own.
// Another process does not wait, so a writer calls flushNames when its file is there.
func mkdirAllPruneSafe(root *os.Root, dir string) error {
	if dir == "." || dir == "" {
		return nil
	}
	for attempt := 1; ; attempt++ {
		dirsInCreation.RLock()
		info, err := root.Stat(dir)
		dirsInCreation.RUnlock()
		if err == nil && info.IsDir() {
			return nil
		}
		if err == nil {
			return &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR}
		}
		dirsInCreation.Lock()
		err = createDir(root, dir)
		dirsInCreation.Unlock()
		if err == nil {
			return nil
		}
		if !(errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist)) || attempt == pruneRetryAttempts {
			return err
		}
	}
}

// dirsInCreation is held for writing while directories are created and their names
// are flushed, so a directory that is found under the read side is durable, unless
// another process creates it. Like the object locks it belongs to the process, because two roots can overlap.
var dirsInCreation sync.RWMutex

// flushParent flushes the directory that holds a new directory. Tests replace it.
var flushParent = syncDir

// createDir creates dir, and its parents when they are missing, and flushes the
// parent of each directory that it creates. A directory whose name cannot be
// flushed is removed again, so that the next call does not take it for durable.
func createDir(root *os.Root, dir string) error {
	parent := filepath.Dir(dir)
	err := root.Mkdir(dir, 0750)
	if errors.Is(err, fs.ErrNotExist) && parent != "." {
		if err := createDir(root, parent); err != nil {
			return err
		}
		err = root.Mkdir(dir, 0750)
	}
	if errors.Is(err, fs.ErrExist) {
		// Another call has created it in the meantime.
		if info, serr := root.Stat(dir); serr == nil && info.IsDir() {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if err := flushParent(root, parent); err != nil {
		_ = root.Remove(dir)
		return err
	}
	return nil
}

// stagedFile is a complete temporary file, flushed to stable storage, that
// waits to be renamed over its target.
type stagedFile struct {
	root      *os.Root
	tmpName   string
	name      string      // the target
	info      os.FileInfo // of the temporary file; the rename keeps size and time
	published bool
}

// publish renames the file over its target.
func (f *stagedFile) publish() error {
	return f.publishAs(f.name)
}

// publishAs renames the file to name. From then on discard leaves it alone.
func (f *stagedFile) publishAs(name string) error {
	if err := f.root.Rename(f.tmpName, name); err != nil {
		return err
	}
	f.published = true
	return nil
}

// discard removes the temporary file unless it was published.
func (f *stagedFile) discard() {
	if !f.published {
		_ = f.root.Remove(f.tmpName)
	}
}

// stageFile writes the temporary file for name in the directory of name.
func stageFile(root *os.Root, mu *sync.RWMutex, name string, mode os.FileMode, makeDirs bool, write func(io.Writer) error) (*stagedFile, error) {
	// A target that is a symlink leading out of the root is refused. The
	// rename would only replace the link, but the caller asked to write
	// through it, which the root forbids.
	if _, err := root.Stat(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	tmp, tmpName, err := createObjectTemp(root, mu, filepath.Dir(name), makeDirs)
	if err != nil {
		return nil, err
	}

	// Ensure the temp file is cleaned up unless it is returned.
	complete := false
	defer func() {
		if !complete {
			_ = tmp.Close()
			_ = root.Remove(tmpName)
		}
	}()

	if err := write(tmp); err != nil {
		return nil, err
	}

	// Match the requested final permissions before publishing the file.
	if err := tmp.Chmod(mode); err != nil {
		return nil, err
	}

	// Flush file contents to stable storage before the rename so the data is
	// durable, not just the directory entry.
	if err := tmp.Sync(); err != nil {
		return nil, err
	}

	info, err := tmp.Stat()
	if err != nil {
		return nil, err
	}

	if err := tmp.Close(); err != nil {
		return nil, err
	}
	complete = true
	return &stagedFile{root: root, tmpName: tmpName, name: name, info: info}, nil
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

// Close stops any background goroutines started by Configure (e.g. the lifecycle
// ticker). It is safe to call multiple times.
func (l *Local) Close() {
	if l.lifecycleCancel != nil {
		l.lifecycleCancel()
	}
	// A later call reopens the root on the configured path.
	l.setRoot(nil)
}
