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

package grpc

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// errExistsQuestion is the answer of a backend that cannot say whether an
// object exists. Its message holds a path, which no client may see.
var errExistsQuestion = fmt.Errorf("stat /srv/objects/obj.bin: %w", common.ErrUnavailable)

// existsFails is a storage whose Exists fails.
type existsFails struct {
	common.Storage
}

func (existsFails) Exists(context.Context, string) (bool, error) {
	return false, errExistsQuestion
}

// storageWithoutMetadata returns a local storage that holds the data of
// obj.bin and not its metadata file, as an interrupted write leaves it.
func storageWithoutMetadata(t *testing.T) common.Storage {
	t.Helper()
	dir := t.TempDir()
	storage := local.New()
	if err := storage.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatalf("configure storage: %v", err)
	}
	if err := storage.Put("obj.bin", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "obj.bin"+common.MetadataSuffix)); err != nil {
		t.Fatalf("remove the metadata file: %v", err)
	}
	return storage
}

// TestMissingMetadataIsNotAbsent checks that an object whose metadata file is
// missing is never answered as absent.
func TestMissingMetadataIsNotAbsent(t *testing.T) {
	storage := storageWithoutMetadata(t)

	tests := []struct {
		name    string
		storage common.Storage
		key     string
		want    codes.Code
	}{
		{"data without metadata", storage, "obj.bin", codes.Internal},
		{"absent", storage, "absent", codes.NotFound},
		{"failed question", existsFails{storage}, "obj.bin", codes.Unavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, err := newTestServer(t, tt.storage)
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			ctx := context.Background()

			getErr := srv.Get(&objstorepb.GetRequest{Key: tt.key}, &mockGetStream{ctx: ctx})
			_, metadataErr := srv.GetMetadata(ctx, &objstorepb.GetMetadataRequest{Key: tt.key})

			for call, callErr := range map[string]error{"Get": getErr, "GetMetadata": metadataErr} {
				if got := status.Code(callErr); got != tt.want {
					t.Errorf("%s: code %v (%v), want %v", call, got, callErr, tt.want)
				}
				if msg := status.Convert(callErr).Message(); strings.Contains(msg, "obj.bin") {
					t.Errorf("%s: the answer names a path: %q", call, msg)
				}
			}
		})
	}
}

// unreadableData is a storage that reads the metadata of an object and fails
// with err when it opens the data.
type unreadableData struct {
	common.Storage
	err error
}

func (s unreadableData) GetWithContext(context.Context, string) (io.ReadCloser, error) {
	return nil, s.err
}

// storageWithObject returns a local storage that holds obj.bin.
func storageWithObject(t *testing.T) common.Storage {
	t.Helper()
	storage := local.New()
	if err := storage.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatalf("configure storage: %v", err)
	}
	if err := storage.Put("obj.bin", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	return storage
}

// TestGet_DataReadWithoutMetadata checks that Get answers a stored object as
// absent only when it is gone, when the backend does not find the metadata as
// it opens the data.
func TestGet_DataReadWithoutMetadata(t *testing.T) {
	storage := storageWithObject(t)

	tests := []struct {
		name    string
		storage common.Storage
		key     string
		err     error
		want    codes.Code
	}{
		{"object stored", storage, "obj.bin", common.ErrMetadataNotFound, codes.Internal},
		{"no answer", existsFails{storage}, "obj.bin", common.ErrMetadataNotFound, codes.Unavailable},
		{"object gone", storage, "absent", common.ErrMetadataNotFound, codes.NotFound},
		{"key not found", storage, "absent", common.ErrKeyNotFound, codes.NotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, err := newTestServer(t, unreadableData{tt.storage, tt.err})
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			err = srv.Get(&objstorepb.GetRequest{Key: tt.key}, &mockGetStream{ctx: context.Background()})
			if got := status.Code(err); got != tt.want {
				t.Errorf("code %v (%v), want %v", got, err, tt.want)
			}
		})
	}
}
