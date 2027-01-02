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

// Package conditionaltest is the shared test suite of the
// common.ConditionalPutter capability. Every backend that has it runs Run.
package conditionaltest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// ErrReader is the error FailingReader ends with.
var ErrReader = errors.New("conditionaltest: reader failed")

// FailingReader returns n bytes and then ErrReader.
func FailingReader(n int) io.Reader {
	return io.MultiReader(strings.NewReader(strings.Repeat("x", n)), errReader{})
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, ErrReader }

// UnreadReader fails the test when it is read.
func UnreadReader(t *testing.T) io.Reader { return unreadReader{t} }

type unreadReader struct{ t *testing.T }

func (r unreadReader) Read([]byte) (int, error) {
	r.t.Error("the body was read")
	return 0, io.EOF
}

// CancelReader returns body and calls cancel when the first byte is read.
func CancelReader(body string, cancel context.CancelFunc) io.Reader {
	return &cancelReader{r: strings.NewReader(body), cancel: cancel}
}

type cancelReader struct {
	r      io.Reader
	cancel context.CancelFunc
}

func (c *cancelReader) Read(p []byte) (int, error) {
	c.cancel()
	return c.r.Read(p)
}

func putter(t *testing.T, store common.Storage) common.ConditionalPutter {
	t.Helper()
	cp, ok := store.(common.ConditionalPutter)
	if !ok {
		t.Fatalf("%T does not implement common.ConditionalPutter", store)
	}
	return cp
}

// RequireObject fails the test unless key holds body, and its metadata the
// content type contentType.
func RequireObject(t *testing.T, store common.Storage, key, body, contentType string) {
	t.Helper()
	r, err := store.GetWithContext(context.Background(), key)
	if err != nil {
		t.Fatalf("Get(%q): %v", key, err)
	}
	defer func() { _ = r.Close() }()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read %q: %v", key, err)
	}
	if !bytes.Equal(got, []byte(body)) {
		t.Errorf("body of %q = %.60q (%d bytes), want %.60q (%d bytes)", key, got, len(got), body, len(body))
	}
	md, err := store.GetMetadata(context.Background(), key)
	if err != nil {
		t.Fatalf("GetMetadata(%q): %v", key, err)
	}
	if md.ContentType != contentType {
		t.Errorf("content type of %q = %q, want %q", key, md.ContentType, contentType)
	}
}

// RequireAbsent fails the test if key exists or is listed.
func RequireAbsent(t *testing.T, store common.Storage, key string) {
	t.Helper()
	ctx := context.Background()
	found, err := store.Exists(ctx, key)
	if err != nil {
		t.Fatalf("Exists(%q): %v", key, err)
	}
	if found {
		t.Errorf("%q exists, want nothing published", key)
	}
	keys, err := store.ListWithContext(ctx, "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, k := range keys {
		if k == key {
			t.Errorf("%q is listed, want nothing published", key)
		}
	}
}

// Option changes what Run accepts from a backend.
type Option func(*options)

type options struct{ retryUnavailable bool }

// RetryUnavailable lets a creator of a contested key try again, with a fresh
// body, when it gets ErrUnavailable. It is for a remote service that may answer
// two creates at once with a conflict that decides nothing, as S3 does. Without
// it that answer fails the test.
func RetryUnavailable() Option {
	return func(o *options) { o.retryUnavailable = true }
}

// Run tests the capability on stores made by newStore, which must be empty.
func Run(t *testing.T, newStore func(t *testing.T) common.Storage, opts ...Option) {
	t.Helper()
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	ctx := context.Background()
	const key = "dir/key"

	t.Run("CreatesNewKey", func(t *testing.T) {
		store := newStore(t)
		md := &common.Metadata{ContentType: "text/a", Custom: map[string]string{"owner": "a"}}
		if err := putter(t, store).PutIfAbsent(ctx, key, strings.NewReader("body"), md); err != nil {
			t.Fatalf("PutIfAbsent: %v", err)
		}
		RequireObject(t, store, key, "body", "text/a")
		got, err := store.GetMetadata(ctx, key)
		if err != nil {
			t.Fatalf("GetMetadata: %v", err)
		}
		if got.Custom["owner"] != "a" || got.Size != 4 {
			t.Errorf("metadata = %+v, want owner a and size 4", got)
		}
	})

	t.Run("NilMetadata", func(t *testing.T) {
		store := newStore(t)
		if err := putter(t, store).PutIfAbsent(ctx, key, strings.NewReader("body"), nil); err != nil {
			t.Fatalf("PutIfAbsent: %v", err)
		}
		RequireObject(t, store, key, "body", "")
	})

	t.Run("RefusesExistingKey", func(t *testing.T) {
		store := newStore(t)
		if err := store.PutWithMetadata(ctx, key, strings.NewReader("first"), &common.Metadata{ContentType: "text/first"}); err != nil {
			t.Fatalf("PutWithMetadata: %v", err)
		}
		err := putter(t, store).PutIfAbsent(ctx, key, strings.NewReader("second"), &common.Metadata{ContentType: "text/second"})
		if !errors.Is(err, common.ErrAlreadyExists) {
			t.Fatalf("PutIfAbsent = %v, want %v", err, common.ErrAlreadyExists)
		}
		RequireObject(t, store, key, "first", "text/first")
	})

	t.Run("ConcurrentOneWinner", func(t *testing.T) {
		store := newStore(t)
		runCreators(t, o, key, 32, store)
	})

	t.Run("FailedReaderPublishesNothing", func(t *testing.T) {
		store := newStore(t)
		err := putter(t, store).PutIfAbsent(ctx, key, FailingReader(4096), nil)
		if !errors.Is(err, ErrReader) {
			t.Fatalf("PutIfAbsent = %v, want %v", err, ErrReader)
		}
		RequireAbsent(t, store, key)
		createLater(t, store, key)
	})

	t.Run("CancelledContextPublishesNothing", func(t *testing.T) {
		store := newStore(t)
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		err := putter(t, store).PutIfAbsent(cctx, key, CancelReader("body", cancel), nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("PutIfAbsent = %v, want %v", err, context.Canceled)
		}
		RequireAbsent(t, store, key)
		createLater(t, store, key)
	})
}

