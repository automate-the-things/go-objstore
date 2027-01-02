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

package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// concurrentTimeout guards every concurrency test in this file against a
// hang. It is not a speed limit: each test bounds its own work.
const concurrentTimeout = 60 * time.Second

// errCollector keeps the first errors reported by goroutines without blocking.
type errCollector struct {
	ch chan error
}

func newErrCollector(n int) *errCollector {
	return &errCollector{ch: make(chan error, n)}
}

func (c *errCollector) report(err error) {
	select {
	case c.ch <- err:
	default:
	}
}

func (c *errCollector) drain(t *testing.T) {
	t.Helper()
	close(c.ch)
	for err := range c.ch {
		t.Error(err)
	}
}

// isNotFound reports whether err is the not-found error a concurrent
// Delete may cause: ErrKeyNotFound, or ErrMetadataNotFound from GetMetadata.
func isNotFound(err error) bool {
	return errors.Is(err, common.ErrKeyNotFound) || errors.Is(err, common.ErrMetadataNotFound)
}

// TestConcurrentPutGetSameKey asserts that readers of one key only ever see
// one complete payload written by a writer: never a torn mix of two, and
// never an empty or missing object once the first write has landed.
func TestConcurrentPutGetSameKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), concurrentTimeout)
	defer cancel()

	const (
		writers  = 16
		readers  = 16
		putsEach = 50
		getsEach = 100
		size     = 4096
		key      = "shared/object"
	)

	m := New()
	payloads := make(map[string]struct{}, writers)
	data := make([][]byte, writers)
	for w := 0; w < writers; w++ {
		data[w] = bytes.Repeat([]byte{byte('A' + w)}, size)
		payloads[string(data[w])] = struct{}{}
	}

	// The first write lands before any reader starts.
	if err := m.PutWithContext(ctx, key, bytes.NewReader(data[0])); err != nil {
		t.Fatalf("seed Put: %v", err)
	}

	errs := newErrCollector(writers + readers)
	var (
		writing sync.WaitGroup
		reading sync.WaitGroup
		active  atomic.Int64 // readers still reading
		left    atomic.Int64 // writers still writing
		landed  atomic.Int64 // writes done since the start
		checked atomic.Int64 // payloads verified between two writes of the run
	)
	active.Store(readers)
	left.Store(writers)
	start := make(chan struct{}) // releases readers and writers together

	for w := 0; w < writers; w++ {
		writing.Add(1)
		go func(w int) {
			defer writing.Done()
			defer left.Add(-1)
			<-start
			// Keep writing until every reader has finished, so no read is
			// left to run after the writes are over.
			for i := 0; (i < putsEach || active.Load() > 0) && ctx.Err() == nil; i++ {
				if err := m.PutWithContext(ctx, key, bytes.NewReader(data[w])); err != nil {
					errs.report(fmt.Errorf("writer %d: Put: %w", w, err))
					return
				}
				landed.Add(1)
			}
		}(w)
	}

	for r := 0; r < readers; r++ {
		reading.Add(1)
		go func(r int) {
			defer reading.Done()
			defer active.Add(-1)
			<-start
			// Keep reading until one payload was checked during the writes: the
			// scheduler may run every reader before the first writer.
			for i := 0; (i < getsEach || (checked.Load() == 0 && left.Load() > 0)) && ctx.Err() == nil; i++ {
				started := landed.Load() > 0
				rc, err := m.GetWithContext(ctx, key)
				if err != nil {
					errs.report(fmt.Errorf("reader %d: Get: %w", r, err))
					return
				}
				got, err := io.ReadAll(rc)
				_ = rc.Close()
				if err != nil {
					errs.report(fmt.Errorf("reader %d: read: %w", r, err))
					return
				}
				if _, ok := payloads[string(got)]; !ok {
					errs.report(fmt.Errorf("reader %d: torn or unknown payload of %d bytes", r, len(got)))
					return
				}
				if started && left.Load() > 0 {
					checked.Add(1)
				}
			}
		}(r)
	}

	close(start)
	writing.Wait()
	if checked.Load() == 0 {
		t.Error("no payload was verified while the writers were running")
	}
	reading.Wait()
	errs.drain(t)
	if err := ctx.Err(); err != nil {
		t.Fatalf("test exceeded %v: %v", concurrentTimeout, err)
	}
}

