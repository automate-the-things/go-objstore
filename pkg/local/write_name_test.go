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
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// writeCalls are the calls that write an object or its metadata. Each writes
// body, which is read only when the write is not refused up front.
var writeCalls = map[string]func(l *Local, key string, body io.Reader) error{
	"Put": func(l *Local, key string, body io.Reader) error {
		return l.PutWithMetadata(context.Background(), key, body, nil)
	},
	"PutIfAbsent": func(l *Local, key string, body io.Reader) error {
		return l.PutIfAbsent(context.Background(), key, body, nil)
	},
	"UpdateMetadata": func(l *Local, key string, _ io.Reader) error {
		return l.UpdateMetadata(context.Background(), key, textMeta("text/new"))
	},
	"InitiateMultipartUpload": func(l *Local, key string, _ io.Reader) error {
		_, err := l.InitiateMultipartUpload(context.Background(), key, nil)
		return err
	},
}

func requireRefusedKey(t *testing.T, err error) {
	t.Helper()
	var ve *common.ValidationError
	if !errors.As(err, &ve) || ve.Field != "key" {
		t.Errorf("err = %v, want a ValidationError for the key", err)
	}
}

// linkDir makes a directory symlink name to target below dir.
func linkDir(t *testing.T, dir, target, name string) {
	t.Helper()
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func TestWriteThroughDirLinkRefused(t *testing.T) {
	for name, write := range writeCalls {
		for _, key := range []string{"link/key", "link/new", "link/a/b", "up/link/key", "dangling/key"} {
			t.Run(name+"/"+key, func(t *testing.T) {
				needsCall(t, name)
				dir := t.TempDir()
				l := newConfigured(t, dir)
				if err := l.PutWithMetadata(context.Background(), "real/key", strings.NewReader("old"), textMeta("text/old")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(dir, "up"), 0750); err != nil {
					t.Fatal(err)
				}
				linkDir(t, dir, "real", "link")
				linkDir(t, dir, "../real", "up/link")
				linkDir(t, dir, "none", "dangling")
				before := filesBelow(t, dir)

				requireRefusedKey(t, write(l, key, strings.NewReader("new")))
				requireFiles(t, dir, before...)
				conditionaltest.RequireObject(t, l, "real/key", "old", "text/old")
			})
		}
	}
}

// moveBehindLink moves the directory "dir" away and leaves a link to it.
func moveBehindLink(t *testing.T, dir string) {
	t.Helper()
	if err := os.Rename(filepath.Join(dir, "dir"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	linkDir(t, dir, "moved", "dir")
}

// readHook runs before the first read of r.
type readHook struct {
	r    io.Reader
	hook func()
}

func (h *readHook) Read(p []byte) (int, error) {
	if h.hook != nil {
		h.hook()
		h.hook = nil
	}
	return h.r.Read(p)
}

// TestDirLinkDuringWriteRefused: the directory becomes a link after the first
// check, while the write reads its body.
func TestDirLinkDuringWriteRefused(t *testing.T) {
	for _, name := range []string{"Put", "PutIfAbsent"} {
		t.Run(name, func(t *testing.T) {
			needsCall(t, name)
			dir := t.TempDir()
			l := newConfigured(t, dir)
			if err := l.PutWithMetadata(context.Background(), "dir/other", strings.NewReader("old"), textMeta("text/old")); err != nil {
				t.Fatal(err)
			}
			body := &readHook{r: strings.NewReader("new"), hook: func() { moveBehindLink(t, dir) }}
			requireRefusedKey(t, writeCalls[name](l, condKey, body))
			requireFiles(t, dir, "dir", "moved", "moved/other", "moved/other"+metadataSuffix)
			conditionaltest.RequireObject(t, l, "moved/other", "old", "text/old")
		})
	}
}

// TestCompleteThroughDirLinkRefused: the directory becomes a link after the
// upload started. The upload stays, so the caller can still abort it.
func TestCompleteThroughDirLinkRefused(t *testing.T) {
	dir := t.TempDir()
	l := newConfigured(t, dir)
	ctx := context.Background()
	if err := l.PutWithMetadata(ctx, condKey, strings.NewReader("old"), textMeta("text/old")); err != nil {
		t.Fatal(err)
	}
	id, err := l.InitiateMultipartUpload(ctx, condKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	part, err := l.UploadPart(ctx, condKey, id, 1, strings.NewReader("new"), 3)
	if err != nil {
		t.Fatal(err)
	}
	moveBehindLink(t, dir)

	requireRefusedKey(t, l.CompleteMultipartUpload(ctx, condKey, id, []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}))
	conditionaltest.RequireObject(t, l, "moved/key", "old", "text/old")
	if err := l.AbortMultipartUpload(ctx, condKey, id); err != nil {
		t.Errorf("AbortMultipartUpload: %v", err)
	}
}

// TestWriteBelowLinkedRoot: only links below the root count.
func TestWriteBelowLinkedRoot(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "store"), 0750); err != nil {
		t.Fatal(err)
	}
	linkDir(t, base, "store", "root")
	l := newConfigured(t, filepath.Join(base, "root"))
	if err := l.PutWithMetadata(context.Background(), condKey, strings.NewReader("body"), textMeta("text/a")); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	conditionaltest.RequireObject(t, l, condKey, "body", "text/a")
}

// ignoreCase answers a lookup as a file system does that ignores letter case.
func ignoreCase(root *os.Root, name string) (fs.FileInfo, error) {
	info, err := root.Lstat(name)
	if !errors.Is(err, fs.ErrNotExist) {
		return info, err
	}
	entries, readErr := fs.ReadDir(root.FS(), filepath.ToSlash(filepath.Dir(name)))
	if readErr != nil {
		return nil, readErr
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name(), filepath.Base(name)) {
			return e.Info()
		}
	}
	return nil, err
}

