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

package storagefs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	// metadataPrefix is the prefix used for storing file metadata
	metadataPrefix = ".meta/"
	// dirMarker is the file name used to mark directories. The metadata of a
	// directory has the same name, below metadataPrefix and the directory.
	dirMarker = ".dir"
)

var (
	// ErrIsDirectory indicates the path is a directory
	ErrIsDirectory = errors.New("is a directory")
	// ErrNotDirectory indicates the path is not a directory
	ErrNotDirectory = errors.New("not a directory")
)

// fileMetadata represents metadata stored for each file/directory
// This is used internally and for the File implementation
type fileMetadata struct {
	Name    string      `json:"name"`
	Size    int64       `json:"size"`
	Mode    os.FileMode `json:"mode"`
	ModTime time.Time   `json:"modTime"`
	IsDir   bool        `json:"isDir"`
}

// StorageFS wraps a common.Storage interface to provide filesystem semantics.
// It implements the Fs interface for file operations over object storage.
type StorageFS struct {
	storage common.Storage
}

// New creates a new StorageFS instance wrapping the given storage backend.
func New(storage common.Storage) *StorageFS {
	return &StorageFS{
		storage: storage,
	}
}

// Name returns the name of the filesystem.
func (fs *StorageFS) Name() string {
	return "StorageFS"
}

// Create creates a file in the filesystem, returning the file and an error, if any.
func (fs *StorageFS) Create(name string) (File, error) {
	return fs.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0666)
}

// Mkdir creates a directory in the filesystem.
func (fs *StorageFS) Mkdir(name string, perm os.FileMode) error {
	name = normalizePath(name)

	// Check if directory already exists
	if exists, _ := fs.dirExists(name); exists {
		return os.ErrExist
	}

	// Create directory marker
	markerKey := path.Join(name, dirMarker)
	if err := fs.storage.Put(markerKey, bytes.NewReader([]byte{})); err != nil {
		return err
	}

	// Create and store metadata
	meta := fileMetadata{
		Name:    path.Base(name),
		Size:    0,
		Mode:    os.ModeDir | perm,
		ModTime: time.Now(),
		IsDir:   true,
	}
	if err := fs.putMetadataInternal(name, meta); err != nil {
		// Try to clean up the marker
		_ = fs.storage.Delete(markerKey)
		return err
	}

	return nil
}

// MkdirAll creates a directory path and all parents that do not exist yet.
func (fs *StorageFS) MkdirAll(name string, perm os.FileMode) error {
	name = normalizePath(name)

	// Split path into components
	parts := splitPath(name)
	currentPath := ""

	for _, part := range parts {
		if currentPath == "" {
			currentPath = part
		} else {
			currentPath = path.Join(currentPath, part)
		}
		if exists, _ := fs.dirExists(currentPath); exists {
			continue
		}

		// Create the directory
		if err := fs.Mkdir(currentPath, perm); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}

	return nil
}

// Open opens a file, returning the file and an error, if any.
func (fs *StorageFS) Open(name string) (File, error) {
	return fs.OpenFile(name, os.O_RDONLY, 0)
}

// OpenFile opens a file with the specified flag and perm.
func (fs *StorageFS) OpenFile(name string, flag int, perm os.FileMode) (File, error) {
	return newStorageFile(fs, name, flag, perm)
}

// Remove removes a file or directory from the filesystem.
func (fs *StorageFS) Remove(name string) error {
	name = normalizePath(name)

	// Check if it's a directory
	if exists, _ := fs.dirExists(name); exists {
		// Remove directory marker
		markerKey := path.Join(name, dirMarker)
		if err := fs.storage.Delete(markerKey); err != nil {
			return err
		}

		// Remove metadata
		if err := fs.deleteDirMetadata(name); err != nil {
			return err
		}

		return nil
	}

	// Check if it's a file
	if exists, _ := fs.fileExists(name); exists {
		// Remove file data
		if err := fs.storage.Delete(name); err != nil {
			return err
		}

		// Remove metadata
		if err := fs.deleteMetadata(name); err != nil {
			return err
		}

		return nil
	}

	return os.ErrNotExist
}

