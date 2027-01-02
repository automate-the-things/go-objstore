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
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/multipart"
	"github.com/jeremyhahn/go-objstore/internal/policyname"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// Compile-time check that Buckets satisfies the bucket capability.
var _ common.BucketManager = (*Buckets)(nil)

// settingBucketRoot names the directory whose subdirectories are the buckets.
const settingBucketRoot = "bucketRoot"

// Buckets emulates buckets over the filesystem: a bucket is a directory
// directly under the bucket root, and Bucket returns a Local rooted there. Each
// bucket has one such store, which every caller gets, until Close.
//
// The root is explicit because its parent, the alternative, could hold
// unrelated directories that would then be listed as buckets.
type Buckets struct {
	root     string
	dirMu    sync.Mutex
	dir      *os.Root          // root opened as an os.Root; bucket directories are reached only through it (see openDir)
	realRoot string            // absolute name without symbolic links that root had when dir was opened
	store    *heldStore        // the directory store beside the buckets; nil means there is none
	settings map[string]string // settings handed to each bucket's Local
	now      func() time.Time  // handed to each bucket; nil means time.Now

	// storesMu guards the two fields below it. It is not held while a store is
	// opened.
	storesMu   sync.Mutex
	stores     map[string]*bucketStore // the store of each bucket opened so far, by bucket name
	encrypters common.EncrypterFactory // handed to each bucket; nil means no encryption at rest

	// bucketMu holds a lock per bucket name. It is held while the store of the
	// bucket is looked up or opened, and while the bucket is deleted.
	bucketMu keyLocks

	// The scheduled pass over the buckets, see runLifecycle. Both are nil when
	// the runLifecycle setting is off, and neither changes after NewBuckets.
	lifecycleCancel context.CancelFunc // stops the pass
	lifecycleDone   chan struct{}      // closed when its goroutine has ended

	// lifecyclePassHook, when set, is called after each scheduled pass over
	// the buckets. It lets tests observe a pass instead of sleeping for one.
	lifecyclePassHook atomic.Pointer[func()]
}

// bucketStore is the one store of a bucket.
type bucketStore struct {
	store *Local
	dir   *os.Root // the directory the store was opened on
}

// close ends the store. Its root stays in place, closed, so a caller that still
// uses the store gets os.ErrClosed. After Local.Close such a call would open the
// directory again by its name, where another bucket, or a link, can be by then.
func (s *bucketStore) close() {
	s.store.stopLifecycle()
	s.store.setHold(nil)
	_ = s.dir.Close()
}

// SetAtRestEncrypterFactory sets the factory that encrypts the objects and
// multipart parts of every bucket handed out afterwards, as it does for a
// single Local. Each bucket gets a new store for it. A store handed out before
// stays open and keeps the factory it has. Policies that only its in-memory
// manager holds are not in the new store.
func (b *Buckets) SetAtRestEncrypterFactory(factory common.EncrypterFactory) {
	b.storesMu.Lock()
	defer b.storesMu.Unlock()
	b.encrypters = factory
	b.stores = nil
}

// Close stops the scheduled lifecycle pass, waits until the one under way has
// ended, and then closes the stores of the buckets and the bucket root. A caller
// that still uses such a store gets os.ErrClosed. It is safe to call Close more
// than once. A later call of Bucket opens a new store, for another Close to
// close, and no pass runs in it. The pass waits for its current call of an
// archive destination, so that may not call Close.
func (b *Buckets) Close() {
	if b.lifecycleCancel != nil {
		b.lifecycleCancel()
		<-b.lifecycleDone
	}

	b.storesMu.Lock()
	stores := b.stores
	b.stores = nil
	b.storesMu.Unlock()
	for _, s := range stores {
		s.close()
	}

	b.dirMu.Lock()
	defer b.dirMu.Unlock()
	if b.dir != nil {
		_ = b.dir.Close()
		b.dir = nil
	}
}

