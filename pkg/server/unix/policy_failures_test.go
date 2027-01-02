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
	"slices"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// keyLogger records the keys of the error entries.
type keyLogger struct {
	adapters.Logger
	keys []string
}

func (l *keyLogger) Error(_ context.Context, _ string, fields ...adapters.Field) {
	for _, field := range fields {
		if field.Key == "key" {
			l.keys = append(l.keys, field.Value.(string))
		}
	}
}

// TestApplyPolicies_LogsFailures: each object a policy could not act on is
// logged with its key.
func TestApplyPolicies_LogsFailures(t *testing.T) {
	storage := &failDeleteStorage{MockStorage: NewMockStorage()}
	storage.objects["old"] = []byte("x")
	storage.metadata["old"] = &common.Metadata{Size: 1, LastModified: time.Now().Add(-48 * time.Hour)}
	storage.policies["p"] = common.LifecyclePolicy{ID: "p", Action: "delete", Retention: time.Hour}
	initTestFacade(t, storage)
	logger := &keyLogger{Logger: &mockLogger{}}
	resp := NewHandler("", logger, nil, nil).Handle(context.Background(),
		&Request{JSONRPC: jsonRPCVersion, Method: MethodApplyPolicies, ID: 1})
	if resp.Error != nil || !slices.Equal(logger.keys, []string{"old"}) {
		t.Errorf("error = %+v, logged keys = %v, want none and [old]", resp.Error, logger.keys)
	}
}