// RemoveAll removes the object name, every object below name/ and their
// metadata. It tries every object and returns the first error. A missing path
// is not an error. The root is refused with os.ErrInvalid.
func (fs *StorageFS) RemoveAll(name string) error {
	name = normalizePath(name)
	if name == "." {
		return os.ErrInvalid
	}

	firstErr := fs.removeTree(name)
	if err := fs.removeTree(metadataPrefix + name); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// Rename renames (moves) oldpath to newpath.
func (fs *StorageFS) Rename(oldpath, newpath string) error {
	oldpath = normalizePath(oldpath)
	newpath = normalizePath(newpath)

	// Check if source exists
	isDir := false
	if exists, _ := fs.dirExists(oldpath); exists {
		isDir = true
	} else if exists, _ := fs.fileExists(oldpath); !exists {
		return os.ErrNotExist
	}

	if oldpath == newpath {
		return nil
	}
	// The root is not a key prefix, and a directory cannot move into itself.
	if oldpath == "." || newpath == "." || (isDir && strings.HasPrefix(newpath, oldpath+"/")) {
		return os.ErrInvalid
	}

	// Get metadata
	meta, err := fs.getMetadataInternal(oldpath)
	if err != nil {
		return err
	}

	// Update the name in metadata
	meta.Name = path.Base(newpath)

	if isDir {
		return fs.renameDir(oldpath, newpath, meta)
	}

	// Copy the data and the metadata before anything old is deleted. The new
	// object is never deleted on an error: a delete that reports an error can
	// still have removed the old object, and then the new one is the only copy.
	if err := fs.copyObject(oldpath, newpath); err != nil {
		return err
	}
	if err := fs.putMetadataInternal(newpath, meta); err != nil {
		return err
	}
	if err := fs.storage.Delete(oldpath); err != nil {
		return err
	}
	return fs.deleteMetadata(oldpath)
}

// Stat returns a FileInfo describing the named file.
func (fs *StorageFS) Stat(name string) (os.FileInfo, error) {
	name = normalizePath(name)

	// Try to get metadata
	meta, err := fs.getMetadataInternal(name)
	if err != nil {
		// If metadata doesn't exist, check if the resource exists
		if exists, _ := fs.dirExists(name); exists {
			// Directory exists but no metadata - create default
			return NewFileInfo(path.Base(name), 0, os.ModeDir|0755, time.Now(), true), nil
		}
		if exists, _ := fs.fileExists(name); exists {
			// File exists but no metadata - create default
			return NewFileInfo(path.Base(name), 0, 0644, time.Now(), false), nil
		}
		return nil, os.ErrNotExist
	}

	return &FileInfo{
		name:    meta.Name,
		size:    meta.Size,
		mode:    meta.Mode,
		modTime: meta.ModTime,
		isDir:   meta.IsDir,
	}, nil
}

// Chmod changes the mode of the named file to mode.
func (fs *StorageFS) Chmod(name string, mode os.FileMode) error {
	name = normalizePath(name)

	// Get current metadata
	meta, err := fs.getMetadataInternal(name)
	if err != nil {
		return err
	}

	// Update mode
	meta.Mode = mode
	if meta.IsDir {
		meta.Mode |= os.ModeDir
	}

	// Save metadata
	return fs.putMetadataInternal(name, meta)
}

// Chown changes the owner and group of the named file.
// Not supported by StorageFS.
func (fs *StorageFS) Chown(name string, uid, gid int) error {
	return os.ErrInvalid
}

// Chtimes changes the access and modification times of the named file.
func (fs *StorageFS) Chtimes(name string, atime time.Time, mtime time.Time) error {
	name = normalizePath(name)

	// Get current metadata
	meta, err := fs.getMetadataInternal(name)
	if err != nil {
		return err
	}

	// Update modification time (we don't track access time separately)
	meta.ModTime = mtime

	// Save metadata
	return fs.putMetadataInternal(name, meta)
}

// Helper functions

// normalizePath cleans and normalizes a path for consistent storage.
func normalizePath(p string) string {
	if p == "" || p == "/" {
		return "."
	}

	// Replace backslashes with forward slashes
	p = strings.ReplaceAll(p, "\\", "/")

	// Clean the path
	p = path.Clean(p)

	// Remove leading slash
	p = strings.TrimPrefix(p, "/")

	// If we end up with empty string or ".", keep "."
	if p == "" {
		return "."
	}

	return p
}

// isDir checks if a path should be treated as a directory based on its name.
func isDir(p string) bool {
	if p == "" || p == "." || p == "/" {
		return true
	}
	return strings.HasSuffix(p, "/")
}

// splitPath splits a path into its components.
func splitPath(p string) []string {
	if p == "" || p == "." {
		return []string{}
	}

	parts := strings.Split(p, "/")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" && part != "." {
			result = append(result, part)
		}
	}
	return result
}

