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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

// notSupportedStorage answers every conditional archive with archiveErr and,
// when listErr is set, every listing with listErr.
type notSupportedStorage struct {
	*MockStorage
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
	return s.MockStorage.ListWithOptions(ctx, opts)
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
			base := NewMockStorage()
			base.policies["keep-copy"] = common.LifecyclePolicy{
				ID:          "keep-copy",
				Action:      "archive",
				Retention:   time.Hour,
				Destination: &mockArchiver{},
			}
			base.objects["old.txt"] = []byte("data")
			base.metadata["old.txt"] = &common.Metadata{LastModified: time.Now().Add(-48 * time.Hour)}
			storage := &notSupportedStorage{MockStorage: base, archiveErr: tt.archiveErr, listErr: tt.listErr}
			objstore.Reset()
			if err := objstore.Initialize(&objstore.FacadeConfig{
				Backends:       map[string]common.Storage{"default": storage},
				DefaultBackend: "default",
			}); err != nil {
				t.Fatalf("init: %v", err)
			}
			handler := NewHandler("", &mockLogger{}, nil, nil)

			resp := handler.Handle(context.Background(), &Request{JSONRPC: jsonRPCVersion, Method: MethodApplyPolicies, ID: 1})
			if resp.Error == nil || resp.Error.Code != ErrCodeUnimplemented {
				t.Fatalf("error = %+v, want code %d", resp.Error, ErrCodeUnimplemented)
			}
			message := resp.Error.Message
			if strings.Contains(message, detail) {
				t.Errorf("message %q holds the text of the backend's error", message)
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
