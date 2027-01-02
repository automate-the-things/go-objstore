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
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const callerID = "given-by-the-caller"

func openVersionIDStore(t *testing.T) *Memory {
	t.Helper()
	store := New().(*Memory)
	if err := store.Configure(nil, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	return store
}

// expectNoVersionID checks every call that returns the metadata of the key.
func expectNoVersionID(t *testing.T, store *Memory, key string) {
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

// expectOwnCopy changes the metadata the caller gave and checks that the
// stored metadata stays as it was.
func expectOwnCopy(t *testing.T, store *Memory, key string, given *common.Metadata) {
	t.Helper()
	given.ContentType, given.Custom["owner"] = "changed", "changed"
	if got := store.objects[key].metadata; got.VersionID != "" {
		t.Errorf("the store holds the version ID %q", got.VersionID)
	}
	md, err := store.GetMetadata(context.Background(), key)
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if md.ContentType != "text/plain" || md.Custom["owner"] != "a" {
		t.Errorf("a change of the caller's metadata reached the store: %+v", md)
	}
}

// A version ID in the metadata a caller gives is neither stored nor returned,
// and the caller's value keeps it.
func TestCallerVersionIDIsNotStored(t *testing.T) {
	ctx := context.Background()
	store := openVersionIDStore(t)
	metadata := func() *common.Metadata {
		return &common.Metadata{ContentType: "text/plain", Custom: map[string]string{"owner": "a"}, VersionID: callerID}
	}

	given := metadata()
	if err := store.PutWithMetadata(ctx, "put", strings.NewReader("content"), given); err != nil {
		t.Fatalf("PutWithMetadata: %v", err)
	}
	expectNoVersionID(t, store, "put")
	if given.VersionID != callerID {
		t.Errorf("the put changed the caller's version ID to %q", given.VersionID)
	}
	if given.Size != int64(len("content")) || given.ETag == "" || given.LastModified.IsZero() {
		t.Errorf("the put did not fill in size, ETag and time: %+v", given)
	}
	expectOwnCopy(t, store, "put", given)

	update := metadata()
	if err := store.UpdateMetadata(ctx, "put", update); err != nil {
		t.Fatalf("UpdateMetadata: %v", err)
	}
	expectNoVersionID(t, store, "put")
	if update.VersionID != callerID {
		t.Errorf("the update changed the caller's version ID to %q", update.VersionID)
	}
	if update.Size != int64(len("content")) || update.ETag == "" || update.LastModified.IsZero() {
		t.Errorf("the update did not fill in size, ETag and time: %+v", update)
	}
	expectOwnCopy(t, store, "put", update)
}

// An upload neither stages a version ID the caller gave nor passes one that is
// staged on to the object.
func TestMultipartVersionIDIsNotStored(t *testing.T) {
	ctx := context.Background()
	store := openVersionIDStore(t)
	given := &common.Metadata{VersionID: callerID}
	id, err := store.InitiateMultipartUpload(ctx, "parts", given)
	if err != nil {
		t.Fatalf("InitiateMultipartUpload: %v", err)
	}
	if got := store.uploads[id].metadata.VersionID; got != "" {
		t.Errorf("the upload holds the version ID %q", got)
	}
	if given.VersionID != callerID {
		t.Errorf("the upload changed the caller's version ID to %q", given.VersionID)
	}
	store.uploads[id].metadata.VersionID = callerID

	part, err := store.UploadPart(ctx, "parts", id, 1, strings.NewReader("content"), int64(len("content")))
	if err != nil {
		t.Fatalf("UploadPart: %v", err)
	}
	if err := store.CompleteMultipartUpload(ctx, "parts", id, []common.CompletedPart{{PartNumber: 1, ETag: part.ETag}}); err != nil {
		t.Fatalf("CompleteMultipartUpload: %v", err)
	}
	if got := store.objects["parts"].metadata.VersionID; got != "" {
		t.Errorf("the object holds the version ID %q", got)
	}
	expectNoVersionID(t, store, "parts")
}
