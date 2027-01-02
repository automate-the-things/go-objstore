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

// Package storagetest is the contract suite for common.Storage: the
// guarantees a caller of the provider seam relies on (see
// docs/architecture/storage-layer.md). It asserts only what the local, memory,
// s3, gcs and azure backends all do. What differs is an expectation of the
// backend, and belongs in that backend's own tests:
//
//   - the error of Delete for a missing key: ErrKeyNotFound from local and
//     memory, nil from s3, the SDK error from gcs and azure;
//   - the error for a cancelled context: it matches context.Canceled except
//     from s3, whose SDK error does not wrap it, and gcs GetMetadata returns
//     no error at all;
//   - the metadata given to PutWithMetadata: local, memory and s3 keep it, gcs
//     and azure drop it. UpdateMetadata stores it on all of them.
package storagetest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// StoreFactory returns a fresh, empty, configured Storage.
type StoreFactory func(t *testing.T) common.Storage

// expectations is what Run expects of the stores of a factory beyond the
// common contract.
type expectations struct {
	storedSize  func(plaintext int64) int64
	storeFields map[string]string
}

// custom checks the custom metadata of an object: the pairs of the caller are
// exactly caller, and the store's own pairs are all there.
func (e expectations) custom(t *testing.T, got, caller map[string]string, what string) {
	t.Helper()
	own, rest := map[string]string{}, map[string]string{}
	for k, v := range got {
		if _, ok := e.storeFields[k]; ok {
			own[k] = v
		} else {
			rest[k] = v
		}
	}
	equal(t, rest, caller, what)
	if len(e.storeFields) > 0 {
		equal(t, own, e.storeFields, what+", fields of the store")
	}
}

// Option states an expectation of the stores a StoreFactory returns.
type Option func(*expectations)

// WithStoredSize sets the metadata size the stores report for an object of
// plaintext bytes. Without it the size is the plaintext length. A store that
// encrypts at rest reports the length of what it stored.
func WithStoredSize(size func(plaintext int64) int64) Option {
	return func(e *expectations) { e.storedSize = size }
}

// WithStoreFields sets the custom metadata pairs the stores add to every
// object themselves, for example to record the key an object is encrypted with.
// The suite expects them beside the pairs of the caller, also after an update
// that does not name them. Without it a store adds none.
func WithStoreFields(fields map[string]string) Option {
	return func(e *expectations) { e.storeFields = fields }
}

// noErr fails the test when err is not nil.
func noErr(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// isErr fails the test when err does not wrap target.
func isErr(t *testing.T, err, target error, what string) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("%s: err = %v, want %v", what, err, target)
	}
}

