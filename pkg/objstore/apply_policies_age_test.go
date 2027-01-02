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

package objstore

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// agelessStore lists every object without a modification time and deletes and
// archives whatever a pass asks it to.
type agelessStore struct{ common.Storage }

func (a agelessStore) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	page, err := a.Storage.ListWithOptions(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, obj := range page.Objects {
		md := *obj.Metadata
		md.LastModified = time.Time{}
		obj.Metadata = &md
	}
	return page, nil
}

func (a agelessStore) DeleteIfUnmodified(ctx context.Context, key string, _ time.Time) error {
	return a.DeleteWithContext(ctx, key)
}

func (a agelessStore) ArchiveIfUnmodified(_ context.Context, key string, _ time.Time, destination common.Archiver) error {
	return a.Archive(key, destination)
}

// TestApplyPolicies_SkipsObjectWithoutAge: an object listed without a
// modification time has no known age, so no policy acts on it. One warning names
// it, and the error of the pass counts it once (#224).
func TestApplyPolicies_SkipsObjectWithoutAge(t *testing.T) {
	logcapture.Default(t) // restores the loggers when the test ends
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))

	mem := memory.New()
	if err := mem.Put("logs/a", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	archiver := newRecordingArchiver(t)
	for _, p := range []common.LifecyclePolicy{
		{ID: "archive", Prefix: "logs/", Retention: time.Hour, Action: "archive", Destination: archiver},
		{ID: "delete", Prefix: "logs/", Retention: time.Hour, Action: "delete"},
	} {
		if err := mem.AddPolicy(p); err != nil {
			t.Fatal(err)
		}
	}
	Reset()
	t.Cleanup(Reset)
	if err := Initialize(&FacadeConfig{Backends: map[string]common.Storage{"m": agelessStore{mem}}, DefaultBackend: "m"}); err != nil {
		t.Fatal(err)
	}

	result, err := ApplyPolicies(context.Background(), "", func(key, action string, err error) {
		t.Errorf("%s %s: %v", action, key, err)
	})
	if !errors.Is(err, common.ErrNotSupported) || !strings.HasSuffix(err.Error(), ": 1") {
		t.Fatalf("error = %v, want common.ErrNotSupported and a count of 1 object", err)
	}
	if result.ObjectsProcessed != 0 || len(archiver.keys) != 0 {
		t.Errorf("ObjectsProcessed = %d, archived %v, want nothing", result.ObjectsProcessed, archiver.keys)
	}
	if got, err := mem.Exists(context.Background(), "logs/a"); err != nil || !got {
		t.Errorf("logs/a exists = %v, %v, want it kept", got, err)
	}
	if got := strings.Count(logs.String(), "key=logs/a"); got != 1 {
		t.Errorf("%d log lines name the object, want 1:\n%s", got, logs.String())
	}
}
