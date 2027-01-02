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
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const condKey = "dir/key"

// filesBelow returns the slash-separated names of every file and directory
// below dir.
func filesBelow(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := fs.WalkDir(os.DirFS(dir), ".", func(name string, _ fs.DirEntry, err error) error {
		if err == nil && name != "." {
			names = append(names, name)
		}
		return err
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	return names
}

func requireFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	if got := filesBelow(t, dir); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("files = %q, want %q", got, want)
	}
}

func textMeta(contentType string) *common.Metadata {
	return &common.Metadata{ContentType: contentType}
}

func TestPutIfAbsent(t *testing.T) {
	needsCreate(t)
	conditionaltest.Run(t, func(t *testing.T) common.Storage {
		return newConfigured(t, t.TempDir())
	})
}

func TestPutIfAbsentTwoStores(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	conditionaltest.RunCreators(t, condKey, 32, newConfigured(t, dir), newConfigured(t, dir))
	requireFiles(t, dir, "dir", condKey, condKey+metadataSuffix)
}

const (
	helperDirEnv   = "OBJSTORE_TEST_PUT_IF_ABSENT_DIR"
	helperIndexEnv = "OBJSTORE_TEST_PUT_IF_ABSENT_INDEX"
	helperTaken    = 3 // exit code of a helper that got ErrAlreadyExists
)

// TestPutIfAbsentHelperProcess is one creator of TestPutIfAbsentTwoProcesses.
// The directory of the environment holds "store" and the start file "start".
func TestPutIfAbsentHelperProcess(t *testing.T) {
	dir := os.Getenv(helperDirEnv)
	if dir == "" {
		t.Skip("runs as a process of TestPutIfAbsentTwoProcesses")
	}
	index, err := strconv.Atoi(os.Getenv(helperIndexEnv))
	if err != nil {
		t.Fatal(err)
	}
	l := newConfigured(t, filepath.Join(dir, "store"))
	if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("ready-%d", index)), nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, filepath.Join(dir, "start"))
	body, contentType := conditionaltest.Creator(index)
	err = l.PutIfAbsent(context.Background(), condKey, strings.NewReader(body), textMeta(contentType))
	switch {
	case err == nil:
	case errors.Is(err, common.ErrAlreadyExists):
		os.Exit(helperTaken)
	default:
		t.Fatal(err)
	}
}

func waitForFile(t *testing.T, name string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(name); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", name)
		}
	}
}