func TestWriteInOtherCaseRefused(t *testing.T) {
	for name, write := range writeCalls {
		for _, key := range []string{"dir/KEY", "Dir/key", "DIR/new", "dir/SUB/new", "dir/\u00c9/new", "DIR"} {
			t.Run(name+"/"+key, func(t *testing.T) {
				needsCall(t, name)
				dir := t.TempDir()
				l := newConfigured(t, dir)
				for _, stored := range []string{condKey, "dir/sub/key", "dir/\u00e9/key"} {
					if err := l.PutWithMetadata(context.Background(), stored, strings.NewReader("old"), textMeta("text/old")); err != nil {
						t.Fatal(err)
					}
				}
				before := filesBelow(t, dir)
				l.lstat = ignoreCase

				requireRefusedKey(t, write(l, key, strings.NewReader("new")))
				requireFiles(t, dir, before...)
				conditionaltest.RequireObject(t, l, condKey, "old", "text/old")
			})
		}
	}
}

// TestWriteStopsOnFailedCaseLookup: an error of the lookup in the other case
// leaves open under which name the file is stored, so nothing is written.
func TestWriteStopsOnFailedCaseLookup(t *testing.T) {
	for name, write := range writeCalls {
		for _, cause := range []syscall.Errno{syscall.EACCES, syscall.EIO} {
			for _, swapped := range []string{"DIR", "dir/KEY"} {
				t.Run(name+"/"+cause.Error()+"/"+swapped, func(t *testing.T) {
					needsCall(t, name)
					dir := t.TempDir()
					l := newConfigured(t, dir)
					if err := l.PutWithMetadata(context.Background(), condKey, strings.NewReader("old"), textMeta("text/old")); err != nil {
						t.Fatal(err)
					}
					before := filesBelow(t, dir)
					l.lstat = func(root *os.Root, name string) (fs.FileInfo, error) {
						if filepath.ToSlash(name) == swapped {
							return nil, &fs.PathError{Op: "lstat", Path: name, Err: cause}
						}
						return root.Lstat(name)
					}

					if err := write(l, condKey, strings.NewReader("new")); !errors.Is(err, cause) {
						t.Errorf("err = %v, want %v", err, cause)
					}
					requireFiles(t, dir, before...)
					conditionaltest.RequireObject(t, l, condKey, "old", "text/old")
				})
			}
		}
	}
}

