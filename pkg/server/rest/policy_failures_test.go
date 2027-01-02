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

package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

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
	inner := newMockLifecycleStorage()
	inner.policies = []common.LifecyclePolicy{{
		ID: "p", Retention: time.Millisecond, Action: "archive", Destination: &mockArchiver{},
	}}
	inner.objects["old"] = &mockObject{
		data:     []byte("x"),
		metadata: &common.Metadata{LastModified: time.Now().Add(-time.Hour)},
	}
	logger := &keyLogger{Logger: adapters.NewDefaultLogger()}
	handler := newTestHandler(t, &errorOnArchiveStorage{mockLifecycleStorage: inner})
	handler.logger = logger
	router := gin.New()
	router.POST("/apply", handler.ApplyPolicies)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/apply", http.NoBody))
	if w.Code != http.StatusOK || !slices.Equal(logger.keys, []string{"old"}) {
		t.Errorf("status %d, logged keys = %v, want 200 and [old]", w.Code, logger.keys)
	}
}
