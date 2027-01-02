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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const metadataSuffix = common.MetadataSuffix

// Local is a storage backend that stores files on the local disk.
type Local struct {
	path                   string
	policyFile             string // a non-default lifecyclePolicyFile, refused as a key
	lifecycleManager       common.LifecycleManager
	replicationManager     common.ReplicationManager
	atRestEncrypterFactory common.EncrypterFactory
	changeLog              ChangeLog
	logger                 adapters.Logger
	auditLog               auditlog.AuditLogger
	lifecycleCancel        context.CancelFunc // stops the background lifecycle goroutine
	multipartExpiry        time.Duration      // age after which an upload in progress is treated as aborted
	now                    func() time.Time   // time source for upload expiry; nil means time.Now
	buckets                *Buckets           // set when the bucketRoot setting is present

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

	// Set by tests only. beforePublish runs when a create has staged its files
	// and has not linked them, afterPublish between the link and the sidecar;
	// linkFile replaces Root.Link, and lstat the Root.Lstat of a name in a write.
	beforePublish func()
	afterPublish  func()
	linkFile      func(root *os.Root, oldname, newname string) error
	lstat         func(root *os.Root, name string) (fs.FileInfo, error)

	// system replaces runtime.GOOS for the create-only put. Set by tests only.
	system string
}

var _ common.ConditionalPutter = (*Local)(nil)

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
		if _, err := mkdirAllPruneSafe(lfs.root, filepath.Dir(name)); err != nil {
			release()
			return nil, err
		}
		var err error
		file, err = lfs.root.OpenFile(name, flag, perm)
		release()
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

// validateKey checks that a key is safe to use and names its file in the one
// spelling that rootName keeps. An authorizer decides on the key as the caller
// wrote it, so a second spelling of a file would pass a rule made for the first.
func (l *Local) validateKey(key string) error {
	if err := l.validatePrefix(key); err != nil {
		return err
	}
	if filepath.ToSlash(rootName(key)) != key {
		return &common.ValidationError{
			Field:   "key",
			Message: "key must be in its cleaned form, without \".\" elements or a trailing slash",
		}
	}
	return nil
}

// validatePrefix checks a list prefix. A prefix is matched against keys and
// opens no file, so it needs no cleaned form: "logs/" is a legal one.
func (l *Local) validatePrefix(prefix string) error {
	if err := common.ValidateKey(prefix); err != nil {
		return err
	}
	if l.policyFile != "" && common.SameKey(prefix, l.policyFile) {
		return &common.ValidationError{
			Field:   "key",
			Message: fmt.Sprintf("key %q is the store's lifecycle policy file", prefix),
		}
	}
	return nil
}

// PutWithMetadata stores an object with associated metadata.
func (l *Local) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	return l.put(ctx, key, data, metadata, false)
}

// createOnlyOn reports whether the create-only put is promised on system, a name
// as in runtime.GOOS. Only Linux is: no other system is tested. Android is not,
// although it builds the files for Linux.
func createOnlyOn(system string) bool {
	return system == "linux"
}

// PutIfAbsent implements common.ConditionalPutter. It is served on Linux only,
// see createOnlyOn. A hard link decides, so the storage directory must be on a
// file system that has them. On another system, and on a file system without
// hard links, the error wraps common.ErrNotSupported and nothing is stored.
func (l *Local) PutIfAbsent(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	system := runtime.GOOS
	if l.system != "" {
		system = l.system
	}
	if !createOnlyOn(system) {
		return fmt.Errorf("%w: the local backend has no create-only put on %s", common.ErrNotSupported, system)
	}
	return l.put(ctx, key, data, metadata, true)
}