// NewBuckets returns a bucket manager for the settings. The bucketRoot
// setting is required; the multipartExpiry setting and the settings that
// configure a Local, other than path, runLifecycle and holdStore, apply to every
// bucket. With runLifecycle "true" one scheduled pass every lifecycleInterval
// applies the policies of each bucket, until Close. When the path
// setting names a directory, that is the directory store beside the buckets.
// A bucket root that overlaps it is an error, and nothing is created for it.
// The same holds for a root that replaces the first one later.
func NewBuckets(settings map[string]string) (*Buckets, error) {
	root := settings[settingBucketRoot]
	if root == "" {
		return nil, common.ErrBucketRootNotSet
	}
	if _, err := multipart.ParseExpiry(settings); err != nil {
		return nil, err
	}
	interval, err := parseLifecycleInterval(settings)
	if err != nil {
		return nil, err
	}
	store, err := holdStore(settings["path"])
	if err != nil {
		return nil, err
	}

	child := make(map[string]string, len(settings))
	for k, v := range settings {
		child[k] = v
	}
	delete(child, settingBucketRoot)
	delete(child, "path")
	// The store of a bucket runs no background goroutine of its own: one pass
	// goes over all of them.
	delete(child, "runLifecycle")
	// It takes no hold on the bucket's directory either.
	delete(child, settingHoldStore)
	b := &Buckets{root: root, store: store, settings: child}
	if _, err := b.openDir(true); err != nil {
		return nil, err
	}
	if settings["runLifecycle"] == "true" {
		ctx, cancel := context.WithCancel(context.Background())
		b.lifecycleCancel, b.lifecycleDone = cancel, make(chan struct{})
		go func() {
			defer close(b.lifecycleDone)
			b.runLifecycle(ctx, interval)
		}()
	}
	return b, nil
}

// runLifecycle runs a lifecycle pass over the buckets every interval until ctx
// is done. One goroutine runs them all, so no two passes overlap.
func (b *Buckets) runLifecycle(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.processLifecycle(ctx)
			if hook := b.lifecyclePassHook.Load(); hook != nil {
				(*hook)()
			}
		}
	}
}

// processLifecycle runs one lifecycle pass in each bucket there is now, in the
// order of their names and in the store that Bucket returns. A bucket that does
// not open, for example because its policy file is damaged, is logged and left
// out, and the pass goes on with the others.
func (b *Buckets) processLifecycle(ctx context.Context) {
	buckets, err := b.ListBuckets(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "lifecycle: listing the buckets failed, no policy was applied", "error", err)
		}
		return
	}
	for _, bucket := range buckets {
		l, err := b.openBucket(ctx, bucket.Name)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, common.ErrBucketNotFound):
			// Deleted since the buckets were listed.
		case err != nil:
			slog.ErrorContext(ctx, "lifecycle: bucket not opened, its policies were not applied", "bucket", bucket.Name, "error", err)
		default:
			l.processLifecycle(ctx)
		}
	}
}

// heldStore is the directory of the path setting as it was when the buckets
// were opened. The store keeps that directory open, so a link that leads
// elsewhere later does not change where the store is.
type heldStore struct {
	dir  string      // absolute name without symbolic links
	info fs.FileInfo // tells the directory from another one under that name; nil when it did not exist
}

// holdStore returns the directory store at path, nil when path is empty. The
// directory does not have to exist: another manager may make it later.
func holdStore(path string) (*heldStore, error) {
	if path == "" {
		return nil, nil
	}
	dir, err := realDir(path)
	if err != nil {
		return nil, fmt.Errorf("resolving the path setting: %w", err)
	}
	// Opened, because the result of os.Stat may look the directory up by its
	// name again when it is compared.
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return &heldStore{dir: dir}, nil
	}
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err := errors.Join(err, root.Close()); err != nil {
		return nil, err
	}
	return &heldStore{dir: dir, info: info}, nil
}

