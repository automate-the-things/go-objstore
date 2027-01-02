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
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// mockArchiver keeps what it is given, so an archived object can be read back.
type mockArchiver struct {
	keys   []string
	bodies map[string][]byte
}

func (m *mockArchiver) Put(key string, r io.Reader) error {
	m.keys = append(m.keys, key)
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if m.bodies == nil {
		m.bodies = make(map[string][]byte)
	}
	m.bodies[key] = data
	return nil
}

func (m *mockArchiver) GetWithContext(_ context.Context, key string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(m.bodies[key])), nil
}

func TestLifecycle_Process_Delete(t *testing.T) {
	requireFileLock(t)
	dir := t.TempDir()
	s := New()
	if err := s.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	ll := s.(*Local)

	// Ensure we're using the in-memory lifecycle manager for this test
	memManager, ok := ll.lifecycleManager.(*LifecycleManager)
	if !ok {
		t.Fatal("expected in-memory lifecycle manager")
	}

	// create old file matching prefix
	key := "logs/old.txt"
	if err := s.Put(key, bytes.NewBufferString("data")); err != nil {
		t.Fatal(err)
	}
	// set modtime to past
	path := filepath.Join(dir, key)
	ageObject(t, ll, dir, key, time.Now().Add(-48*time.Hour))

	// add policy to delete anything under logs/ older than 1h
	if err := s.AddPolicy(common.LifecyclePolicy{ID: "p1", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}

	memManager.Process(ll)

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected file deleted by lifecycle, got err=%v", err)
	}
}

