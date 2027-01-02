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
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// concurrentTestTimeout guards every concurrency test in this file against a
// hang. It is not a speed limit: each test does a fixed amount of work.
const concurrentTestTimeout = 60 * time.Second

// resetFacade resets the package-level facade now and when the test ends.
func resetFacade(t *testing.T) {
	t.Helper()
	Reset()
	t.Cleanup(Reset)
}

// twoMemoryBackends returns a config with the memory backends "a" and "b",
// "a" being the default.
func twoMemoryBackends() *FacadeConfig {
	return &FacadeConfig{
		BackendConfigs: map[string]BackendConfig{
			"a": {Type: "memory", Settings: map[string]string{}},
			"b": {Type: "memory", Settings: map[string]string{}},
		},
		DefaultBackend: "a",
	}
}

// waitOrTimeout waits for wg, failing the test if ctx expires first.
func waitOrTimeout(ctx context.Context, t *testing.T, wg *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatalf("goroutines did not finish: %v", ctx.Err())
	}
}

func TestConcurrentInitialize(t *testing.T) {
	resetFacade(t)
	ctx, cancel := context.WithTimeout(context.Background(), concurrentTestTimeout)
	defer cancel()

	const workers = 32
	config := twoMemoryBackends()
	errs := make([]error, workers)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = Initialize(config)
		}(i)
	}
	close(start)
	waitOrTimeout(ctx, t, &wg)

	for i, err := range errs {
		if err != nil {
			t.Errorf("Initialize() in goroutine %d: %v", i, err)
		}
	}
	if names := Backends(); len(names) != 2 {
		t.Fatalf("Backends() = %v, want two names", names)
	}

	a1, err := Backend("a")
	if err != nil {
		t.Fatalf("Backend(a): %v", err)
	}
	b1, err := Backend("b")
	if err != nil {
		t.Fatalf("Backend(b): %v", err)
	}

	// A further Initialize is a no-op: the backends stay the same instances.
	if err := Initialize(twoMemoryBackends()); err != nil {
		t.Fatalf("Initialize() again: %v", err)
	}
	a2, _ := Backend("a")
	b2, _ := Backend("b")
	if a1 != a2 || b1 != b2 {
		t.Error("backends were replaced by a later Initialize()")
	}
	def, err := DefaultBackend()
	if err != nil {
		t.Fatalf("DefaultBackend(): %v", err)
	}
	if def != a1 {
		t.Error("DefaultBackend() is not backend a")
	}
}

// TestLookupsDuringFirstInitialize reads the facade while the first
// Initialize publishes it: a lookup finds no facade or a complete one.
func TestLookupsDuringFirstInitialize(t *testing.T) {
	resetFacade(t)
	ctx, cancel := context.WithTimeout(context.Background(), concurrentTestTimeout)
	defer cancel()

	const readers = 16
	errCh := make(chan error, readers)
	var reading, wg sync.WaitGroup
	reading.Add(readers)
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for r := 0; ctx.Err() == nil; r++ {
				// Asked before the lookups, so they must succeed when it is true.
				initialized := IsInitialized()
				if err := lookupAll(initialized); err != nil {
					errCh <- fmt.Errorf("reader %d: %w", i, err)
					initialized = true // the first failure ends the reader
				}
				if r == 0 {
					reading.Done()
				}
				if initialized {
					return
				}
			}
		}(i)
	}

	// Every reader has done a round without a facade and goes on reading.
	waitOrTimeout(ctx, t, &reading)
	if err := Initialize(twoMemoryBackends()); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	waitOrTimeout(ctx, t, &wg)
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

// errLookup reports a lookup whose result is neither that of a missing facade
// nor that of the complete one.
var errLookup = errors.New("unexpected lookup result")

// lookupAll does each lookup once. A missing facade is an accepted result
// unless initialized is set.
func lookupAll(initialized bool) error {
	accepted := func(err error) bool {
		return err == nil || (!initialized && errors.Is(err, ErrNotInitialized))
	}
	if _, err := Backend("b"); !accepted(err) {
		return fmt.Errorf("%w: Backend(b): %w", errLookup, err)
	}
	if _, err := DefaultBackend(); !accepted(err) {
		return fmt.Errorf("%w: DefaultBackend(): %w", errLookup, err)
	}
	if n := len(Backends()); n != 2 && (initialized || n != 0) {
		return fmt.Errorf("%w: %d names from Backends()", errLookup, n)
	}
	return nil
}