// requireApart returns an error when a bucket below bucketRoot and the store
// would hold each other's files, and when the store is no longer where it was,
// because then nothing tells which directories it is in.
func (s *heldStore) requireApart(bucketRoot string) error {
	if s == nil {
		return nil
	}
	if s.info != nil {
		info, err := os.Stat(s.dir)
		if err != nil || !os.SameFile(info, s.info) {
			return fmt.Errorf("%w: the directory %q of the path setting was moved or replaced, so %s %q is not opened",
				common.ErrUnavailable, s.dir, settingBucketRoot, bucketRoot)
		}
	}
	return requireApart(s.dir, bucketRoot)
}

// requireApart returns an error when the directory store of the path setting
// and a bucket below bucketRoot would hold each other's files. The policies of
// the store would then act on the objects of buckets, under the locks of the
// store, which the writers of a bucket do not take. The real directories are
// compared, so a link or a relative path hides nothing. Neither has to exist.
func requireApart(store, bucketRoot string) error {
	storeDir, err := realDir(store)
	if err != nil {
		return fmt.Errorf("resolving the path setting: %w", err)
	}
	rootDir, err := realDir(bucketRoot)
	if err != nil {
		return fmt.Errorf("resolving the %s setting: %w", settingBucketRoot, err)
	}
	if _, within := childToward(storeDir, rootDir); within {
		return fmt.Errorf("%w: %s %q is the directory of the path setting %q or below it",
			common.ErrInvalidArgument, settingBucketRoot, bucketRoot, store)
	}
	if child, within := childToward(rootDir, storeDir); within && isBucketDir(rootDir, child) {
		return fmt.Errorf("%w: the path setting %q is in the bucket %q of %s %q",
			common.ErrInvalidArgument, store, child, settingBucketRoot, bucketRoot)
	}
	return nil
}

// childToward reports whether dir is below top or is top itself, and returns
// the name of the directory in top that leads to dir, empty when dir is top.
func childToward(top, dir string) (child string, within bool) {
	for {
		if sameDir(top, dir) {
			return child, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		child, dir = filepath.Base(dir), parent
	}
}

// isBucketDir reports whether the directory child of the bucket root is one
// that a bucket name leads to. A file system that ignores case finds a name with
// upper-case letters under the lower-case name, which can be that of a bucket.
func isBucketDir(root, child string) bool {
	if common.ValidateBucketName(child) == nil {
		return true
	}
	lower := strings.ToLower(child)
	return common.ValidateBucketName(lower) == nil && sameDir(filepath.Join(root, lower), filepath.Join(root, child))
}

// sameDir reports whether two names are equal or lead to one directory.
func sameDir(a, b string) bool {
	if a == b {
		return true
	}
	infoA, err := os.Stat(a)
	if err != nil {
		return false
	}
	infoB, err := os.Stat(b)
	return err == nil && os.SameFile(infoA, infoB)
}

// realDir returns the absolute name of dir without symbolic links. The part of
// dir that does not exist yet is taken as it is.
func realDir(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		// The working directory may be known by a name with links, and
		// filepath.Abs would take a ".." after one as text.
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		if wd, err = filepath.EvalSymlinks(wd); err != nil {
			return "", err
		}
		if filepath.VolumeName(dir) == "" && !os.IsPathSeparator(dir[0]) {
			dir = wd + string(filepath.Separator) + dir
		} else if dir, err = filepath.Abs(dir); err != nil {
			return "", err
		}
	}
	rest := ""
	for {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(real, rest), nil
		}
		// filepath.Split, unlike filepath.Dir, leaves a ".." in what stays.
		parent, name := filepath.Split(strings.TrimRight(dir, string(filepath.Separator)))
		if !errors.Is(err, fs.ErrNotExist) || parent == dir {
			return "", err
		}
		dir, rest = parent, filepath.Join(name, rest)
	}
}

func (b *Buckets) bucketPath(name string) string {
	return filepath.Join(b.root, name)
}

// CreateBucket creates an empty bucket.
func (b *Buckets) CreateBucket(ctx context.Context, name string) error {
	if err := common.ValidateBucketName(name); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := b.openDir(true)
	if err != nil {
		return err
	}
	err = dir.Mkdir(name, 0750)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: %s", common.ErrBucketAlreadyExists, name)
	}
	if err != nil {
		return err
	}
	if err := syncChain(dir, []string{".", name}, 1); err != nil {
		// The bucket may not survive a power failure, so there is none.
		_ = dir.Remove(name)
		return err
	}
	return nil
}