// contextReader reads from r until ctx is done, and then fails with the error
// of ctx. It cannot interrupt a Read that is blocked.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// put stores an object and its sidecar. With createOnly it never replaces an
// object: publishNew decides, and an existing key gives ErrAlreadyExists.
func (l *Local) put(ctx context.Context, key string, data io.Reader, metadata *common.Metadata, createOnly bool) (putErr error) {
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
	if err := l.checkWriteName(root, name); err != nil {
		return err
	}

	if createOnly {
		// This only saves the upload; publishNew makes the decision.
		switch info, err := l.look(root, name); {
		case err == nil:
			return l.nameTaken(root, key, name, info)
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}

	// Get at-rest encrypter if factory is set
	var encrypter common.Encrypter
	if l.atRestEncrypterFactory != nil {
		var err error
		encrypter, err = l.atRestEncrypterFactory.GetEncrypter("")
		if err != nil {
			return fmt.Errorf("failed to get encrypter: %w", err)
		}
	}

	// Encrypt data if encrypter is available. An encrypter may read all of data
	// before it returns, so both sides of it stop when ctx is done.
	dataToWrite := io.Reader(contextReader{ctx: ctx, r: data})
	if encrypter != nil {
		encryptedData, err := encrypter.Encrypt(ctx, dataToWrite)
		if err != nil {
			return fmt.Errorf("encryption failed: %w", err)
		}
		defer func() { _ = encryptedData.Close() }()
		dataToWrite = contextReader{ctx: ctx, r: encryptedData}
	}

	var size int64
	writeBody := func(w io.Writer) error {
		n, werr := io.Copy(w, dataToWrite)
		size = n
		return werr
	}
	written := name // the file that holds the body when the metadata is made
	if createOnly {
		var created []string
		written, created, err = stageFile(root, &l.pruneMu, name, 0644, true, writeBody)
		// Whatever the outcome, the temporary name goes. After a create that
		// failed, so do the directories made for it.
		defer func() {
			if written != "" {
				_ = root.Remove(written)
			}
			if putErr != nil {
				l.removeCreatedDirs(root, created)
			}
		}()
	} else {
		err = l.writeObjectContext(ctx, root, name, name, 0644, writeBody)
	}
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

	// Get file info for ETag (using modification time as simple ETag)
	info, err := root.Stat(written)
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

	if createOnly {
		if err := l.publishNew(ctx, root, key, written, metadata); err != nil {
			if !errors.Is(err, common.ErrAlreadyExists) {
				log.Printf("[LOCAL] ✗ Failed to create object '%s': %v", key, err)
			}
			return err
		}
	} else if err := l.saveMetadata(key, metadata); err != nil {
		log.Printf("[LOCAL] ✗ Failed to save metadata for '%s': %v", key, err)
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

	return nil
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
	name := rootName(key)
	path := filepath.Join(l.path, name)
	file, err := root.Open(name)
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

	// Get at-rest encrypter if factory is set
	var encrypter common.Encrypter
	if l.atRestEncrypterFactory != nil {
		var err error
		encrypter, err = l.atRestEncrypterFactory.GetEncrypter("")
		if err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("failed to get encrypter: %w", err)
		}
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

// errKeyIsDirectory refuses a create whose key is a prefix of stored keys.
var errKeyIsDirectory = errors.New("local: key names a directory of the store")

// keyTaken is the answer of a create whose key info's file already has. info
// must describe the file a symbolic link leads to, not the link. Only a regular
// file is an object. A directory is not: other keys lie below it, and this one
// cannot be stored at all. Nor is a socket, a FIFO or a device.
func keyTaken(key string, info fs.FileInfo) error {
	switch {
	case info.Mode().IsRegular():
		return fmt.Errorf("%w: %s", common.ErrAlreadyExists, key)
	case info.IsDir():
		return fmt.Errorf("%w: %s", errKeyIsDirectory, key)
	default:
		return fmt.Errorf("%w: %s", errNoObject, key)
	}
}

// publishNew gives the staged body the name of key, if that name is free, and
// then puts the sidecar beside it. The link is the one step that decides
// between threads, processes and hosts that share the file system: it refuses
// an existing name. A create that loses has written only temporary files. The
// caller removes the temporary name of the body.
//
// Between the link and the sidecar the object is complete and its metadata is
// missing; a plain put has the same window. If the sidecar fails, the object
// stays and the error is returned.
func (l *Local) publishNew(ctx context.Context, root *os.Root, key, staged string, metadata *common.Metadata) error {
	name := rootName(key)
	sidecar, err := encodeMetadata(metadata)
	if err != nil {
		return err
	}
	// The staged body lies in the same directory, so there is none to make.
	stagedSidecar, _, err := stageFile(root, &l.pruneMu, name+metadataSuffix, 0600, false, func(w io.Writer) error {
		_, werr := w.Write(sidecar)
		return werr
	})
	if err != nil {
		return err
	}
	defer func() {
		if stagedSidecar != "" {
			_ = root.Remove(stagedSidecar)
		}
	}()

	if l.beforePublish != nil {
		l.beforePublish()
	}
	if err := l.linkNew(ctx, root, key, staged, name); err != nil {
		return err
	}
	if l.afterPublish != nil {
		l.afterPublish()
	}

	if err := root.Rename(stagedSidecar, name+metadataSuffix); err != nil {
		return err
	}
	stagedSidecar = ""
	_ = root.Remove(staged) // before the sync, so that the removal is durable too
	return syncDir(root, filepath.Dir(name))
}

// linkNew links staged to name, which must be free. There is no fallback: a
// rename would replace an object that appeared in the meantime. It makes no
// attempt once ctx is done.
func (l *Local) linkNew(ctx context.Context, root *os.Root, key, staged, name string) error {
	for attempt := 1; ; attempt++ {
		if err := l.checkWriteName(root, name); err != nil {
			return err
		}
		// Last, so that a context that ends during the lookup stops the link.
		if err := ctx.Err(); err != nil {
			return err
		}
		err := l.link(root, staged, name)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, fs.ErrExist):
			info, statErr := l.look(root, name)
			if errors.Is(statErr, fs.ErrNotExist) && attempt < linkAttempts {
				continue // the object was deleted since; the name is free again
			}
			return l.linkRefused(root, key, staged, name, info, statErr)
		case noHardLinks(err):
			return fmt.Errorf("%w: create-only put needs a file system with hard links: %w", common.ErrNotSupported, err)
		default:
			return err
		}
	}
}

// look is Root.Lstat, or its replacement in a test.
func (l *Local) look(root *os.Root, name string) (fs.FileInfo, error) {
	if l.lstat != nil {
		return l.lstat(root, name)
	}
	return root.Lstat(name)
}

// link is Root.Link, or its replacement in a test.
func (l *Local) link(root *os.Root, oldname, newname string) error {
	if l.linkFile != nil {
		return l.linkFile(root, oldname, newname)
	}
	return root.Link(oldname, newname)
}

// noHardLinks reports whether err, the error of a link to a file this process
// has just made, says that the file system has no hard links.
func noHardLinks(err error) bool {
	return errors.Is(err, errors.ErrUnsupported) || errors.Is(err, fs.ErrPermission)
}

// linkAttempts bounds how often a put or a create repeats a link whose name was
// taken and then gone.
const linkAttempts = 100

// errNameUnsettled ends a put whose name was taken at every link and gone at
// every look.
var errNameUnsettled = errors.New("local: the name of the key is taken and freed again and again")

// publishObject gives the staged body the name of an object, which may exist.
// An existing name in the spelling of the key is replaced with a rename. A free
// name is taken with a link, which refuses a name that appeared after the look:
// a rename would replace it, also when the file system ignores letter case and
// the name is that of another key. After such a refusal the name is looked at
// again, unless ctx is done. The staged name is gone when it returns nil.
//
// Two windows stay, both between the look and the rename. An existing name can
// be removed and stored again in other case. On a file system without hard
// links a free name is taken with the rename too, so an object that appears
// there in other case is replaced.
func (l *Local) publishObject(ctx context.Context, root *os.Root, staged, name string) error {
	lstat := (*os.Root).Lstat
	if l.lstat != nil {
		lstat = l.lstat
	}
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		// The look comes before the check. The other way round, a name that
		// appears between the two would be replaced without a check.
		info, statErr := lstat(root, name)
		if err := l.checkWriteName(root, name); err != nil {
			return err
		}
		if statErr == nil {
			// A network file system may repeat a link whose answer was lost and
			// then find the name taken by this put. A rename between two names
			// of one file does nothing, and would leave the staged one.
			if own, err := root.Lstat(staged); err == nil && os.SameFile(info, own) {
				_ = root.Remove(staged)
				return nil
			}
			return root.Rename(staged, name)
		}
		if !errors.Is(statErr, fs.ErrNotExist) {
			return statErr
		}
		err := l.link(root, staged, name)
		switch {
		case err == nil:
			_ = root.Remove(staged)
			return nil
		case noHardLinks(err):
			return root.Rename(staged, name)
		case !errors.Is(err, fs.ErrExist):
			return err
		case attempt == linkAttempts:
			return fmt.Errorf("%w: %s", errNameUnsettled, filepath.ToSlash(name))
		}
	}
}