// An object replaced between lifecycle expiry's decision and its delete
// survives: the delete re-reads the age under the key's write lock (#224).
func TestLifecycle_Process_ReplacedAfterDecisionSurvives(t *testing.T) {
	dir := t.TempDir()
	s := New()
	if err := s.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	ll := s.(*Local)
	memManager, ok := ll.lifecycleManager.(*LifecycleManager)
	if !ok {
		t.Fatal("expected in-memory lifecycle manager")
	}

	key := "logs/old.txt"
	if err := s.Put(key, bytes.NewBufferString("old")); err != nil {
		t.Fatal(err)
	}
	ageObject(t, ll, dir, key, time.Now().Add(-48*time.Hour))
	if err := s.AddPolicy(common.LifecyclePolicy{ID: "p1", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}

	replaced := false
	ll.afterJudge = func(k string) {
		if k != key || replaced {
			return
		}
		replaced = true
		if err := s.Put(key, bytes.NewBufferString("new")); err != nil {
			t.Errorf("replacing %s: %v", key, err)
		}
	}
	memManager.Process(ll)

	if !replaced {
		t.Fatal("lifecycle never decided to expire the old object")
	}
	rc, err := s.Get(key)
	if err != nil {
		t.Fatalf("replacement written after the expiry decision was deleted: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, err := io.ReadAll(rc)
	if err != nil || string(got) != "new" {
		t.Fatalf("Get(%s) = %q, %v; want the replacement %q", key, got, err, "new")
	}
}

func TestLifecycle_Process_Archive(t *testing.T) {
	requireFileLock(t)
	dir := t.TempDir()
	s := New()
	if err := s.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	ll := s.(*Local)

	// Ensure we're using the in-memory lifecycle manager for this test
	memManager, ok := ll.lifecycleManager.(*LifecycleManager)
	if !ok {
		t.Fatal("expected in-memory lifecycle manager")
	}

	key := "docs/old.txt"
	if err := s.Put(key, bytes.NewBufferString("data")); err != nil {
		t.Fatal(err)
	}
	ageObject(t, ll, dir, key, time.Now().Add(-72*time.Hour))

	ma := &mockArchiver{}
	if err := s.AddPolicy(common.LifecyclePolicy{ID: "p2", Prefix: "docs/", Retention: time.Hour, Action: "archive", Destination: ma}); err != nil {
		t.Fatal(err)
	}

	memManager.Process(ll)

	name, err := ll.archiveName(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(ma.keys) != 1 || ma.keys[0] != name {
		t.Fatalf("expected archived key %s, got %v", name, ma.keys)
	}
}

// staleSidecar leaves key as a PUT that ended between its two renames does:
// put publishes the data "new", and the sidecar of the expired object it
// replaced stays, last written at when.
func staleSidecar(t *testing.T, put *Local, dir, key string, when time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(dir, key)+metadataSuffix, when, when); err != nil {
		t.Fatal(err)
	}
	root, err := put.fsRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(root, rootName(key), 0644, func(w io.Writer) error {
		_, werr := io.WriteString(w, "new")
		return werr
	}); err != nil {
		t.Fatal(err)
	}
}

// wantContent checks that key is still stored with the data want.
func wantContent(t *testing.T, l *Local, key, want string) {
	t.Helper()
	rc, err := l.Get(key)
	if err != nil {
		t.Fatalf("Get(%s): %v; want the object kept", key, err)
	}
	defer func() { _ = rc.Close() }()
	got, err := io.ReadAll(rc)
	if err != nil || string(got) != want {
		t.Fatalf("Get(%s) = %q, %v; want %q", key, got, err, want)
	}
}

// New data under an older sidecar, as a failed metadata save leaves it, is
// aged by its data file: the scheduled pass neither deletes nor archives it,
// and a manual pass, which ages objects by the listing and deletes with
// DeleteIfUnmodified, keeps it too (#224).
func TestLifecycle_StaleSidecarKeepsNewData(t *testing.T) {
	const key = "logs/old.txt"
	old := time.Now().Add(-48 * time.Hour)
	setup := func(t *testing.T) (*Local, string) {
		t.Helper()
		dir := t.TempDir()
		l := new(Local)
		if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		if err := l.PutWithMetadata(context.Background(), key, bytes.NewBufferString("old"),
			&common.Metadata{Custom: map[string]string{"owner": "ops"}}); err != nil {
			t.Fatal(err)
		}
		ageObject(t, l, dir, key, old)
		staleSidecar(t, l, dir, key, old)
		return l, dir
	}

	t.Run("scheduled delete", func(t *testing.T) {
		l, _ := setup(t)
		if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
			t.Fatal(err)
		}
		l.processLifecycle(t.Context())
		wantContent(t, l, key, "new")
	})

	t.Run("scheduled archive", func(t *testing.T) {
		l, _ := setup(t)
		ma := &mockArchiver{}
		if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "archive", Destination: ma}); err != nil {
			t.Fatal(err)
		}
		l.processLifecycle(t.Context())
		if len(ma.keys) != 0 {
			t.Fatalf("archived %v, want nothing", ma.keys)
		}
	})

	t.Run("manual", func(t *testing.T) {
		l, _ := setup(t)
		listed, err := l.ListWithOptions(context.Background(), &common.ListOptions{Prefix: "logs/"})
		if err != nil {
			t.Fatal(err)
		}
		if len(listed.Objects) != 1 {
			t.Fatalf("listed %d objects, want 1", len(listed.Objects))
		}
		md := listed.Objects[0].Metadata
		if age := time.Since(md.LastModified); age > time.Hour {
			t.Errorf("listed age = %v, want the age of the new data", age)
		}
		if md.Custom["owner"] != "ops" {
			t.Errorf("listed custom metadata = %v, want the sidecar's", md.Custom)
		}
		// The revision an earlier listing showed is no longer the object.
		requireFileLock(t)
		if err := l.DeleteIfUnmodified(context.Background(), key, old); !errors.Is(err, common.ErrObjectChanged) {
			t.Errorf("DeleteIfUnmodified(old revision) = %v, want ErrObjectChanged", err)
		}
		wantContent(t, l, key, "new")
	})

	t.Run("expires by the data file's age", func(t *testing.T) {
		requireFileLock(t)
		l, dir := setup(t)
		if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
			t.Fatal(err)
		}
		// Newer than the sidecar, and past the retention as well.
		when := old.Add(time.Hour)
		if err := os.Chtimes(filepath.Join(dir, key), when, when); err != nil {
			t.Fatal(err)
		}
		l.processLifecycle(t.Context())
		if _, err := os.Stat(filepath.Join(dir, key)); !os.IsNotExist(err) {
			t.Fatalf("expected %s deleted, got err=%v", key, err)
		}
	})
}

// A sidecar with the same modification time as the data file is current:
// its LastModified is the object's age.
func TestLifecycle_SidecarWithEqualTimeIsCurrent(t *testing.T) {
	requireFileLock(t)
	dir := t.TempDir()
	l := new(Local)
	if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	key := "logs/old.txt"
	if err := l.Put(key, bytes.NewBufferString("data")); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, dir, key, time.Now().Add(-48*time.Hour))
	now := time.Now()
	for _, p := range []string{key, key + metadataSuffix} {
		if err := os.Chtimes(filepath.Join(dir, p), now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	l.processLifecycle(t.Context())
	if _, err := os.Stat(filepath.Join(dir, key)); !os.IsNotExist(err) {
		t.Fatalf("expected %s deleted, got err=%v", key, err)
	}
}

// An object with no sidecar expires by its data file's age.
func TestLifecycle_NoSidecarExpiresByDataAge(t *testing.T) {
	requireFileLock(t)
	dir := t.TempDir()
	l := new(Local)
	if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	old := time.Now().Add(-48 * time.Hour)
	for _, name := range []string{"old.txt", "new.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(dir, "old.txt"), old, old); err != nil {
		t.Fatal(err)
	}
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	l.processLifecycle(t.Context())
	if _, err := os.Stat(filepath.Join(dir, "old.txt")); !os.IsNotExist(err) {
		t.Errorf("expected old.txt deleted, got err=%v", err)
	}
	wantContent(t, l, "new.txt", "data")
}
