package repo

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	objstore "github.com/jeremyhahn/go-objstore/api/sdks/go"

	"github.com/jeremyhahn/go-objstore/backup/pkg/store"
)

// blindClient is an objstore.Client over mem whose Exists answers false for
// every name and whose Put replaces an object, as a backend's can. Get fails
// with getErr when it is set. Methods that the packer does not need panic
// through the nil embedded interface.
type blindClient struct {
	objstore.Client
	mem        *store.Memory
	getErr     error
	gets, puts int
}

func (c *blindClient) Exists(context.Context, string) (bool, error) {
	return false, nil
}

func (c *blindClient) Put(_ context.Context, key string, data []byte, _ *objstore.Metadata) (*objstore.PutResult, error) {
	c.puts++
	c.mem.Replace(key, data)
	return &objstore.PutResult{Success: true}, nil
}

func (c *blindClient) Get(ctx context.Context, key string) (*objstore.GetResult, error) {
	c.gets++
	if c.getErr != nil {
		return nil, c.getErr
	}
	data, err := c.mem.Get(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return nil, objstore.ErrObjectNotFound
	}
	if err != nil {
		return nil, err
	}
	return &objstore.GetResult{Data: data}, nil
}

// TestFlushReadsBeforeWrite flushes chunks through the SDK store to a server
// whose Exists answers false. Flush leaves a version 1 pack of the same chunks as
// it is, and writes only when the read says that there is no pack.
func TestFlushReadsBeforeWrite(t *testing.T) {
	ctx := context.Background()
	chunks := [][]byte{bytes.Repeat([]byte("a"), 500), bytes.Repeat([]byte("b"), 700)}
	flip := func(pack []byte) []byte {
		pack = bytes.Clone(pack)
		pack[10] ^= 1
		return pack
	}
	for name, tc := range map[string]struct {
		change  func(pack []byte) []byte // changes the stored pack; nil deletes it
		getErr  error
		want    []error
		written int
		reused  int
	}{
		"stored":       {change: bytes.Clone, reused: 1},
		"damaged":      {change: flip, want: []error{ErrCorrupt}},
		"read refused": {change: bytes.Clone, getErr: errDown, want: []error{ErrStorage, errDown}},
		"not stored":   {written: 1},
	} {
		t.Run(name, func(t *testing.T) {
			r, mem := newRepo(t)
			stored, err := r.WriteVersion1Pack(ctx, chunks...)
			if err != nil {
				t.Fatalf("WriteVersion1Pack: %v", err)
			}
			object := r.Layout().Name(KindPack, stored[0].Pack)
			before, err := mem.Get(ctx, object)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if tc.change == nil {
				mem.Delete(object)
			} else {
				before = tc.change(before)
				mem.Replace(object, before)
			}

			client := &blindClient{mem: mem, getErr: tc.getErr}
			sdk, err := store.NewSDK(client)
			if err != nil {
				t.Fatalf("NewSDK: %v", err)
			}
			fr := *r
			fr.st = sdk
			p := fr.NewPacker()
			for i, c := range chunks {
				if err := p.Add(ctx, stored[i].Chunk, c); err != nil {
					t.Fatalf("Add: %v", err)
				}
			}
			err = p.Flush(ctx)
			if tc.want != nil {
				assertRepoError(t, err, tc.want...)
			} else if err != nil {
				t.Fatalf("Flush: %v", err)
			}
			if written, reused := p.Written(); written != tc.written || reused != tc.reused {
				t.Fatalf("written %d reused %d, want %d and %d", written, reused, tc.written, tc.reused)
			}
			if client.gets != 1 || client.puts != tc.written {
				t.Fatalf("%d reads and %d writes, want 1 and %d", client.gets, client.puts, tc.written)
			}
			if tc.reused == 1 && !slices.Equal(p.Entries(), stored) {
				t.Fatalf("Entries = %+v, want the stored %+v", p.Entries(), stored)
			}
			if after, err := mem.Get(ctx, object); tc.written == 0 && (err != nil || !bytes.Equal(after, before)) {
				t.Fatalf("the stored pack changed: %d bytes, %v; want the same %d", len(after), err, len(before))
			}
		})
	}
}

// TestFlushPackStoredAfterRead has the pack appear between the read and the
// write of Flush. The store refuses the write, and Flush uses the stored pack.
func TestFlushPackStoredAfterRead(t *testing.T) {
	ctx := context.Background()
	r, mem := newRepo(t)
	chunk := bytes.Repeat([]byte("a"), 500)
	stored, err := r.WriteVersion1Pack(ctx, chunk)
	if err != nil {
		t.Fatalf("WriteVersion1Pack: %v", err)
	}
	gets := 0
	fr := *r
	fr.st = &faulty{Store: mem, fail: func(op, name string) error {
		if op == "get" && strings.Contains(name, "/packs/") {
			if gets++; gets == 1 {
				return store.ErrNotFound
			}
		}
		return nil
	}}
	p := fr.NewPacker()
	if err := p.Add(ctx, stored[0].Chunk, chunk); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := p.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if written, reused := p.Written(); written != 0 || reused != 1 || !slices.Equal(p.Entries(), stored) {
		t.Fatalf("written %d reused %d entries %+v, want 0, 1 and %+v", written, reused, p.Entries(), stored)
	}
}
