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

package unix

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"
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
// missing is never answered as absent. The get method answers with the data,
// which it reads without the metadata.
func TestMissingMetadataIsNotAbsent(t *testing.T) {
	storage := storageWithoutMetadata(t)

	tests := []struct {
		name    string
		storage common.Storage
		method  string
		key     string
		want    int // 0 for a result
	}{
		{"get data without metadata", storage, MethodGet, "obj.bin", 0},
		{"get_metadata of data without metadata", storage, MethodGetMetadata, "obj.bin", ErrCodeInternalError},
		{"get absent", storage, MethodGet, "absent", jsonrpc.CodeNotFound},
		{"get_metadata of absent", storage, MethodGetMetadata, "absent", jsonrpc.CodeNotFound},
		{"get_metadata with a failed question", existsFails{storage}, MethodGetMetadata, "obj.bin", jsonrpc.CodeUnavailable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, err := json.Marshal(map[string]string{"key": tt.key})
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}
			handler := createTestHandler(t, tt.storage)
			resp := handler.Handle(context.Background(), &Request{
				JSONRPC: jsonRPCVersion,
				Method:  tt.method,
				Params:  params,
				ID:      1,
			})

			if tt.want == 0 {
				if resp.Error != nil {
					t.Fatalf("%s: unexpected error %+v", tt.method, resp.Error)
				}
				return
			}
			if resp.Error == nil {
				t.Fatalf("%s: no error, want code %d", tt.method, tt.want)
			}
			if resp.Error.Code != tt.want {
				t.Errorf("%s: code %d (%s), want %d", tt.method, resp.Error.Code, resp.Error.Message, tt.want)
			}
			if strings.Contains(resp.Error.Message, "obj.bin") {
				t.Errorf("%s: the answer names a path: %q", tt.method, resp.Error.Message)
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

// TestGet_DataReadWithoutMetadata checks that the get method answers a stored
// object as absent only when it is gone, when the backend does not find the
// metadata as it opens the data.
func TestGet_DataReadWithoutMetadata(t *testing.T) {
	storage := storageWithObject(t)

	tests := []struct {
		name    string
		storage common.Storage
		key     string
		err     error
		want    int
	}{
		{"object stored", storage, "obj.bin", common.ErrMetadataNotFound, ErrCodeInternalError},
		{"no answer", existsFails{storage}, "obj.bin", common.ErrMetadataNotFound, jsonrpc.CodeUnavailable},
		{"object gone", storage, "absent", common.ErrMetadataNotFound, jsonrpc.CodeNotFound},
		{"key not found", storage, "absent", common.ErrKeyNotFound, jsonrpc.CodeNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params, err := json.Marshal(map[string]string{"key": tt.key})
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}
			resp := createTestHandler(t, unreadableData{tt.storage, tt.err}).Handle(context.Background(), &Request{
				JSONRPC: jsonRPCVersion,
				Method:  MethodGet,
				Params:  params,
				ID:      1,
			})
			if resp.Error == nil {
				t.Fatalf("no error, want code %d", tt.want)
			}
			if resp.Error.Code != tt.want {
				t.Errorf("code %d (%s), want %d", resp.Error.Code, resp.Error.Message, tt.want)
			}
		})
	}
}