// errNoObject refuses a create whose name is taken by something that is not an
// object: a dangling symbolic link, or a file that is not a regular one.
var errNoObject = errors.New("local: the name of the key is taken, but not by an object")

// linkRefused is the outcome of a link that found name taken. info and err are
// the answer of look for name.
func (l *Local) linkRefused(root *os.Root, key, staged, name string, info fs.FileInfo, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// Not wrapped: "not found" is no answer to a put.
		return fmt.Errorf("%w: %s", errNoObject, key)
	case err != nil:
		return lookupFailed(key, err)
	}
	// A network file system may repeat a request whose answer was lost; the
	// name it then finds taken is the one this create made.
	if own, ownErr := root.Lstat(staged); ownErr == nil && os.SameFile(info, own) {
		return nil
	}
	return l.nameTaken(root, key, name, info)
}

// nameTaken is the answer of a create that found name taken. info is the answer
// of look for name. An entry stored in other case has another key, so the error
// is then that of checkWriteName. Only an object that is there gives
// ErrAlreadyExists.
func (l *Local) nameTaken(root *os.Root, key, name string, info fs.FileInfo) error {
	if err := l.checkWriteName(root, name); err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		target, err := root.Stat(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("%w: %s", errNoObject, key)
		case err != nil:
			return lookupFailed(key, err)
		}
		info = target
	}
	return keyTaken(key, info)
}