func TestConcurrentInitializeFailure(t *testing.T) {
	resetFacade(t)
	ctx, cancel := context.WithTimeout(context.Background(), concurrentTestTimeout)
	defer cancel()

	const workers = 16
	config := &FacadeConfig{
		BackendConfigs: map[string]BackendConfig{
			"bad": {Type: "nonexistent-backend-type", Settings: map[string]string{}},
		},
	}
	errs := make([]error, workers)
	start := make(chan struct{})

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = Initialize(config)
		}(i)
	}
	close(start)
	waitOrTimeout(ctx, t, &wg)

	for i, err := range errs {
		if !errors.Is(err, ErrInitializationFailed) {
			t.Errorf("Initialize() in goroutine %d = %v, want ErrInitializationFailed", i, err)
		}
		// Each failed initialization wraps its cause in a new error, so only the
		// cached error itself has errs[0] in its chain.
		if !errors.Is(err, errs[0]) {
			t.Errorf("Initialize() in goroutine %d returned a different error value", i)
		}
	}
	if IsInitialized() {
		t.Error("IsInitialized() = true after a failed Initialize()")
	}
}

// keyRef returns the reference goroutine n uses: odd goroutines address
// backend b explicitly, even ones the default backend.
func keyRef(n int, suffix string) (ref, key string, onB bool) {
	key = fmt.Sprintf("k%d%s", n, suffix)
	if n%2 == 1 {
		return "b:" + key, key, true
	}
	return key, key, false
}

// put writes through Put for a plain key (Put addresses the default backend
// only) and through PutWithContext for a "backend:key" reference.
func put(ctx context.Context, ref string, data io.Reader) error {
	if strings.Contains(ref, ":") {
		return PutWithContext(ctx, ref, data)
	}
	return Put(ref, data)
}

// get reads through Get for a plain key and GetWithContext for a reference.
func get(ctx context.Context, ref string) (io.ReadCloser, error) {
	if strings.Contains(ref, ":") {
		return GetWithContext(ctx, ref)
	}
	return Get(ref)
}

