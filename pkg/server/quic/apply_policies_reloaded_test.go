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

package quic

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// reloadedArchivePolicy returns a store with one expired object and an archive
// policy that it loaded from its policy file, which holds no destination.
func reloadedArchivePolicy(t *testing.T) common.Storage {
	t.Helper()
	settings := map[string]string{"path": t.TempDir(), "lifecycleManagerType": "persistent"}
	open := func() common.Storage {
		store := local.New()
		if err := store.Configure(settings, common.Credentials{}); err != nil {
			t.Fatalf("Configure: %v", err)
		}
		return store
	}
	policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Nanosecond, Action: "archive", Destination: discardArchive{}}
	if err := open().AddPolicy(policy); err != nil {
		t.Fatalf("AddPolicy: %v", err)
	}
	store := open()
	if err := store.Put(expiredKey, strings.NewReader("data")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	return store
}

// An archive policy without a destination archives nothing, so each object that
// it takes is a failed action.
func TestApplyPoliciesReportsReloadedArchivePolicy(t *testing.T) {
	storage := reloadedArchivePolicy(t)
	logger := &errorLog{Logger: adapters.NewNoOpLogger()}
	handler := createHandlerWithStorage(t, storage, 1<<20, time.Minute, time.Minute, logger, &mockAuthenticator{})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/policies/apply", http.NoBody))
	if body := w.Body.String(); !strings.Contains(body, `"failed_actions":1,`) || !strings.Contains(body, `"success":false`) ||
		!strings.Contains(body, `"objects_processed":0,`) {
		t.Errorf("answer = %s, want no success and 1 failed action", body)
	}
	if len(logger.lines) != 1 || !strings.Contains(logger.lines[0], expiredKey) {
		t.Errorf("logged %q, want one line for %s", logger.lines, expiredKey)
	}
	if _, err := storage.GetMetadata(t.Context(), expiredKey); err != nil {
		t.Errorf("the object that was not archived: %v", err)
	}
}