// TestConcurrentMixedOperations runs metadata, metadata update, existence,
// delete and list operations over an overlapping key set from many goroutines.
// The only error allowed is the not-found error a concurrent Delete can cause.
// One key is seeded and never deleted: GetMetadata and UpdateMetadata must
// succeed on it, so the test cannot pass on not-found errors alone.
func TestConcurrentMixedOperations(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), concurrentTimeout)
	defer cancel()

	const (
		workers = 8
		rounds  = 100
		keys    = 6
	)

	m := New()
	keyName := func(i int) string { return fmt.Sprintf("mixed/k%d", i%keys) }
	kept := keyName(0)
	seed := &common.Metadata{ContentType: "text/plain", Custom: map[string]string{"updater": "seed"}}
	if err := m.PutWithMetadata(ctx, kept, bytes.NewReader([]byte("seed")), seed); err != nil {
		t.Fatalf("seed PutWithMetadata: %v", err)
	}

	var metaReads, metaUpdates atomic.Int64 // successful calls on the kept key
	errs := newErrCollector(workers * 8)
	check := func(op, key string, err error) bool {
		if err == nil || (key != kept && isNotFound(err)) {
			return true
		}
		errs.report(fmt.Errorf("%s(%q): %w", op, key, err))
		return false
	}

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(7)

		go func(w int) { // PutWithMetadata
			defer wg.Done()
			for i := 0; i < rounds && ctx.Err() == nil; i++ {
				key := keyName(w + i)
				meta := &common.Metadata{
					ContentType: "text/plain",
					Custom:      map[string]string{"writer": fmt.Sprint(w), "round": fmt.Sprint(i)},
				}
				payload := []byte(fmt.Sprintf("w%d-r%d", w, i))
				if !check("PutWithMetadata", key, m.PutWithMetadata(ctx, key, bytes.NewReader(payload), meta)) {
					return
				}
			}
		}(w)

		go func(w int) { // GetMetadata
			defer wg.Done()
			for i := 0; i < rounds && ctx.Err() == nil; i++ {
				key := keyName(w + i + 1)
				meta, err := m.GetMetadata(ctx, key)
				if !check("GetMetadata", key, err) {
					return
				}
				if err != nil {
					continue
				}
				// PutWithMetadata writes writer and round, UpdateMetadata
				// writes updater: a mix of the two is a torn read.
				_, put := meta.Custom["writer"]
				_, updated := meta.Custom["updater"]
				if meta.ContentType != "text/plain" || put == updated {
					errs.report(fmt.Errorf("GetMetadata(%q): torn metadata %+v", key, *meta))
					return
				}
				if key == kept {
					metaReads.Add(1)
				}
			}
		}(w)

		go func(w int) { // UpdateMetadata, on the keys GetMetadata reads
			defer wg.Done()
			for i := 0; i < rounds && ctx.Err() == nil; i++ {
				key := keyName(w + i + 1)
				meta := &common.Metadata{
					ContentType: "text/plain",
					Custom:      map[string]string{"updater": fmt.Sprint(w)},
				}
				if !check("UpdateMetadata", key, m.UpdateMetadata(ctx, key, meta)) {
					return
				}
				if key == kept {
					metaUpdates.Add(1)
				}
			}
		}(w)

		go func(w int) { // Exists
			defer wg.Done()
			for i := 0; i < rounds && ctx.Err() == nil; i++ {
				key := keyName(w + i + 3)
				_, err := m.Exists(ctx, key)
				if !check("Exists", key, err) {
					return
				}
			}
		}(w)

		go func(w int) { // Delete
			defer wg.Done()
			for i := 0; i < rounds && ctx.Err() == nil; i++ {
				key := keyName(w + i + 4)
				if key == kept {
					continue
				}
				if !check("Delete", key, m.DeleteWithContext(ctx, key)) {
					return
				}
			}
		}(w)

		go func() { // List
			defer wg.Done()
			for i := 0; i < rounds && ctx.Err() == nil; i++ {
				if _, err := m.ListWithContext(ctx, "mixed/"); !check("List", "mixed/", err) {
					return
				}
			}
		}()

		go func() { // ListWithOptions, paging through every page
			defer wg.Done()
			for i := 0; i < rounds && ctx.Err() == nil; i++ {
				opts := &common.ListOptions{Prefix: "mixed/", MaxResults: 2}
				for page := 0; page <= keys; page++ {
					res, err := m.ListWithOptions(ctx, opts)
					if !check("ListWithOptions", opts.ContinueFrom, err) {
						return
					}
					for _, obj := range res.Objects {
						if obj.Metadata == nil {
							errs.report(fmt.Errorf("ListWithOptions: %q has nil metadata", obj.Key))
							return
						}
					}
					if !res.Truncated {
						break
					}
					opts.ContinueFrom = res.NextToken
				}
			}
		}()
	}

	wg.Wait()
	errs.drain(t)
	if metaReads.Load() == 0 || metaUpdates.Load() == 0 {
		t.Errorf("%q: %d metadata reads and %d updates succeeded, want both above zero",
			kept, metaReads.Load(), metaUpdates.Load())
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("test exceeded %v: %v", concurrentTimeout, err)
	}
}