func TestConcurrentRoutedOperations(t *testing.T) {
	resetFacade(t)
	if err := Initialize(twoMemoryBackends()); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), concurrentTestTimeout)
	defer cancel()

	const workers = 16
	errCh := make(chan error, workers*32)
	report := func(n int, op string, err error) {
		// Every goroutine works on its own keys, so no operation may fail:
		// a not-found error means a call was routed to the wrong backend.
		if err != nil {
			errCh <- fmt.Errorf("goroutine %d %s: %w", n, op, err)
		}
	}

	// What PutWithMetadata writes differs from every other write, so the final
	// check can tell whether it replaced the object of its own backend.
	metaPayload := func(n int) string { return fmt.Sprintf("with-metadata-%d", n) }
	metaCustom := func(n int) map[string]string { return map[string]string{"owner": fmt.Sprintf("g%d", n)} }

	var wg sync.WaitGroup
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			ref, _, onB := keyRef(n, "")
			keepRef, keepKey, _ := keyRef(n, "-keep")
			metaRef, _, _ := keyRef(n, "-meta")
			payload := []byte(fmt.Sprintf("payload-%d", n))

			report(n, "Put", put(ctx, ref, bytes.NewReader(payload)))
			report(n, "Put keep", put(ctx, keepRef, bytes.NewReader(payload)))
			report(n, "Put meta", put(ctx, metaRef, bytes.NewReader(payload)))
			report(n, "PutWithMetadata", PutWithMetadata(ctx, metaRef, strings.NewReader(metaPayload(n)),
				&common.Metadata{ContentType: "text/x-meta", Custom: metaCustom(n)}))

			rc, err := get(ctx, ref)
			report(n, "Get", err)
			if err == nil {
				got, rerr := io.ReadAll(rc)
				report(n, "read", rerr)
				report(n, "close", rc.Close())
				if rerr == nil && !bytes.Equal(got, payload) {
					errCh <- fmt.Errorf("goroutine %d Get = %q, want %q", n, got, payload)
				}
			}

			_, err = GetMetadata(ctx, ref)
			report(n, "GetMetadata", err)

			ok, err := Exists(ctx, ref)
			report(n, "Exists", err)
			if err == nil && !ok {
				errCh <- fmt.Errorf("goroutine %d Exists(%s) = false", n, ref)
			}

			keys, err := List("k")
			report(n, "List", err)
			// List reads the default backend, which holds the keys of the even
			// goroutines only.
			if err == nil && slices.Contains(keys, keepKey) == onB {
				errCh <- fmt.Errorf("goroutine %d List() lists %s = %v, want %v", n, keepKey, onB, !onB)
			}

			backendName := ""
			if onB {
				backendName = "b"
			}
			res, err := ListWithOptions(ctx, backendName, &common.ListOptions{Prefix: "k"})
			report(n, "ListWithOptions", err)
			if err == nil && !slices.ContainsFunc(res.Objects, func(o *common.ObjectInfo) bool { return o.Key == keepKey }) {
				errCh <- fmt.Errorf("goroutine %d ListWithOptions(%q) does not list %s", n, backendName, keepKey)
			}

			report(n, "DeleteWithContext", DeleteWithContext(ctx, ref))
		}(n)
	}
	waitOrTimeout(ctx, t, &wg)
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}

	a, err := DefaultBackend()
	if err != nil {
		t.Fatalf("DefaultBackend(): %v", err)
	}
	b, err := Backend("b")
	if err != nil {
		t.Fatalf("Backend(b): %v", err)
	}
	for n := 0; n < workers; n++ {
		_, key, onB := keyRef(n, "-keep")
		want, other := a, b
		if onB {
			want, other = b, a
		}
		if ok, err := want.Exists(ctx, key); err != nil || !ok {
			t.Errorf("key %s missing on its backend (exists=%v, err=%v)", key, ok, err)
		}
		if ok, err := other.Exists(ctx, key); err != nil || ok {
			t.Errorf("key %s found on the other backend (exists=%v, err=%v)", key, ok, err)
		}

		_, key, _ = keyRef(n, "-meta")
		rc, err := want.GetWithContext(ctx, key)
		if err != nil {
			t.Errorf("key %s on its backend: %v", key, err)
		} else {
			got, err := io.ReadAll(rc)
			if err := errors.Join(err, rc.Close()); err != nil {
				t.Errorf("key %s read: %v", key, err)
			}
			if string(got) != metaPayload(n) {
				t.Errorf("key %s on its backend = %q, want %q", key, got, metaPayload(n))
			}
		}
		if md, err := want.GetMetadata(ctx, key); err != nil {
			t.Errorf("metadata of key %s on its backend: %v", key, err)
		} else if md.ContentType != "text/x-meta" || !maps.Equal(md.Custom, metaCustom(n)) {
			t.Errorf("metadata of key %s on its backend = %+v, want text/x-meta and %v", key, md, metaCustom(n))
		}
		if ok, err := other.Exists(ctx, key); err != nil || ok {
			t.Errorf("key %s found on the other backend (exists=%v, err=%v)", key, ok, err)
		}

		_, deleted, _ := keyRef(n, "")
		if ok, err := want.Exists(ctx, deleted); err != nil || ok {
			t.Errorf("key %s not deleted by DeleteWithContext (exists=%v, err=%v)", deleted, ok, err)
		}
	}
}

// writeGate holds writes open until a full round of lookups has run.
type writeGate struct {
	expired <-chan struct{} // ends every wait, so a failure cannot hang the test
	pending sync.WaitGroup  // the gated writes that are not in progress yet
	open    chan struct{}   // closed when every gated write is in progress
	looked  chan struct{}   // closed after the first lookup round that began after open
	once    sync.Once
}

// newWriteGate returns a gate for the given number of writes. Its waits end
// when ctx does.
func newWriteGate(ctx context.Context, writes int) *writeGate {
	g := &writeGate{expired: ctx.Done(), open: make(chan struct{}), looked: make(chan struct{})}
	g.pending.Add(writes)
	go func() {
		g.pending.Wait()
		close(g.open)
	}()
	return g
}