// DeleteBucket removes an empty bucket. A bucket that holds objects or
// uploads in progress, or for which lifecycle policies were saved, is not empty.
// One whose store lock, archive lock or policy file lock is held, because an
// object is being published, expired or archived or the policies are being read
// or saved, or whose directory a server holds as its store, is in use: the error
// wraps common.ErrUnavailable. The store of a bucket that was removed is closed,
// and a caller that still uses it gets os.ErrClosed.
func (b *Buckets) DeleteBucket(ctx context.Context, name string) error {
	if err := common.ValidateBucketName(name); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := b.openDir(false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s", common.ErrBucketNotFound, name)
		}
		return err
	}
	// No store is opened on a bucket that is half removed.
	unlock, err := b.bucketMu.lockCtx(ctx, name)
	if err != nil {
		return err
	}
	defer unlock()
	if err := requireDir(dir, name); err != nil {
		return err
	}

	// Directories that held objects, and the staging directory once its
	// uploads are gone, are left behind empty. Only those go: os.Remove
	// refuses a directory that still holds an object, a sidecar or an upload.
	removeEmptyDirs(dir, name)
	locks, err := policyLocks(dir, name)
	if err != nil {
		return err
	}
	release, err := lockPoliciesToRemove(dir, name, locks)
	if err != nil {
		return err
	}
	err = removeStoreLock(dir, name, locks)
	release()
	if err != nil {
		return err
	}
	// The lock file of a policy file with a name of its own had a directory.
	removeEmptyDirs(dir, name)
	if err := dir.Remove(name); err != nil {
		if entries, rerr := fs.ReadDir(dir.FS(), name); rerr == nil && len(entries) > 0 {
			return fmt.Errorf("%w: %s", common.ErrBucketNotEmpty, name)
		}
		return err
	}
	if held := b.dropStore(name); held != nil {
		held.close()
	}
	return nil
}

// policyLockName returns the name of the lock file of policyFile.
func policyLockName(policyFile string) string {
	return policyname.Lock(common.TempFilePrefix, policyFile)
}

// policyLocks returns the names, in the bucket directory dir below root, of the
// lock files that policy managers left there. Listing the policies makes one,
// also under a policy file name the settings had before, so the files are looked
// for and not derived from the settings. See isPolicyLock for what counts.
func policyLocks(root *os.Root, dir string) ([]string, error) {
	var names []string
	add := func(name string, info fs.FileInfo) {
		if isPolicyLock(name, info) {
			names = append(names, filepath.FromSlash(name))
		}
	}

	name := filepath.ToSlash(policyLockName(common.LifecyclePolicyFile))
	info, err := root.Lstat(filepath.Join(dir, filepath.FromSlash(name)))
	if err == nil {
		add(name, info)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	// Every other policy file is below one reserved directory. A symbolic link
	// in its place could lead to the locks of another bucket.
	anyFile, err := common.PolicyFileName("any")
	if err != nil {
		return nil, err
	}
	policyDir := path.Dir(anyFile)
	info, err = root.Lstat(filepath.Join(dir, filepath.FromSlash(policyDir)))
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return names, nil
	}
	if err != nil {
		return nil, err
	}
	bucket := filepath.ToSlash(dir)
	err = fs.WalkDir(root.FS(), path.Join(bucket, policyDir), func(file string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			info, err = e.Info()
			if err == nil {
				add(strings.TrimPrefix(file, bucket+"/"), info)
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed since the directory was read
		}
		return err
	})
	return names, err
}

