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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// archiveStore is an archive destination that keeps what Put gives it and
// returns it from GetWithContext. onPut and onGet, when set, replace a call
// for the keys they handle. Like a local store in another directory it reports
// that it took the copy.
type archiveStore struct {
	mu     sync.Mutex
	bodies map[string]string
	puts   []string // keys, in the order of the Put calls
	gets   []string // keys, in the order of the GetWithContext calls
	ended  []string // keys read back to the end

	onPut func(key string, r io.Reader) (stored string, err error)
	onGet func(key, stored string) (io.Reader, error)
}

var errDestination = errors.New("destination failed")

func (a *archiveStore) Put(key string, r io.Reader) error {
	a.mu.Lock()
	a.puts = append(a.puts, key)
	a.mu.Unlock()
	read := func(_ string, r io.Reader) (string, error) {
		data, err := io.ReadAll(r)
		return string(data), err
	}
	if a.onPut != nil {
		read = a.onPut
	}
	body, err := read(key, r)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bodies == nil {
		a.bodies = make(map[string]string)
	}
	a.bodies[key] = body
	if sent, ok := r.(interface{ archiveOrigin() *archiveOrigin }); ok {
		sent.archiveOrigin().landed()
	}
	return nil
}

func (a *archiveStore) GetWithContext(_ context.Context, key string) (io.ReadCloser, error) {
	a.mu.Lock()
	a.gets = append(a.gets, key)
	stored := a.bodies[key]
	a.mu.Unlock()
	var r io.Reader = strings.NewReader(stored)
	if a.onGet != nil {
		var err error
		if r, err = a.onGet(key, stored); err != nil {
			return nil, err
		}
	}
	return io.NopCloser(&endReader{r: r, ended: func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.ended = append(a.ended, key)
	}}), nil
}

// endReader calls ended when r reports its end.
type endReader struct {
	r     io.Reader
	ended func()
}

func (e *endReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		e.ended()
	}
	return n, err
}

// putOnlyArchiver is a destination that cannot be read back.
type putOnlyArchiver struct{ puts int }

func (p *putOnlyArchiver) Put(_ string, r io.Reader) error {
	p.puts++
	_, err := io.Copy(io.Discard, r)
	return err
}

// passRecorder keeps the fields of every line a pass logs.
type passRecorder struct {
	*adapters.NoOpLogger
	warnings, errors []map[string]any
}

func newPassRecorder() *passRecorder {
	return &passRecorder{NoOpLogger: adapters.NewNoOpLogger().(*adapters.NoOpLogger)}
}

func fieldMap(fields []adapters.Field) map[string]any {
	m := make(map[string]any, len(fields))
	for _, f := range fields {
		m[f.Key] = f.Value
	}
	return m
}

func (r *passRecorder) Warn(_ context.Context, _ string, fields ...adapters.Field) {
	r.warnings = append(r.warnings, fieldMap(fields))
}

func (r *passRecorder) Error(_ context.Context, _ string, fields ...adapters.Field) {
	r.errors = append(r.errors, fieldMap(fields))
}

// archivePolicy returns a policy that archives logs/ to destination.
func archivePolicy(destination common.Archiver) common.LifecyclePolicy {
	return common.LifecyclePolicy{ID: "archive-logs", Prefix: "logs/", Retention: time.Hour, Action: "archive", Destination: destination}
}

func mustAddPolicy(t *testing.T, l *Local, policy common.LifecyclePolicy) {
	t.Helper()
	if err := l.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
}

// requireSource checks that key and its sidecar are both there, or both gone.
func requireSource(t *testing.T, l *Local, key string, want bool) {
	t.Helper()
	for _, name := range []string{key, key + metadataSuffix} {
		_, err := os.Stat(filepath.Join(l.path, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if there := err == nil; there != want {
			t.Errorf("%s in the store: %v, want %v", name, there, want)
		}
	}
}

// passInBackground runs a pass and returns a function that waits for its end.
func passInBackground(ctx context.Context, t *testing.T, l *Local) (wait func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.processLifecycle(ctx)
	}()
	return func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(signalTimeout):
			t.Fatal("the pass did not return")
		}
	}
}

// gate stops a destination in the middle of a stream.
type gate struct {
	reached chan struct{}
	open    chan struct{}
}

func newGate() *gate {
	return &gate{reached: make(chan struct{}), open: make(chan struct{})}
}

// middle returns r with a stop after its first byte.
func (g *gate) middle(r io.Reader) io.Reader {
	return io.MultiReader(io.LimitReader(r, 1), &gateReader{gate: g}, r)
}

func (g *gate) await(t *testing.T) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(signalTimeout):
		t.Fatal("the destination was not reached")
	}
}

type gateReader struct{ gate *gate }

func (g *gateReader) Read([]byte) (int, error) {
	close(g.gate.reached)
	<-g.gate.open
	return 0, io.EOF
}

