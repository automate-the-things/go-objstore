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
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// pausingEncrypter is a keyedEncrypter whose first KeyID call, which a put
// makes after writing the data and before saving the metadata, waits until
// the test releases it.
type pausingEncrypter struct {
	keyedEncrypter
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (p *pausingEncrypter) KeyID() string {
	p.once.Do(func() {
		close(p.entered)
		<-p.release
	})
	return p.keyedEncrypter.KeyID()
}

// sequenceFactory hands out its encrypters in order for new writes and
// looks them up by key ID for reads.
type sequenceFactory struct {
	mu   sync.Mutex
	next []common.Encrypter
	byID map[string]common.Encrypter
}

func (f *sequenceFactory) GetEncrypter(id string) (common.Encrypter, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != "" {
		return f.byID[id], nil
	}
	e := f.next[0]
	f.next = f.next[1:]
	return e, nil
}
func (f *sequenceFactory) DefaultKeyID() string { return "" }
func (f *sequenceFactory) Close() error         { return nil }

// Two overlapping puts of one key must not leave the bytes of one and the
// at-rest key ID of the other (#243).
func TestAtRestOverlappingPutsKeepKeyIDWithData(t *testing.T) {
	a := &pausingEncrypter{keyedEncrypter: keyedEncrypter{id: "A"}, entered: make(chan struct{}), release: make(chan struct{})}
	b := &keyedEncrypter{id: "B"}
	f := &sequenceFactory{next: []common.Encrypter{a, b}, byID: map[string]common.Encrypter{"A": a, "B": b}}
	l := newAtRestLocal(t, f)
	ctx := context.Background()

	errs := make(chan error, 2)
	go func() { errs <- l.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("one")), nil) }()
	<-a.entered // the first put has written its data, not yet its metadata

	second := make(chan struct{})
	go func() { errs <- l.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("two")), nil); close(second) }()
	select {
	case <-second: // no per-key lock: the second put overtook the first
	case <-time.After(200 * time.Millisecond): // the second put waits for the first
	}
	close(a.release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("put: %v", err)
		}
	}

	md, err := l.GetMetadata(ctx, "obj")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	got, err := readAll(t, l, "obj")
	if err != nil {
		t.Fatalf("read with recorded key %q: %v", md.Custom["at_rest_encryption_key_id"], err)
	}
	if got != "two" {
		t.Fatalf("read %q, want the later put %q", got, "two")
	}
}

func TestKeyLocksReleaseEntries(t *testing.T) {
	var k keyLocks
	unlock := k.lock("a")
	done := make(chan struct{})
	go func() { k.lock("a")(); close(done) }()
	select {
	case <-done:
		t.Fatal("second lock of the same key did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	k.lock("b")() // another key does not wait
	unlock()
	<-done
	if len(k.m) != 0 {
		t.Fatalf("entries left after release: %d", len(k.m))
	}
}

// Operations on many store directories leave no lock entry behind: the
// table holds an entry only while a key is locked (#243).
func TestKeyLockRegistryEmptyAfterManyBuckets(t *testing.T) {
	for i := 0; i < 50; i++ {
		l := newAtRestLocal(t, newRotatingFactory("A", "A"))
		if err := l.Put("dir/obj.txt", strings.NewReader("x")); err != nil {
			t.Fatalf("put: %v", err)
		}
		if _, err := readAll(t, l, "dir/obj.txt"); err != nil {
			t.Fatalf("get: %v", err)
		}
		if err := l.Delete("dir/obj.txt"); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	objectLocks.mu.Lock()
	n := len(objectLocks.m)
	objectLocks.mu.Unlock()
	if n != 0 {
		t.Fatalf("lock table holds %d entries after the operations, want 0", n)
	}
}

// Two handles on one bucket, each from its own Buckets.Bucket call, share
// the key locks: overlapping puts through them across a key rotation must
// not leave the bytes of one and the at-rest key ID of the other (#243).
func TestAtRestPutsThroughTwoBucketHandlesKeepKeyIDWithData(t *testing.T) {
	a := &pausingEncrypter{keyedEncrypter: keyedEncrypter{id: "A"}, entered: make(chan struct{}), release: make(chan struct{})}
	b := &keyedEncrypter{id: "B"}
	f := &sequenceFactory{next: []common.Encrypter{a, b}, byID: map[string]common.Encrypter{"A": a, "B": b}}
	ctx := context.Background()
	buckets, err := NewBuckets(map[string]string{settingBucketRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("NewBuckets: %v", err)
	}
	buckets.SetAtRestEncrypterFactory(f)
	if err := buckets.CreateBucket(ctx, "bkt"); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	handle := func() *Local {
		s, err := buckets.Bucket(ctx, "bkt")
		if err != nil {
			t.Fatalf("Bucket: %v", err)
		}
		l := s.(*Local)
		t.Cleanup(l.Close)
		return l
	}
	h1, h2 := handle(), handle()

	errs := make(chan error, 2)
	go func() { errs <- h1.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("one")), nil) }()
	<-a.entered // the first put has written its data, not yet its metadata

	second := make(chan struct{})
	go func() { errs <- h2.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("two")), nil); close(second) }()
	select {
	case <-second: // separate lock tables: the second put overtook the first
	case <-time.After(200 * time.Millisecond): // the second put waits for the first
	}
	close(a.release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("put: %v", err)
		}
	}

	got, err := readAll(t, handle(), "obj")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got != "two" {
		t.Fatalf("read %q, want the later put %q", got, "two")
	}
}

