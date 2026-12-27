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

package surface

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/server/mcp"
)

// TestMCPServedList changes the answer of the real server to tools/list and
// compares it with the committed baseline. The tools themselves stay callable.
func TestMCPServedList(t *testing.T) {
	ask, err := startMCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(objstore.Reset)
	const tool = "objstore_health"
	if _, err := ask(mcpCall{tool: tool, arguments: `{}`, backend: mcpFilled}); err != nil {
		t.Fatalf("%s cannot be called: %v", tool, err)
	}
	// change gives the listed tools to edit, and puts the result in their place.
	change := func(edit func(tools []mcp.Tool) []mcp.Tool) func(map[string]any) {
		return func(answer map[string]any) {
			answer["tools"] = edit(slices.Clone(answer["tools"].([]mcp.Tool)))
		}
	}
	for _, tc := range []struct {
		name   string
		change func(answer map[string]any)
		want   error
		text   string
	}{
		{"unchanged", func(map[string]any) {}, nil, ""},
		{"callable but not listed", change(func(tools []mcp.Tool) []mcp.Tool {
			return slices.DeleteFunc(tools, func(listed mcp.Tool) bool { return listed.Name == tool })
		}), errIncompatible, "- removed or changed:      " + tool + " tool\n"},
		{"listed with another schema", change(func(tools []mcp.Tool) []mcp.Tool {
			i := slices.IndexFunc(tools, func(listed mcp.Tool) bool { return listed.Name == "objstore_get" })
			tools[i].InputSchema = map[string]any{"type": "object"}
			return tools
		}), errIncompatible, "- removed or changed:      objstore_get.key required-argument string\n"},
		{"listed without a call", change(func(tools []mcp.Tool) []mcp.Tool {
			return append(tools, mcp.Tool{Name: "objstore_new", InputSchema: map[string]any{"type": "object"}})
		}), errNoCall, "objstore_new"},
		{"another page", func(answer map[string]any) { answer["nextCursor"] = "2" }, nil, "nextCursor"},
		{"not JSON", func(answer map[string]any) { answer["tools"] = func() {} }, nil, "tools/list: json: unsupported type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := servedMCPGuard(func(backend, method string, params any) (any, error) {
				answer, err := serveMCP(backend, method, params)
				if err == nil {
					tc.change(answer.(map[string]any))
				}
				return answer, err
			}, ask)
			if err == nil {
				err = g.Run("../..", false)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.text != "" {
				wantErr(t, err, tc.text)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestMCPServedErrors covers a server that does not answer tools/list.
func TestMCPServedErrors(t *testing.T) {
	_, err := servedMCPGuard(func(string, string, any) (any, error) { return nil, errName }, nil)
	wantErr(t, err, "tools/list: "+errName.Error())

	objstore.Reset()
	_, err = serveMCP(mcpFilled, "tools/list", nil)
	wantErr(t, err, "not initialized")

	t.Cleanup(objstore.Reset)
	if _, err := startMCP(); err != nil {
		t.Fatal(err)
	}
	_, err = serveMCP(mcpFilled, "tools/list", json.RawMessage("{"))
	wantErr(t, err, "unexpected end of JSON input")
}