// equal fails the test when got and want differ.
func equal(t *testing.T, got, want any, what string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

// read returns the content of key.
func read(t *testing.T, r io.ReadCloser, err error) string {
	t.Helper()
	noErr(t, err, "get")
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	noErr(t, err, "read")
	return string(b)
}

// put stores each key with its own name as content.
func put(t *testing.T, s common.Storage, keys ...string) {
	t.Helper()
	for _, k := range keys {
		noErr(t, s.Put(k, strings.NewReader(k)), "put "+k)
	}
}

// sorted returns a sorted copy of keys, with nil as an empty slice.
func sorted(keys []string) []string {
	out := append([]string{}, keys...)
	sort.Strings(out)
	return out
}

var (
	// ErrArchiveCopy reports that the destination of Archive did not receive
	// exactly one copy with the key and the bytes of the source.
	ErrArchiveCopy = errors.New("archive: wrong copy at the destination")
	// ErrArchiveSource reports that Archive did not keep the source.
	ErrArchiveSource = errors.New("archive: source not kept")
	// ErrArchiveError reports that Archive did not return the error of a
	// destination whose Put failed.
	ErrArchiveError = errors.New("archive: error of the destination not returned")

	// errRefused is the error of a refusingArchiver.
	errRefused = errors.New("destination refuses the copy")
)

// archived is one Put a recordingArchiver received.
type archived struct {
	key, content string
}

// recordingArchiver is an Archiver that keeps what it is given.
type recordingArchiver struct {
	puts []archived
}

func (a *recordingArchiver) Put(key string, data io.Reader) error {
	b, err := io.ReadAll(data)
	if err != nil {
		return err
	}
	a.puts = append(a.puts, archived{key: key, content: string(b)})
	return nil
}

// refusingArchiver is an Archiver whose Put fails.
type refusingArchiver struct{}

func (refusingArchiver) Put(string, io.Reader) error { return errRefused }

// CheckArchive reports how Archive of s breaks the contract: it gives the
// destination one copy with the key and the bytes of the source, it returns an
// error that wraps the one of a destination whose Put fails, and the source
// keeps its content in both cases.
func CheckArchive(s common.Storage) error {
	const key, content = "archive/source.bin", "archived \x00 content"
	if err := s.Put(key, strings.NewReader(content)); err != nil {
		return fmt.Errorf("put: %w", err)
	}
	var dst recordingArchiver
	if err := s.Archive(key, &dst); err != nil {
		return fmt.Errorf("archive: %w", err)
	}
	if want := []archived{{key: key, content: content}}; !reflect.DeepEqual(dst.puts, want) {
		return fmt.Errorf("%w: received %q, want %q", ErrArchiveCopy, dst.puts, want)
	}
	if err := checkSource(s, key, content); err != nil {
		return err
	}
	if err := s.Archive(key, refusingArchiver{}); !errors.Is(err, errRefused) {
		return fmt.Errorf("%w: err = %v, want %w", ErrArchiveError, err, errRefused)
	}
	return checkSource(s, key, content)
}

// checkSource reports whether the source of an Archive lost its content.
func checkSource(s common.Storage, key, content string) error {
	r, err := s.Get(key)
	if err != nil {
		return fmt.Errorf("%w: get: %w", ErrArchiveSource, err)
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	if err != nil {
		return fmt.Errorf("%w: read: %w", ErrArchiveSource, err)
	}
	if string(b) != content {
		return fmt.Errorf("%w: content = %q, want %q", ErrArchiveSource, b, content)
	}
	return nil
}

// Run runs the Storage contract tests, each on a fresh store.
func Run(t *testing.T, newStorage StoreFactory, opts ...Option) {
	ctx := context.Background()
	want := expectations{storedSize: func(plaintext int64) int64 { return plaintext }}
	for _, opt := range opts {
		opt(&want)
	}

	t.Run("put get round trip and overwrite", func(t *testing.T) {
		s := newStorage(t)
		noErr(t, s.Put("a/b.txt", strings.NewReader("first")), "put")
		r, err := s.Get("a/b.txt")
		equal(t, read(t, r, err), "first", "content")
		noErr(t, s.Put("a/b.txt", strings.NewReader("second")), "overwrite")
		r, err = s.Get("a/b.txt")
		equal(t, read(t, r, err), "second", "content after overwrite")
	})

	t.Run("put get with context", func(t *testing.T) {
		s := newStorage(t)
		noErr(t, s.PutWithContext(ctx, "k", strings.NewReader("ctx")), "put")
		r, err := s.GetWithContext(ctx, "k")
		equal(t, read(t, r, err), "ctx", "content")
	})

	t.Run("missing key is not found", func(t *testing.T) {
		s := newStorage(t)
		_, err := s.Get("missing")
		isErr(t, err, common.ErrKeyNotFound, "Get")
		_, err = s.GetWithContext(ctx, "missing")
		isErr(t, err, common.ErrKeyNotFound, "GetWithContext")
		err = s.UpdateMetadata(ctx, "missing", &common.Metadata{ContentType: "text/plain"})
		isErr(t, err, common.ErrKeyNotFound, "UpdateMetadata")
	})

	// The error is not part of the contract, only the state afterwards is.
	t.Run("delete of a missing key leaves it absent", func(t *testing.T) {
		s := newStorage(t)
		put(t, s, "other")
		if err := s.Delete("missing"); err != nil {
			t.Logf("Delete of a missing key: %v", err)
		}
		ok, err := s.Exists(ctx, "missing")
		noErr(t, err, "exists")
		equal(t, ok, false, "Exists after Delete")
		ok, err = s.Exists(ctx, "other")
		noErr(t, err, "exists")
		equal(t, ok, true, "Exists(other) after Delete")
	})

	t.Run("exists", func(t *testing.T) {
		s := newStorage(t)
		put(t, s, "here")
		ok, err := s.Exists(ctx, "here")
		noErr(t, err, "exists")
		equal(t, ok, true, "Exists(here)")
		ok, err = s.Exists(ctx, "absent")
		noErr(t, err, "exists")
		equal(t, ok, false, "Exists(absent)")
	})

	t.Run("delete then get is not found", func(t *testing.T) {
		s := newStorage(t)
		put(t, s, "gone")
		noErr(t, s.Delete("gone"), "delete")
		_, err := s.Get("gone")
		isErr(t, err, common.ErrKeyNotFound, "Get after Delete")
		ok, err := s.Exists(ctx, "gone")
		noErr(t, err, "exists")
		equal(t, ok, false, "Exists after Delete")
	})

	t.Run("list by prefix", func(t *testing.T) {
		s := newStorage(t)
		put(t, s, "p/one", "p/two", "p/sub/three", "q/four", "pz")
		want := []string{"p/one", "p/sub/three", "p/two"}
		keys, err := s.List("p/")
		noErr(t, err, "List")
		equal(t, sorted(keys), want, "List(p/)")
		keys, err = s.ListWithContext(ctx, "p/")
		noErr(t, err, "ListWithContext")
		equal(t, sorted(keys), want, "ListWithContext(p/)")
		keys, err = s.List("")
		noErr(t, err, "List all")
		equal(t, len(keys), 5, "len(List(\"\"))")
		keys, err = s.List("none/")
		noErr(t, err, "List none")
		equal(t, len(keys), 0, "len(List(none/))")
	})

	t.Run("list with options pages every key once", func(t *testing.T) {
		s := newStorage(t)
		var want []string
		for i := range 7 {
			want = append(want, fmt.Sprintf("page/k%02d", i))
		}
		put(t, s, want...)
		put(t, s, "other")
		var got []string
		opts := &common.ListOptions{Prefix: "page/", MaxResults: 3}
		for pages := 0; ; pages++ {
			if pages > len(want) {
				t.Fatal("pagination does not terminate")
			}
			res, err := s.ListWithOptions(ctx, opts)
			noErr(t, err, "ListWithOptions")
			if len(res.Objects) > opts.MaxResults {
				t.Fatalf("page of %d objects exceeds MaxResults %d", len(res.Objects), opts.MaxResults)
			}
			for _, o := range res.Objects {
				got = append(got, o.Key)
			}
			if !res.Truncated {
				break
			}
			opts.ContinueFrom = res.NextToken
		}
		equal(t, sorted(got), want, "paged keys")
	})

	// PutWithMetadata may drop the metadata, so it is stored by UpdateMetadata.
	t.Run("metadata round trip", func(t *testing.T) {
		s := newStorage(t)
		md := func() *common.Metadata {
			return &common.Metadata{ContentType: "application/json", Custom: map[string]string{"owner": "alice"}}
		}
		noErr(t, s.PutWithMetadata(ctx, "m", strings.NewReader(`{"a":1}`), md()), "PutWithMetadata")
		r, err := s.Get("m")
		equal(t, read(t, r, err), `{"a":1}`, "content")
		noErr(t, s.UpdateMetadata(ctx, "m", md()), "UpdateMetadata")
		got, err := s.GetMetadata(ctx, "m")
		noErr(t, err, "GetMetadata")
		equal(t, got.ContentType, "application/json", "ContentType")
		want.custom(t, got.Custom, map[string]string{"owner": "alice"}, "Custom")
		equal(t, got.Size, want.storedSize(int64(len(`{"a":1}`))), "Size")
	})

	t.Run("update metadata replaces custom", func(t *testing.T) {
		s := newStorage(t)
		noErr(t, s.Put("u", strings.NewReader("body")), "Put")
		// The old pair must be stored before the update that replaces it, or a
		// backend that merges would pass.
		old := &common.Metadata{ContentType: "text/plain", Custom: map[string]string{"old": "1"}}
		noErr(t, s.UpdateMetadata(ctx, "u", old), "UpdateMetadata old")
		got, err := s.GetMetadata(ctx, "u")
		noErr(t, err, "GetMetadata old")
		want.custom(t, got.Custom, map[string]string{"old": "1"}, "Custom before update")
		upd := &common.Metadata{ContentType: "text/plain", Custom: map[string]string{"new": "2"}}
		noErr(t, s.UpdateMetadata(ctx, "u", upd), "UpdateMetadata new")
		got, err = s.GetMetadata(ctx, "u")
		noErr(t, err, "GetMetadata new")
		want.custom(t, got.Custom, map[string]string{"new": "2"}, "Custom after update")
		r, err := s.Get("u")
		equal(t, read(t, r, err), "body", "content after update")
	})

	t.Run("archive copies, reports a failed copy and keeps the source", func(t *testing.T) {
		noErr(t, CheckArchive(newStorage(t)), "Archive")
	})

	// Which error is returned depends on the backend's SDK.
	t.Run("cancelled context fails", func(t *testing.T) {
		s := newStorage(t)
		put(t, s, "c")
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		fails := func(err error, what string) {
			t.Helper()
			if err == nil {
				t.Errorf("%s with a cancelled context: no error", what)
			}
		}
		fails(s.PutWithContext(cctx, "c2", strings.NewReader("x")), "PutWithContext")
		_, err := s.GetWithContext(cctx, "c")
		fails(err, "GetWithContext")
		fails(s.UpdateMetadata(cctx, "c", &common.Metadata{}), "UpdateMetadata")
		fails(s.DeleteWithContext(cctx, "c"), "DeleteWithContext")
		_, err = s.Exists(cctx, "c")
		fails(err, "Exists")
		_, err = s.ListWithContext(cctx, "")
		fails(err, "ListWithContext")
		_, err = s.ListWithOptions(cctx, &common.ListOptions{MaxResults: 1})
		fails(err, "ListWithOptions")
	})

	t.Run("invalid keys are refused", func(t *testing.T) {
		s := newStorage(t)
		for _, key := range []string{"../x", ""} {
			isErr(t, s.Put(key, strings.NewReader("x")), common.ErrInvalidArgument, fmt.Sprintf("Put(%q)", key))
			_, err := s.Get(key)
			isErr(t, err, common.ErrInvalidArgument, fmt.Sprintf("Get(%q)", key))
		}
	})
}
