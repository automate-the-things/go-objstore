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

// publishDataOnly writes key's data file the way a writer publishes it
// before saving its sidecar: the old sidecar stays behind, and the data
// file's modification time is now.
func publishDataOnly(t *testing.T, dir, key string, data string) {
	t.Helper()
	p := filepath.Join(dir, key)
	tmp := p + ".publish"
	if err := os.WriteFile(tmp, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
}

func newStaleSidecarStore(t *testing.T, key string) (*Local, string) {
	t.Helper()
	dir := t.TempDir()
	l := new(Local)
	if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "expire-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Put(key, bytes.NewBufferString("old")); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, dir, key, time.Now().Add(-48*time.Hour))
	return l, dir
}

// A replacement published before its sidecar is saved (by another
// instance sharing the directory, or a write whose metadata save failed)
// is new data: the scheduled pass keeps it although the old sidecar is
// past retention.
func TestLocal_ScheduledPassKeepsDataNewerThanSidecar(t *testing.T) {
	key := "logs/replaced.txt"
	l, dir := newStaleSidecarStore(t, key)

	publishDataOnly(t, dir, key, "new")
	l.processLifecycle()

	got, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil {
		t.Fatalf("scheduled pass deleted data newer than its sidecar: %v", err)
	}
	if string(got) != "new" {
		t.Fatalf("data = %q, want the replacement", got)
	}
}

// The replacement lands after the pass judged the old revision expired
// and before it rechecks under the key lock: the recheck sees a revision
// it did not judge and keeps it.
func TestLocal_ScheduledPassKeepsDataPublishedAfterJudging(t *testing.T) {
	key := "logs/raced.txt"
	l, dir := newStaleSidecarStore(t, key)

	l.expiryHook = func(k string) {
		if k == key {
			publishDataOnly(t, dir, key, "new")
		}
	}
	l.processLifecycle()

	got, err := os.ReadFile(filepath.Join(dir, key))
	if err != nil {
		t.Fatalf("scheduled pass deleted data published during the pass: %v", err)
	}
	if string(got) != "new" {
		t.Fatalf("data = %q, want the replacement", got)
	}
}

// A manual pass that judged the old sidecar cannot delete the replacement.
func TestLocal_DeleteIfUnmodifiedRefusesDataNewerThanSidecar(t *testing.T) {
	key := "logs/manual.txt"
	l, dir := newStaleSidecarStore(t, key)

	md, err := l.loadMetadata(key)
	if err != nil {
		t.Fatal(err)
	}
	publishDataOnly(t, dir, key, "new")

	err = l.DeleteIfUnmodified(context.Background(), key, md.LastModified)
	if !errors.Is(err, common.ErrObjectChanged) {
		t.Fatalf("DeleteIfUnmodified = %v, want ErrObjectChanged", err)
	}
	if _, err := os.Stat(filepath.Join(dir, key)); err != nil {
		t.Fatalf("replacement deleted: %v", err)
	}
}

// Once both the data and the sidecar are past retention, the object
// still expires: the guard only protects a revision newer than its age.
func TestLocal_ScheduledPassStillExpiresAgedObject(t *testing.T) {
	key := "logs/aged.txt"
	l, dir := newStaleSidecarStore(t, key)

	l.processLifecycle()

	if _, err := os.Stat(filepath.Join(dir, key)); !os.IsNotExist(err) {
		t.Fatalf("aged object kept: %v", err)
	}
}
