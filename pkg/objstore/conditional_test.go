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

package objstore_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/internal/conditionaltest/servertest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

// throughFacade is a store whose creates go through the facade by the backend
// name.
type throughFacade struct {
	common.Storage
	name string
}

func (s throughFacade) PutIfAbsent(ctx context.Context, key string, data io.Reader, md *common.Metadata) error {
	return objstore.PutIfAbsent(ctx, s.name+":"+key, data, md)
}

func TestPutIfAbsent(t *testing.T) {
	ctx := context.Background()
	md := &common.Metadata{ContentType: "text/plain"}
	first, second := servertest.NewLocal(t, t.TempDir()), servertest.NewLocal(t, t.TempDir())
	servertest.InitFacade(t, map[string]common.Storage{"main": first, "second": second})

	t.Run("routes to the backend of the reference", func(t *testing.T) {
		if err := objstore.PutIfAbsent(ctx, "key", strings.NewReader("one"), md); err != nil {
			t.Fatalf("default backend: %v", err)
		}
		if err := objstore.PutIfAbsent(ctx, "second:key", strings.NewReader("two"), md); err != nil {
			t.Fatalf("named backend: %v", err)
		}
		conditionaltest.RequireObject(t, first, "key", "one", "text/plain")
		conditionaltest.RequireObject(t, second, "key", "two", "text/plain")
	})

	t.Run("existing key", func(t *testing.T) {
		if err := objstore.PutIfAbsent(ctx, "main:key", strings.NewReader("new"), nil); !errors.Is(err, common.ErrAlreadyExists) {
			t.Errorf("err = %v, want ErrAlreadyExists", err)
		}
		conditionaltest.RequireObject(t, first, "key", "one", "text/plain")
	})

	t.Run("invalid input is refused before the body is read", func(t *testing.T) {
		body := conditionaltest.UnreadReader(t)
		if err := objstore.PutIfAbsent(ctx, "../escape", body, nil); err == nil {
			t.Error("a key reference outside the store was accepted")
		}
		if err := objstore.PutIfAbsent(ctx, "unknown:key", body, nil); !errors.Is(err, objstore.ErrBackendNotFound) {
			t.Errorf("unknown backend: err = %v, want ErrBackendNotFound", err)
		}
		bad := &common.Metadata{Custom: map[string]string{"name": "line\nbreak"}}
		if err := objstore.PutIfAbsent(ctx, "other", body, bad); err == nil {
			t.Error("metadata with a control character was accepted")
		}
		conditionaltest.RequireAbsent(t, first, "other")
	})
}

func TestPutIfAbsentUnsupportedBackend(t *testing.T) {
	ctx := context.Background()
	store := servertest.NewLocal(t, t.TempDir())
	if err := store.PutWithMetadata(ctx, "key", strings.NewReader("original"), &common.Metadata{ContentType: "text/plain"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	servertest.InitFacade(t, map[string]common.Storage{"main": servertest.Plain(store)})

	for _, ref := range []string{"key", "main:key", "absent"} {
		err := objstore.PutIfAbsent(ctx, ref, conditionaltest.UnreadReader(t), nil)
		if !errors.Is(err, common.ErrNotSupported) {
			t.Errorf("%s: err = %v, want ErrNotSupported", ref, err)
		} else if !strings.Contains(err.Error(), "backend main ") {
			t.Errorf("%s: err = %v, want the backend's name in it", ref, err)
		}
	}
	conditionaltest.RequireObject(t, store, "key", "original", "text/plain")
	conditionaltest.RequireAbsent(t, store, "absent")
}

// refusingStore has the call but cannot decide a create, as a local store on a
// file system without hard links.
type refusingStore struct {
	common.Storage
	err error
}

func (s refusingStore) PutIfAbsent(context.Context, string, io.Reader, *common.Metadata) error {
	return s.err
}

func TestPutIfAbsentRefusedByBackend(t *testing.T) {
	cause := errors.New("no hard links")
	unsupported := fmt.Errorf("%w: %w", common.ErrNotSupported, cause)
	other := errors.New("disk full")
	servertest.InitFacade(t, map[string]common.Storage{
		"main":   refusingStore{err: unsupported},
		"second": refusingStore{err: unsupported},
		"third":  refusingStore{err: other},
	})

	for ref, name := range map[string]string{"key": "main", "main:key": "main", "second:key": "second"} {
		err := objstore.PutIfAbsent(context.Background(), ref, strings.NewReader("body"), nil)
		if !errors.Is(err, common.ErrNotSupported) || !errors.Is(err, cause) {
			t.Errorf("%s: err = %v, want ErrNotSupported and its cause", ref, err)
		} else if !strings.Contains(err.Error(), "backend "+name+":") {
			t.Errorf("%s: err = %v, want the name of backend %s in it", ref, err, name)
		}
	}
	if err := objstore.PutIfAbsent(context.Background(), "third:key", strings.NewReader("body"), nil); err != other {
		t.Errorf("err = %v, want the error of the backend as it is", err)
	}
}

// resettingStore resets the facade during a create, which it then refuses.
type resettingStore struct{ refusingStore }

func (s resettingStore) PutIfAbsent(ctx context.Context, key string, data io.Reader, md *common.Metadata) error {
	objstore.Reset()
	return s.refusingStore.PutIfAbsent(ctx, key, data, md)
}

// TestPutIfAbsentRefusedAfterReset: the message names the backend that got the
// create, also when the facade was reset in the meantime.
func TestPutIfAbsentRefusedAfterReset(t *testing.T) {
	for _, ref := range []string{"key", "main:key"} {
		t.Run(ref, func(t *testing.T) {
			servertest.InitFacade(t, map[string]common.Storage{
				"main": resettingStore{refusingStore{err: common.ErrNotSupported}},
			})
			err := objstore.PutIfAbsent(context.Background(), ref, strings.NewReader("body"), nil)
			if !errors.Is(err, common.ErrNotSupported) {
				t.Errorf("err = %v, want ErrNotSupported", err)
			} else if !strings.Contains(err.Error(), "backend main:") {
				t.Errorf("err = %v, want the backend's name in it", err)
			}
		})
	}
}

func TestPutIfAbsentTwoBackendNamesOneDirectory(t *testing.T) {
	dir := t.TempDir()
	first, second := servertest.NewLocal(t, dir), servertest.NewLocal(t, dir)
	servertest.InitFacade(t, map[string]common.Storage{"main": first, "second": second})
	conditionaltest.RunCreators(t, "dir/key", 32, throughFacade{first, "main"}, throughFacade{second, "second"})
}
