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

package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var _ common.ConditionalDeleter = (*Memory)(nil)

// TestMemory_DeleteIfUnmodified deletes only the revision the caller saw.
func TestMemory_DeleteIfUnmodified(t *testing.T) {
	ctx := context.Background()
	m, ok := New().(*Memory)
	if !ok {
		t.Fatal("New() is not a *Memory")
	}
	if err := m.Put("a", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	seen, err := m.GetMetadata(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := m.DeleteIfUnmodified(cancelled, "a", seen.LastModified); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v, want context.Canceled", err)
	}
	if err := m.DeleteIfUnmodified(ctx, "", time.Time{}); err == nil {
		t.Error("empty key: no error")
	}
	if err := m.DeleteIfUnmodified(ctx, "a", seen.LastModified.Add(-time.Second)); !errors.Is(err, common.ErrObjectChanged) {
		t.Errorf("other revision: %v, want ErrObjectChanged", err)
	}
	if got, err := m.Exists(ctx, "a"); err != nil || !got {
		t.Fatalf("a exists = %v, %v, want it kept", got, err)
	}
	if err := m.DeleteIfUnmodified(ctx, "a", seen.LastModified); err != nil {
		t.Errorf("same revision: %v", err)
	}
	if err := m.DeleteIfUnmodified(ctx, "a", seen.LastModified); !errors.Is(err, common.ErrKeyNotFound) {
		t.Errorf("deleted: %v, want ErrKeyNotFound", err)
	}
}
