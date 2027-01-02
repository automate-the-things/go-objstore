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

//go:build azureblob

package azure

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Azure/azure-storage-blob-go/azblob"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// revisionServer answers like Blob Storage for the blobs "logs/a" and "logs/b",
// at one time and ETag, and records the If-Match header of each delete. A delete
// succeeds, or is refused with deleteStatus and deleteCode.
type revisionServer struct {
	updated      time.Time
	etag         string
	missing      bool
	deleteStatus int
	deleteCode   azblob.ServiceCodeType
	deletes      []string
}

func (s *revisionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	refuse := func(status int, code azblob.ServiceCodeType) {
		w.Header().Set("X-Ms-Error-Code", string(code))
		w.WriteHeader(status)
	}
	modified := s.updated.UTC().Format(http.TimeFormat)
	switch {
	case r.Method == http.MethodDelete:
		s.deletes = append(s.deletes, r.Header.Get("If-Match"))
		if s.deleteStatus != 0 {
			refuse(s.deleteStatus, s.deleteCode)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	case s.missing:
		refuse(http.StatusNotFound, azblob.ServiceCodeBlobNotFound)
	case r.URL.Query().Get("comp") == "list":
		w.Header().Set("Content-Type", "application/xml")
		_, _ = fmt.Fprint(w, `<?xml version="1.0" encoding="utf-8"?><EnumerationResults><Blobs>`)
		for _, name := range []string{"logs/a", "logs/b"} {
			_, _ = fmt.Fprintf(w, `<Blob><Name>%s</Name><Properties><Last-Modified>%s</Last-Modified><Etag>0x1</Etag><Content-Length>1</Content-Length></Properties></Blob>`, name, modified)
		}
		_, _ = fmt.Fprint(w, `</Blobs><NextMarker/></EnumerationResults>`)
	default:
		w.Header().Set("Last-Modified", modified)
		if s.etag != "" {
			w.Header().Set("ETag", s.etag)
		}
	}
}

// open returns an azure backend that talks to s.
func (s *revisionServer) open(t *testing.T) common.Storage {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	a := New()
	err := a.Configure(map[string]string{
		"accountName":   "account",
		"containerName": "container",
		"endpoint":      srv.URL,
	}, common.Credentials{Secret: credHandle(t, RandomAccountKey(t))})
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return a
}

func deleteIfUnmodified(t *testing.T, store common.Storage, key string, lastModified time.Time) error {
	t.Helper()
	deleter, ok := store.(common.ConditionalDeleter)
	if !ok {
		t.Fatal("the azure backend is no common.ConditionalDeleter")
	}
	return deleter.DeleteIfUnmodified(t.Context(), key, lastModified)
}

var revisionTime = time.Date(2026, 12, 23, 10, 0, 7, 0, time.UTC)

// TestDeleteIfUnmodified_SendsETagCondition: the delete names the ETag that was
// read with the time.
func TestDeleteIfUnmodified_SendsETagCondition(t *testing.T) {
	srv := &revisionServer{updated: revisionTime, etag: `"0x1"`}
	if err := deleteIfUnmodified(t, srv.open(t), "logs/a", revisionTime.In(time.FixedZone("", 3600))); err != nil {
		t.Fatal(err)
	}
	if len(srv.deletes) != 1 || srv.deletes[0] != `"0x1"` {
		t.Errorf("conditions of the deletes sent = %q, want one with the ETag", srv.deletes)
	}
}

// TestDeleteIfUnmodified_ChangedBlobStays: no delete without the ETag is ever
// sent, and a blob that is another one, or gone, gives the error the interface
// names. A blob under a lease is the same blob, so its error is the service's.
func TestDeleteIfUnmodified_ChangedBlobStays(t *testing.T) {
	const etag = `"0x1"`
	tests := []struct {
		name    string
		srv     revisionServer
		key     string
		want    error // nil for an error that is none of the interface's
		deletes int   // all with the condition etag
	}{
		{"changed since the listing", revisionServer{updated: revisionTime.Add(time.Second), etag: etag}, "logs/a", common.ErrObjectChanged, 0},
		{"changed before the delete", revisionServer{updated: revisionTime, etag: etag, deleteStatus: http.StatusPreconditionFailed, deleteCode: azblob.ServiceCodeConditionNotMet}, "logs/a", common.ErrObjectChanged, 1},
		{"under a lease", revisionServer{updated: revisionTime, etag: etag, deleteStatus: http.StatusPreconditionFailed, deleteCode: azblob.ServiceCodeLeaseIDMissing}, "logs/a", nil, 1},
		{"gone before the delete", revisionServer{updated: revisionTime, etag: etag, deleteStatus: http.StatusNotFound, deleteCode: azblob.ServiceCodeBlobNotFound}, "logs/a", common.ErrKeyNotFound, 1},
		{"gone since the listing", revisionServer{missing: true}, "logs/a", common.ErrKeyNotFound, 0},
		{"no ETag", revisionServer{updated: revisionTime}, "logs/a", common.ErrNotSupported, 0},
		{"invalid key", revisionServer{updated: revisionTime, etag: etag}, "../a", common.ErrInvalidArgument, 0},
	}
	for i := range tests {
		tt := &tests[i]
		t.Run(tt.name, func(t *testing.T) {
			err := deleteIfUnmodified(t, tt.srv.open(t), tt.key, revisionTime)
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
			if tt.want == nil && (err == nil || errors.Is(err, common.ErrObjectChanged) || errors.Is(err, common.ErrKeyNotFound)) {
				t.Errorf("error = %v, want the refusal of the service", err)
			}
			if len(tt.srv.deletes) != tt.deletes || tt.deletes == 1 && tt.srv.deletes[0] != etag {
				t.Errorf("conditions of the deletes sent = %q, want %d with the ETag", tt.srv.deletes, tt.deletes)
			}
		})
	}
}

func TestDeleteIfUnmodified_NotConfigured(t *testing.T) {
	if err := deleteIfUnmodified(t, New(), "logs/a", revisionTime); !errors.Is(err, common.ErrNotConfigured) {
		t.Errorf("error = %v, want %v", err, common.ErrNotConfigured)
	}
}

// TestListWithOptions_CarriesLastModified: every listed blob has the time that
// DeleteIfUnmodified compares.
func TestListWithOptions_CarriesLastModified(t *testing.T) {
	store := (&revisionServer{updated: revisionTime, etag: `"0x1"`}).open(t)
	page, err := store.ListWithOptions(context.Background(), &common.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 2 {
		t.Fatalf("blobs listed = %d, want 2", len(page.Objects))
	}
	for _, object := range page.Objects {
		if object.Metadata == nil || !object.Metadata.LastModified.Equal(revisionTime) {
			t.Errorf("%s has the metadata %+v, want the time %v", object.Key, object.Metadata, revisionTime)
		}
	}
}