// TestArchive_DestinationIsTheStore: no archive goes to the store itself, also
// not through another Local on its directory. The object stays, nothing is
// written, and a pass logs that once for the policy.
// TestArchive_PolicyChangedDuringCopy: the policy of an archive is removed or
// changed while the destination gives the copy back. The object stays, on the
// schedule and in the call a manual pass makes.
func TestArchive_PolicyChangedDuringCopy(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		change func(l, other *Local, dir string) error
		keeps  bool
	}{
		"removed": {func(_, other *Local, _ string) error { return other.RemovePolicy("archive-logs") }, true},
		"retention extended": {func(_, other *Local, _ string) error {
			longer := archivePolicy(nil)
			longer.Retention = 1000 * time.Hour
			return other.AddPolicy(longer)
		}, true},
		"added again by another process": {func(_, other *Local, _ string) error {
			return other.AddPolicy(archivePolicy(nil))
		}, true},
		"other destination": {func(l, _ *Local, _ string) error { return l.AddPolicy(archivePolicy(&archiveStore{})) }, true},
		"policy file damaged": {func(_, _ *Local, dir string) error {
			return os.WriteFile(filepath.Join(dir, common.LifecyclePolicyFile), []byte("{"), 0600)
		}, true},
		"another policy added": {func(_, other *Local, _ string) error {
			return other.AddPolicy(common.LifecyclePolicy{ID: "tmp", Prefix: "tmp/", Retention: time.Hour, Action: "delete"})
		}, false},
	} {
		for path, archive := range map[string]func(l *Local, destination common.Archiver) error{
			"scheduled pass": func(l *Local, _ common.Archiver) error {
				l.processLifecycle(t.Context())
				return nil
			},
			"conditional call": func(l *Local, destination common.Archiver) error {
				err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination)
				if (err != nil) != tc.keeps || revisionGone(err) {
					return fmt.Errorf("ArchiveIfUnmodified = %v, want an error of its own: %v", err, tc.keeps)
				}
				return nil
			},
		} {
			t.Run(name+", "+path, func(t *testing.T) {
				dir := t.TempDir()
				l, other := persistentStore(t, dir), persistentStore(t, dir)
				destination := &archiveStore{}
				destination.onGet = func(_, stored string) (io.Reader, error) {
					return strings.NewReader(stored), tc.change(l, other, dir)
				}
				putOldObject(t, l, key)
				mustAddPolicy(t, l, archivePolicy(destination))

				if err := archive(l, destination); err != nil {
					t.Error(err)
				}
				if len(destination.ended) != 1 {
					t.Errorf("read back %v, want one copy", destination.ended)
				}
				requireSource(t, l, key, tc.keeps)
			})
		}
	}
}

func TestArchive_DestinationIsTheStore(t *testing.T) {
	const key, second = "logs/a", "logs/b"
	for name, other := range map[string]bool{"same Local": false, "same directory": true} {
		t.Run(name, func(t *testing.T) {
			stores := openStores(t, t.TempDir(), 2)
			l, destination := stores[0], stores[0]
			if other {
				destination = stores[1]
			}
			putOldObject(t, l, key)
			putOldObject(t, l, second)

			if err := l.Archive(key, destination); !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("Archive() = %v, want ErrNotSupported", err)
			}
			err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination)
			if !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("ArchiveIfUnmodified() = %v, want ErrNotSupported", err)
			}

			recorder := newPassRecorder()
			l.SetLogger(recorder)
			mustAddPolicy(t, l, archivePolicy(destination))
			passInBackground(t.Context(), t, l)()
			if len(recorder.warnings) != 1 || recorder.warnings[0]["policy_id"] != "archive-logs" || len(recorder.errors) != 0 {
				t.Errorf("warnings %v and errors %v logged, want one warning for the policy", recorder.warnings, recorder.errors)
			}
			keys, err := l.List("")
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(keys)
			if want := []string{key, second}; !slices.Equal(keys, want) {
				t.Errorf("objects in the store = %v, want %v", keys, want)
			}
			wantContent(t, l, key, "old")
		})
	}

	t.Run("another directory", func(t *testing.T) {
		l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
		putOldObject(t, l, key)
		mustAddPolicy(t, l, archivePolicy(destination))
		l.processLifecycle(t.Context())
		wantContent(t, destination, passCopyName(t, l, key), "old")
		requireSource(t, l, key, false)
	})
}

