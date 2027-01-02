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
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// keyedEncrypter binds its ciphertext to its key id, so decrypting with any
// other key fails the way a real cipher would.
type keyedEncrypter struct{ id string }

func (k *keyedEncrypter) prefix() []byte { return []byte("ENC[" + k.id + "]:") }

func (k *keyedEncrypter) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(append(k.prefix(), b...))), nil
}

func (k *keyedEncrypter) Decrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(b, k.prefix()) {
		return nil, fmt.Errorf("ciphertext not sealed with key %q", k.id)
	}
	return io.NopCloser(bytes.NewReader(bytes.TrimPrefix(b, k.prefix()))), nil
}

func (k *keyedEncrypter) Algorithm() string { return "TEST-KEYED" }
func (k *keyedEncrypter) KeyID() string     { return k.id }

// rotatingFactory is an at-rest key store whose default key can rotate.
type rotatingFactory struct {
	def  string
	keys map[string]common.Encrypter
}

func newRotatingFactory(def string, ids ...string) *rotatingFactory {
	f := &rotatingFactory{def: def, keys: map[string]common.Encrypter{}}
	for _, id := range ids {
		f.keys[id] = &keyedEncrypter{id: id}
	}
	return f
}

func (f *rotatingFactory) GetEncrypter(id string) (common.Encrypter, error) {
	if id == "" {
		id = f.def
	}
	if e, ok := f.keys[id]; ok {
		return e, nil
	}
	return nil, errors.New("unknown key id")
}
func (f *rotatingFactory) DefaultKeyID() string { return f.def }
func (f *rotatingFactory) Close() error         { return nil }

func newAtRestLocal(t *testing.T, f common.EncrypterFactory) *Local {
	t.Helper()
	l := New().(*Local)
	if err := l.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
		t.Fatalf("configure: %v", err)
	}
	l.SetAtRestEncrypterFactory(f)
	return l
}

func readAll(t *testing.T, l *Local, key string) (string, error) {
	t.Helper()
	r, err := l.GetWithContext(context.Background(), key)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	return string(b), err
}

// TestAtRestReadUsesRecordedKeyID: an object written under key A still
// reads after the default rotates to key B (#243).
func TestAtRestReadUsesRecordedKeyID(t *testing.T) {
	f := newRotatingFactory("A", "A", "B")
	l := newAtRestLocal(t, f)
	if err := l.Put("old.txt", strings.NewReader("under A")); err != nil {
		t.Fatalf("put: %v", err)
	}

	f.def = "B"
	if err := l.Put("new.txt", strings.NewReader("under B")); err != nil {
		t.Fatalf("put: %v", err)
	}

	for key, want := range map[string]string{"old.txt": "under A", "new.txt": "under B"} {
		got, err := readAll(t, l, key)
		if err != nil {
			t.Fatalf("get %s after rotation: %v", key, err)
		}
		if got != want {
			t.Fatalf("get %s = %q, want %q", key, got, want)
		}
	}
}

// A put that fails on its metadata after an at-rest key rotation leaves the
// old bytes and the old key ID: the new ciphertext is never published with
// the old key ID in the sidecar (#243).
func TestAtRestFailedPutKeepsOldVersion(t *testing.T) {
	f := newRotatingFactory("A", "A", "B")
	l := newAtRestLocal(t, f)
	if err := l.Put("obj.txt", strings.NewReader("under A")); err != nil {
		t.Fatalf("put: %v", err)
	}

	f.def = "B"
	bad := &common.Metadata{Custom: map[string]string{"": "invalid"}}
	if err := l.PutWithMetadata(context.Background(), "obj.txt", strings.NewReader("under B"), bad); err == nil {
		t.Fatal("put with invalid metadata succeeded")
	}

	got, err := readAll(t, l, "obj.txt")
	if err != nil {
		t.Fatalf("get after failed put: %v", err)
	}
	if got != "under A" {
		t.Fatalf("get = %q, want %q", got, "under A")
	}
	md, err := l.GetMetadata(context.Background(), "obj.txt")
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if id := md.Custom["at_rest_encryption_key_id"]; id != "A" {
		t.Fatalf("key id = %q, want A", id)
	}
}