// putMetadata stores file metadata (using FileInfo type)
func (fs *StorageFS) putMetadata(name string, info *FileInfo) error {
	meta := fileMetadata{
		Name:    info.name,
		Size:    info.size,
		Mode:    info.mode,
		ModTime: info.modTime,
		IsDir:   info.isDir,
	}
	return fs.putMetadataInternal(name, meta)
}

// dirMetadataKey returns the key that holds the metadata of the directory name.
// It is below the name, so a file store can also keep the metadata of the
// files in the directory there. Older versions used metadataPrefix + name.
func dirMetadataKey(name string) string {
	return path.Join(metadataPrefix, name, dirMarker)
}

// isMissing reports whether err says that a key does not exist. A file store
// returns ENOTDIR when a parent of the key is a file, so the key cannot exist.
func isMissing(err error) bool {
	return isNotFoundError(err) || errors.Is(err, common.ErrKeyNotFound) || errors.Is(err, syscall.ENOTDIR)
}

// putMetadataInternal stores file metadata in the storage backend.
func (fs *StorageFS) putMetadataInternal(name string, meta fileMetadata) error {
	data, err := json.Marshal(meta)
	if err != nil {
		return err
	}

	if !meta.IsDir {
		metaKey := metadataPrefix + name
		return fs.withParentsMoved(metaKey, func() error {
			return fs.storage.Put(metaKey, bytes.NewReader(data))
		})
	}
	return fs.withParentsMoved(dirMetadataKey(name), func() error {
		old, err := fs.readOldDirMetadata(name)
		if err != nil {
			return err
		}
		return fs.writeDirMetadata(name, data, old)
	})
}

// withParentsMoved calls write, which stores the metadata object metaKey. When
// the store reports that a parent of metaKey is a file, that file is the
// metadata of a directory at its old key: it moves to the new key and write
// runs again.
func (fs *StorageFS) withParentsMoved(metaKey string, write func() error) error {
	err := write()
	if !errors.Is(err, syscall.ENOTDIR) {
		return err
	}

	// From the top down: a parent can only be written once its own parents
	// are directories.
	name := strings.TrimPrefix(metaKey, metadataPrefix)
	for i, c := range name {
		if c != '/' {
			continue
		}
		parent := name[:i]
		old, err := fs.readOldDirMetadata(parent)
		if err != nil {
			return err
		}
		var meta fileMetadata
		if old == nil || json.Unmarshal(old, &meta) != nil || !meta.IsDir {
			continue
		}
		if err := fs.writeDirMetadata(parent, old, old); err != nil {
			return err
		}
	}
	return write()
}

// readOldDirMetadata returns the object at the old metadata key of the
// directory name, or nil when there is none.
func (fs *StorageFS) readOldDirMetadata(name string) ([]byte, error) {
	data, err := fs.storage.Get(metadataPrefix + name)
	if err == nil {
		defer func() { _ = data.Close() }()
		var buf []byte
		if buf, err = io.ReadAll(data); err == nil {
			return buf, nil
		}
	}
	// A file store opens the directory that holds the new key.
	if isMissing(err) || errors.Is(err, syscall.EISDIR) {
		return nil, nil
	}
	return nil, err
}