// TestArchive_DestinationInsideTheStore: the policies and listings of a store
// cover every directory in it, so a copy there would be archived again or
// deleted. No archive goes there, and the object stays.
func TestArchive_DestinationInsideTheStore(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		source, destination string
		link, encrypted     bool
		refused             bool
	}{
		"directory in the store":              {source: "store", destination: "store/archive", refused: true},
		"deeper directory":                    {source: "store", destination: "store/a/b/c", refused: true},
		"through a link from outside":         {source: "store", destination: "store/archive", link: true, refused: true},
		"encrypted, directory in the store":   {source: "store", destination: "store/archive", encrypted: true, refused: true},
		"beside the store, name starts alike": {source: "store", destination: "store-archive"},
		"directory above the store":           {source: "all/store", destination: "all"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, filepath.FromSlash(tc.destination))
			if err := os.MkdirAll(path, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.link {
				link := filepath.Join(t.TempDir(), "link")
				if err := os.Symlink(path, link); err != nil {
					t.Fatal(err)
				}
				path = link
			}
			l, inner := openStores(t, filepath.Join(dir, filepath.FromSlash(tc.source)), 1)[0], openStores(t, path, 1)[0]
			var destination common.Storage = inner
			if tc.encrypted {
				destination = common.NewEncryptedStorage(inner, rotatedFactory("first"))
			}
			putOldObject(t, l, key)

			if tc.refused {
				if err := l.Archive(key, destination); !errors.Is(err, errArchiveToSelf) {
					t.Errorf("Archive() = %v, want errArchiveToSelf", err)
				}
				if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); !errors.Is(err, errArchiveToSelf) {
					t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveToSelf", err)
				}
			}
			policy := archivePolicy(destination)
			policy.Prefix = ""
			mustAddPolicy(t, l, policy)
			l.processLifecycle(t.Context())

			requireSource(t, l, key, tc.refused)
			copies, err := inner.List("")
			if err != nil {
				t.Fatal(err)
			}
			if tc.refused && len(copies) != 0 {
				t.Errorf("the destination holds %v, want nothing", copies)
			}
			if !tc.refused {
				wantPlain(t, destination, passCopyName(t, l, key), "old")
			}
		})
	}
}

func TestLifecycle_ArchiveCopyHoldsNoLock(t *testing.T) {
	tests := map[string]func(*archiveStore, *gate){
		"in the copy": func(a *archiveStore, g *gate) {
			a.onPut = func(_ string, r io.Reader) (string, error) {
				data, err := io.ReadAll(g.middle(r))
				return string(data), err
			}
		},
		"in the read back": func(a *archiveStore, g *gate) {
			a.onGet = func(_, stored string) (io.Reader, error) {
				return g.middle(strings.NewReader(stored)), nil
			}
		},
	}
	for name, stop := range tests {
		t.Run(name, func(t *testing.T) {
			stores := openStores(t, t.TempDir(), 2)
			a, b := stores[0], stores[1]
			putOldObject(t, a, "logs/a")
			destination, g := &archiveStore{}, newGate()
			stop(destination, g)
			mustAddPolicy(t, a, archivePolicy(destination))
			letGo := sync.OnceFunc(func() { close(g.open) })
			defer letGo()

			wait := passInBackground(t.Context(), t, a)
			g.await(t)
			requireStoreLock(t, b, true, true)
			for _, put := range []struct {
				store *Local
				key   string
			}{{a, "logs/a"}, {b, "logs/a"}, {a, "logs/other"}} {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				err := put.store.PutWithMetadata(ctx, put.key, strings.NewReader("new"), &common.Metadata{ContentType: newContentType})
				cancel()
				if err != nil {
					t.Errorf("PutWithMetadata(%s) during the archive = %v", put.key, err)
				}
			}
			letGo()
			wait()

			if got := destination.bodies[passCopyName(t, a, "logs/a")]; got != "old" {
				t.Errorf("archived %q, want the judged body %q", got, "old")
			}
			wantNewObject(t, a, "logs/a")
			wantNewObject(t, a, "logs/other")
		})
	}
}

func TestLifecycle_ArchiveRemovesSource(t *testing.T) {
	const key = "logs/a"
	t.Run("recording destination", func(t *testing.T) {
		l := openStores(t, t.TempDir(), 1)[0]
		putOldObject(t, l, key)
		destination := &archiveStore{}
		destination.onGet = func(_, stored string) (io.Reader, error) {
			requireSource(t, l, key, true)
			return strings.NewReader(stored), nil
		}
		mustAddPolicy(t, l, archivePolicy(destination))
		copied := passCopyName(t, l, key)
		for range 2 {
			l.processLifecycle(t.Context())
			if got := destination.bodies[copied]; got != "old" {
				t.Errorf("archived %q, want %q", got, "old")
			}
			requireSource(t, l, key, false)
			for call, keys := range map[string][]string{"Put": destination.puts, "GetWithContext": destination.gets, "end of the read back": destination.ended} {
				if !slices.Equal(keys, []string{copied}) {
					t.Errorf("%s for %v, want %s once", call, keys, copied)
				}
			}
		}
	})

	t.Run("local store", func(t *testing.T) {
		l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
		putOldObject(t, l, key)
		mustAddPolicy(t, l, archivePolicy(destination))
		l.processLifecycle(t.Context())
		requireSource(t, l, key, false)
		wantContent(t, destination, passCopyName(t, l, key), "old")
	})

	t.Run("encrypted local store", func(t *testing.T) {
		l, under := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
		destination := common.NewEncryptedStorage(under, atRestFactory())
		putOldObject(t, l, key)
		mustAddPolicy(t, l, archivePolicy(destination))
		l.processLifecycle(t.Context())
		requireSource(t, l, key, false)
		wantContent(t, under, passCopyName(t, l, key), "ENCRYPTED:old")
		rc, err := destination.GetWithContext(t.Context(), passCopyName(t, l, key))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()
		if got, err := io.ReadAll(rc); err != nil || string(got) != "old" {
			t.Errorf("read back %q, %v; want %q", got, err, "old")
		}
	})

	t.Run("source encrypted at rest", func(t *testing.T) {
		l := openStores(t, t.TempDir(), 1)[0]
		l.SetAtRestEncrypterFactory(atRestFactory())
		putOldObject(t, l, key)
		destination := &archiveStore{}
		mustAddPolicy(t, l, archivePolicy(destination))
		l.processLifecycle(t.Context())
		requireSource(t, l, key, false)
		if got := destination.bodies[passCopyName(t, l, key)]; got != "old" {
			t.Errorf("archived %q, want %q", got, "old")
		}
	})
}

