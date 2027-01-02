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

package objstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

func openLocal(t *testing.T, dir string) *local.Local {
	t.Helper()
	store, ok := local.New().(*local.Local)
	if !ok {
		t.Fatal("local.New() is not a *local.Local")
	}
	if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	return store
}

// openPersistent opens a store that keeps its policies in a file. Its manager
// accepts an archive policy without a destination, the in-memory one does not.
func openPersistent(t *testing.T) *local.Local {
	t.Helper()
	needsStoreLock(t)
	store := new(local.Local)
	if err := store.Configure(map[string]string{"path": t.TempDir(), "lifecycleManagerType": "persistent"}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	return store
}

// fill stores the policies and the keys, each with its own name as content and
// older than a retention of 1.
func fill(t *testing.T, store common.Storage, policies []common.LifecyclePolicy, keys ...string) {
	t.Helper()
	for _, p := range policies {
		if err := store.AddPolicy(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range keys {
		if err := store.Put(key, strings.NewReader(key)); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(time.Millisecond)
}

func readObject(t *testing.T, store common.Storage, key string) string {
	t.Helper()
	r, err := store.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err := errors.Join(err, r.Close()); err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// replacedLocal is a local store whose object is replaced once a pass has read
// its metadata, and at the latest just before the store archives it.
type replacedLocal struct {
	*local.Local
	replace func(key string)
}

func (r *replacedLocal) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	md, err := r.Local.GetMetadata(ctx, key)
	r.replace(key)
	return md, err
}

func (r *replacedLocal) ArchiveIfUnmodified(ctx context.Context, key string, lastModified time.Time, destination common.Archiver) error {
	r.replace(key)
	return r.Local.ArchiveIfUnmodified(ctx, key, lastModified, destination)
}

// TestApplyPolicies_ArchiveCopiesListedRevisionOnly: an object another store on
// the directory replaces during the pass is neither copied nor removed, and an
// unchanged one is copied, read back and removed (#224).
func TestApplyPolicies_ArchiveCopiesListedRevisionOnly(t *testing.T) {
	needsStoreLock(t)
	dir := t.TempDir()
	store, server := openLocal(t, dir), openLocal(t, dir)
	archiver := newRecordingArchiver(t)
	fill(t, store, []common.LifecyclePolicy{{ID: "p", Retention: 1, Action: "archive", Destination: archiver}}, "logs/a", "logs/b")

	replaced := false
	result, err := applyTo(t, &replacedLocal{Local: store, replace: func(key string) {
		if key != "logs/a" || replaced {
			return
		}
		replaced = true
		if err := server.Put(key, strings.NewReader("fresh")); err != nil {
			t.Error(err)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !replaced || result.ObjectsProcessed != 1 {
		t.Errorf("replaced = %v, ObjectsProcessed = %d, want true and 1", replaced, result.ObjectsProcessed)
	}
	if len(archiver.keys) != 1 || archivedKeys(archiver.keys)[0] != "logs/b" ||
		string(archiver.stored[archiver.keys[0]]) != "logs/b" {
		t.Errorf("the destination holds %q, want logs/b only", archiver.stored)
	}
	wantStored(t, server, map[string]bool{"logs/a": true, "logs/b": false})
	if got := readObject(t, server, "logs/a"); got != "fresh" {
		t.Errorf("logs/a = %q, want the replacement", got)
	}
}

// putOnlyArchiver is a destination that cannot be read back.
type putOnlyArchiver struct{ puts int }

func (p *putOnlyArchiver) Put(_ string, data io.Reader) error {
	p.puts++
	_, err := io.Copy(io.Discard, data)
	return err
}

// countingLocal is a local store that counts the conditional archive calls.
type countingLocal struct {
	*local.Local
	archives int
}

func (c *countingLocal) ArchiveIfUnmodified(ctx context.Context, key string, lastModified time.Time, destination common.Archiver) error {
	c.archives++
	return c.Local.ArchiveIfUnmodified(ctx, key, lastModified, destination)
}

// TestApplyPolicies_ArchiveDestinationWithOnlyPut: a destination that cannot be
// read back ends its policy after one call that copies nothing. The pass
// applies the other policy and names the first in its error.
func TestApplyPolicies_ArchiveDestinationWithOnlyPut(t *testing.T) {
	needsStoreLock(t)
	archiver := &putOnlyArchiver{}
	store := &countingLocal{Local: openLocal(t, t.TempDir())}
	fill(t, store, []common.LifecyclePolicy{
		{ID: "keep-copy", Prefix: "data/", Retention: 1, Action: "archive", Destination: archiver},
		{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"},
	}, "data/a", "data/b", "data/c", "logs/a")

	result, err := applyTo(t, store)
	wantNotSupported(t, err, "keep-copy")
	if strings.Contains(err.Error(), "expire") {
		t.Errorf("error %q names the policy that was applied", err)
	}
	if result == nil || result.PoliciesCount != 2 || result.ObjectsProcessed != 1 {
		t.Errorf("result = %+v, want two policies and one object", result)
	}
	if store.archives != 1 || archiver.puts != 0 {
		t.Errorf("%d archive calls and %d puts, want 1 and 0", store.archives, archiver.puts)
	}
	wantStored(t, store, map[string]bool{"data/a": true, "data/b": true, "data/c": true, "logs/a": false})
}

// passWarnings runs one pass over backend and returns its result, how many
// warnings named a policy as not applied, and its error.
func passWarnings(t *testing.T, backend common.Storage) (*ApplyPoliciesResult, int, error) {
	t.Helper()
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(previous)
	result, err := applyTo(t, backend)
	return result, strings.Count(logged.String(), "Lifecycle policy not applied"), err
}

// TestApplyPolicies_ArchiveWithoutDestination: an archive policy without a
// destination is named in the error and logged once, also when none of its
// objects is due. Its objects stay and the other policy is applied.
func TestApplyPolicies_ArchiveWithoutDestination(t *testing.T) {
	needsStoreLock(t)
	for name, retention := range map[string]time.Duration{"objects due": 1, "no object due": time.Hour} {
		t.Run(name, func(t *testing.T) {
			store := &countingLocal{Local: openPersistent(t)}
			fill(t, store, []common.LifecyclePolicy{
				{ID: "keep-copy", Prefix: "data/", Retention: retention, Action: "archive"},
				{ID: "expire", Prefix: "logs/", Retention: 1, Action: "delete"},
			}, "data/a", "data/b", "logs/a")

			result, warnings, err := passWarnings(t, store)
			wantNotSupported(t, err, "keep-copy")
			if strings.Contains(err.Error(), "expire") {
				t.Errorf("error %q names the policy that was applied", err)
			}
			if result == nil || result.PoliciesCount != 2 || result.ObjectsProcessed != 1 {
				t.Errorf("result = %+v, want two policies and one object", result)
			}
			if store.archives != 0 || warnings != 1 {
				t.Errorf("%d archive calls and %d warnings, want 0 and 1", store.archives, warnings)
			}
			wantStored(t, store, map[string]bool{"data/a": true, "data/b": true, "logs/a": false})
		})
	}
}

// TestApplyPolicies_DestinationLostDuringPass: a policy added again without its
// destination while the pass lists ends there. The next pass names it.
func TestApplyPolicies_DestinationLostDuringPass(t *testing.T) {
	store, archiver := openPersistent(t), newRecordingArchiver(t)
	policy := common.LifecyclePolicy{ID: "keep-copy", Prefix: "data/", Retention: 1, Action: "archive", Destination: archiver}
	fill(t, store, []common.LifecyclePolicy{policy}, "data/a", "data/b")

	result, warnings, err := passWarnings(t, &listedHook{Local: store, listed: func() {
		if err := store.RemovePolicy(policy.ID); err != nil {
			t.Error(err)
		}
		policy.Destination = nil
		if err := store.AddPolicy(policy); err != nil {
			t.Error(err)
		}
	}})
	if err != nil || warnings != 0 {
		t.Errorf("error = %v with %d warnings, want neither", err, warnings)
	}
	if result == nil || result.ObjectsProcessed != 0 || len(archiver.keys) != 0 {
		t.Errorf("result = %+v, archived %v, want nothing", result, archiver.keys)
	}
	wantStored(t, store, map[string]bool{"data/a": true, "data/b": true})

	_, warnings, err = passWarnings(t, store)
	wantNotSupported(t, err, "keep-copy")
	if warnings != 1 {
		t.Errorf("the next pass logged %d warnings, want 1", warnings)
	}
}

// flipFactory gives an encrypter that inverts every bit.
type flipFactory struct{}

func (flipFactory) DefaultKeyID() string                          { return "flip" }
func (flipFactory) GetEncrypter(string) (common.Encrypter, error) { return flipFactory{}, nil }
func (flipFactory) Close() error                                  { return nil }
func (flipFactory) Algorithm() string                             { return "flip" }
func (flipFactory) KeyID() string                                 { return "flip" }

func (flipFactory) Encrypt(_ context.Context, plain io.Reader) (io.ReadCloser, error) {
	data, err := io.ReadAll(plain)
	if err != nil {
		return nil, err
	}
	for i := range data {
		data[i] = ^data[i]
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f flipFactory) Decrypt(ctx context.Context, stored io.Reader) (io.ReadCloser, error) {
	return f.Encrypt(ctx, stored)
}

// metadataArchiver is a recordingArchiver that also keeps the metadata of an
// object, as the archive of an encrypted object needs.
type metadataArchiver struct {
	recordingArchiver
	metadata map[string]*common.Metadata
}

func newMetadataArchiver(t *testing.T) *metadataArchiver {
	t.Helper()
	return &metadataArchiver{recordingArchiver: recordingArchiver{apart: openLocal(t, t.TempDir())}}
}

func (m *metadataArchiver) PutWithMetadata(_ context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if m.metadata == nil {
		m.metadata = make(map[string]*common.Metadata)
	}
	m.metadata[key] = metadata
	return m.Put(key, data)
}

func (m *metadataArchiver) GetMetadata(_ context.Context, key string) (*common.Metadata, error) {
	metadata, ok := m.metadata[key]
	if !ok {
		return nil, common.ErrKeyNotFound
	}
	return metadata, nil
}

// TestApplyPolicies_EncryptedLocalArchives: a manual pass archives through the
// encryption wrapper the bytes and the metadata a direct Archive on the wrapper
// hands over, the bytes being the stored ones, and removes the objects with
// their sidecars.
func TestApplyPolicies_EncryptedLocalArchives(t *testing.T) {
	needsStoreLock(t)
	dir := t.TempDir()
	keys := []string{"logs/a", "logs/b"}
	archiver, direct := newMetadataArchiver(t), newMetadataArchiver(t)
	backend := common.NewEncryptedStorage(openLocal(t, dir), flipFactory{})
	fill(t, backend, []common.LifecyclePolicy{{ID: "p", Retention: 1, Action: "archive", Destination: archiver}}, keys...)
	for _, key := range keys {
		if err := backend.Archive(key, direct); err != nil {
			t.Fatal(err)
		}
	}

	result, err := applyTo(t, backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.ObjectsProcessed != len(keys) {
		t.Errorf("ObjectsProcessed = %d, want %d", result.ObjectsProcessed, len(keys))
	}
	copies := make(map[string]string, len(keys))
	for i, key := range archivedKeys(archiver.keys) {
		copies[key] = archiver.keys[i]
	}
	for _, key := range keys {
		r, err := archiver.GetWithContext(t.Context(), copies[key])
		if err != nil {
			t.Fatalf("%s was not archived: %v", key, err)
		}
		got, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, direct.stored[key]) || string(got) == key {
			t.Errorf("archived %q for %s, want the stored bytes %q", got, key, direct.stored[key])
		}
		sent, copied := archiver.metadata[copies[key]], direct.metadata[key]
		if sent == nil || !reflect.DeepEqual(copied, sent) {
			t.Errorf("direct copy of %s got metadata %+v, want %+v", key, copied, sent)
		}
	}
	wantStored(t, backend, map[string]bool{"logs/a": false, "logs/b": false})
	if left, err := filepath.Glob(filepath.Join(dir, "logs", "*")); err != nil || len(left) != 0 {
		t.Errorf("left in the store: %v, %v, want no object and no sidecar", left, err)
	}
}

// busyLocal is a local store whose lock another process takes after the first
// action and keeps.
type busyLocal struct {
	*local.Local
	calls int
}

func (b *busyLocal) lock() error {
	b.calls++
	if b.calls > 1 {
		return fmt.Errorf("%w: the store lock is held", common.ErrUnavailable)
	}
	return nil
}

func (b *busyLocal) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	if err := b.lock(); err != nil {
		return err
	}
	return b.Local.DeleteIfUnmodified(ctx, key, lastModified)
}

func (b *busyLocal) ArchiveIfUnmodified(ctx context.Context, key string, lastModified time.Time, destination common.Archiver) error {
	if err := b.lock(); err != nil {
		return err
	}
	return b.Local.ArchiveIfUnmodified(ctx, key, lastModified, destination)
}

// TestApplyPolicies_StopsWhenStoreUnavailable: a delete or an archive that does
// not get the store lock ends the pass for every policy, so the pass waits for
// the lock once and not once per object.
func TestApplyPolicies_StopsWhenStoreUnavailable(t *testing.T) {
	needsStoreLock(t)
	for _, action := range []string{"delete", "archive"} {
		t.Run(action, func(t *testing.T) {
			store := &busyLocal{Local: openLocal(t, t.TempDir())}
			fill(t, store, []common.LifecyclePolicy{
				{ID: "first", Prefix: "a/", Retention: 1, Action: action, Destination: newRecordingArchiver(t)},
				{ID: "second", Prefix: "b/", Retention: 1, Action: "delete"},
			}, "a/1", "a/2", "a/3", "b/1")

			result, err := applyTo(t, store)
			if !errors.Is(err, common.ErrUnavailable) || common.Classify(err) != common.CodeUnavailable {
				t.Fatalf("error = %v, want ErrUnavailable", err)
			}
			if result == nil || result.PoliciesCount != 2 || result.ObjectsProcessed != 1 {
				t.Errorf("result = %+v, want two policies and one object", result)
			}
			if store.calls != 2 {
				t.Errorf("%d actions reached the store, want 2", store.calls)
			}
			wantStored(t, store, map[string]bool{"a/1": false, "a/2": true, "a/3": true, "b/1": true})
		})
	}
}