// writeDirMetadata stores data as the metadata of the directory name. old is
// the object at the old key, or nil. It is deleted first, because a file store
// cannot create the new key below it, and it is put back on an error.
func (fs *StorageFS) writeDirMetadata(name string, data, old []byte) error {
	oldKey := metadataPrefix + name
	if old != nil {
		if err := fs.storage.Delete(oldKey); err != nil && !isMissing(err) {
			// A delete that reports an error can still have removed the object.
			_ = fs.storage.Put(oldKey, bytes.NewReader(old)) // #nosec G104 -- Best effort, the first error is returned
			return err
		}
	}

	err := fs.storage.Put(dirMetadataKey(name), bytes.NewReader(data))
	if err != nil && old != nil {
		// The failed Put can leave an empty directory at the old key.
		_ = fs.storage.Delete(oldKey)                    // #nosec G104 -- Best effort, the first error is returned
		_ = fs.storage.Put(oldKey, bytes.NewReader(old)) // #nosec G104 -- Best effort, the first error is returned
	}
	return err
}

// getMetadata retrieves the metadata of a file (returning FileInfo type)
func (fs *StorageFS) getMetadata(name string) (*FileInfo, error) {
	meta, err := fs.readMetadata(metadataPrefix + name)
	if err != nil {
		return nil, err
	}

	return &FileInfo{
		name:    meta.Name,
		size:    meta.Size,
		mode:    meta.Mode,
		modTime: meta.ModTime,
		isDir:   meta.IsDir,
	}, nil
}

// getMetadataInternal retrieves the metadata of a directory or a file. The key
// metadataPrefix + name holds the metadata of a file, or of a directory that an
// older version wrote. It is read only when the directory key does not exist.
func (fs *StorageFS) getMetadataInternal(name string) (fileMetadata, error) {
	meta, dirErr := fs.readMetadata(dirMetadataKey(name))
	if dirErr == nil || !isMissing(dirErr) {
		return meta, dirErr
	}

	meta, err := fs.readMetadata(metadataPrefix + name)
	if errors.Is(err, syscall.EISDIR) {
		// A file store has only the metadata of the entries below name.
		return fileMetadata{}, dirErr
	}
	return meta, err
}

// readMetadata reads and decodes the metadata object at metaKey.
func (fs *StorageFS) readMetadata(metaKey string) (fileMetadata, error) {
	data, err := fs.storage.Get(metaKey)
	if err != nil {
		return fileMetadata{}, err
	}
	defer func() { _ = data.Close() }()

	buf, err := io.ReadAll(data)
	if err != nil {
		return fileMetadata{}, err
	}

	var meta fileMetadata
	if err := json.Unmarshal(buf, &meta); err != nil {
		return fileMetadata{}, err
	}

	return meta, nil
}

// deleteMetadata removes file metadata from the storage backend.
func (fs *StorageFS) deleteMetadata(name string) error {
	metaKey := metadataPrefix + name
	if err := fs.storage.Delete(metaKey); err != nil {
		return err
	}
	return nil
}

// deleteDirMetadata removes the metadata of the directory name at both keys.
// The metadata of the entries below name stays.
func (fs *StorageFS) deleteDirMetadata(name string) error {
	if err := fs.deleteIfExists(dirMetadataKey(name)); err != nil {
		return err
	}
	old, err := fs.readOldDirMetadata(name)
	if err != nil || old == nil {
		return err
	}
	return fs.deleteIfExists(metadataPrefix + name)
}

// deleteIfExists deletes the object at key. A missing key is not an error.
// Some providers return their own error when a missing key is deleted, so it
// asks first.
func (fs *StorageFS) deleteIfExists(key string) error {
	exists, err := fs.storage.Exists(context.Background(), key)
	if err == nil && exists {
		err = fs.storage.Delete(key)
	}
	if isMissing(err) {
		return nil
	}
	return err
}

