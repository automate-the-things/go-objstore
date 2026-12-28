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

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"
	"github.com/sourcegraph/jsonrpc2"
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

// TestMissingMetadataIsNotAbsent checks that the metadata tool and the
// resource never answer an object whose metadata file is missing as absent.
func TestMissingMetadataIsNotAbsent(t *testing.T) {
	storage := storageWithoutMetadata(t)

	const (
		tool     = "tools/call"
		resource = "resources/read"
		internal = "internal server error"
	)

	tests := []struct {
		name        string
		storage     common.Storage
		method      string
		key         string
		wantCode    int64
		wantMessage string
	}{
		{"tool, data without metadata", storage, tool, "obj.bin", jsonrpc.CodeInternal, internal},
		{"resource, data without metadata", storage, resource, "obj.bin", jsonrpc.CodeInternal, internal},
		{"tool, absent", storage, tool, "absent", jsonrpc.CodeNotFound, "object not found"},
		{"resource, absent", storage, resource, "absent", jsonrpc.CodeNotFound, "object not found"},
		{"tool, failed question", existsFails{storage}, tool, "obj.bin", jsonrpc.CodeUnavailable, "service unavailable"},
		{"resource, failed question", existsFails{storage}, resource, "obj.bin", jsonrpc.CodeUnavailable, "service unavailable"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := NewRPCHandler(createTestServer(t, tt.storage, ModeStdio))

			params := map[string]any{"uri": "objstore://" + tt.key}
			if tt.method == tool {
				params = map[string]any{
					"name":      "objstore_get_metadata",
					"arguments": map[string]any{"key": tt.key},
				}
			}
			encoded, err := json.Marshal(params)
			if err != nil {
				t.Fatalf("encode the parameters: %v", err)
			}
			raw := json.RawMessage(encoded)

			_, err = handler.Handle(context.Background(), nil, &jsonrpc2.Request{Method: tt.method, Params: &raw})

			var rpcErr *jsonrpc2.Error
			if !errors.As(err, &rpcErr) {
				t.Fatalf("%s %s = %v, want a JSON-RPC error", tt.method, tt.key, err)
			}
			if rpcErr.Code != tt.wantCode || rpcErr.Message != tt.wantMessage {
				t.Errorf("%s %s = %d %q, want %d %q", tt.method, tt.key,
					rpcErr.Code, rpcErr.Message, tt.wantCode, tt.wantMessage)
			}
		})
	}
}