func TestPutIfAbsentTwoProcesses(t *testing.T) {
	needsCreate(t)
	const processes = 6
	dir := t.TempDir()
	store := filepath.Join(dir, "store")
	if err := os.Mkdir(store, 0750); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	errs := make([]error, processes)
	outs := make([][]byte, processes)
	var wg sync.WaitGroup
	for i := range processes {
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestPutIfAbsentHelperProcess$")
		cmd.Env = append(os.Environ(), helperDirEnv+"="+dir, helperIndexEnv+"="+strconv.Itoa(i))
		wg.Go(func() { outs[i], errs[i] = cmd.CombinedOutput() })
	}
	for i := range processes {
		waitForFile(t, filepath.Join(dir, fmt.Sprintf("ready-%d", i)))
	}
	if err := os.WriteFile(filepath.Join(dir, "start"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	wg.Wait()

	var winners []int
	for i, err := range errs {
		var exit *exec.ExitError
		switch {
		case err == nil:
			winners = append(winners, i)
		case errors.As(err, &exit) && exit.ExitCode() == helperTaken:
		default:
			t.Errorf("process %d: %v\n%s", i, err, outs[i])
		}
	}
	if len(winners) != 1 {
		t.Fatalf("winners = %v, want exactly one", winners)
	}
	body, contentType := conditionaltest.Creator(winners[0])
	conditionaltest.RequireObject(t, newConfigured(t, store), condKey, body, contentType)
	requireFiles(t, store, "dir", condKey, condKey+metadataSuffix)
}

func TestPutIfAbsentLosesRace(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	first, second := newConfigured(t, dir), newConfigured(t, dir)
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var object, sidecar string
	first.beforePublish = func() {
		if err := second.PutIfAbsent(context.Background(), condKey, strings.NewReader("second"), textMeta("text/second")); err != nil {
			t.Fatalf("second: %v", err)
		}
		object, sidecar = read(condKey), read(condKey+metadataSuffix)
	}
	err := first.PutIfAbsent(context.Background(), condKey, strings.NewReader("first"), textMeta("text/first"))
	if !errors.Is(err, common.ErrAlreadyExists) {
		t.Fatalf("first = %v, want %v", err, common.ErrAlreadyExists)
	}
	if object != "second" || read(condKey) != object || read(condKey+metadataSuffix) != sidecar {
		t.Error("the losing create changed the object or its sidecar")
	}
	requireFiles(t, dir, "dir", condKey, condKey+metadataSuffix)
}

func TestPutIfAbsentStoppedUpload(t *testing.T) {
	needsCreate(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		data io.Reader
		want error
	}{
		{"Reader", context.Background(), conditionaltest.FailingReader(100 << 10), conditionaltest.ErrReader},
		{"Context", ctx, conditionaltest.CancelReader("body", cancel), context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			if err := l.PutIfAbsent(tc.ctx, "a/b/key", tc.data, nil); !errors.Is(err, tc.want) {
				t.Fatalf("PutIfAbsent = %v, want %v", err, tc.want)
			}
			conditionaltest.RequireAbsent(t, l, "a/b/key")
			requireFiles(t, dir)
			if err := l.PutIfAbsent(context.Background(), "a/b/key", strings.NewReader("later"), textMeta("text/later")); err != nil {
				t.Fatalf("later create: %v", err)
			}
			conditionaltest.RequireObject(t, l, "a/b/key", "later", "text/later")
		})
	}
}

// endlessReader never ends. It cancels a context at the third read and fails
// the test's put, instead of filling the disk, if the reads go on after that.
type endlessReader struct {
	cancel context.CancelFunc
	reads  int
}

var errReadOn = errors.New("read on after the cancel")

func (r *endlessReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 3 {
		r.cancel()
	}
	if r.reads > 3 {
		return 0, errReadOn
	}
	return copy(p, "body"), nil
}

// TestPutCanceledStopsReading: a canceled put or create stops at the next read
// with the error of the context. What was stored stays, and nothing else is
// left.
func TestPutCanceledStopsReading(t *testing.T) {
	puts := map[string]func(*Local, context.Context, string, io.Reader) error{
		"put": func(l *Local, ctx context.Context, key string, r io.Reader) error {
			return l.PutWithMetadata(ctx, key, r, textMeta("text/new"))
		},
		"create": func(l *Local, ctx context.Context, key string, r io.Reader) error {
			return l.PutIfAbsent(ctx, key, r, textMeta("text/new"))
		},
	}
	for name, put := range puts {
		for _, encrypted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/encrypted=%v", name, encrypted), func(t *testing.T) {
				if name == "create" {
					needsCreate(t)
				}
				dir := t.TempDir()
				l := newConfigured(t, dir)
				if encrypted {
					l.SetAtRestEncrypterFactory(&mockEncrypterFactory{
						defaultKeyID: "k1",
						encrypters:   map[string]common.Encrypter{"k1": &mockEncrypter{algorithm: "XOR", keyID: "k1"}},
					})
				}
				if err := l.PutWithMetadata(context.Background(), condKey, strings.NewReader("old"), textMeta("text/old")); err != nil {
					t.Fatal(err)
				}
				// A create of the stored key would not read at all.
				key := condKey
				if name == "create" {
					key = "dir/new"
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if err := put(l, ctx, key, &endlessReader{cancel: cancel}); !errors.Is(err, context.Canceled) {
					t.Errorf("%s = %v, want %v", name, err, context.Canceled)
				}
				conditionaltest.RequireObject(t, l, condKey, "old", "text/old")
				requireFiles(t, dir, "dir", condKey, condKey+metadataSuffix)
			})
		}
	}
}

