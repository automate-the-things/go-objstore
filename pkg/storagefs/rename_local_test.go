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

package storagefs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// refusingChangeLog fails to record the changes of one key.
type refusingChangeLog struct{ key string }

func (c refusingChangeLog) RecordChange(event local.ChangeEvent) error {
	if event.Key == c.key {
		return errNotRecorded
	}
	return nil
}

// The local store returns an error for a write that it made but could not
// record. Both objects stay, and the new name gets no metadata.
func TestRenameOnLocalStoreLeavesMetadataWhenPutReportsLate(t *testing.T) {
	storage := local.New()
	if err := storage.Configure(map[string]string{"path": t.TempDir()}, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	store, ok := storage.(*local.Local)
	if !ok {
		t.Fatalf("local.New returned %T", storage)
	}
	sfs := New(storage)
	if err := storage.Put(renameOld, strings.NewReader(renameContent)); err != nil {
		t.Fatalf("Put: %v", err)
	}
	meta := fileMetadata{Name: renameOld, Size: int64(len(renameContent)), Mode: 0o600, ModTime: time.Unix(1, 0)}
	if err := sfs.putMetadataInternal(renameOld, meta); err != nil {
		t.Fatalf("metadata of %q: %v", renameOld, err)
	}

	store.SetChangeLog(refusingChangeLog{key: renameNew})
	if err := sfs.Rename(renameOld, renameNew); !errors.Is(err, errNotRecorded) {
		t.Fatalf("Rename = %v, want %v", err, errNotRecorded)
	}
	for key, want := range map[string]bool{
		renameOld:                  true,
		renameNew:                  true,
		metadataPrefix + renameOld: true,
		metadataPrefix + renameNew: false,
	} {
		got, err := storage.Exists(context.Background(), key)
		if err != nil {
			t.Fatalf("Exists(%q): %v", key, err)
		}
		if got != want {
			t.Errorf("Exists(%q) = %v, want %v", key, got, want)
		}
	}
}