// TestConcurrentGetMetadataCopy asserts that a caller mutating the Custom map
// GetMetadata returned does not race with another goroutine reading the same
// key's metadata: GetMetadata hands out a copy.
func TestConcurrentGetMetadataCopy(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), concurrentTimeout)
	defer cancel()

	const (
		key    = "copy/object"
		rounds = 500
	)

	m := New()
	seed := &common.Metadata{Custom: map[string]string{"owner": "seed"}}
	if err := m.PutWithMetadata(ctx, key, bytes.NewReader([]byte("payload")), seed); err != nil {
		t.Fatalf("seed PutWithMetadata: %v", err)
	}

	errs := newErrCollector(4)
	var wg sync.WaitGroup
	wg.Add(2)

	go func() { // mutates the copy it was given
		defer wg.Done()
		for i := 0; i < rounds && ctx.Err() == nil; i++ {
			meta, err := m.GetMetadata(ctx, key)
			if err != nil {
				errs.report(fmt.Errorf("mutator: GetMetadata: %w", err))
				return
			}
			meta.Custom["owner"] = fmt.Sprintf("mutator-%d", i)
			meta.Custom[fmt.Sprintf("extra-%d", i)] = "x"
			delete(meta.Custom, "owner")
		}
	}()

	go func() { // reads the stored metadata
		defer wg.Done()
		for i := 0; i < rounds && ctx.Err() == nil; i++ {
			meta, err := m.GetMetadata(ctx, key)
			if err != nil {
				errs.report(fmt.Errorf("reader: GetMetadata: %w", err))
				return
			}
			if got := meta.Custom["owner"]; got != "seed" {
				errs.report(fmt.Errorf("reader: owner = %q, want %q", got, "seed"))
				return
			}
			if len(meta.Custom) != 1 {
				errs.report(fmt.Errorf("reader: Custom has %d entries, want 1", len(meta.Custom)))
				return
			}
		}
	}()

	wg.Wait()
	errs.drain(t)
	if err := ctx.Err(); err != nil {
		t.Fatalf("test exceeded %v: %v", concurrentTimeout, err)
	}
}