func lookupFailed(key string, err error) error {
	return fmt.Errorf("local: look up the taken name of %q: %w", key, err)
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

	// Verify object exists
	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	name := rootName(key)
	if err := l.checkWriteName(root, name); err != nil {
		return err
	}
	info, err := root.Stat(name)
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

	return l.saveMetadata(key, metadata)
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

	// Delete metadata file if it exists
	_ = root.Remove(name + metadataSuffix) // Ignore error if metadata doesn't exist

	err = root.Remove(name)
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
// an object, a sidecar or an upload is kept, and so is a symlink to one.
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
		if err := removeDir(root, dir); err != nil {
			return
		}
	}
}

// removeCreatedDirs removes the directories a failed create made, given
// parents first. One that another writer uses by now is not empty and stays,
// and with it its parents. It holds pruneMu as pruneEmptyDirs does.
func (l *Local) removeCreatedDirs(root *os.Root, created []string) {
	if len(created) == 0 {
		return
	}
	l.pruneMu.Lock()
	defer l.pruneMu.Unlock()
	for _, dir := range slices.Backward(created) {
		if err := removeDir(root, dir); err != nil {
			return
		}
	}
}

// removeDir removes dir, which must be an empty directory. Root.Remove alone
// also removes a file or a symlink. The check refuses both. Should another
// process put one there after the check, the trailing separator still keeps the
// call from removing it: only an empty directory can go.
func removeDir(root *os.Root, dir string) error {
	info, err := root.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return &fs.PathError{Op: "rmdir", Path: dir, Err: syscall.ENOTDIR}
	}
	return root.Remove(dir + string(filepath.Separator))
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
		if err := l.validatePrefix(prefix); err != nil {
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
		if err := l.validatePrefix(opts.Prefix); err != nil {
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

// encodeMetadata validates metadata and returns the content of its sidecar.
func encodeMetadata(metadata *common.Metadata) ([]byte, error) {
	if metadata.Custom != nil {
		if err := common.ValidateMetadata(metadata.Custom); err != nil {
			return nil, err
		}
	}
	return json.Marshal(metadata)
}

// saveMetadata saves metadata to a sidecar file.
func (l *Local) saveMetadata(key string, metadata *common.Metadata) error {
	if err := l.validateKey(key); err != nil {
		return err
	}

	if metadata == nil {
		return nil
	}

	root, err := l.fsRoot()
	if err != nil {
		return err
	}
	name := rootName(key)

	data, err := encodeMetadata(metadata)
	if err != nil {
		return err
	}

	// Write the sidecar atomically so a crash mid-write cannot leave a
	// truncated or partial metadata file alongside the object. The parent
	// directory is created under the prune lock.
	return l.writeObject(root, name, name+metadataSuffix, 0600, func(w io.Writer) error {
		_, werr := w.Write(data)
		return werr
	})
}

// loadMetadata loads metadata from a sidecar file.
func (l *Local) loadMetadata(key string) (*common.Metadata, error) {
	if err := l.validateKey(key); err != nil {
		return nil, err
	}

	root, err := l.fsRoot()
	if err != nil {
		return nil, err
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
	rename := func(staged string) error { return root.Rename(staged, name) }
	return writeAtomic(root, nil, name, mode, false, rename, write)
}

// writeObject is writeObjectContext for a write that no context ends.
func (l *Local) writeObject(root *os.Root, name, file string, mode os.FileMode, write func(io.Writer) error) error {
	return l.writeObjectContext(context.Background(), root, name, file, mode, write)
}

// writeObjectContext is writeFileAtomic for file, which is the object of the root
// relative name or its sidecar. The directory may not exist yet. Deleting an
// object prunes the directories it leaves empty, so the directory is created,
// and the temp file made in it, while holding off the prune of the store (see
// createObjectTemp). The caller has checked name with checkWriteName; the
// check runs again before the file gets its name. The object gets it from
// publishObject, which stops when ctx is done, the sidecar from a rename.
func (l *Local) writeObjectContext(ctx context.Context, root *os.Root, name, file string, mode os.FileMode, write func(io.Writer) error) error {
	publish := func(staged string) error {
		if file == name {
			return l.publishObject(ctx, root, staged, name)
		}
		if err := l.checkWriteName(root, name); err != nil {
			return err
		}
		return root.Rename(staged, file)
	}
	return writeAtomic(root, &l.pruneMu, file, mode, true, publish, write)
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
// with its name. With makeDirs it also creates dir, and returns the directories
// it made, parents first, also on an error. mu is held from the mkdir
// until the temp file exists, and a file in dir keeps a remove from pruning
// it, so within one store no prune can land in that window.
//
// Pruning by another process sharing the root takes no part in mu, so the
// ENOENT retry stays as a second line of defense. It is bounded by
// pruneRetryAttempts and so only makes losing the race unlikely: a writer
// that loses every round still fails. The store-level lock, not the retry, is
// what makes writers within one process safe.
func createObjectTemp(root *os.Root, mu *sync.RWMutex, dir string, makeDirs bool) (f *os.File, name string, created []string, err error) {
	for attempt := 1; ; attempt++ {
		release := holdDirs(mu)
		if makeDirs {
			made, err := mkdirAllPruneSafe(root, dir)
			created = recordMade(created, made)
			if err != nil {
				release()
				return nil, "", created, err
			}
		}
		tmp, name, err := createTemp(root, dir)
		release()
		if err == nil || !makeDirs || !errors.Is(err, fs.ErrNotExist) || attempt == pruneRetryAttempts {
			return tmp, name, created, err
		}
	}
}

// pruneRetryAttempts bounds how often a writer repeats a mkdir-then-create
// sequence that a prune by another process interrupted.
const pruneRetryAttempts = 100

// mkdirAllPruneSafe makes the directory dir and its missing parents, as
// Root.MkdirAll does, and survives a prune removing one of them while the path
// is being created. Within a store the caller excludes pruneEmptyDirs with
// holdDirs; this retry covers a prune by another process sharing the same
// root, which no in-process lock can order. Each retry follows a prune that has
// already completed, and the number of prunes is bounded by the deletes in
// flight, but the bound is not a guarantee. A caller still has to retry its own
// create step after this returns, since a prune can land between the two.
//
// It returns the directories it made itself, parents first, also on an error.
// Every directory is made by mkdirEach, which tells them from those of another
// writer, and never by Root.MkdirAll, which does not say what it made.
func mkdirAllPruneSafe(root *os.Root, dir string) (created []string, err error) {
	if dir == "." || dir == "" {
		return nil, nil
	}
	for attempt := 1; ; attempt++ {
		missing, err := missingDirs(root, dir)
		if err != nil || len(missing) == 0 {
			return created, err
		}
		made, err := mkdirEach(root, missing)
		created = recordMade(created, made)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return created, err
		}
		if err == nil && len(made) > 0 && made[len(made)-1] == dir {
			return created, nil
		}
		if attempt == pruneRetryAttempts {
			if err == nil {
				// The name is taken, and yet no directory is found under it: a
				// symbolic link to nothing, for one.
				err = &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.EEXIST}
			}
			return created, err
		}
	}
}

// recordMade adds the directories made, parents first, to those that an
// earlier attempt at the same path created. The first of made was missing, so
// what created holds from there down was pruned and is dropped. This way no
// directory is in the result twice, and parents stay first.
func recordMade(created, made []string) []string {
	if len(made) == 0 {
		return created
	}
	created = slices.DeleteFunc(created, func(d string) bool { return len(d) >= len(made[0]) })
	return append(created, made...)
}

// missingDirs returns the directories of the path dir that do not exist, dir
// itself first. A file in the way is an error, and so is a failed lookup.
func missingDirs(root *os.Root, dir string) (missing []string, err error) {
	for d := dir; d != "." && d != string(filepath.Separator); d = filepath.Dir(d) {
		info, err := root.Stat(d)
		if errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, d)
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			cause := syscall.ENOTDIR
			if d == dir {
				cause = syscall.EEXIST
			}
			return nil, &fs.PathError{Op: "mkdir", Path: d, Err: cause}
		}
		break
	}
	return missing, nil
}