// createLater checks that a stopped create does not keep the key.
func createLater(t *testing.T, store common.Storage, key string) {
	t.Helper()
	if err := putter(t, store).PutIfAbsent(context.Background(), key, strings.NewReader("later"), &common.Metadata{ContentType: "text/later"}); err != nil {
		t.Fatalf("later PutIfAbsent: %v", err)
	}
	RequireObject(t, store, key, "later", "text/later")
}

// Creator returns the body and the content type creator i of RunCreators
// writes. The bodies differ in length and content.
func Creator(i int) (body, contentType string) {
	return strings.Repeat(fmt.Sprintf("creator-%d;", i), 200+i), fmt.Sprintf("text/creator-%d", i)
}

// RunCreators starts n creators of key at once, spread over stores, which all
// reach the same storage. Exactly one must win, the others must get
// ErrAlreadyExists, and every store must then show the winner's object.
func RunCreators(t *testing.T, key string, n int, stores ...common.Storage) {
	t.Helper()
	runCreators(t, options{}, key, n, stores...)
}

func runCreators(t *testing.T, o options, key string, n int, stores ...common.Storage) {
	t.Helper()
	putters := make([]common.ConditionalPutter, len(stores))
	for i, store := range stores {
		putters[i] = putter(t, store)
	}
	winner, err := oneWinner(createAll(o, key, n, putters))
	if err != nil {
		t.Fatal(err)
	}
	body, contentType := Creator(winner)
	for _, store := range stores {
		RequireObject(t, store, key, body, contentType)
	}
}

// createAll starts n creators of key at once and returns the answer of each.
func createAll(o options, key string, n int, putters []common.ConditionalPutter) []error {
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-start
			errs[i] = create(o, putters[i%len(putters)], key, i)
		})
	}
	close(start)
	wg.Wait()
	return errs
}

// createAttempts bounds the tries of one creator with RetryUnavailable.
const createAttempts = 20

// create is creator i. Every try has a body of its own.
func create(o options, cp common.ConditionalPutter, key string, i int) error {
	body, contentType := Creator(i)
	for attempt := 1; ; attempt++ {
		err := cp.PutIfAbsent(context.Background(), key, strings.NewReader(body), &common.Metadata{ContentType: contentType})
		if !o.retryUnavailable || !errors.Is(err, common.ErrUnavailable) || attempt == createAttempts {
			return err
		}
		time.Sleep(time.Duration(attempt) * 10 * time.Millisecond)
	}
}

// errNotOneWinner: no creator of a key succeeded, or more than one did.
var errNotOneWinner = errors.New("conditionaltest: want exactly one winner")

// oneWinner returns the creator that succeeded. It is an error when not exactly
// one did, or when another got anything but ErrAlreadyExists.
func oneWinner(answers []error) (int, error) {
	winner := -1
	var errs []error
	for i, err := range answers {
		switch {
		case err == nil && winner >= 0:
			errs = append(errs, fmt.Errorf("%w: creators %d and %d both succeeded", errNotOneWinner, winner, i))
		case err == nil:
			winner = i
		case !errors.Is(err, common.ErrAlreadyExists):
			errs = append(errs, fmt.Errorf("creator %d = %w, want %w", i, err, common.ErrAlreadyExists))
		}
	}
	if winner < 0 {
		errs = append(errs, fmt.Errorf("%w: no creator succeeded", errNotOneWinner))
	}
	return winner, errors.Join(errs...)
}