func TestPutIfAbsentAfterKilledUpload(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	if err := os.Mkdir(filepath.Join(dir, "dir"), 0750); err != nil {
		t.Fatal(err)
	}
	for _, left := range []string{"BODY", "SIDECAR"} {
		if err := os.WriteFile(filepath.Join(dir, "dir", tmpFilePrefix+left), []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	conditionaltest.RequireAbsent(t, l, condKey)
	if err := l.PutIfAbsent(context.Background(), condKey, strings.NewReader("body"), textMeta("text/a")); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	conditionaltest.RequireObject(t, l, condKey, "body", "text/a")
	keys, err := l.List("")
	if err != nil || len(keys) != 1 || keys[0] != condKey {
		t.Errorf("List = %q, %v, want only %q", keys, err, condKey)
	}
}

// TestPutIfAbsentThroughDirSymlink: a create below a symlink to a directory of
// the store is refused and changes nothing. A reader still finds the objects
// through the symlink, and a delete keeps it.
func TestPutIfAbsentThroughDirSymlink(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	ctx := context.Background()
	if err := l.PutWithMetadata(ctx, "real/sibling", strings.NewReader("sibling"), textMeta("text/s")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}

	requireRefusedKey(t, l.PutIfAbsent(ctx, "link/key", strings.NewReader("body"), textMeta("text/a")))
	requireRefusedKey(t, l.PutIfAbsent(ctx, "link/a/b/key", conditionaltest.FailingReader(10), nil))
	requireRefusedKey(t, l.PutIfAbsent(ctx, "link/sibling", strings.NewReader("body"), nil))
	requireFiles(t, dir, "link", "real", "real/sibling", "real/sibling"+metadataSuffix)
	conditionaltest.RequireObject(t, l, "link/sibling", "sibling", "text/s")

	// The delete of a key below the symlink does not remove the symlink.
	if err := l.Put("real/key", strings.NewReader("body")); err != nil {
		t.Fatal(err)
	}
	if err := l.Delete("link/key"); err != nil {
		t.Fatal(err)
	}
	conditionaltest.RequireObject(t, l, "link/sibling", "sibling", "text/s")
}

// TestPutIfAbsentFailureKeepsForeignDirs: a failed create leaves an empty
// directory that was there before it.
func TestPutIfAbsentFailureKeepsForeignDirs(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	if err := os.Mkdir(filepath.Join(dir, "own"), 0750); err != nil {
		t.Fatal(err)
	}
	err := l.PutIfAbsent(context.Background(), "own/a/key", conditionaltest.FailingReader(10), nil)
	if !errors.Is(err, conditionaltest.ErrReader) {
		t.Fatalf("PutIfAbsent = %v, want %v", err, conditionaltest.ErrReader)
	}
	requireFiles(t, dir, "own")
}

// TestRemoveDir: only an empty directory goes, and Root.Remove with a trailing
// separator, which covers the time after removeDir's own check, never removes a
// file or a symlink.
func TestRemoveDir(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := errors.Join(
		root.Mkdir("empty", 0750), root.Mkdir("full", 0750), root.WriteFile("full/file", nil, 0600),
		root.Mkdir("target", 0750), root.Symlink("target", "link"), root.Symlink("none", "dangling"),
	); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"full", "full/file", "link", "dangling"} {
		if err := removeDir(root, name); err == nil {
			t.Errorf("removeDir(%q) succeeded", name)
		}
	}
	if err := removeDir(root, "empty"); err != nil {
		t.Errorf("removeDir(empty) = %v", err)
	}
	requireFiles(t, dir, "dangling", "full", "full/file", "link", "target")

	// Without the check, the separator alone keeps each file and symlink. The
	// empty target of a symlink may go.
	for _, name := range []string{"full", "full/file", "link", "dangling"} {
		_ = root.Remove(name + string(filepath.Separator))
		if _, err := root.Lstat(name); err != nil {
			t.Errorf("Remove(%q) with a trailing separator removed it: %v", name, err)
		}
	}
}

// TestMkdirEachPassesOverExisting: a directory that another writer made after
// the lookup is not counted, and the ones below it still are.
func TestMkdirEachPassesOverExisting(t *testing.T) {
	for _, tt := range []struct {
		between string
		want    []string
	}{
		{"", []string{"a", "a/b", "a/b/c"}},
		{"a", []string{"a/b", "a/b/c"}},
		{"a/b", []string{"a/b/c"}},
		{"a/b/c", nil},
	} {
		t.Run("between="+tt.between, func(t *testing.T) {
			dir := t.TempDir()
			root := openTestRoot(t, dir)
			missing, err := missingDirs(root, "a/b/c")
			if err != nil {
				t.Fatal(err)
			}
			if err := root.MkdirAll(filepath.Join(".", tt.between), 0750); err != nil {
				t.Fatal(err)
			}
			if got, err := mkdirEach(root, missing); err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("created = %q, %v, want %q", got, err, tt.want)
			}
			requireFiles(t, dir, "a", "a/b", "a/b/c")
		})
	}
}