// dataArchiver records what Archive copies.
type dataArchiver struct {
	mu   sync.Mutex
	data []string
}

func (d *dataArchiver) Put(_ string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.data = append(d.data, string(b))
	d.mu.Unlock()
	return nil
}

// An Archive that overlaps a Delete either copies the plaintext or finds no
// object: Delete removes the data and its sidecar under the key lock, so
// Archive never reads the ciphertext without its at-rest key ID (#243).
func TestAtRestArchiveOverlappingDelete(t *testing.T) {
	f := newRotatingFactory("A", "A", "B")
	l := newAtRestLocal(t, f)
	for i := 0; i < 300; i++ {
		f.def = "A"
		if err := l.Put("obj.txt", strings.NewReader("under A")); err != nil {
			t.Fatalf("put: %v", err)
		}
		f.def = "B" // an object read without its key ID decrypts with B and fails
		dest := &dataArchiver{}
		var wg sync.WaitGroup
		var archErr error
		wg.Add(2)
		go func() { defer wg.Done(); archErr = l.Archive("obj.txt", dest) }()
		go func() { defer wg.Done(); _ = l.Delete("obj.txt") }()
		wg.Wait()
		if archErr != nil && !errors.Is(archErr, common.ErrKeyNotFound) {
			t.Fatalf("iteration %d: Archive overlapping Delete: %v", i, archErr)
		}
		for _, d := range dest.data {
			if d != "under A" {
				t.Fatalf("iteration %d: archived %q", i, d)
			}
		}
	}
}

// Closing an encrypted Get closes the object file too (#243).
func TestAtRestGetCloseClosesFile(t *testing.T) {
	l := newAtRestLocal(t, newRotatingFactory("A", "A"))
	if err := l.Put("obj.txt", strings.NewReader("under A")); err != nil {
		t.Fatalf("put: %v", err)
	}
	openFDs := func() int {
		fds, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skipf("no /proc/self/fd: %v", err)
		}
		return len(fds)
	}
	before := openFDs()
	for i := 0; i < 20; i++ {
		if got, err := readAll(t, l, "obj.txt"); err != nil || got != "under A" {
			t.Fatalf("get = %q, %v", got, err)
		}
	}
	if after := openFDs(); after-before >= 10 {
		t.Fatalf("open files grew from %d to %d over 20 closed gets", before, after)
	}
}

