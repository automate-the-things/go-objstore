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

package storagetest_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// errSDK stands for a cloud SDK error that wraps no sentinel.
var errSDK = errors.New("sdk error")

// cloudLike is memory with what the cloud backends are free to do: Delete of
// a missing key returns deleteErr, PutWithMetadata drops the metadata, and a
// cancelled context gives an error that does not match context.Canceled.
type cloudLike struct {
	common.Storage
	deleteErr error
}

func (c cloudLike) Delete(key string) error {
	if err := c.Storage.Delete(key); !errors.Is(err, common.ErrKeyNotFound) {
		return err
	}
	return c.deleteErr
}

func (c cloudLike) PutWithMetadata(ctx context.Context, key string, data io.Reader, _ *common.Metadata) error {
	return c.PutWithContext(ctx, key, data)
}

func (c cloudLike) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	return hideCancel(c.Storage.PutWithContext(ctx, key, data))
}

func (c cloudLike) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	r, err := c.Storage.GetWithContext(ctx, key)
	return r, hideCancel(err)
}

func (c cloudLike) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	keys, err := c.Storage.ListWithContext(ctx, prefix)
	return keys, hideCancel(err)
}

// hideCancel replaces a cancellation error by errSDK.
func hideCancel(err error) error {
	if errors.Is(err, context.Canceled) {
		return errSDK
	}
	return err
}

// TestCloudLikeContract shows that the suite accepts the differences between
// the backends that its package comment lists.
func TestCloudLikeContract(t *testing.T) {
	for name, deleteErr := range map[string]error{"silent delete": nil, "sdk delete error": errSDK} {
		t.Run(name, func(t *testing.T) {
			storagetest.Run(t, func(t *testing.T) common.Storage {
				return cloudLike{Storage: memory.New(), deleteErr: deleteErr}
			})
		})
	}
}

// brokenArchive is memory with another Archive.
type brokenArchive struct {
	common.Storage
	archive func(s common.Storage, key string, dst common.Archiver) error
}

func (b brokenArchive) Archive(key string, dst common.Archiver) error {
	return b.archive(b.Storage, key, dst)
}

// TestCheckArchive shows that the archive contract accepts memory and refuses
// a provider that breaks one part of it.
func TestCheckArchive(t *testing.T) {
	if err := storagetest.CheckArchive(memory.New()); err != nil {
		t.Errorf("memory: %v", err)
	}
	type archiveFunc func(common.Storage, string, common.Archiver) error
	for name, tc := range map[string]struct {
		want    error
		archive archiveFunc
	}{
		"no copy": {storagetest.ErrArchiveCopy, func(common.Storage, string, common.Archiver) error { return nil }},
		"source deleted": {storagetest.ErrArchiveSource, func(s common.Storage, key string, dst common.Archiver) error {
			if err := s.Archive(key, dst); err != nil {
				return err
			}
			return s.Delete(key)
		}},
		"source changed": {storagetest.ErrArchiveSource, func(s common.Storage, key string, dst common.Archiver) error {
			if err := s.Archive(key, dst); err != nil {
				return err
			}
			return s.Put(key, strings.NewReader("stub"))
		}},
		"other key": {storagetest.ErrArchiveCopy, func(s common.Storage, key string, dst common.Archiver) error {
			r, err := s.Get(key)
			if err != nil {
				return err
			}
			defer func() { _ = r.Close() }()
			return dst.Put("other/"+key, r)
		}},
		"other bytes": {storagetest.ErrArchiveCopy, func(_ common.Storage, key string, dst common.Archiver) error {
			return dst.Put(key, strings.NewReader("x"))
		}},
		"error dropped": {storagetest.ErrArchiveError, func(s common.Storage, key string, dst common.Archiver) error {
			_ = s.Archive(key, dst)
			return nil
		}},
		"error replaced": {storagetest.ErrArchiveError, func(s common.Storage, key string, dst common.Archiver) error {
			if err := s.Archive(key, dst); err != nil {
				return errSDK
			}
			return nil
		}},
		"source deleted after an error": {storagetest.ErrArchiveSource, func(s common.Storage, key string, dst common.Archiver) error {
			err := s.Archive(key, dst)
			if err != nil {
				return errors.Join(err, s.Delete(key))
			}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			err := storagetest.CheckArchive(brokenArchive{memory.New(), tc.archive})
			if !errors.Is(err, tc.want) {
				t.Errorf("CheckArchive = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestMemoryExpectations covers what memory does beyond the contract.
func TestMemoryExpectations(t *testing.T) {
	ctx := t.Context()
	s := memory.New()

	if err := s.Delete("missing"); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("Delete of a missing key = %v, want ErrKeyNotFound", err)
	}

	md := &common.Metadata{ContentType: "text/plain", Custom: map[string]string{"owner": "alice"}}
	if err := s.PutWithMetadata(ctx, "m", strings.NewReader("x"), md); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	got, err := s.GetMetadata(ctx, "m")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if got.ContentType != "text/plain" || !maps.Equal(got.Custom, map[string]string{"owner": "alice"}) {
		t.Errorf("metadata after PutWithMetadata = %+v", got)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, getErr := s.GetWithContext(cctx, "m")
	_, metaErr := s.GetMetadata(cctx, "m")
	_, existsErr := s.Exists(cctx, "m")
	_, listErr := s.ListWithContext(cctx, "")
	_, optsErr := s.ListWithOptions(cctx, nil)
	for op, err := range map[string]error{
		"PutWithContext":    s.PutWithContext(cctx, "m", strings.NewReader("y")),
		"GetWithContext":    getErr,
		"GetMetadata":       metaErr,
		"UpdateMetadata":    s.UpdateMetadata(cctx, "m", nil),
		"DeleteWithContext": s.DeleteWithContext(cctx, "m"),
		"Exists":            existsErr,
		"ListWithContext":   listErr,
		"ListWithOptions":   optsErr,
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s with a cancelled context = %v, want context.Canceled", op, err)
		}
	}
}

func TestMemoryContract(t *testing.T) {
	storagetest.Run(t, func(t *testing.T) common.Storage {
		s := memory.New()
		if err := s.Configure(map[string]string{}, common.Credentials{}); err != nil {
			t.Fatalf("Configure: %v", err)
		}
		return s
	})
}