// waitOpen blocks until every gated write is in progress or the gate expires.
func (g *writeGate) waitOpen() {
	select {
	case <-g.open:
	case <-g.expired:
	}
}

// roundDone records a lookup round, whether its lookups succeeded or not.
func (g *writeGate) roundDone() { g.once.Do(func() { close(g.looked) }) }

// put writes data to ref and stays in progress until a lookup round has run. A
// write that ends before it reads its data does not hold up the others.
func (g *writeGate) put(ctx context.Context, ref string, data io.Reader) error {
	r := &gatedReader{gate: g, data: data}
	defer r.started()
	return put(ctx, ref, r)
}

// gatedReader is the data of a gated write. Its first Read marks the write as
// in progress; every Read waits for a lookup round.
type gatedReader struct {
	gate *writeGate
	data io.Reader
	once sync.Once
}

func (r *gatedReader) started() { r.once.Do(r.gate.pending.Done) }

func (r *gatedReader) Read(p []byte) (int, error) {
	r.started()
	select {
	case <-r.gate.looked:
		return r.data.Read(p)
	case <-r.gate.expired:
		return 0, errors.New("no lookup round ran during the write")
	}
}

func TestConcurrentBackendLookups(t *testing.T) {
	resetFacade(t)
	if err := Initialize(twoMemoryBackends()); err != nil {
		t.Fatalf("Initialize(): %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), concurrentTestTimeout)
	defer cancel()

	const readers, writers, rounds = 32, 8, 50
	errCh := make(chan error, (4*readers+writers)*rounds)
	var lookups, roundTrips atomic.Int64 // rounds whose checks were all reached

	// The first write of every writer stays in progress until a lookup round
	// has run from start to end, so lookups and writes do overlap.
	gate := newWriteGate(ctx, writers)

	var wg sync.WaitGroup
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			gate.waitOpen()
			for r := 0; r < rounds && ctx.Err() == nil; r++ {
				if _, err := Backend("b"); err != nil {
					errCh <- fmt.Errorf("reader %d Backend: %w", i, err)
				}
				if _, err := DefaultBackend(); err != nil {
					errCh <- fmt.Errorf("reader %d DefaultBackend: %w", i, err)
				}
				if names := Backends(); len(names) != 2 {
					errCh <- fmt.Errorf("reader %d Backends() = %v", i, names)
				}
				if !IsInitialized() {
					errCh <- fmt.Errorf("reader %d IsInitialized() = false", i)
				}
				lookups.Add(1)
				gate.roundDone()
			}
		}(i)
	}
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for r := 0; r < rounds && ctx.Err() == nil; r++ {
				ref, _, _ := keyRef(i, fmt.Sprintf("-r%d", r))
				want := fmt.Sprintf("v-%d-%d", i, r)
				write := put
				if r == 0 {
					write = gate.put
				}
				if err := write(ctx, ref, strings.NewReader(want)); err != nil {
					errCh <- fmt.Errorf("writer %d Put: %w", i, err)
					continue
				}
				rc, err := get(ctx, ref)
				if err != nil {
					errCh <- fmt.Errorf("writer %d Get: %w", i, err)
					continue
				}
				got, err := io.ReadAll(rc)
				if err := errors.Join(err, rc.Close()); err != nil {
					errCh <- fmt.Errorf("writer %d read: %w", i, err)
					continue
				}
				if string(got) != want {
					errCh <- fmt.Errorf("writer %d Get = %q, want %q", i, got, want)
					continue
				}
				roundTrips.Add(1)
			}
		}(i)
	}
	waitOrTimeout(ctx, t, &wg)
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	// The loops stop early when ctx expires, so the work done is checked too.
	if got := lookups.Load(); got != readers*rounds {
		t.Errorf("%d lookup rounds ran, want %d", got, readers*rounds)
	}
	if got := roundTrips.Load(); got != writers*rounds {
		t.Errorf("%d payloads were verified, want %d", got, writers*rounds)
	}
}