// closingEncrypter closes the reader it decrypts as soon as it has read it.
type closingEncrypter struct{ mockEncrypter }

func (c *closingEncrypter) Decrypt(ctx context.Context, data io.Reader) (io.ReadCloser, error) {
	if closer, ok := data.(io.Closer); ok {
		defer func() { _ = closer.Close() }()
	}
	return c.mockEncrypter.Decrypt(ctx, data)
}

// holdsOpen reports whether this process has the file want open.
func holdsOpen(t *testing.T, want os.FileInfo) bool {
	t.Helper()
	const dir = "/proc/self/fd"
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Skipf("no list of open files: %v", err)
	}
	return slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		// The descriptor ReadDir used is closed by now.
		info, err := os.Stat(filepath.Join(dir, entry.Name()))
		return err == nil && os.SameFile(want, info)
	})
}

// TestArchiveIfUnmodified_FileOpenUntilRemoval: the archived file is still
// open when the store lock is taken to remove the source. Closed earlier, the
// inode of a replaced object could pass to the file that is compared with it.
func TestArchiveIfUnmodified_FileOpenUntilRemoval(t *testing.T) {
	const key = "logs/a"
	tests := map[string]common.EncrypterFactory{
		"plain":             nil,
		"encrypted at rest": atRestFactory(),
		"encrypter that closes its input": &mockEncrypterFactory{
			defaultKeyID: "key1",
			encrypters:   map[string]common.Encrypter{"key1": &closingEncrypter{mockEncrypter{keyID: "key1", algorithm: "AES256-TEST"}}},
		},
	}
	for name, factory := range tests {
		t.Run(name, func(t *testing.T) {
			l := openStores(t, t.TempDir(), 1)[0]
			if factory != nil {
				l.SetAtRestEncrypterFactory(factory)
			}
			putOldObject(t, l, key)
			source, err := os.Stat(filepath.Join(l.path, key))
			if err != nil {
				t.Fatal(err)
			}

			var open []bool // at each exclusive lock
			old := lockStoreFile
			lockStoreFile = func(l *Local, ctx context.Context, exclusive bool) (func(), error) {
				if exclusive {
					open = append(open, holdsOpen(t, source))
				}
				return old(l, ctx, exclusive)
			}
			t.Cleanup(func() { lockStoreFile = old })

			destination := &archiveStore{}
			if err := l.ArchiveIfUnmodified(t.Context(), key, ageOf(t, l, key), destination); err != nil {
				t.Fatal(err)
			}
			if want := []bool{false, true}; !slices.Equal(open, want) {
				t.Errorf("file open at the exclusive locks: %v, want %v", open, want)
			}
			if holdsOpen(t, source) {
				t.Error("the file is still open after the archive")
			}
			if got := destination.bodies[passCopyName(t, l, key)]; got != "old" {
				t.Errorf("archived %q, want %q", got, "old")
			}
			requireSource(t, l, key, false)
		})
	}
}

// keepsBadCopy runs a pass with two expired objects and a destination that
// break makes fail for the first. That object stays and is logged once, the
// second is archived. ArchiveIfUnmodified fails for the first too, and its
// error is returned. A later pass with a sound destination archives it.
func keepsBadCopy(t *testing.T, breakIt func(*archiveStore)) (manual error) {
	t.Helper()
	const bad, good = "logs/a", "logs/b"
	l := openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, bad)
	putOldObject(t, l, good)
	destination := &archiveStore{}
	breakIt(destination)
	mustAddPolicy(t, l, archivePolicy(destination))
	logged := newPassRecorder()
	l.SetLogger(logged)

	l.processLifecycle(t.Context())
	requireSource(t, l, bad, true)
	requireSource(t, l, good, false)
	if len(logged.errors) != 1 || len(logged.warnings) != 0 ||
		logged.errors[0]["key"] != bad || logged.errors[0]["policy_id"] != "archive-logs" || logged.errors[0]["error"] == nil {
		t.Errorf("logged errors %v and warnings %v, want one error for %s", logged.errors, logged.warnings, bad)
	}

	manual = l.ArchiveIfUnmodified(t.Context(), bad, ageOf(t, l, bad), destination)
	if manual == nil {
		t.Error("ArchiveIfUnmodified() = nil, want an error")
	}
	requireSource(t, l, bad, true)

	destination.onPut, destination.onGet = nil, nil
	l.processLifecycle(t.Context())
	requireSource(t, l, bad, false)
	badCopy, goodCopy := passCopyName(t, l, bad), passCopyName(t, l, good)
	if want := []string{badCopy, goodCopy, badCopy, badCopy}; !slices.Equal(destination.puts, want) {
		t.Errorf("Put for %v, want %v", destination.puts, want)
	}
	if got := destination.bodies[badCopy]; got != "old" {
		t.Errorf("archived %q, want %q", got, "old")
	}
	return manual
}

