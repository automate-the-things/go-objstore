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
	"slices"
	"strings"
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

// TestApplyPolicies_ReportsFailures: a pass in which no archive succeeded is
// not reported as a success. The result has the number of failed objects and
// the first error, and each key is logged.
func TestApplyPolicies_ReportsFailures(t *testing.T) {
	storage := newMockLifecycleStorage()
	keys := []string{"old/1", "old/2", "old/3"}
	for _, key := range keys {
		if err := storage.PutWithContext(context.Background(), key, strings.NewReader("data")); err != nil {
			t.Fatal(err)
		}
		storage.metadata[key].LastModified = time.Now().Add(-48 * time.Hour)
	}
	storage.archiveError = errors.New("write /srv/private: disk full")
	if err := storage.AddPolicy(common.LifecyclePolicy{
		ID: "p", Prefix: "old/", Retention: time.Hour, Action: "archive", Destination: &mockArchiver{},
	}); err != nil {
		t.Fatal(err)
	}
	logger := &keyLogger{Logger: adapters.NewDefaultLogger()}
	executor := createTestToolExecutor(t, storage)
	executor.logger = logger

	text, err := executor.executeApplyPolicies(context.Background(), map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Success    bool   `json:"success"`
		Processed  int    `json:"objects_processed"`
		Failed     int    `json:"objects_failed"`
		FirstError string `json:"first_error"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	if result.Success || result.Processed != 0 || result.Failed != len(keys) {
		t.Errorf("result = %s, want no success and %d failed objects", text, len(keys))
	}
	if !strings.HasPrefix(result.FirstError, "archive \"old/") || strings.Contains(result.FirstError, "/srv/private") {
		t.Errorf("first_error = %q, want the action and the key, and no detail of the server", result.FirstError)
	}
	slices.Sort(logger.keys)
	if !slices.Equal(logger.keys, keys) {
		t.Errorf("logged keys = %v, want %v", logger.keys, keys)
	}
}

// TestNewServer_ToolLogger: the tools log to the logger of the caller, and not
// to the default one, which writes between the answers in stdio mode.
func TestNewServer_ToolLogger(t *testing.T) {
	createTestToolExecutor(t, newMockLifecycleStorage())
	logger := &keyLogger{Logger: adapters.NewDefaultLogger()}
	for _, want := range []adapters.Logger{nil, logger} {
		server, err := NewServer(&ServerConfig{Mode: ModeStdio, Logger: want})
		if err != nil {
			t.Fatal(err)
		}
		if got := server.toolExecutor.logger; got != want {
			t.Errorf("tool logger = %v, want %v", got, want)
		}
	}
}