// TestAtRestReadUnknownKeyIDFails: a recorded key id the factory does not
// know fails the read instead of falling back to the default key.
func TestAtRestReadUnknownKeyIDFails(t *testing.T) {
	f := newRotatingFactory("A", "A")
	l := newAtRestLocal(t, f)
	if err := l.Put("obj.txt", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	md, err := l.loadMetadata("obj.txt")
	if err != nil {
		t.Fatalf("load metadata: %v", err)
	}
	md.Custom["at_rest_encryption_key_id"] = "gone"
	if err := l.saveMetadata("obj.txt", md); err != nil {
		t.Fatalf("save metadata: %v", err)
	}

	_, err = readAll(t, l, "obj.txt")
	if err == nil || !strings.Contains(err.Error(), `"gone"`) {
		t.Fatalf("get with unknown key id: err = %v, want failure naming the id", err)
	}
}

// TestAtRestUpdateMetadataKeepsKeyID checks that UpdateMetadata keeps the
// recorded at-rest key id, ignores a caller supplied one (in any case), and
// does so for nil metadata too, so the object still decrypts after the
// default key changes (#243).
func TestAtRestUpdateMetadataKeepsKeyID(t *testing.T) {
	for name, md := range map[string]*common.Metadata{
		"forged id":       {Custom: map[string]string{"at_rest_encryption_key_id": "B", "owner": "x"}},
		"forged id upper": {Custom: map[string]string{"AT_REST_ENCRYPTION_KEY_ID": "B"}},
		"forged unknown":  {Custom: map[string]string{"at_rest_encryption_key_id": "gone"}},
		"no custom":       {ContentType: "text/plain"},
		"nil":             nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newRotatingFactory("A", "A", "B")
			l := newAtRestLocal(t, f)
			if err := l.Put("obj.txt", strings.NewReader("under A")); err != nil {
				t.Fatalf("put: %v", err)
			}
			if err := l.UpdateMetadata(context.Background(), "obj.txt", md); err != nil {
				t.Fatalf("update metadata: %v", err)
			}

			stored, err := l.loadMetadata("obj.txt")
			if err != nil {
				t.Fatalf("load metadata: %v", err)
			}
			if got := stored.Custom["at_rest_encryption_key_id"]; got != "A" {
				t.Fatalf("stored at_rest_encryption_key_id = %q, want %q", got, "A")
			}
			if _, ok := stored.Custom["AT_REST_ENCRYPTION_KEY_ID"]; ok {
				t.Fatalf("caller supplied AT_REST_ENCRYPTION_KEY_ID was stored")
			}
			if md != nil && md.Custom["owner"] != "" && stored.Custom["owner"] != "x" {
				t.Fatalf("stored owner = %q, want %q", stored.Custom["owner"], "x")
			}

			f.def = "B"
			got, err := readAll(t, l, "obj.txt")
			if err != nil {
				t.Fatalf("get after update and rotation: %v", err)
			}
			if got != "under A" {
				t.Fatalf("get = %q, want %q", got, "under A")
			}
		})
	}
}