// isCopyOf reports whether name is that of the copy a pass makes of key, in
// whatever store the object is.
func isCopyOf(name, key string) bool {
	id, rest, _ := strings.Cut(name, "/")
	return len(id) == archiveIDLength && rest == key
}

func TestLifecycle_ArchiveKeepsSourceWhenReadBackDiffers(t *testing.T) {
	// readBack makes the read back of the first object return body.
	readBack := func(body string) func(*archiveStore) {
		return func(a *archiveStore) {
			a.onGet = func(name, stored string) (io.Reader, error) {
				if isCopyOf(name, "logs/a") {
					stored = body
				}
				return strings.NewReader(stored), nil
			}
		}
	}
	tests := map[string]func(*archiveStore){
		"one byte changed": readBack("olD"),
		"one byte short":   readBack("ol"),
		"put reads half": func(a *archiveStore) {
			a.onPut = func(name string, r io.Reader) (string, error) {
				if isCopyOf(name, "logs/a") {
					r = io.LimitReader(r, 1)
				}
				data, err := io.ReadAll(r)
				return string(data), err
			}
		},
	}
	for name, breakIt := range tests {
		t.Run(name, func(t *testing.T) {
			err := keepsBadCopy(t, breakIt)
			if !errors.Is(err, errArchiveNotVerified) || errors.Is(err, common.ErrObjectChanged) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotVerified only", err)
			}
		})
	}
}

func TestLifecycle_ArchiveKeepsSourceWhenReadBackFails(t *testing.T) {
	readBack := func(r func() io.Reader, err error) func(*archiveStore) {
		return func(a *archiveStore) {
			a.onGet = func(name, stored string) (io.Reader, error) {
				if isCopyOf(name, "logs/a") {
					return r(), err
				}
				return strings.NewReader(stored), nil
			}
		}
	}
	none := func() io.Reader { return nil }
	tests := map[string]func(*archiveStore){
		"no reader": readBack(none, errDestination),
		"reader fails halfway": readBack(func() io.Reader {
			return io.MultiReader(strings.NewReader("o"), iotest.ErrReader(errDestination))
		}, nil),
		"not found": readBack(none, fmt.Errorf("%w: logs/a", common.ErrKeyNotFound)),
	}
	for name, breakIt := range tests {
		t.Run(name, func(t *testing.T) {
			err := keepsBadCopy(t, breakIt)
			if !errors.Is(err, errArchiveNotVerified) || errors.Is(err, common.ErrKeyNotFound) {
				t.Errorf("ArchiveIfUnmodified() = %v, want errArchiveNotVerified only", err)
			}
		})
	}
}

func TestLifecycle_ArchiveKeepsSourceWhenCopyFails(t *testing.T) {
	// The cause is an answer about the destination, never about the source.
	for _, cause := range []error{errDestination, common.ErrKeyNotFound, common.ErrObjectChanged, common.ErrNotSupported, common.ErrUnavailable} {
		t.Run(cause.Error(), func(t *testing.T) {
			var destination *archiveStore
			err := keepsBadCopy(t, func(a *archiveStore) {
				destination = a
				a.onPut = func(name string, r io.Reader) (string, error) {
					if isCopyOf(name, "logs/a") {
						return "", cause
					}
					data, err := io.ReadAll(r)
					return string(data), err
				}
			})
			if got := errors.Is(err, cause); got != (cause == errDestination) {
				t.Errorf("ArchiveIfUnmodified() = %v, wraps the destination's error: %v", err, got)
			}
			if gets := destination.gets; len(gets) != 2 || !isCopyOf(gets[0], "logs/b") || !isCopyOf(gets[1], "logs/a") {
				t.Errorf("read back %v, want the copies of logs/b and logs/a: a failed copy is not read", gets)
			}
		})
	}
}

// failOnceEncrypter decrypts to a reader that fails after its first byte and
// then reports the end of the data.
type failOnceEncrypter struct{ common.Encrypter }

func (failOnceEncrypter) Decrypt(context.Context, io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader("o"), iotest.TimeoutReader(iotest.OneByteReader(strings.NewReader("l"))))), nil
}

