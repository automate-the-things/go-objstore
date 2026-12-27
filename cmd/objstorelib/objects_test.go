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

package main

import (
	"bytes"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// unknownHandle is a handle that registerStorage never issues.
const unknownHandle = -7

// openTestStorage opens a backend through buildStorage, as a C caller does,
// and returns its handle and the storage behind it.
func openTestStorage(t *testing.T, backendType string, settings map[string]string) (int, common.Storage) {
	t.Helper()
	handle := int(buildStorage(backendType, settings, nil, nil))
	if handle < 0 {
		t.Fatalf("buildStorage(%q) failed: %s", backendType, lastError)
	}
	t.Cleanup(func() { unregisterStorage(handle) })
	storage, err := openStorage(handle)
	if err != nil {
		t.Fatalf("openStorage(%d) failed: %v", handle, err)
	}
	return handle, storage
}

// storeObject puts data under key and fails the test on an error.
func storeObject(t *testing.T, storage common.Storage, key, data string) {
	t.Helper()
	if err := storage.Put(key, bytes.NewReader([]byte(data))); err != nil {
		t.Fatalf("Put(%q) failed: %v", key, err)
	}
}

func TestObjectExists(t *testing.T) {
	handle, storage := openTestStorage(t, "memory", map[string]string{})
	storeObject(t, storage, "present.txt", "data")

	tests := []struct {
		name    string
		handle  int
		key     string
		want    int32
		wantErr bool
	}{
		{"stored object", handle, "present.txt", 1, false},
		{"missing object", handle, "missing.txt", 0, false},
		{"unknown handle", unknownHandle, "present.txt", -1, true},
		{"empty key", handle, "", -1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The opposite of what the call must leave behind.
			if tt.wantErr {
				setLastError(nil)
			} else {
				setLastError(common.ErrInvalidArgument)
			}
			if got := objectExists(tt.handle, tt.key); got != tt.want {
				t.Errorf("objectExists = %d, want %d", got, tt.want)
			}
			if (lastError != "") != tt.wantErr {
				t.Errorf("lastError = %q, want an error: %t", lastError, tt.wantErr)
			}
		})
	}
}