func TestRecordMade(t *testing.T) {
	for _, tt := range []struct{ created, made, want []string }{
		{nil, []string{"a", "a/b"}, []string{"a", "a/b"}},
		{[]string{"a", "a/b"}, nil, []string{"a", "a/b"}},
		{[]string{"a", "a/b"}, []string{"a/b"}, []string{"a", "a/b"}},
		{[]string{"a", "a/b", "a/b/c"}, []string{"a/b"}, []string{"a", "a/b"}},
		{[]string{"a/b"}, []string{"a", "a/b"}, []string{"a", "a/b"}},
	} {
		if got := recordMade(slices.Clone(tt.created), tt.made); !slices.Equal(got, tt.want) {
			t.Errorf("recordMade(%q, %q) = %q, want %q", tt.created, tt.made, got, tt.want)
		}
	}
}

// TestPutIfAbsentFailureAfterPrune: another process prunes a directory of the
// create right after it was made. The create makes it again, and when it fails
// it removes every directory it made. The prune runs once, at the first moment
// it can.
func TestPutIfAbsentFailureAfterPrune(t *testing.T) {
	needsCreate(t)
	for _, pruned := range []string{"a", "a/b"} {
		t.Run(pruned, func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			for range 100 {
				var stop atomic.Bool
				started, done := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(done)
					close(started)
					for !stop.Load() {
						if os.Remove(filepath.Join(dir, pruned)) == nil {
							// As every prune does, it goes on with the parents.
							for d := filepath.Dir(pruned); d != "." && os.Remove(filepath.Join(dir, d)) == nil; d = filepath.Dir(d) {
							}
							return
						}
					}
				}()
				<-started
				err := l.PutIfAbsent(context.Background(), "a/b/key", conditionaltest.FailingReader(10), nil)
				stop.Store(true)
				<-done
				if !errors.Is(err, conditionaltest.ErrReader) {
					t.Fatalf("PutIfAbsent = %v, want %v", err, conditionaltest.ErrReader)
				}
				if left := filesBelow(t, dir); len(left) != 0 {
					t.Fatalf("the failed create left %q", left)
				}
			}
		})
	}
}

// TestMkdirAllPruneSafeErrors: what is not a prune reaches the caller, and
// nothing is made.
func TestMkdirAllPruneSafeErrors(t *testing.T) {
	dir := t.TempDir()
	root := openTestRoot(t, dir)
	if err := errors.Join(
		root.WriteFile("file", nil, 0600), root.Symlink("none", "dangling"),
		root.Mkdir("closed", 0500),
	); err != nil {
		t.Fatal(err)
	}
	before := filesBelow(t, dir)
	for name, want := range map[string]error{
		"file": fs.ErrExist, "file/a": syscall.ENOTDIR, "file/a/b": syscall.ENOTDIR,
		"dangling": fs.ErrExist, "dangling/a": fs.ErrNotExist,
		"closed/a": fs.ErrPermission, "closed/a/b": fs.ErrPermission,
	} {
		if errors.Is(want, fs.ErrPermission) && os.Getuid() == 0 {
			continue // root may write there
		}
		created, err := mkdirAllPruneSafe(root, filepath.FromSlash(name))
		if !errors.Is(err, want) || len(created) != 0 {
			t.Errorf("mkdirAllPruneSafe(%q) = %q, %v, want %v", name, created, err, want)
		}
	}
	requireFiles(t, dir, before...)
	for _, name := range []string{".", "", "closed"} {
		if created, err := mkdirAllPruneSafe(root, name); err != nil || len(created) != 0 {
			t.Errorf("mkdirAllPruneSafe(%q) = %q, %v", name, created, err)
		}
	}
}