// readFailure returns its error once and io.EOF after it.
type readFailure struct{ failed bool }

func (r *readFailure) Read([]byte) (int, error) {
	if r.failed {
		return 0, io.EOF
	}
	r.failed = true
	return 0, errDestination
}

// A source that cannot be read to its end stays, also when the destination
// takes the error for the end of the data and stores what it got.
func TestLifecycle_ArchiveKeepsSourceWhenSourceReadFails(t *testing.T) {
	r := &contextReader{ctx: t.Context(), r: io.MultiReader(strings.NewReader("o"), &readFailure{})}
	if got, err := io.ReadAll(r); string(got) != "o" || !errors.Is(err, errDestination) {
		t.Errorf("first read = %q, %v; want the error", got, err)
	}
	if _, err := io.ReadAll(r); !errors.Is(err, errDestination) {
		t.Errorf("read after an error = %v, want the same error", err)
	}

	l := openStores(t, t.TempDir(), 1)[0]
	putOldObject(t, l, "logs/a")
	l.SetAtRestEncrypterFactory(&mockEncrypterFactory{defaultKeyID: "k", encrypters: map[string]common.Encrypter{"k": failOnceEncrypter{}}})
	destination := &archiveStore{onPut: func(_ string, r io.Reader) (string, error) {
		data, _ := io.ReadAll(r)
		return string(data), nil
	}}
	if err := l.ArchiveIfUnmodified(t.Context(), "logs/a", ageOf(t, l, "logs/a"), destination); !errors.Is(err, iotest.ErrTimeout) {
		t.Errorf("ArchiveIfUnmodified() = %v, want the read error", err)
	}
	requireSource(t, l, "logs/a", true)
}

func TestLifecycle_ArchiveKeepsSourceWhenDestinationHasOnlyPut(t *testing.T) {
	l := openStores(t, t.TempDir(), 1)[0]
	keys := make([]string, 10)
	for i := range keys {
		keys[i] = fmt.Sprintf("logs/%d", i)
		putOldObject(t, l, keys[i])
	}
	putOldObject(t, l, "tmp/a")
	destination := &putOnlyArchiver{}
	mustAddPolicy(t, l, archivePolicy(destination))
	mustAddPolicy(t, l, common.LifecyclePolicy{ID: "expire-tmp", Prefix: "tmp/", Retention: time.Hour, Action: "delete"})

	for pass := range 2 {
		logged := newPassRecorder()
		l.SetLogger(logged)
		l.processLifecycle(t.Context())
		if len(logged.warnings) != 1 || len(logged.errors) != 0 || logged.warnings[0]["policy_id"] != "archive-logs" ||
			!strings.Contains(fmt.Sprint(logged.warnings[0]["error"]), "*local.putOnlyArchiver") {
			t.Errorf("pass %d logged warnings %v and errors %v, want one warning with the policy and the destination's type", pass, logged.warnings, logged.errors)
		}
		for _, key := range keys {
			requireSource(t, l, key, true)
		}
		requireSource(t, l, "tmp/a", false)
	}
	if err := l.ArchiveIfUnmodified(t.Context(), keys[0], ageOf(t, l, keys[0]), destination); !errors.Is(err, common.ErrNotSupported) {
		t.Errorf("ArchiveIfUnmodified() = %v, want ErrNotSupported", err)
	}
	requireSource(t, l, keys[0], true)
	if destination.puts != 0 {
		t.Errorf("Put was called %d times, want none", destination.puts)
	}

	// The direct call copies to such a destination and keeps the source.
	if err := l.Archive(keys[0], destination); err != nil || destination.puts != 1 {
		t.Errorf("Archive() = %v after %d copies, want one", err, destination.puts)
	}
	requireSource(t, l, keys[0], true)
}

// TestLifecycle_ArchiveWithoutDestinationWarnsOncePerPass checks that the
// scheduled pass leaves out an archive policy without a destination with one
// warning, and that the other policies still act. A policy added again without
// its destination during a pass ends there, and the next pass warns.
func TestLifecycle_ArchiveWithoutDestinationWarnsOncePerPass(t *testing.T) {
	for name, lostInPass := range map[string]bool{"before the pass": false, "during the pass": true} {
		t.Run(name, func(t *testing.T) {
			l := persistentStore(t, t.TempDir())
			putOldObject(t, l, "logs/a")
			putOldObject(t, l, "logs/b")
			destination := &archiveStore{}
			if lostInPass {
				mustAddPolicy(t, l, archivePolicy(destination))
				l.afterJudge = func(key string) {
					if strings.HasPrefix(key, "logs/") {
						mustAddPolicy(t, l, archivePolicy(nil))
					}
				}
			} else {
				mustAddPolicy(t, l, archivePolicy(nil))
			}
			mustAddPolicy(t, l, common.LifecyclePolicy{ID: "expire-tmp", Prefix: "tmp/", Retention: time.Hour, Action: "delete"})

			for pass := range 2 {
				putOldObject(t, l, "tmp/a")
				logged := newPassRecorder()
				l.SetLogger(logged)
				l.processLifecycle(t.Context())
				if lostInPass && pass == 0 {
					if len(logged.warnings)+len(logged.errors) != 0 {
						t.Errorf("the pass logged warnings %v and errors %v, want none", logged.warnings, logged.errors)
					}
				} else if len(logged.warnings) != 1 || len(logged.errors) != 0 || logged.warnings[0]["policy_id"] != "archive-logs" ||
					!strings.Contains(fmt.Sprint(logged.warnings[0]["error"]), "has no destination") {
					t.Errorf("pass %d logged warnings %v and errors %v, want one warning that the policy has no destination", pass, logged.warnings, logged.errors)
				}
				requireSource(t, l, "logs/a", true)
				requireSource(t, l, "logs/b", true)
				requireSource(t, l, "tmp/a", false)
			}
			if len(destination.puts) != 0 {
				t.Errorf("Put for %v, want no copy", destination.puts)
			}
		})
	}
}