// copyObject copies the object at oldKey to newKey.
func (fs *StorageFS) copyObject(oldKey, newKey string) error {
	data, err := fs.storage.Get(oldKey)
	if err != nil {
		return err
	}
	defer func() { _ = data.Close() }()

	return fs.storage.Put(newKey, data)
}

// renameDir moves the directory oldpath, with every object and all metadata
// below it, to newpath. meta is the metadata of the directory at its new
// name. Nothing old is deleted before every copy is in place.
func (fs *StorageFS) renameDir(oldpath, newpath string, meta fileMetadata) error {
	oldMarker := path.Join(oldpath, dirMarker)
	newMarker := path.Join(newpath, dirMarker)
	oldMetaKey := dirMetadataKey(oldpath)

	// List matches the prefix byte by byte: the final slash keeps siblings
	// such as "older" out of a rename of "old".
	existing, err := fs.storage.List(newpath + "/")
	if err != nil {
		return err
	}
	for _, key := range existing {
		if key != newMarker {
			return os.ErrExist
		}
	}

	type move struct{ from, to string }
	var moves []move
	for _, prefix := range []string{"", metadataPrefix} {
		oldPrefix := prefix + oldpath + "/"
		keys, err := fs.storage.List(oldPrefix)
		if err != nil {
			return err
		}
		for _, key := range keys {
			// meta replaces the metadata of the directory itself.
			if key != oldMarker && key != oldMetaKey {
				moves = append(moves, move{key, prefix + newpath + "/" + strings.TrimPrefix(key, oldPrefix)})
			}
		}
	}
	// The marker is last, so an unfinished rename still has the old directory.
	moves = append(moves, move{oldMarker, newMarker})

	// undo deletes the copies. It keeps the marker, which can be older than
	// this call. A Put that fails can still have stored its object, so the
	// copy that failed is deleted too.
	undo := func(copies []move) {
		for _, m := range copies {
			if m.to != newMarker {
				_ = fs.storage.Delete(m.to) // #nosec G104 -- Best effort, the first error is returned
			}
		}
	}
	for i, m := range moves {
		copyMove := func() error { return fs.copyObject(m.from, m.to) }
		var err error
		if strings.HasPrefix(m.to, metadataPrefix) {
			err = fs.withParentsMoved(m.to, copyMove)
		} else {
			err = copyMove()
		}
		if err != nil {
			undo(moves[:i+1])
			return err
		}
	}
	if err := fs.putMetadataInternal(newpath, meta); err != nil {
		undo(moves)
		return err
	}

	for _, m := range moves {
		if err := fs.storage.Delete(m.from); err != nil {
			return err
		}
	}
	return fs.deleteDirMetadata(oldpath)
}

// removeTree deletes every key below root/ and then root itself. It continues
// after an error and returns the first one. A key that is already gone is not
// an error.
func (fs *StorageFS) removeTree(root string) error {
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	remove := func(key string) {
		if err := fs.storage.Delete(key); !isMissing(err) {
			keep(err)
		}
	}

	// The slash keeps siblings such as root2 out of the listing.
	keys, err := fs.storage.List(root + "/")
	keep(err)
	for _, key := range keys {
		remove(key)
	}

	// The children go first because a file provider also reports a directory as
	// existing until its last object is gone.
	keep(fs.deleteIfExists(root))
	return firstErr
}