// TestWriteOfNameTooLongInOtherCase: the swapped spelling of the name takes
// more bytes than a file name can have. The stored name is accepted, and one
// that differs from it in case is still found.
func TestWriteOfNameTooLongInOtherCase(t *testing.T) {
	long := strings.Repeat("\u0250", 100)
	if swapped := swapCase(long); len(swapped) <= 255 {
		t.Fatalf("the swapped name has %d bytes, want more than 255", len(swapped))
	}
	l := newConfigured(t, t.TempDir())
	ctx := context.Background()
	for _, body := range []string{"old", "new"} {
		if err := l.PutWithMetadata(ctx, long+"\u00e9", strings.NewReader(body), textMeta("text/a")); err != nil {
			t.Fatalf("PutWithMetadata: %v", err)
		}
		conditionaltest.RequireObject(t, l, long+"\u00e9", body, "text/a")
	}

	l.lstat = ignoreCase
	requireRefusedKey(t, l.Put(long+"\u00c9", strings.NewReader("other")))
	conditionaltest.RequireObject(t, l, long+"\u00e9", "new", "text/a")
}

// TestWriteInStoredCase: with a lookup that ignores case, the stored names and
// new ones are accepted.
func TestWriteInStoredCase(t *testing.T) {
	dir := t.TempDir()
	l := newConfigured(t, dir)
	l.lstat = ignoreCase
	ctx := context.Background()
	for _, key := range []string{condKey, "dir/other", "2024/12", "2024/12", condKey, "Dir2/Key", "Dir2/Key"} {
		if err := l.PutWithMetadata(ctx, key, strings.NewReader("body"), textMeta("text/a")); err != nil {
			t.Fatalf("PutWithMetadata(%q): %v", key, err)
		}
		conditionaltest.RequireObject(t, l, key, "body", "text/a")
	}
	t.Run("PutIfAbsent", func(t *testing.T) {
		needsCreate(t)
		if err := l.PutIfAbsent(ctx, "dir/created", strings.NewReader("body"), nil); err != nil {
			t.Errorf("PutIfAbsent: %v", err)
		}
		if err := l.PutIfAbsent(ctx, condKey, strings.NewReader("new"), nil); !errors.Is(err, common.ErrAlreadyExists) {
			t.Errorf("PutIfAbsent = %v, want %v", err, common.ErrAlreadyExists)
		}
	})

	// A key that was deleted leaves its name free in every case.
	if err := l.Delete("dir/other"); err != nil {
		t.Fatal(err)
	}
	if err := l.Put("dir/OTHER", strings.NewReader("body")); err != nil {
		t.Errorf("Put after the delete: %v", err)
	}
}

// TestWriteOfHardLinksInTwoCases: two names of one file that differ in case are
// both stored, so each is accepted.
func TestWriteOfHardLinksInTwoCases(t *testing.T) {
	dir := t.TempDir()
	l := newConfigured(t, dir)
	if err := l.Put("name", strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "name"), filepath.Join(dir, "NAME")); err != nil {
		t.Skipf("no second name in other case: %v", err)
	}
	for _, key := range []string{"name", "NAME"} {
		if err := l.UpdateMetadata(context.Background(), key, textMeta("text/a")); err != nil {
			t.Errorf("UpdateMetadata(%q): %v", key, err)
		}
	}
}