func TestPutIfAbsentNoHardLinks(t *testing.T) {
	needsCreate(t)
	for _, cause := range []syscall.Errno{syscall.ENOTSUP, syscall.EPERM} {
		t.Run(cause.Error(), func(t *testing.T) {
			dir := t.TempDir()
			l := newConfigured(t, dir)
			noLinks := func(_ *os.Root, oldname, newname string) error {
				return &os.LinkError{Op: "linkat", Old: oldname, New: newname, Err: cause}
			}
			l.linkFile = noLinks
			err := l.PutIfAbsent(context.Background(), condKey, strings.NewReader("new"), nil)
			if !errors.Is(err, common.ErrNotSupported) || !errors.Is(err, cause) {
				t.Fatalf("PutIfAbsent = %v, want %v with cause %v", err, common.ErrNotSupported, cause)
			}
			if code := common.Classify(err); code != common.CodeUnimplemented {
				t.Errorf("Classify = %v, want %v", code, common.CodeUnimplemented)
			}
			conditionaltest.RequireAbsent(t, l, condKey)
			requireFiles(t, dir)

			// An object that appears before the link must survive it.
			l.linkFile = func(root *os.Root, oldname, newname string) error {
				l.linkFile = noLinks // for the put as well
				if err := l.PutWithMetadata(context.Background(), condKey, strings.NewReader("old"), textMeta("text/old")); err != nil {
					t.Fatal(err)
				}
				return noLinks(root, oldname, newname)
			}
			err = l.PutIfAbsent(context.Background(), condKey, strings.NewReader("new"), nil)
			if !errors.Is(err, common.ErrNotSupported) {
				t.Fatalf("PutIfAbsent = %v, want %v", err, common.ErrNotSupported)
			}
			conditionaltest.RequireObject(t, l, condKey, "old", "text/old")
			requireFiles(t, dir, "dir", condKey, condKey+metadataSuffix)
		})
	}
}

func TestPutIfAbsentRepeatedLink(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	l.linkFile = func(root *os.Root, oldname, newname string) error {
		if err := root.Link(oldname, newname); err != nil {
			return err
		}
		return root.Link(oldname, newname)
	}
	if err := l.PutIfAbsent(context.Background(), condKey, strings.NewReader("body"), textMeta("text/a")); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	conditionaltest.RequireObject(t, l, condKey, "body", "text/a")
	requireFiles(t, dir, "dir", condKey, condKey+metadataSuffix)
}

// TestPutIfAbsentTakenByNoObject: "already exists" needs an object that can be
// read. A dangling symlink and a failed lookup are errors of their own.
func TestPutIfAbsentTakenByNoObject(t *testing.T) {
	needsCreate(t)
	create := func(t *testing.T, l *Local) error {
		t.Helper()
		err := l.PutIfAbsent(context.Background(), condKey, strings.NewReader("body"), nil)
		if err == nil || errors.Is(err, common.ErrAlreadyExists) {
			t.Fatalf("PutIfAbsent = %v, want an error other than %v", err, common.ErrAlreadyExists)
		}
		return err
	}
	taken := func(_ *os.Root, oldname, newname string) error {
		return &os.LinkError{Op: "linkat", Old: oldname, New: newname, Err: syscall.EEXIST}
	}

	t.Run("dangling symlink", func(t *testing.T) {
		dir := t.TempDir()
		l := newConfigured(t, dir)
		if err := errors.Join(os.Mkdir(filepath.Join(dir, "dir"), 0750),
			os.Symlink("none", filepath.Join(dir, condKey))); err != nil {
			t.Fatal(err)
		}
		if err := create(t, l); !errors.Is(err, errNoObject) || common.Classify(err) != common.CodeInternal {
			t.Errorf("PutIfAbsent = %v (%v), want %v", err, common.Classify(err), errNoObject)
		}
		requireFiles(t, dir, "dir", condKey)
	})
	t.Run("lookup fails", func(t *testing.T) {
		l := newConfigured(t, t.TempDir())
		l.linkFile = func(root *os.Root, oldname, newname string) error {
			_ = root.Close()
			return taken(root, oldname, newname)
		}
		if err := create(t, l); !errors.Is(err, os.ErrClosed) {
			t.Errorf("PutIfAbsent = %v, want %v", err, os.ErrClosed)
		}
	})
	t.Run("name never found", func(t *testing.T) {
		dir := t.TempDir()
		l := newConfigured(t, dir)
		l.linkFile = taken
		if err := create(t, l); !errors.Is(err, errNoObject) {
			t.Errorf("PutIfAbsent = %v, want %v", err, errNoObject)
		}
		requireFiles(t, dir)
	})
}