// TestApplyLifecycle_WarnsArchiveWithoutDestination: the policy file keeps no
// destination, so after a restart every archive policy in it has none. Each pass
// logs one warning for each of them, and the delete policy still acts.
func TestApplyLifecycle_WarnsArchiveWithoutDestination(t *testing.T) {
	dir := t.TempDir()
	first := persistentStore(t, dir)
	destination := &archiveStore{}
	mustAddPolicy(t, first, archivePolicy(destination))
	more := archivePolicy(destination)
	more.ID, more.Prefix = "archive-more", "more/"
	mustAddPolicy(t, first, more)
	mustAddPolicy(t, first, common.LifecyclePolicy{ID: "expire-tmp", Prefix: "tmp/", Retention: time.Hour, Action: "delete"})
	first.Close()

	l := persistentStore(t, dir)
	for _, key := range []string{"logs/a", "logs/b", "more/a"} {
		putOldObject(t, l, key)
	}
	for pass := range 2 {
		putOldObject(t, l, "tmp/a")
		recorder := newPassRecorder()
		l.SetLogger(recorder)
		l.processLifecycle(t.Context())
		var warned []string
		for _, warning := range recorder.warnings {
			warned = append(warned, fmt.Sprint(warning["policy_id"]))
			if text := fmt.Sprint(warning["error"]); !strings.Contains(text, "has no destination") {
				t.Errorf("pass %d warned %q, want that the policy has no destination", pass, text)
			}
		}
		slices.Sort(warned)
		if want := []string{"archive-logs", "archive-more"}; !slices.Equal(warned, want) || len(recorder.errors) != 0 {
			t.Errorf("pass %d warned for %v and logged errors %v, want one warning each for %v", pass, warned, recorder.errors, want)
		}
		for _, key := range []string{"logs/a", "logs/b", "more/a"} {
			requireSource(t, l, key, true)
		}
		requireSource(t, l, "tmp/a", false)
	}
	if len(destination.puts) != 0 {
		t.Errorf("Put for %v, want no copy", destination.puts)
	}
}

func TestLifecycle_ArchiveKeepsSourceWhenCancelledInReadBack(t *testing.T) {
	// setup returns a store with two expired objects and a destination that
	// stops in the read back.
	setup := func(t *testing.T) (*Local, *archiveStore, *gate) {
		t.Helper()
		l, g := openStores(t, t.TempDir(), 1)[0], newGate()
		putOldObject(t, l, "logs/a")
		putOldObject(t, l, "logs/b")
		return l, &archiveStore{onGet: func(_, stored string) (io.Reader, error) {
			return g.middle(strings.NewReader(stored)), nil
		}}, g
	}

	t.Run("ArchiveIfUnmodified", func(t *testing.T) {
		l, destination, g := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		judged := ageOf(t, l, "logs/a")
		result := make(chan error, 1)
		go func() { result <- l.ArchiveIfUnmodified(ctx, "logs/a", judged, destination) }()
		g.await(t)
		cancel()
		close(g.open)
		select {
		case err := <-result:
			if !errors.Is(err, context.Canceled) || errors.Is(err, errArchiveNotVerified) {
				t.Errorf("ArchiveIfUnmodified() = %v, want the context's error", err)
			}
		case <-time.After(signalTimeout):
			t.Fatal("ArchiveIfUnmodified did not return")
		}
		requireSource(t, l, "logs/a", true)
	})

	t.Run("scheduled pass", func(t *testing.T) {
		l, destination, g := setup(t)
		mustAddPolicy(t, l, archivePolicy(destination))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wait := passInBackground(ctx, t, l)
		g.await(t)
		cancel()
		close(g.open)
		wait()
		requireSource(t, l, "logs/a", true)
		requireSource(t, l, "logs/b", true)
		if !slices.Equal(destination.puts, []string{passCopyName(t, l, "logs/a")}) {
			t.Errorf("Put for %v, want logs/a only", destination.puts)
		}
	})
}