// TestAtRestUpdateMetadataNoSidecar checks that an object without a sidecar
// still takes the caller's metadata, minus any at-rest entries.
func TestAtRestUpdateMetadataNoSidecar(t *testing.T) {
	l := newAtRestLocal(t, newRotatingFactory("A", "A"))
	if err := l.Put("obj.txt", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	root, err := l.fsRoot()
	if err != nil {
		t.Fatalf("root: %v", err)
	}
	if err := root.Remove(rootName("obj.txt") + metadataSuffix); err != nil {
		t.Fatalf("remove sidecar: %v", err)
	}

	md := &common.Metadata{Custom: map[string]string{"owner": "x", "at_rest_encryption_key_id": "gone"}}
	if err := l.UpdateMetadata(context.Background(), "obj.txt", md); err != nil {
		t.Fatalf("update metadata: %v", err)
	}
	stored, err := l.loadMetadata("obj.txt")
	if err != nil {
		t.Fatalf("load metadata: %v", err)
	}
	if stored.Custom["owner"] != "x" {
		t.Fatalf("stored owner = %q, want %q", stored.Custom["owner"], "x")
	}
	if id, ok := stored.Custom["at_rest_encryption_key_id"]; ok {
		t.Fatalf("caller supplied at_rest_encryption_key_id %q was stored", id)
	}
	if md.Custom["at_rest_encryption_key_id"] != "gone" {
		t.Fatalf("caller's metadata was modified")
	}
}

// TestAtRestReadNoKeyIDUsesDefault: an object whose metadata records no key
// id (written before ids were recorded) decrypts with the default key.
func TestAtRestReadNoKeyIDUsesDefault(t *testing.T) {
	f := newRotatingFactory("A", "A")
	l := newAtRestLocal(t, f)
	if err := l.Put("obj.txt", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	md, err := l.loadMetadata("obj.txt")
	if err != nil {
		t.Fatalf("load metadata: %v", err)
	}
	delete(md.Custom, "at_rest_encryption_key_id")
	if err := l.saveMetadata("obj.txt", md); err != nil {
		t.Fatalf("save metadata: %v", err)
	}
	if got, err := readAll(t, l, "obj.txt"); err != nil || got != "data" {
		t.Fatalf("get = %q, %v; want %q", got, err, "data")
	}
}

// TestAtRestMultipartPartsSurviveRotation: parts staged under key A are
// decrypted with key A when the upload completes after a rotation to B.
func TestAtRestMultipartPartsSurviveRotation(t *testing.T) {
	ctx := context.Background()
	f := newRotatingFactory("A", "A", "B")
	l := newAtRestLocal(t, f)

	id, err := l.InitiateMultipartUpload(ctx, "mp.txt", nil)
	if err != nil {
		t.Fatalf("initiate: %v", err)
	}
	one := strings.Repeat("1", 5<<20)
	p1, err := l.UploadPart(ctx, "mp.txt", id, 1, strings.NewReader(one), int64(len(one)))
	if err != nil {
		t.Fatalf("upload part 1: %v", err)
	}
	f.def = "B"
	p2, err := l.UploadPart(ctx, "mp.txt", id, 2, strings.NewReader("part-two"), 8)
	if err != nil {
		t.Fatalf("upload part 2: %v", err)
	}
	parts := []common.CompletedPart{{PartNumber: 1, ETag: p1.ETag}, {PartNumber: 2, ETag: p2.ETag}}
	if err := l.CompleteMultipartUpload(ctx, "mp.txt", id, parts); err != nil {
		t.Fatalf("complete after rotation: %v", err)
	}
	if got, err := readAll(t, l, "mp.txt"); err != nil || got != one+"part-two" {
		t.Fatalf("get: len %d, err %v; want len %d", len(got), err, len(one)+8)
	}
	md, err := l.loadMetadata("mp.txt")
	if err != nil {
		t.Fatalf("load metadata: %v", err)
	}
	if md.Custom["at_rest_encryption_key_id"] != "B" {
		t.Fatalf("completed object key id = %q, want B", md.Custom["at_rest_encryption_key_id"])
	}
}

type putOnlyArchiver struct{ puts int }

func (p *putOnlyArchiver) Put(string, io.Reader) error { p.puts++; return nil }

func putClientEncrypted(t *testing.T, l *Local) {
	t.Helper()
	md := &common.Metadata{Custom: map[string]string{
		"encryption_algorithm": "AES-256-GCM",
		"encryption_key_id":    "dek-1",
	}}
	if err := l.PutWithMetadata(context.Background(), "obj", strings.NewReader("ciphertext"), md); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
}

// TestArchiveKeepsEncryptionMetadata: archiving a client-side encrypted
// object from an at-rest encrypted store keeps encryption_* on the copy,
// drops the source's at-rest keys, and writes the at-rest plaintext (#243).
func TestArchiveKeepsEncryptionMetadata(t *testing.T) {
	src := newAtRestLocal(t, newRotatingFactory("A", "A"))
	putClientEncrypted(t, src)

	dst := New().(*Local)
	if err := dst.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if err := src.Archive("obj", dst); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	md, err := dst.loadMetadata("obj")
	if err != nil {
		t.Fatalf("destination metadata: %v", err)
	}
	if md.Custom["encryption_key_id"] != "dek-1" || md.Custom["encryption_algorithm"] != "AES-256-GCM" {
		t.Fatalf("archived metadata lost encryption_*: %v", md.Custom)
	}
	if _, ok := md.Custom["at_rest_encryption_key_id"]; ok {
		t.Fatalf("source at-rest key id carried to destination: %v", md.Custom)
	}
	if got, err := readAll(t, dst, "obj"); err != nil || got != "ciphertext" {
		t.Fatalf("archived data = %q, %v", got, err)
	}
}

// TestArchiveEncryptedRefusesMetadataLessDestination: a destination that
// cannot store metadata is refused with a clear error, nothing written.
func TestArchiveEncryptedRefusesMetadataLessDestination(t *testing.T) {
	src := newAtRestLocal(t, newRotatingFactory("A", "A"))
	putClientEncrypted(t, src)
	dst := &putOnlyArchiver{}
	if err := src.Archive("obj", dst); !errors.Is(err, common.ErrArchiveMetadataUnsupported) {
		t.Fatalf("Archive err = %v, want ErrArchiveMetadataUnsupported", err)
	}
	if dst.puts != 0 {
		t.Fatalf("refused archive wrote %d objects", dst.puts)
	}
}
