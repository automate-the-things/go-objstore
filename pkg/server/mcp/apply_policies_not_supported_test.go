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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server/jsonrpc"
)

// notSupportedStorage answers every conditional archive with archiveErr and,
// when listErr is set, every listing with listErr.
type notSupportedStorage struct {
	*mockLifecycleStorage
	archiveErr error
	listErr    error
}

func (s *notSupportedStorage) ArchiveIfUnmodified(context.Context, string, time.Time, common.Archiver) error {
	return s.archiveErr
}

func (s *notSupportedStorage) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.mockLifecycleStorage.ListWithOptions(ctx, opts)
}

// TestApplyPoliciesNotSupportedMessage checks that a client learns which
// policies a pass left out, and nothing of any other backend error.
func TestApplyPoliciesNotSupportedMessage(t *testing.T) {
	const detail = "detail-of-the-backend"
	tests := []struct {
		name       string
		archiveErr error
		listErr    error
		named      bool
	}{
		{
			name:       "a policy left out is named",
			archiveErr: fmt.Errorf("%w: %s", common.ErrNotSupported, detail),
			named:      true,
		},
		{
			name:    "a listing the backend does not support keeps the generic text",
			listErr: fmt.Errorf("%w: %s", common.ErrNotSupported, detail),
		},
		{
			name:       "an error that stops the pass keeps the generic text",
			archiveErr: fmt.Errorf("%w: %w: %s", common.ErrUnavailable, common.ErrNotSupported, detail),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := newMockLifecycleStorage()
			base.policies = []common.LifecyclePolicy{{
				ID:          "keep-copy",
				Action:      "archive",
				Retention:   time.Hour,
				Destination: &mockArchiver{},
			}}
			base.data["old.txt"] = []byte("data")
			base.metadata["old.txt"] = &common.Metadata{LastModified: time.Now().Add(-48 * time.Hour)}
			storage := &notSupportedStorage{mockLifecycleStorage: base, archiveErr: tt.archiveErr, listErr: tt.listErr}
			handler := NewHTTPHandler(createTestServer(t, storage, ModeHTTP))

			const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"objstore_apply_policies","arguments":{}}}`
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(call)))
			var resp JSONRPCResponse
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decoding the answer: %v", err)
			}
			if resp.Error == nil {
				t.Fatalf("the answer holds no error: %s", w.Body.String())
			}
			if resp.Error.Code != jsonrpc.CodeUnimplemented {
				t.Errorf("code = %d, want %d", resp.Error.Code, jsonrpc.CodeUnimplemented)
			}
			message := resp.Error.Message
			if strings.Contains(w.Body.String(), detail) {
				t.Errorf("answer %s holds the text of the backend's error", w.Body.String())
			}
			if !tt.named {
				if message != "not implemented" {
					t.Errorf("message = %q, want the generic text", message)
				}
				return
			}
			for _, want := range []string{`"default"`, `"keep-copy"`} {
				if !strings.Contains(message, want) {
					t.Errorf("message %q does not name %s", message, want)
				}
			}
		})
	}
}
