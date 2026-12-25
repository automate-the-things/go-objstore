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
	"reflect"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/conditionaltest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var _ common.ConditionalPutter = (*Memory)(nil)

func TestPutIfAbsent(t *testing.T) {
	conditionaltest.Run(t, func(*testing.T) common.Storage { return New() })
}

// TestPutIfAbsentManyRaces repeats the race of the shared suite, so that a
// check and an insert under two holds of the lock would show.
func TestPutIfAbsentManyRaces(t *testing.T) {
	for range 50 {
		conditionaltest.RunCreators(t, "dir/key", 16, New())
	}
}

func TestPutIfAbsentTakenKeyKeepsCallerMetadata(t *testing.T) {
	ctx := context.Background()
	m := New().(*Memory)
	if err := m.PutIfAbsent(ctx, "key", strings.NewReader("first"), nil); err != nil {
		t.Fatalf("PutIfAbsent: %v", err)
	}
	md := &common.Metadata{ContentType: "text/second", Custom: map[string]string{"owner": "b"}}
	if err := m.PutIfAbsent(ctx, "key", strings.NewReader("second"), md); !errors.Is(err, common.ErrAlreadyExists) {
		t.Fatalf("second PutIfAbsent = %v, want %v", err, common.ErrAlreadyExists)
	}
	want := &common.Metadata{ContentType: "text/second", Custom: map[string]string{"owner": "b"}}
	if !reflect.DeepEqual(md, want) {
		t.Errorf("metadata of the caller = %+v, want %+v", md, want)
	}
	conditionaltest.RequireObject(t, m, "key", "first", "")
}

func TestPutIfAbsentRefusedBeforeTheBody(t *testing.T) {
	m := New().(*Memory)
	if err := m.PutIfAbsent(context.Background(), "../escape", conditionaltest.UnreadReader(t), nil); err == nil {
		t.Error("an invalid key was accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.PutIfAbsent(ctx, "key", conditionaltest.UnreadReader(t), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: err = %v, want %v", err, context.Canceled)
	}
	conditionaltest.RequireAbsent(t, m, "key")
}
