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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

// revisionServer answers like Cloud Storage for the objects "logs/a" and
// "logs/b" of the bucket "b", at one generation and metageneration, and records
// the conditions of each delete. A delete gets deleteStatus.
type revisionServer struct {
	updated                    time.Time
	generation, metageneration string
	missing                    bool
	deleteStatus               int
	deletes                    []string
}

func (s *revisionServer) attrs(name string) map[string]any {
	return map[string]any{
		"kind": "storage#object", "bucket": "b", "name": name, "size": "1",
		"updated": s.updated.Format(time.RFC3339Nano), "generation": s.generation, "metageneration": s.metageneration,
	}
}

func (s *revisionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	refuse := func(status int) {
		answer(status, map[string]any{"error": map[string]any{"code": status, "message": http.StatusText(status)}})
	}
	switch {
	case r.Method == http.MethodDelete:
		query := r.URL.Query()
		s.deletes = append(s.deletes, query.Get("ifGenerationMatch")+"/"+query.Get("ifMetagenerationMatch"))
		if s.deleteStatus != http.StatusNoContent {
			refuse(s.deleteStatus)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case s.missing:
		refuse(http.StatusNotFound)
	case strings.HasSuffix(r.URL.Path, "/b/b/o"):
		answer(http.StatusOK, map[string]any{"kind": "storage#objects", "items": []any{s.attrs("logs/a"), s.attrs("logs/b")}})
	default:
		answer(http.StatusOK, s.attrs("logs/a"))
	}
}

// open returns a gcs backend that talks to s.
func (s *revisionServer) open(t *testing.T) common.Storage {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)
	store, err := factory.NewStorage("gcs", map[string]string{"bucket": "b"}, common.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func deleteIfUnmodified(t *testing.T, store common.Storage, key string, lastModified time.Time) error {
	t.Helper()
	deleter, ok := store.(common.ConditionalDeleter)
	if !ok {
		t.Fatal("the gcs backend is no common.ConditionalDeleter")
	}
	return deleter.DeleteIfUnmodified(t.Context(), key, lastModified)
}

var revisionTime = time.Date(2026, 12, 23, 10, 0, 7, 5e6, time.UTC)

// TestDeleteIfUnmodified_SendsGenerationCondition: the delete names the
// generation and the metageneration that were read with the time.
func TestDeleteIfUnmodified_SendsGenerationCondition(t *testing.T) {
	srv := &revisionServer{updated: revisionTime, generation: "1700", metageneration: "3", deleteStatus: http.StatusNoContent}
	if err := deleteIfUnmodified(t, srv.open(t), "logs/a", revisionTime.In(time.FixedZone("", 3600))); err != nil {
		t.Fatal(err)
	}
	if len(srv.deletes) != 1 || srv.deletes[0] != "1700/3" {
		t.Errorf("conditions of the deletes sent = %q, want one with 1700/3", srv.deletes)
	}
}

// TestDeleteIfUnmodified_ChangedObjectStays: no delete without both conditions
// is ever sent, and an object that is another one, or gone, gives the error the
// interface names.
func TestDeleteIfUnmodified_ChangedObjectStays(t *testing.T) {
	tests := []struct {
		name    string
		srv     revisionServer
		key     string
		want    error
		deletes int // all with the condition 1700/3
	}{
		{"changed since the listing", revisionServer{updated: revisionTime.Add(time.Millisecond), generation: "1700", metageneration: "3"}, "logs/a", common.ErrObjectChanged, 0},
		{"changed before the delete", revisionServer{updated: revisionTime, generation: "1700", metageneration: "3", deleteStatus: http.StatusPreconditionFailed}, "logs/a", common.ErrObjectChanged, 1},
		{"gone before the delete", revisionServer{updated: revisionTime, generation: "1700", metageneration: "3", deleteStatus: http.StatusNotFound}, "logs/a", common.ErrKeyNotFound, 1},
		{"gone since the listing", revisionServer{missing: true}, "logs/a", common.ErrKeyNotFound, 0},
		{"no generation", revisionServer{updated: revisionTime, generation: "0", metageneration: "3"}, "logs/a", common.ErrNotSupported, 0},
		{"no metageneration", revisionServer{updated: revisionTime, generation: "1700", metageneration: "0"}, "logs/a", common.ErrNotSupported, 0},
		{"invalid key", revisionServer{updated: revisionTime, generation: "1700", metageneration: "3"}, "../a", common.ErrInvalidArgument, 0},
	}
	for i := range tests {
		tt := &tests[i]
		t.Run(tt.name, func(t *testing.T) {
			if err := deleteIfUnmodified(t, tt.srv.open(t), tt.key, revisionTime); !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
			if len(tt.srv.deletes) != tt.deletes || tt.deletes == 1 && tt.srv.deletes[0] != "1700/3" {
				t.Errorf("conditions of the deletes sent = %q, want %d with 1700/3", tt.srv.deletes, tt.deletes)
			}
		})
	}
}

// TestListWithOptions_CarriesLastModified: every listed object has the time that
// DeleteIfUnmodified compares.
func TestListWithOptions_CarriesLastModified(t *testing.T) {
	store := (&revisionServer{updated: revisionTime, generation: "1700", metageneration: "3"}).open(t)
	page, err := store.ListWithOptions(t.Context(), &common.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 2 {
		t.Fatalf("objects listed = %d, want 2", len(page.Objects))
	}
	for _, object := range page.Objects {
		if object.Metadata == nil || !object.Metadata.LastModified.Equal(revisionTime) {
			t.Errorf("%s has the metadata %+v, want the time %v", object.Key, object.Metadata, revisionTime)
		}
	}
}
