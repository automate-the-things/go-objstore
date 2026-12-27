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

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// nilListStorage answers every listing with a nil object slice.
type nilListStorage struct {
	common.Storage
}

func (nilListStorage) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	return &common.ListResult{}, nil
}

// listResourcesPage sends one resources/list request and returns the fields of
// the JSON answer.
func listResourcesPage(t *testing.T, h *RPCHandler, cursor string) map[string]json.RawMessage {
	t.Helper()
	params, err := json.Marshal(map[string]string{"cursor": cursor})
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(params)
	result, err := h.handleResourcesList(context.Background(), &raw)
	if err != nil {
		t.Fatalf("resources/list with cursor %q: %v", cursor, err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestResourcesList_FollowCursor(t *testing.T) {
	const total = 250 // three pages of at most 100
	storage := memory.New()
	for i := range total {
		if err := storage.Put(fmt.Sprintf("key-%03d", i), strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	h := NewRPCHandler(createTestServer(t, storage, ModeStdio))

	seen := map[string]int{}
	cursor := ""
	pages := 0
	for {
		pages++
		if pages > 3 {
			t.Fatal("more than three pages")
		}
		fields := listResourcesPage(t, h, cursor)

		var resources []Resource
		if err := json.Unmarshal(fields["resources"], &resources); err != nil {
			t.Fatal(err)
		}
		for _, r := range resources {
			seen[r.URI]++
		}

		next, ok := fields["nextCursor"]
		if !ok {
			break
		}
		if err := json.Unmarshal(next, &cursor); err != nil {
			t.Fatal(err)
		}
		if cursor == "" {
			t.Fatal("nextCursor is present but empty")
		}
	}

	if pages != 3 {
		t.Errorf("read %d pages, want 3", pages)
	}
	if len(seen) != total {
		t.Errorf("got %d different resources, want %d", len(seen), total)
	}
	for uri, n := range seen {
		if n != 1 {
			t.Errorf("%s was listed %d times, want once", uri, n)
		}
	}
}

func TestEmptyListing_IsAnEmptyArray(t *testing.T) {
	server := createTestServer(t, nilListStorage{memory.New()}, ModeStdio)

	fields := listResourcesPage(t, NewRPCHandler(server), "")
	if got := string(fields["resources"]); got != "[]" {
		t.Errorf("resources = %s, want []", got)
	}
	if next, ok := fields["nextCursor"]; ok {
		t.Errorf("nextCursor = %s, want no field", next)
	}

	answer, err := NewToolExecutor("").executeList(context.Background(), map[string]any{})
	if err != nil {
		t.Fatalf("objstore_list: %v", err)
	}
	var tool map[string]json.RawMessage
	if err := json.Unmarshal([]byte(answer), &tool); err != nil {
		t.Fatal(err)
	}
	if got := string(tool["keys"]); got != "[]" {
		t.Errorf("objstore_list keys = %s, want []", got)
	}
}
