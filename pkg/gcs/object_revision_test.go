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

//go:build gcpstorage

package gcs_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
)

// replacedObject answers like Cloud Storage for the one object "key" of the
// bucket "b". Each read of its data is followed by an upload of other data of
// the same size, for the given number of reads.
type replacedObject struct {
	mu           sync.Mutex
	revision     int
	replacements int
}

func (o *replacedObject) data() string { return fmt.Sprintf("rev %d", o.revision) }

func (o *replacedObject) attrs() map[string]any {
	return map[string]any{
		"kind": "storage#object", "bucket": "b", "name": "key",
		"size":        fmt.Sprint(len(o.data())),
		"contentType": "text/plain",
		"etag":        fmt.Sprintf("CJ%dQAQ==", o.revision),
		"updated":     time.Date(2026, 12, 23, 10, 0, o.revision, 5e6, time.UTC).Format(time.RFC3339Nano),
		"metadata":    map[string]string{"owner": "zoe"},
	}
}

func (o *replacedObject) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	writeJSON := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method != http.MethodGet:
		http.Error(w, "unexpected request", http.StatusNotImplemented)
	case strings.HasSuffix(r.URL.Path, "/b/b/o"):
		writeJSON(map[string]any{"kind": "storage#objects", "items": []any{o.attrs()}})
	case strings.HasSuffix(r.URL.Path, "/b/b/o/key") && r.URL.Query().Get("alt") != "media":
		writeJSON(o.attrs())
	default:
		_, _ = io.WriteString(w, o.data())
		if o.replacements > 0 {
			o.replacements--
			o.revision++
		}
	}
}

// serve makes the gcs backend of this test talk to o.
func (o *replacedObject) serve(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(o)
	t.Cleanup(srv.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)
}

// TestGCS_MetadataTellsTheRevision: GetMetadata and the listing return the same
// metadata of an object, with its ETag and its update time.
func TestGCS_MetadataTellsTheRevision(t *testing.T) {
	(&replacedObject{revision: 7}).serve(t)
	store, err := factory.NewStorage("gcs", map[string]string{"bucket": "b"}, common.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	want := &common.Metadata{
		Size:         5,
		ContentType:  "text/plain",
		ETag:         "CJ7QAQ==",
		LastModified: time.Date(2026, 12, 23, 10, 0, 7, 5e6, time.UTC),
		Custom:       map[string]string{"owner": "zoe"},
	}
	got, err := store.GetMetadata(t.Context(), "key")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("GetMetadata = %+v, want %+v", got, want)
	}
	listed, err := store.ListWithOptions(t.Context(), &common.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Objects) != 1 || !reflect.DeepEqual(listed.Objects[0].Metadata, want) {
		t.Errorf("listed objects = %+v, want one with %+v", listed.Objects, want)
	}
}

// TestGCS_SyncObject_SourceReplacedDuringCopy: an object replaced by one of the
// same size while it was copied is copied again.
func TestGCS_SyncObject_SourceReplacedDuringCopy(t *testing.T) {
	(&replacedObject{replacements: 1}).serve(t)
	dir := map[string]string{"path": t.TempDir()}
	syncer, err := replication.NewSyncer(common.ReplicationPolicy{
		ID:                  "p",
		SourceBackend:       "gcs",
		SourceSettings:      map[string]string{"bucket": "b"},
		DestinationBackend:  "local",
		DestinationSettings: dir,
		ReplicationMode:     common.ReplicationModeTransparent,
	}, nil, nil, nil, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.SyncObject(t.Context(), "key"); err != nil {
		t.Fatal(err)
	}
	dest, err := factory.NewStorage("local", dir, common.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := dest.GetWithContext(t.Context(), "key")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if data, err := io.ReadAll(r); err != nil || string(data) != "rev 1" {
		t.Errorf("the copy holds %q, %v; want the data of the last upload", data, err)
	}
}