// TestPutIfAbsentTakenThenDeleted: an object deleted between the link and the
// lookup leaves the name free, and the create takes it. A symlink to an object
// counts as that object.
func TestPutIfAbsentTakenThenDeleted(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	calls := 0
	l.linkFile = func(root *os.Root, oldname, newname string) error {
		if calls++; calls == 1 {
			return &os.LinkError{Op: "linkat", Old: oldname, New: newname, Err: syscall.EEXIST}
		}
		return root.Link(oldname, newname)
	}
	if err := l.PutIfAbsent(context.Background(), condKey, strings.NewReader("body"), textMeta("text/a")); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	conditionaltest.RequireObject(t, l, condKey, "body", "text/a")

	l.linkFile = nil
	l.beforePublish = func() {
		if err := os.Symlink("key", filepath.Join(dir, "dir", "link")); err != nil {
			t.Fatal(err)
		}
	}
	err := l.PutIfAbsent(context.Background(), "dir/link", strings.NewReader("other"), nil)
	if !errors.Is(err, common.ErrAlreadyExists) {
		t.Errorf("PutIfAbsent = %v, want %v", err, common.ErrAlreadyExists)
	}
}

func TestPutIfAbsentVisibleBeforeMetadata(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	reached := false
	l.afterPublish = func() {
		reached = true
		r, err := l.Get(condKey)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		defer func() { _ = r.Close() }()
		if body, err := io.ReadAll(r); err != nil || string(body) != "body" {
			t.Errorf("body = %q, %v, want the whole body", body, err)
		}
		if _, err := l.GetMetadata(context.Background(), condKey); !errors.Is(err, common.ErrMetadataNotFound) {
			t.Errorf("GetMetadata = %v, want %v", err, common.ErrMetadataNotFound)
		}
	}
	if err := l.PutIfAbsent(context.Background(), condKey, strings.NewReader("body"), textMeta("text/a")); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	if !reached {
		t.Fatal("the hook between link and sidecar did not run")
	}
	conditionaltest.RequireObject(t, l, condKey, "body", "text/a")

	// A sidecar left under the name is replaced.
	l.afterPublish = nil
	if err := os.WriteFile(filepath.Join(dir, "stale"+metadataSuffix), []byte(`{"content_type":"text/stale"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := l.PutIfAbsent(context.Background(), "stale", strings.NewReader("body"), textMeta("text/b")); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	conditionaltest.RequireObject(t, l, "stale", "body", "text/b")
}

// TestPutIfAbsentBesideWriters checks every read for one writer's complete
// body. Then, with the key taken and only replaced, no create may succeed.
func TestPutIfAbsentBesideWriters(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	stores := []*Local{newConfigured(t, dir), newConfigured(t, dir)}
	ctx := context.Background()
	const rounds = 40

	run := func(withDeletes bool) (created int) {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for i, l := range stores {
			body, contentType := conditionaltest.Creator(i)
			wg.Go(func() {
				for range rounds {
					err := l.PutIfAbsent(ctx, condKey, strings.NewReader(body), textMeta(contentType))
					switch {
					case err == nil:
						mu.Lock()
						created++
						mu.Unlock()
					case !errors.Is(err, common.ErrAlreadyExists):
						t.Errorf("PutIfAbsent: %v", err)
					}
				}
			})
			wg.Go(func() {
				for range rounds {
					if err := l.PutWithMetadata(ctx, condKey, strings.NewReader(body), textMeta(contentType)); err != nil {
						t.Errorf("PutWithMetadata: %v", err)
					}
					if withDeletes {
						if err := l.DeleteWithContext(ctx, condKey); err != nil && !errors.Is(err, common.ErrKeyNotFound) {
							t.Errorf("Delete: %v", err)
						}
					}
				}
			})
			wg.Go(func() {
				for range rounds {
					r, err := l.GetWithContext(ctx, condKey)
					if errors.Is(err, common.ErrKeyNotFound) && withDeletes {
						continue
					}
					if err != nil {
						t.Errorf("Get: %v", err)
						continue
					}
					got, err := io.ReadAll(r)
					_ = r.Close()
					a, _ := conditionaltest.Creator(0)
					b, _ := conditionaltest.Creator(1)
					if err != nil || (string(got) != a && string(got) != b) {
						t.Errorf("read %d bytes, %v, want one writer's complete body", len(got), err)
					}
				}
			})
		}
		wg.Wait()
		return created
	}

	run(true)
	if err := stores[0].Put(condKey, strings.NewReader(func() string { b, _ := conditionaltest.Creator(0); return b }())); err != nil {
		t.Fatal(err)
	}
	if created := run(false); created != 0 {
		t.Errorf("%d creates succeeded while the key had an object", created)
	}
}

func TestPutIfAbsentAtRestEncryption(t *testing.T) {
	needsCreate(t)
	dir := t.TempDir()
	l := newConfigured(t, dir)
	l.SetAtRestEncrypterFactory(&mockEncrypterFactory{
		defaultKeyID: "k1",
		encrypters:   map[string]common.Encrypter{"k1": &mockEncrypter{algorithm: "XOR", keyID: "k1"}},
	})
	if err := l.PutIfAbsent(context.Background(), condKey, strings.NewReader("plain body"), textMeta("text/a")); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	stored, err := os.ReadFile(filepath.Join(dir, condKey))
	if err != nil {
		t.Fatal(err)
	}
	if string(stored) == "plain body" {
		t.Error("the body is stored in the clear")
	}
	conditionaltest.RequireObject(t, l, condKey, "plain body", "text/a")
	md, err := l.GetMetadata(context.Background(), condKey)
	if err != nil {
		t.Fatal(err)
	}
	if md.Custom["at_rest_encryption_key_id"] != "k1" {
		t.Errorf("custom metadata = %v, want the key id", md.Custom)
	}
}

func TestPutIfAbsentRecordsChange(t *testing.T) {
	needsCreate(t)
	l := newConfigured(t, t.TempDir())
	changes := newMockChangeLog()
	l.SetChangeLog(changes)
	ctx := context.Background()
	if err := l.PutIfAbsent(ctx, condKey, strings.NewReader("body"), nil); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	if err := l.PutIfAbsent(ctx, condKey, strings.NewReader("again"), nil); !errors.Is(err, common.ErrAlreadyExists) {
		t.Fatalf("second PutIfAbsent = %v, want %v", err, common.ErrAlreadyExists)
	}
	events := changes.getEvents()
	if len(events) != 1 || events[0].Operation != "put" || events[0].Key != condKey || events[0].Size != 4 {
		t.Errorf("events = %+v, want one put of %q", events, condKey)
	}
}

func TestPutIfAbsentRootEscape(t *testing.T) {
	needsCreate(t)
	dir, outside := t.TempDir(), t.TempDir()
	l := newConfigured(t, dir)
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"out/key", "link", "../key"} {
		if err := l.PutIfAbsent(context.Background(), key, strings.NewReader("body"), nil); err == nil || errors.Is(err, common.ErrAlreadyExists) {
			t.Errorf("PutIfAbsent(%q) = %v, want a refusal", key, err)
		}
	}
	requireFiles(t, outside)
}

// TestPutIfAbsentDirectoryIsNotAnObject: "already exists" tells a client its
// content is stored, so a key that only names a directory must not give it.
func TestPutIfAbsentDirectoryIsNotAnObject(t *testing.T) {
	needsCreate(t)
	l := newConfigured(t, t.TempDir())
	ctx := context.Background()
	if err := l.PutIfAbsent(ctx, condKey, strings.NewReader("body"), nil); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	if err := l.PutIfAbsent(ctx, "dir", strings.NewReader("body"), nil); !errors.Is(err, errKeyIsDirectory) || errors.Is(err, common.ErrAlreadyExists) {
		t.Errorf("PutIfAbsent of a directory = %v, want %v", err, errKeyIsDirectory)
	}
}