// TestOtherCaseDuringWriteRefused: the name in other case appears after the
// first check.
func TestOtherCaseDuringWriteRefused(t *testing.T) {
	for _, name := range []string{"Put", "PutIfAbsent"} {
		t.Run(name, func(t *testing.T) {
			needsCall(t, name)
			dir := t.TempDir()
			l := newConfigured(t, dir)
			l.lstat = ignoreCase
			body := &readHook{r: strings.NewReader("new"), hook: func() {
				if err := os.WriteFile(filepath.Join(dir, "dir", "KEY"), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
			}}
			requireRefusedKey(t, writeCalls[name](l, condKey, body))
			requireFiles(t, dir, "dir", "dir/KEY")
		})
	}
}

// TestCreateOfNameTakenInOtherCase: an entry in other case appears after a
// check of the create, and the next step finds the name taken. The entry has
// another key, so the answer is the one of the check, whatever the entry is.
func TestCreateOfNameTakenInOtherCase(t *testing.T) {
	needsCreate(t)
	entries := map[string]func(path string) error{
		"object":        func(path string) error { return os.WriteFile(path, []byte("old"), 0600) },
		"directory":     func(path string) error { return os.Mkdir(path, 0750) },
		"dangling link": func(path string) error { return os.Symlink("none", path) },
	}
	for name, place := range entries {
		t.Run("before the upload/"+name, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			if err := os.Mkdir(filepath.Join(dir, "dir"), 0750); err != nil {
				t.Fatal(err)
			}
			looks := 0
			l.lstat = func(root *os.Root, name string) (fs.FileInfo, error) {
				info, err := ignoreCase(root, name)
				if filepath.ToSlash(name) == condKey {
					if looks++; looks == 1 {
						if err := place(filepath.Join(dir, "dir", "KEY")); err != nil {
							t.Fatal(err)
						}
					}
				}
				return info, err
			}
			body := &readHook{r: strings.NewReader("new"), hook: func() {
				t.Error("the body was read")
			}}
			requireRefusedKey(t, l.PutIfAbsent(context.Background(), condKey, body, nil))
			requireFiles(t, dir, "dir", "dir/KEY")
		})
		t.Run("at the link/"+name, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			l.lstat = ignoreCase
			links := 0
			l.linkFile = func(root *os.Root, oldname, newname string) error {
				if links++; links == 1 {
					if err := place(filepath.Join(dir, "dir", "KEY")); err != nil {
						t.Fatal(err)
					}
				}
				return linkIgnoringCase(root, oldname, newname)
			}
			requireRefusedKey(t, l.PutIfAbsent(context.Background(), condKey, strings.NewReader("new"), nil))
			if links != 1 {
				t.Errorf("links = %d, want 1", links)
			}
			requireFiles(t, dir, "dir", "dir/KEY")
		})
	}
}

// objectPuts are the writes that may replace an object. Each stores body with
// the content type "text/new".
var objectPuts = map[string]func(l *Local, key, body string) error{
	"Put": func(l *Local, key, body string) error {
		return l.PutWithMetadata(context.Background(), key, strings.NewReader(body), textMeta("text/new"))
	},
	"CompleteMultipartUpload": func(l *Local, key, body string) error {
		ctx := context.Background()
		id, err := l.InitiateMultipartUpload(ctx, key, textMeta("text/new"))
		if err != nil {
			return err
		}
		part, err := l.UploadPart(ctx, key, id, 1, strings.NewReader(body), int64(len(body)))
		if err != nil {
			return err
		}
		return l.CompleteMultipartUpload(ctx, key, id, []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}})
	},
}

// linkIgnoringCase links as a file system does that ignores letter case.
func linkIgnoringCase(root *os.Root, oldname, newname string) error {
	if _, err := ignoreCase(root, newname); err == nil {
		return linkError(oldname, newname, syscall.EEXIST)
	}
	return root.Link(oldname, newname)
}

func linkError(oldname, newname string, cause error) error {
	return &os.LinkError{Op: "linkat", Old: oldname, New: newname, Err: cause}
}