// isPolicyLock reports whether the file name, slash-separated and relative to
// the store's root, is certainly the lock file of a policy file: an empty
// regular file, as every lock file is, with the very name the lock of a valid
// policy file has. No object key can have such a name.
func isPolicyLock(name string, info fs.FileInfo) bool {
	if !info.Mode().IsRegular() || info.Size() != 0 {
		return false
	}
	base, ok := strings.CutPrefix(path.Base(name), common.TempFilePrefix)
	if !ok {
		return false
	}
	policyFile, err := common.PolicyFileName(path.Join(path.Dir(name), strings.TrimSuffix(base, path.Ext(base))))
	return err == nil && filepath.ToSlash(policyLockName(policyFile)) == name
}

// removeEmptyDirs removes the directories below dir that hold nothing, deepest
// first. dir itself stays.
func removeEmptyDirs(root *os.Root, dir string) {
	entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(dir))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sub := filepath.Join(dir, e.Name())
		removeEmptyDirs(root, sub)
		_ = root.Remove(sub) // fails, as wanted, while the directory holds anything
	}
}

// ListBuckets returns the buckets under the root, sorted by name. The
// creation time is the modification time of the bucket's directory, because
// the filesystem interface offers no portable birth time.
func (b *Buckets) ListBuckets(ctx context.Context) ([]common.BucketInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := b.openDir(false)
	if errors.Is(err, fs.ErrNotExist) {
		return []common.BucketInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []common.BucketInfo{}, nil
		}
		return nil, err
	}
	out := make([]common.BucketInfo, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || common.ValidateBucketName(e.Name()) != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, common.BucketInfo{Name: e.Name(), Created: info.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Bucket returns the Storage bound to the named bucket. Every call returns the
// same store, so its callers share the locks of the keys and the policies. It is
// not for the caller to close: Close does that. A new store takes its place when
// it was closed all the same, and when another directory has the bucket's name.
func (b *Buckets) Bucket(ctx context.Context, name string) (common.Storage, error) {
	l, err := b.openBucket(ctx, name)
	if err != nil {
		return nil, err
	}
	return l, nil
}

// openBucket returns the one store of the named bucket and opens it on first
// use.
func (b *Buckets) openBucket(ctx context.Context, name string) (*Local, error) {
	if err := common.ValidateBucketName(name); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := b.openDir(false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", common.ErrBucketNotFound, name)
		}
		return nil, err
	}
	if err := requireDir(root, name); err != nil {
		return nil, err
	}
	// The call that made the bucket may still be at work, or its process may
	// have stopped in it.
	if err := syncDirsAbove(root, name); err != nil {
		return nil, err
	}

	unlock, err := b.bucketMu.lockCtx(ctx, name)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if l := b.heldBucket(root, name); l != nil {
		return l, nil
	}

	settings := make(map[string]string, len(b.settings)+1)
	for k, v := range b.settings {
		settings[k] = v
	}
	settings["path"] = b.bucketPath(name)
	// The bucket's store is rooted in the bucket directory opened through
	// the bucket root, so a bucket directory swapped for a symlink cannot
	// lead the store outside the bucket root.
	dir, err := root.OpenRoot(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", common.ErrBucketNotFound, name)
		}
		return nil, err
	}
	l := &Local{lifecycleManager: NewLifecycleManager()}
	if err := l.configure(settings, dir); err != nil {
		_ = dir.Close()
		return nil, err
	}
	l.now = b.now
	b.storesMu.Lock()
	defer b.storesMu.Unlock()
	l.atRestEncrypterFactory = b.encrypters
	if b.stores == nil {
		b.stores = make(map[string]*bucketStore)
	}
	// A store that is replaced stays open, as in openDir.
	b.stores[name] = &bucketStore{store: l, dir: dir}
	return l, nil
}

// heldBucket returns the store held for the named bucket. It returns nil when
// there is none, when that store was closed, and when its directory is not the
// one that has the name in root now.
func (b *Buckets) heldBucket(root *os.Root, name string) *Local {
	b.storesMu.Lock()
	s := b.stores[name]
	b.storesMu.Unlock()
	if s == nil {
		return nil
	}
	held, herr := s.dir.Stat(".")
	cur, cerr := root.Lstat(name)
	if herr != nil || cerr != nil || !os.SameFile(held, cur) {
		return nil
	}
	return s.store
}

