package local

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// newStaleSidecarStore returns a store with a one-hour delete policy on
// "logs/" and the object key stored 48 hours ago (data and sidecar).
func newStaleSidecarStore(t *testing.T, key string) (*Local, string) {
	t.Helper()
	dir := t.TempDir()
	l := new(Local)
	if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	policy := common.LifecyclePolicy{ID: "expire-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}
	if err := l.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	if err := l.Put(key, bytes.NewBufferString("old")); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, dir, key, time.Now().Add(-48*time.Hour))
	return l, dir
}

// publishData writes new data for key the way another writer sharing the
// directory does before it saves the sidecar: the data file is replaced
// and the old, expired sidecar is left in place.
func publishData(t *testing.T, dir, key, content string) {
	t.Helper()
	path := filepath.Join(dir, key)
	tmp := path + ".publish"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func assertData(t *testing.T, dir, key, want string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil {
		t.Fatalf("%s: %v (the replacement data was expired)", key, err)
	}
	if string(got) != want {
		t.Fatalf("%s = %q, want %q", key, got, want)
	}
}

// Data published before its sidecar (or with a failed sidecar save) is
// newer than the sidecar's LastModified: the scheduled pass keeps it.
func TestLocal_ScheduledPassKeepsDataNewerThanSidecar(t *testing.T) {
	const key = "logs/a.txt"
	l, dir := newStaleSidecarStore(t, key)

	publishData(t, dir, key, "new")
	l.processLifecycle()

	assertData(t, dir, key, "new")
}

// The window between data publication and metadata publication opens while
// the scheduled pass runs: the walk judged the old object expired, then a
// writer published new data before the pass took the key. The pass must
// not delete the new data.
func TestLocal_ScheduledPassKeepsDataPublishedDuringPass(t *testing.T) {
	const key = "logs/a.txt"
	l, dir := newStaleSidecarStore(t, key)

	hooked := false
	l.expiryHook = func(k string) {
		if k == key {
			hooked = true
			publishData(t, dir, k, "new")
		}
	}
	l.processLifecycle()

	if !hooked {
		t.Fatal("the scheduled pass did not judge the old object expired")
	}
	assertData(t, dir, key, "new")
}

// Control: with the sidecar describing the data, the same pass expires it.
func TestLocal_ScheduledPassExpiresWhenSidecarDescribesData(t *testing.T) {
	const key = "logs/a.txt"
	l, dir := newStaleSidecarStore(t, key)

	l.processLifecycle()

	if _, err := os.Stat(filepath.Join(dir, key)); !os.IsNotExist(err) {
		t.Fatalf("%s: stat err = %v, want it expired", key, err)
	}
}

// The manual pass's conditional delete refuses the same stale state.
func TestLocal_DeleteIfUnmodifiedRefusesDataNewerThanSidecar(t *testing.T) {
	const key = "logs/a.txt"
	l, dir := newStaleSidecarStore(t, key)
	md, err := l.loadMetadata(key)
	if err != nil {
		t.Fatal(err)
	}

	publishData(t, dir, key, "new")
	err = l.DeleteIfUnmodified(context.Background(), key, md.LastModified)

	if !errors.Is(err, common.ErrObjectChanged) {
		t.Fatalf("DeleteIfUnmodified err = %v, want ErrObjectChanged", err)
	}
	assertData(t, dir, key, "new")
}