func TestLifecycle_ArchiveLeavesObjectReplacedAfterJudgement(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	putOldObject(t, a, "logs/a")
	destination := &archiveStore{}
	mustAddPolicy(t, a, archivePolicy(destination))
	a.afterJudge = func(key string) {
		if err := b.PutWithMetadata(t.Context(), key, strings.NewReader("new"), &common.Metadata{ContentType: newContentType}); err != nil {
			t.Error(err)
		}
	}
	a.processLifecycle(t.Context())
	if len(destination.puts) != 0 {
		t.Errorf("Put for %v, want no copy", destination.puts)
	}
	wantNewObject(t, a, "logs/a")
}

// The pass waits for the store lock once, not once per expired object, before
// the copy and before the removal.
func TestLifecycle_ArchiveStoreLockBusyEndsPass(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	putOldObject(t, a, "logs/a")
	putOldObject(t, a, "logs/b")
	destination := &archiveStore{}
	mustAddPolicy(t, a, archivePolicy(destination))
	setStoreLockWait(t, 20*time.Millisecond)

	release := mustLockStore(t, b, false)
	a.processLifecycle(t.Context())
	release()
	if len(destination.puts) != 0 {
		t.Errorf("Put for %v without the store lock, want no copy", destination.puts)
	}

	// Now the lock is lost during the copy.
	destination.onGet = func(_, stored string) (io.Reader, error) {
		release = mustLockStore(t, b, false)
		return strings.NewReader(stored), nil
	}
	logged := newPassRecorder()
	a.SetLogger(logged)
	a.processLifecycle(t.Context())
	release()
	if !slices.Equal(destination.puts, []string{passCopyName(t, a, "logs/a")}) {
		t.Errorf("Put for %v, want logs/a only", destination.puts)
	}
	if len(logged.errors) != 1 || logged.errors[0]["key"] != "logs/a" {
		t.Errorf("logged errors %v, want one for logs/a", logged.errors)
	}
	requireSource(t, a, "logs/a", true)
	requireSource(t, a, "logs/b", true)

	destination.onGet = nil
	a.processLifecycle(t.Context())
	requireNoKeys(t, a)
}

func TestArchiveIfUnmodified_ReplacedObjectIsNotCopied(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	a, b := stores[0], stores[1]
	ctx := t.Context()
	putOldObject(t, a, "logs/a")
	putOldObject(t, a, "logs/b")
	replaced, kept := ageOf(t, a, "logs/a"), ageOf(t, a, "logs/b")
	if err := b.PutWithMetadata(ctx, "logs/a", strings.NewReader("new"), &common.Metadata{ContentType: newContentType}); err != nil {
		t.Fatal(err)
	}

	destination := &archiveStore{}
	if err := a.ArchiveIfUnmodified(ctx, "logs/a", replaced, destination); !errors.Is(err, common.ErrObjectChanged) {
		t.Errorf("ArchiveIfUnmodified(replaced object) = %v, want ErrObjectChanged", err)
	}
	if err := a.ArchiveIfUnmodified(ctx, "logs/none", replaced, destination); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("ArchiveIfUnmodified(missing object) = %v, want ErrKeyNotFound", err)
	}
	if err := a.ArchiveIfUnmodified(ctx, "logs/b", kept, nil); !errors.Is(err, common.ErrArchiveDestinationNil) {
		t.Errorf("ArchiveIfUnmodified(no destination) = %v, want ErrArchiveDestinationNil", err)
	}
	if err := a.ArchiveIfUnmodified(ctx, "../b", kept, destination); err == nil {
		t.Error("ArchiveIfUnmodified(key outside the store) = nil, want an error")
	}
	if len(destination.puts) != 0 {
		t.Errorf("Put for %v, want no copy", destination.puts)
	}
	wantNewObject(t, a, "logs/a")

	if err := a.ArchiveIfUnmodified(ctx, "logs/b", kept, destination); err != nil {
		t.Errorf("ArchiveIfUnmodified() = %v", err)
	}
	copied := passCopyName(t, a, "logs/b")
	if got := destination.bodies[copied]; got != "old" || !slices.Equal(destination.ended, []string{copied}) {
		t.Errorf("archived %q and read back %v, want %q read back once", got, destination.ended, "old")
	}
	requireSource(t, a, "logs/b", false)
}

// An object larger than the copy buffer is streamed, compared and removed.
func TestArchiveIfUnmodified_LargeObject(t *testing.T) {
	l, destination := openStores(t, t.TempDir(), 1)[0], openStores(t, t.TempDir(), 1)[0]
	body := bytes.Repeat([]byte("0123456789abcdef"), 1<<14)
	if err := l.Put("big", bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	if err := l.ArchiveIfUnmodified(t.Context(), "big", ageOf(t, l, "big"), destination); err != nil {
		t.Fatal(err)
	}
	wantContent(t, destination, passCopyName(t, l, "big"), string(body))
	requireSource(t, l, "big", false)
}