// dropStore takes the store of the named bucket out of those held and returns
// it, nil when there is none.
func (b *Buckets) dropStore(name string) *bucketStore {
	b.storesMu.Lock()
	defer b.storesMu.Unlock()
	s := b.stores[name]
	delete(b.stores, name)
	return s
}

// openDir returns the bucket root as an os.Root. The handle held in b.dir is
// reused while it still names the directory at b.root. At first, and once that
// directory has been moved, removed or replaced, the path is opened, after creating it
// when create is set, so the buckets follow the root rather than a directory
// that is gone. The new directory is used only when it does not overlap the
// directory store beside the buckets, and nothing is created in that store. A
// handle that is replaced stays open: a call still using it must not see it
// closed under it.
func (b *Buckets) openDir(create bool) (*os.Root, error) {
	b.dirMu.Lock()
	defer b.dirMu.Unlock()
	if b.dir != nil {
		held, herr := b.dir.Stat(".")
		cur, cerr := os.Stat(b.root)
		if herr == nil && cerr == nil && os.SameFile(held, cur) {
			// The directory may have been moved into the store, with a link
			// left in its place.
			if real, err := realDir(b.root); err == nil && real == b.realRoot {
				return b.dir, nil
			}
		}
	}
	if create {
		if err := b.store.requireApart(b.root); err != nil {
			return nil, err
		}
		if err := makeRootDir(b.root); err != nil {
			return nil, err
		}
	}
	dir, err := os.OpenRoot(b.root)
	if err != nil {
		return nil, err
	}
	real, err := realOpened(dir, b.root)
	if err == nil {
		err = b.store.requireApart(real)
	}
	if err == nil && !create {
		// Another process made this root, and may have stopped before it was
		// durable.
		err = syncDirsAbove(osTree{}, real)
	}
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	b.dir, b.realRoot = dir, real
	return dir, nil
}

// realOpened returns the absolute name without symbolic links of dir, which was
// opened under name. It is an error when name leads elsewhere by now.
func realOpened(dir *os.Root, name string) (string, error) {
	real, err := realDir(name)
	if err != nil {
		return "", err
	}
	opened, err := dir.Stat(".")
	if err != nil {
		return "", err
	}
	info, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !os.SameFile(opened, info) {
		return "", fmt.Errorf("%w: %s %q was replaced while it was opened", common.ErrUnavailable, settingBucketRoot, name)
	}
	return real, nil
}

// requireDir reports ErrBucketNotFound unless the bucket is a directory.
func requireDir(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s", common.ErrBucketNotFound, name)
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s", common.ErrBucketNotFound, name)
	}
	return nil
}

// Compile-time check that Local satisfies the bucket capability.
var _ common.BucketManager = (*Local)(nil)

// bucketManager returns the buckets configured by the bucketRoot setting.
func (l *Local) bucketManager() (*Buckets, error) {
	if l.buckets == nil {
		return nil, common.ErrBucketRootNotSet
	}
	return l.buckets, nil
}

// CreateBucket creates a bucket under the bucketRoot setting.
func (l *Local) CreateBucket(ctx context.Context, name string) error {
	b, err := l.bucketManager()
	if err != nil {
		return err
	}
	return b.CreateBucket(ctx, name)
}

// DeleteBucket removes an empty bucket under the bucketRoot setting.
func (l *Local) DeleteBucket(ctx context.Context, name string) error {
	b, err := l.bucketManager()
	if err != nil {
		return err
	}
	return b.DeleteBucket(ctx, name)
}

// ListBuckets returns the buckets under the bucketRoot setting.
func (l *Local) ListBuckets(ctx context.Context) ([]common.BucketInfo, error) {
	b, err := l.bucketManager()
	if err != nil {
		return nil, err
	}
	return b.ListBuckets(ctx)
}

// Bucket returns the Storage bound to a bucket under the bucketRoot setting.
func (l *Local) Bucket(ctx context.Context, name string) (common.Storage, error) {
	b, err := l.bucketManager()
	if err != nil {
		return nil, err
	}
	return b.Bucket(ctx, name)
}