// TestObjectStoredBeforePublish: another writer stores an object after the last
// check of a put and before its publish. One stored in other case has another
// key and stays. One stored in the same spelling is replaced.
func TestObjectStoredBeforePublish(t *testing.T) {
	for name, put := range objectPuts {
		for _, stored := range []string{"dir/KEY", condKey} {
			t.Run(name+"/"+stored, func(t *testing.T) {
				dir := t.TempDir()
				l, other := newConfigured(t, dir), newConfigured(t, dir)
				l.lstat = ignoreCase
				links := 0
				l.linkFile = func(root *os.Root, oldname, newname string) error {
					if links++; links == 1 {
						if err := other.PutWithMetadata(context.Background(), stored, strings.NewReader("old"), textMeta("text/old")); err != nil {
							t.Fatal(err)
						}
					}
					return linkIgnoringCase(root, oldname, newname)
				}

				err := put(l, condKey, "new")
				if links != 1 {
					t.Errorf("links = %d, want 1", links)
				}
				if stored == condKey {
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					conditionaltest.RequireObject(t, l, condKey, "new", "text/new")
				} else {
					requireRefusedKey(t, err)
					conditionaltest.RequireObject(t, other, stored, "old", "text/old")
				}
				base := filepath.Base(stored)
				requireFiles(t, filepath.Join(dir, "dir"), base, base+metadataSuffix)
			})
		}
	}
}

// TestPutWithoutHardLinks: a put stores and replaces an object on a file system
// that has no hard links.
func TestPutWithoutHardLinks(t *testing.T) {
	for name, put := range objectPuts {
		for _, cause := range []syscall.Errno{syscall.ENOTSUP, syscall.EPERM} {
			t.Run(name+"/"+cause.Error(), func(t *testing.T) {
				dir := t.TempDir()
				l := newConfigured(t, dir)
				links := 0
				l.linkFile = func(_ *os.Root, oldname, newname string) error {
					links++
					return linkError(oldname, newname, cause)
				}
				for _, body := range []string{"first", "second"} {
					if err := put(l, condKey, body); err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					conditionaltest.RequireObject(t, l, condKey, body, "text/new")
					requireFiles(t, filepath.Join(dir, "dir"), "key", "key"+metadataSuffix)
				}
				if links != 1 {
					t.Errorf("links = %d, want 1: only the first put finds the name free", links)
				}
			})
		}
	}
}

// TestPutLinkAnswers: how a put goes on after each other answer of the link. No
// staged file is left.
func TestPutLinkAnswers(t *testing.T) {
	for _, tc := range []struct {
		name  string
		link  func(root *os.Root, call int, oldname, newname string) error
		calls int
		want  error
	}{
		{"taken and gone", func(root *os.Root, call int, oldname, newname string) error {
			if call == 1 {
				return linkError(oldname, newname, syscall.EEXIST)
			}
			return root.Link(oldname, newname)
		}, 2, nil},
		{"always taken and gone", func(_ *os.Root, _ int, oldname, newname string) error {
			return linkError(oldname, newname, syscall.EEXIST)
		}, linkAttempts, errNameUnsettled},
		{"answer lost and link repeated", func(root *os.Root, _ int, oldname, newname string) error {
			return errors.Join(root.Link(oldname, newname), root.Link(oldname, newname))
		}, 1, nil},
		{"failed", func(_ *os.Root, _ int, oldname, newname string) error {
			return linkError(oldname, newname, syscall.EIO)
		}, 1, syscall.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			calls := 0
			l.linkFile = func(root *os.Root, oldname, newname string) error {
				calls++
				return tc.link(root, calls, oldname, newname)
			}
			err := objectPuts["Put"](l, condKey, "new")
			if !errors.Is(err, tc.want) || calls != tc.calls {
				t.Fatalf("Put = %v after %d links, want %v after %d", err, calls, tc.want, tc.calls)
			}
			if tc.want != nil {
				requireFiles(t, filepath.Join(dir, "dir"))
				return
			}
			conditionaltest.RequireObject(t, l, condKey, "new", "text/new")
			requireFiles(t, filepath.Join(dir, "dir"), "key", "key"+metadataSuffix)
		})
	}
}
