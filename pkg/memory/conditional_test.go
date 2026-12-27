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
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var _ common.ConditionalPutter = (*Memory)(nil)

func TestPutIfAbsent(t *testing.T) {
	conditionaltest.Run(t, func(*testing.T) common.Storage { return New() })
}

// TestPutIfAbsentManyRaces repeats the race of the shared suite, so that a
// check and an insert under two holds of the lock would show.
func TestPutIfAbsentManyRaces(t *testing.T) {
	for range 50 {
		conditionaltest.RunCreators(t, "dir/key", 16, New())
	}
}

func TestPutIfAbsentTakenKeyKeepsCallerMetadata(t *testing.T) {
	ctx := context.Background()
	m := New().(*Memory)
	if err := m.PutIfAbsent(ctx, "key", strings.NewReader("first"), nil); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	md := &common.Metadata{ContentType: "text/second", Custom: map[string]string{"owner": "b"}}
	if err := m.PutIfAbsent(ctx, "key", strings.NewReader("second"), md); !errors.Is(err, common.ErrAlreadyExists) {
		t.Fatalf("second PutIfAbsent = %v, want %v", err, common.ErrAlreadyExists)
	}
	want := &common.Metadata{ContentType: "text/second", Custom: map[string]string{"owner": "b"}}
	if !reflect.DeepEqual(md, want) {
		t.Errorf("metadata of the caller = %+v, want %+v", md, want)
	}
	conditionaltest.RequireObject(t, m, "key", "first", "")
}

func TestPutIfAbsentRefusedBeforeTheBody(t *testing.T) {
	m := New().(*Memory)
	if err := m.PutIfAbsent(context.Background(), "../escape", conditionaltest.UnreadReader(t), nil); err == nil {
		t.Error("an invalid key was accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.PutIfAbsent(ctx, "key", conditionaltest.UnreadReader(t), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: err = %v, want %v", err, context.Canceled)
	}
	conditionaltest.RequireAbsent(t, m, "key")
}

// errHookContext is a context that calls onErr after each call of Err, with
// the number of calls so far.
type errHookContext struct {
	context.Context
	calls int
	onErr func(calls int)
}

func (c *errHookContext) Err() error {
	err := c.Context.Err()
	c.calls++
	c.onErr(c.calls)
	return err
}

// TestPutIfAbsentCancelledAtTheLock: a create that is cancelled while it waits
// for the lock stores nothing.
func TestPutIfAbsentCancelledAtTheLock(t *testing.T) {
	m := New().(*Memory)
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Err is called before the body, before each of its two reads (the data
	// and io.EOF) and after it. The fourth call is the last one before the
	// create asks for the lock.
	bodyRead := make(chan struct{})
	ctx := &errHookContext{Context: parent, onErr: func(calls int) {
		if calls == 4 {
			close(bodyRead)
		}
	}}

	m.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- m.PutIfAbsent(ctx, "key", strings.NewReader("body"), nil) }()
	<-bodyRead
	cancel()
	m.mu.Unlock()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("PutIfAbsent = %v, want %v", err, context.Canceled)
	}
	conditionaltest.RequireAbsent(t, m, "key")
}

// endlessReader gives data for ever. It calls afterFirst after its first read
// and fails the test when it is read again.
type endlessReader struct {
	t          *testing.T
	reads      int
	afterFirst func()
}

func (r *endlessReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads > 1 {
		r.t.Error("the body was read after the context was cancelled")
		return 0, io.ErrUnexpectedEOF
	}
	for i := range p {
		p[i] = 'x'
	}
	r.afterFirst()
	return len(p), nil
}

// lastReader gives all its data and io.EOF in one read, and calls onRead in it.
type lastReader struct{ onRead func() }

func (r lastReader) Read(p []byte) (int, error) {
	r.onRead()
	return copy(p, "body"), io.EOF
}

// TestPutStopsWhenCancelled: a put whose context ends while the body is read
// stops reading and stores nothing, for the create and for the plain puts.
func TestPutStopsWhenCancelled(t *testing.T) {
	type putFunc func(m *Memory, ctx context.Context, data io.Reader) error
	puts := map[string]putFunc{
		"create": func(m *Memory, ctx context.Context, data io.Reader) error {
			return m.PutIfAbsent(ctx, "key", data, nil)
		},
		"put": func(m *Memory, ctx context.Context, data io.Reader) error {
			return m.PutWithContext(ctx, "key", data)
		},
		"put with metadata": func(m *Memory, ctx context.Context, data io.Reader) error {
			return m.PutWithMetadata(ctx, "key", data, &common.Metadata{})
		},
	}
	bodies := map[string]func(t *testing.T, cancel func()) io.Reader{
		"after the first chunk": func(t *testing.T, cancel func()) io.Reader {
			return &endlessReader{t: t, afterFirst: cancel}
		},
		"in the last read": func(_ *testing.T, cancel func()) io.Reader {
			return lastReader{onRead: cancel}
		},
	}
	for putName, put := range puts {
		for bodyName, body := range bodies {
			t.Run(putName+" "+bodyName, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				m := New().(*Memory)
				if err := put(m, ctx, body(t, cancel)); !errors.Is(err, context.Canceled) {
					t.Errorf("put = %v, want %v", err, context.Canceled)
				}
				conditionaltest.RequireAbsent(t, m, "key")
			})
		}
	}
}

// TestPutKeepsItsOwnMetadata: the store and the caller share no metadata, for
// the create and for the plain put.
func TestPutKeepsItsOwnMetadata(t *testing.T) {
	type putFunc func(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error
	m := New().(*Memory)
	for name, put := range map[string]putFunc{"create": m.PutIfAbsent, "put": m.PutWithMetadata} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			md := &common.Metadata{Custom: map[string]string{"owner": "a"}}
			if err := put(ctx, name+"/first", strings.NewReader("first"), md); err != nil {
				t.Fatalf("first put: %v", err)
			}
			if md.Size != int64(len("first")) || md.ETag == "" {
				t.Errorf("metadata of the caller = %+v, want the size and the ETag filled in", md)
			}
			firstETag := md.ETag
			if err := put(ctx, name+"/second", strings.NewReader("the second body"), md); err != nil {
				t.Fatalf("second put: %v", err)
			}
			md.Custom["owner"] = "b"

			got, err := m.GetMetadata(ctx, name+"/first")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if got.Size != int64(len("first")) || got.ETag != firstETag {
				t.Errorf("first object has size %d and ETag %q, want %d and %q", got.Size, got.ETag, len("first"), firstETag)
			}
			if got.Custom["owner"] != "a" {
				t.Errorf("first object has owner %q, want %q", got.Custom["owner"], "a")
			}
		})
	}
}