// readDirEntries reads directory entries for the given directory path.
// It uses the storage backend's List functionality to find all items under the directory.
func (sfs *StorageFS) readDirEntries(name string) ([]fs.DirEntry, error) {
	name = normalizePath(name)

	// Build the prefix to search for
	// For a directory "a/b", we want to list items with prefix "a/b/"
	prefix := name
	if prefix != "." && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if prefix == "./" {
		prefix = ""
	}

	// Use ListWithOptions with delimiter to get only direct children
	opts := &common.ListOptions{
		Prefix:    prefix,
		Delimiter: "/",
	}

	result, err := sfs.storage.ListWithOptions(context.Background(), opts)
	if err != nil {
		return nil, err
	}

	// Pre-allocate with reasonable capacity to reduce allocations
	entries := make([]fs.DirEntry, 0, 50)
	seen := make(map[string]bool, 50)

	// Add subdirectories from CommonPrefixes
	for _, commonPrefix := range result.CommonPrefixes {
		// Remove trailing slash and get the directory name
		dirPath := strings.TrimSuffix(commonPrefix, "/")
		if dirPath == "" || commonPrefix == metadataPrefix {
			continue
		}

		// Get just the base name for this directory
		baseName := path.Base(dirPath)
		if seen[baseName] {
			continue
		}
		seen[baseName] = true

		// Try to get metadata for this directory
		meta, err := sfs.getMetadataInternal(dirPath)
		var info os.FileInfo
		if err != nil {
			// Create default directory info if metadata doesn't exist
			info = NewFileInfo(baseName, 0, os.ModeDir|0755, time.Now(), true)
		} else {
			info = &FileInfo{
				name:    baseName,
				size:    meta.Size,
				mode:    meta.Mode,
				modTime: meta.ModTime,
				isDir:   true,
			}
		}

		entries = append(entries, &dirEntry{info: info})
	}

	// Add files from Objects
	for _, obj := range result.Objects {
		// Skip metadata files and directory markers
		if strings.HasPrefix(obj.Key, metadataPrefix) || path.Base(obj.Key) == dirMarker {
			continue
		}

		// Skip if not a direct child (shouldn't happen with delimiter, but be safe)
		relPath := strings.TrimPrefix(obj.Key, prefix)
		if strings.Contains(relPath, "/") {
			continue
		}

		baseName := path.Base(obj.Key)
		if baseName == "" || seen[baseName] {
			continue
		}
		seen[baseName] = true

		// Try to get metadata for this file
		meta, err := sfs.readMetadata(metadataPrefix + obj.Key)
		var info os.FileInfo
		if err != nil || meta.Size == 0 && obj.Metadata != nil {
			// Use object metadata if file metadata isn't available
			size := int64(0)
			modTime := time.Now()
			if obj.Metadata != nil {
				size = obj.Metadata.Size
				modTime = obj.Metadata.LastModified
			}
			info = NewFileInfo(baseName, size, 0644, modTime, false)
		} else {
			info = &FileInfo{
				name:    baseName,
				size:    meta.Size,
				mode:    meta.Mode,
				modTime: meta.ModTime,
				isDir:   false,
			}
		}

		entries = append(entries, &dirEntry{info: info})
	}

	return entries, nil
}

// dirEntry implements fs.DirEntry
type dirEntry struct {
	info os.FileInfo
}

func (d *dirEntry) Name() string {
	return d.info.Name()
}

func (d *dirEntry) IsDir() bool {
	return d.info.IsDir()
}

func (d *dirEntry) Type() fs.FileMode {
	return d.info.Mode().Type()
}

func (d *dirEntry) Info() (os.FileInfo, error) {
	return d.info, nil
}

// dirExists checks if a directory exists in the storage backend.
func (fs *StorageFS) dirExists(name string) (bool, error) {
	markerKey := path.Join(name, dirMarker)
	return fs.storage.Exists(context.Background(), markerKey)
}

// fileExists checks if a file exists in the storage backend.
func (fs *StorageFS) fileExists(name string) (bool, error) {
	return fs.storage.Exists(context.Background(), name)
}

// fileInfo is a simple implementation of os.FileInfo for internal use
type fileInfo struct {
	name    string
	size    int64
	mode    os.FileMode
	modTime time.Time
	isDir   bool
}

func (fi *fileInfo) Name() string       { return fi.name }
func (fi *fileInfo) Size() int64        { return fi.size }
func (fi *fileInfo) Mode() os.FileMode  { return fi.mode }
func (fi *fileInfo) ModTime() time.Time { return fi.modTime }
func (fi *fileInfo) IsDir() bool        { return fi.isDir }
func (fi *fileInfo) Sys() any           { return nil }

// Compile-time check that StorageFS implements Fs interface
var _ Fs = (*StorageFS)(nil)