// A read that runs while a put under a new default key has renamed its data
// into place but not yet saved its metadata must not pair the new bytes with
// the old at-rest key ID (#243).
func TestAtRestReadDuringPutAfterKeyChangeKeepsKeyIDWithData(t *testing.T) {
	a := &keyedEncrypter{id: "A"}
	b := &pausingEncrypter{keyedEncrypter: keyedEncrypter{id: "B"}, entered: make(chan struct{}), release: make(chan struct{})}
	f := &sequenceFactory{next: []common.Encrypter{a, b}, byID: map[string]common.Encrypter{"A": a, "B": b}}
	l := newAtRestLocal(t, f)
	ctx := context.Background()
	if err := l.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("one")), nil); err != nil {
		t.Fatalf("put under key A: %v", err)
	}

	putErr := make(chan error, 1)
	go func() { putErr <- l.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("two")), nil) }()
	<-b.entered // the put has renamed its data into place, its metadata still names A

	type result struct {
		data string
		err  error
	}
	read := make(chan result, 1)
	go func() {
		data, err := readAll(t, l, "obj")
		read <- result{data, err}
	}()
	select {
	case r := <-read: // the read did not wait for the put
		close(b.release)
		<-putErr
		t.Fatalf("read during the put returned %q, %v; want it to wait for the put", r.data, r.err)
	case <-time.After(200 * time.Millisecond):
	}
	close(b.release)
	if err := <-putErr; err != nil {
		t.Fatalf("put under key B: %v", err)
	}
	r := <-read
	if r.err != nil {
		t.Fatalf("read: %v", r.err)
	}
	if r.data != "two" {
		t.Fatalf("read %q, want %q", r.data, "two")
	}
}

// bufArchiver keeps the data of the last archived copy.
type bufArchiver struct{ data string }

func (b *bufArchiver) Put(_ string, r io.Reader) error {
	d, err := io.ReadAll(r)
	b.data = string(d)
	return err
}

// An archive that runs while a put under a new default key has renamed its
// data into place but not yet saved its metadata takes the data and the key
// ID of one put (#243).
func TestAtRestArchiveDuringPutAfterKeyChangeKeepsKeyIDWithData(t *testing.T) {
	a := &keyedEncrypter{id: "A"}
	b := &pausingEncrypter{keyedEncrypter: keyedEncrypter{id: "B"}, entered: make(chan struct{}), release: make(chan struct{})}
	f := &sequenceFactory{next: []common.Encrypter{a, b}, byID: map[string]common.Encrypter{"A": a, "B": b}}
	l := newAtRestLocal(t, f)
	ctx := context.Background()
	if err := l.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("one")), nil); err != nil {
		t.Fatalf("put under key A: %v", err)
	}

	putErr := make(chan error, 1)
	go func() { putErr <- l.PutWithMetadata(ctx, "obj", bytes.NewReader([]byte("two")), nil) }()
	<-b.entered // the put has renamed its data into place, its metadata still names A

	dst := &bufArchiver{}
	archived := make(chan error, 1)
	go func() { archived <- l.Archive("obj", dst) }()
	select {
	case err := <-archived: // the archive did not wait for the put
		close(b.release)
		<-putErr
		t.Fatalf("archive during the put returned %v; want it to wait for the put", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(b.release)
	if err := <-putErr; err != nil {
		t.Fatalf("put under key B: %v", err)
	}
	if err := <-archived; err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if dst.data != "two" {
		t.Fatalf("archived %q, want %q", dst.data, "two")
	}
}
