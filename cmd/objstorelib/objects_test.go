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
	"encoding/json"
	"slices"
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

// listPage is the JSON that listObjects returns.
type listPage struct {
	Objects        []common.ObjectInfo `json:"objects"`
	CommonPrefixes []string            `json:"common_prefixes"`
}

// mustList reads one page and fails the test on an error.
func mustList(t *testing.T, handle int, opts *common.ListOptions) (page listPage, text, next string) {
	t.Helper()
	text, next, ok := listObjects(handle, opts)
	if !ok {
		t.Fatalf("listObjects failed: %s", lastError)
	}
	if lastError != "" {
		t.Errorf("lastError = %q after a success", lastError)
	}
	if err := json.Unmarshal([]byte(text), &page); err != nil {
		t.Fatalf("page is not JSON: %v: %s", err, text)
	}
	return page, text, next
}

func TestListObjects(t *testing.T) {
	const emptyPage = `{"objects":[],"common_prefixes":[]}`

	for _, backend := range []string{"memory", "local"} {
		t.Run(backend, func(t *testing.T) {
			settings := map[string]string{}
			if backend == "local" {
				settings["path"] = t.TempDir()
			}
			handle, storage := openTestStorage(t, backend, settings)

			if _, text, next := mustList(t, handle, &common.ListOptions{}); text != emptyPage || next != "" {
				t.Errorf("empty store: page %s, token %q", text, next)
			}

			want := []string{"docs/a.txt", "docs/b.txt", "docs/c.txt", "docs/d.txt", "docs/sub/e.txt"}
			for _, key := range want {
				storeObject(t, storage, key, "data")
			}
			storeObject(t, storage, "other/f.txt", "data")

			t.Run("pages", func(t *testing.T) {
				seen := map[string]int{}
				token := ""
				for pages := 0; ; pages++ {
					if pages == 10 {
						t.Fatal("the listing does not end")
					}
					page, _, next := mustList(t, handle, &common.ListOptions{Prefix: "docs/", MaxResults: 2, ContinueFrom: token})
					if len(page.Objects) > 2 {
						t.Errorf("page has %d objects, want at most 2", len(page.Objects))
					}
					for _, object := range page.Objects {
						seen[object.Key]++
						if object.Metadata == nil || object.Metadata.Size != 4 {
							t.Errorf("%s: metadata %+v, want size 4", object.Key, object.Metadata)
						}
					}
					if next == "" {
						break
					}
					token = next
				}
				if len(seen) != len(want) {
					t.Errorf("seen %v, want %v", seen, want)
				}
				for _, key := range want {
					if seen[key] != 1 {
						t.Errorf("%s seen %d times, want once", key, seen[key])
					}
				}
			})

			t.Run("delimiter", func(t *testing.T) {
				page, _, _ := mustList(t, handle, &common.ListOptions{Prefix: "docs/", Delimiter: "/"})
				if len(page.Objects) != 4 {
					t.Errorf("got %d objects, want 4", len(page.Objects))
				}
				for _, object := range page.Objects {
					if object.Key == "docs/sub/e.txt" {
						t.Error("a nested key must not be in objects")
					}
				}
				if !slices.Equal(page.CommonPrefixes, []string{"docs/sub/"}) {
					t.Errorf("common_prefixes = %v, want [docs/sub/]", page.CommonPrefixes)
				}
			})

			t.Run("no match", func(t *testing.T) {
				if _, text, next := mustList(t, handle, &common.ListOptions{Prefix: "none/"}); text != emptyPage || next != "" {
					t.Errorf("page %s, token %q", text, next)
				}
			})
		})
	}

	t.Run("unknown handle", func(t *testing.T) {
		setLastError(nil)
		if text, next, ok := listObjects(unknownHandle, &common.ListOptions{}); ok || text != "" || next != "" {
			t.Errorf("listObjects = %q, %q, %t, want a failure", text, next, ok)
		}
		if lastError == "" {
			t.Error("lastError must be set")
		}
	})
}
