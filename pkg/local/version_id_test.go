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

package local

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const callerID = "given-by-the-caller"

func openVersionIDStore(t *testing.T) (store *Local, dir string) {
	t.Helper()
	dir = t.TempDir()
	store = New().(*Local)
	if err := store.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return store, dir
}

// expectNoVersionID checks every call that returns the metadata of the key.
func expectNoVersionID(t *testing.T, store *Local, key string) {
	t.Helper()
	ctx := context.Background()
	md, err := store.GetMetadata(ctx, key)
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if md.VersionID != "" {
		t.Errorf("GetMetadata returns the version ID %q", md.VersionID)
	}
	res, err := store.ListWithOptions(ctx, &common.ListOptions{Prefix: key})
	if err != nil || len(res.Objects) != 1 {
		t.Fatalf("ListWithOptions = %+v, %v, want one object", res, err)
	}
	if got := res.Objects[0].Metadata.VersionID; got != "" {
		t.Errorf("ListWithOptions returns the version ID %q", got)
	}
}

func expectSidecarWithoutID(t *testing.T, dir, key string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, key+metadataSuffix))
	if err != nil {
		t.Fatalf("read the sidecar: %v", err)
	}
	if strings.Contains(string(b), callerID) {
		t.Errorf("the sidecar holds the version ID of the caller: %s", b)
	}
}

// A version ID in the metadata a caller gives is neither stored nor returned,
// and the caller's value keeps it.
func TestCallerVersionIDIsNotStored(t *testing.T) {
	ctx := context.Background()
	store, dir := openVersionIDStore(t)

	given := &common.Metadata{ContentType: "text/plain", VersionID: callerID}
	if err := store.PutWithMetadata(ctx, "put", strings.NewReader("content"), given); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	expectSidecarWithoutID(t, dir, "put")
	expectNoVersionID(t, store, "put")
	if given.VersionID != callerID {
		t.Errorf("the put changed the caller's version ID to %q", given.VersionID)
	}
	if given.Size != int64(len("content")) || given.ETag == "" || given.LastModified.IsZero() {
		t.Errorf("the put did not fill in size, ETag and time: %+v", given)
	}

	update := &common.Metadata{ContentType: "text/html", VersionID: callerID}
	if err := store.UpdateMetadata(ctx, "put", update); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	expectSidecarWithoutID(t, dir, "put")
	expectNoVersionID(t, store, "put")
	if update.VersionID != callerID {
		t.Errorf("the update changed the caller's version ID to %q", update.VersionID)
	}
	if update.Size != int64(len("content")) || update.ETag == "" || update.LastModified.IsZero() {
		t.Errorf("the update did not fill in size, ETag and time: %+v", update)
	}
}

// A sidecar written before the store dropped the caller's version ID can still
// hold one.
func TestOldSidecarVersionIDIsNotReturned(t *testing.T) {
	store, dir := openVersionIDStore(t)
	if err := store.Put("old", strings.NewReader("content")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	sidecar := `{"content_type":"text/plain","size":7,"version_id":"` + callerID + `"}`
	if err := os.WriteFile(filepath.Join(dir, "old"+metadataSuffix), []byte(sidecar), 0600); err != nil {
		t.Fatalf("write the sidecar: %v", err)
	}
	expectNoVersionID(t, store, "old")
}

// An upload neither stages a version ID the caller gave nor passes one of an
// older record on to the object.
func TestMultipartVersionIDIsNotStored(t *testing.T) {
	ctx := context.Background()
	store, dir := openVersionIDStore(t)
	id, err := store.InitiateMultipartUpload(ctx, "parts", &common.Metadata{VersionID: callerID})
	if err != nil {
		t.Fatalf("InitiateMultipartUpload: %v", err)
	}
	record := filepath.Join(dir, store.stagingPath(), id, uploadFile)
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatalf("read the upload record: %v", err)
	}
	if strings.Contains(string(b), callerID) {
		t.Errorf("the upload record holds the version ID of the caller: %s", b)
	}

	older := uploadRecord{Key: "parts", Metadata: &common.Metadata{VersionID: callerID}, Initiated: time.Now()}
	if b, err = json.Marshal(older); err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if err := os.WriteFile(record, b, 0600); err != nil {
		t.Fatalf("write the upload record: %v", err)
	}
	part, err := store.UploadPart(ctx, "parts", id, 1, strings.NewReader("content"), int64(len("content")))
	if err != nil {
		t.Fatalf("UploadPart: %v", err)
	}
	if err := store.CompleteMultipartUpload(ctx, "parts", id, []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}); err != nil {
		t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	expectSidecarWithoutID(t, dir, "parts")
	expectNoVersionID(t, store, "parts")
}