// mkdirEach makes the directories dirs, given parents last, and returns those
// it made, parents first, also on an error. One that exists by now belongs to
// another writer and is passed over. Any other failure ends it.
func mkdirEach(root *os.Root, dirs []string) (created []string, err error) {
	for _, d := range slices.Backward(dirs) {
		err := root.Mkdir(d, 0750)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return created, err
		}
		created = append(created, d)
	}
	return created, nil
}

// writeAtomic stages the file name and calls publish with the staged name, which
// puts the file into place. An error of publish stops the write, and the staged
// file is removed.
func writeAtomic(root *os.Root, mu *sync.RWMutex, name string, mode os.FileMode, makeDirs bool, publish func(staged string) error, write func(io.Writer) error) error {
	tmpName, _, err := stageFile(root, mu, name, mode, makeDirs, write)
	if err != nil {
		return err
	}
	if err := publish(tmpName); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	return syncDir(root, filepath.Dir(name))
}

// stageFile writes a temporary file in the directory of name, with name's
// final mode and its contents on stable storage, and returns its name. The
// caller publishes or removes it. On an error no file is left and the returned
// name is empty. created are the directories it made, also on an error.
func stageFile(root *os.Root, mu *sync.RWMutex, name string, mode os.FileMode, makeDirs bool, write func(io.Writer) error) (stagedName string, created []string, err error) {
	// A target that is a symlink leading out of the root is refused.
	// Publishing would only replace the link, but the caller asked to
	// write through it, which the root forbids.
	if _, err := root.Stat(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", nil, err
	}

	tmp, tmpName, created, err := createObjectTemp(root, mu, filepath.Dir(name), makeDirs)
	if err != nil {
		return "", created, err
	}

	// Ensure the temp file is cleaned up unless it was staged completely.
	staged := false
	defer func() {
		if !staged {
			_ = tmp.Close()
			_ = root.Remove(tmpName)
		}
	}()

	if err := write(tmp); err != nil {
		return "", created, err
	}

	// Match the requested final permissions before publishing the file.
	if err := tmp.Chmod(mode); err != nil {
		return "", created, err
	}

	// Flush file contents to stable storage before publishing so the data is
	// durable, not just the directory entry.
	if err := tmp.Sync(); err != nil {
		return "", created, err
	}

	if err := tmp.Close(); err != nil {
		return "", created, err
	}
	staged = true
	return tmpName, created, nil
}

// syncDir fsyncs dir, so that a name published in it is durable.
func syncDir(root *os.Root, dir string) error {
	d, err := root.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// A concurrent delete removed the published file and pruned the now
		// empty directory; there is nothing left to make durable.
		return nil
	}
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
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
