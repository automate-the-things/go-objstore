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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sourcegraph/jsonrpc2"

	"github.com/jeremyhahn/go-objstore/internal/surface/wire"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/server/mcp"
)

// MCPFile is the MCP baseline's path from the repository root.
const MCPFile = "api/surface/mcp-tools.txt"

var (
	errNoCall     = errors.New("the tool has no call in mcpCalls, so its result fields are not recorded")
	errToolAnswer = errors.New("want one content item of type text")
	errNoType     = errors.New("the answer has null or an empty list, which hides a type")
)

// MCPGuard compares the tools the MCP server offers, and the fields of their
// results, with MCPFile. It calls the tools, so it replaces the storage of
// package objstore while it runs and leaves that package without one.
func MCPGuard() (Guard, error) {
	ask, err := startMCP()
	if err != nil {
		return Guard{}, err
	}
	defer objstore.Reset()
	return mcpGuard(ask)
}

func mcpGuard(ask askTool) (Guard, error) {
	return servedMCPGuard(serveMCP, ask)
}

// servedMCPGuard takes the tools from the answer of serve to tools/list, which
// is what a client sees. A tool that can be called but is not listed is gone
// for a client, so its lines are too.
func servedMCPGuard(serve serveRPC, ask askTool) (Guard, error) {
	tools, err := servedTools(serve)
	if err != nil {
		return Guard{}, err
	}
	lines, err := MCPTools(tools)
	if err != nil {
		return Guard{}, err
	}
	results, err := mcpResults(tools, ask)
	if err != nil {
		return Guard{}, err
	}
	lines = append(lines, results...)
	slices.Sort(lines)
	if err := checkListedOnce(lines); err != nil {
		return Guard{}, err
	}
	return LineGuard("MCP tool list", MCPFile, lines), nil
}

// The backends the tools are called on.
const (
	mcpFilled = "filled" // every operation answers with a value in each field
	mcpEmpty  = "empty"  // the same without a lifecycle policy
)

// mcpMainResult is the baseline's name for the answer of a tool, or for the
// usual one when the tool builds its answer in two places.
const mcpMainResult = "result"

// mcpCall is one fixed call of a tool.
type mcpCall struct {
	tool, arguments string
	// result names the answer in the baseline. A tool that builds its answer
	// in two places has a call and a name for each.
	result, backend string
}

// mcpCalls holds the calls whose answers are recorded. The arguments are
// written out, so they do not follow a rename in the server.
var mcpCalls = []mcpCall{
	{"objstore_put", `{"key":"reports/2026.txt","data":"YW5udWFsIHJlcG9ydA=="}`, mcpMainResult, mcpFilled},
	{"objstore_get", `{"key":"reports/2026.txt"}`, mcpMainResult, mcpFilled},
	{"objstore_delete", `{"key":"reports/2026.txt"}`, mcpMainResult, mcpFilled},
	{"objstore_list", `{"prefix":"reports/"}`, mcpMainResult, mcpFilled},
	{"objstore_exists", `{"key":"reports/2026.txt"}`, mcpMainResult, mcpFilled},
	{"objstore_get_metadata", `{"key":"reports/2026.txt"}`, mcpMainResult, mcpFilled},
	{"objstore_update_metadata", `{"key":"reports/2026.txt","metadata":{"content_type":"text/plain"}}`, mcpMainResult, mcpFilled},
	{"objstore_health", `{}`, mcpMainResult, mcpFilled},
	{"objstore_archive", `{"key":"reports/2026.txt","destination_type":"wire-destination"}`, mcpMainResult, mcpFilled},
	{"objstore_add_policy", `{"id":"expire-reports","action":"delete","retention_seconds":90}`, mcpMainResult, mcpFilled},
	{"objstore_remove_policy", `{"id":"expire-reports"}`, mcpMainResult, mcpFilled},
	{"objstore_get_policies", `{}`, mcpMainResult, mcpFilled},
	{"objstore_apply_policies", `{}`, mcpMainResult, mcpFilled},
	{"objstore_apply_policies", `{}`, "result-without-policies", mcpEmpty},
	{"objstore_add_replication_policy", `{"id":"copy-reports","source_backend":"local","destination_backend":"s3","check_interval":300}`, mcpMainResult, mcpFilled},
	{"objstore_remove_replication_policy", `{"id":"copy-reports"}`, mcpMainResult, mcpFilled},
	{"objstore_list_replication_policies", `{}`, mcpMainResult, mcpFilled},
	{"objstore_get_replication_policy", `{"id":"copy-reports"}`, mcpMainResult, mcpFilled},
	{"objstore_trigger_replication", `{"policy_id":"copy-reports"}`, mcpMainResult, mcpFilled},
	{"objstore_get_replication_status", `{"policy_id":"copy-reports"}`, mcpMainResult, mcpFilled},
}

// serveRPC sends a request to an MCP server on the backend and returns the
// answer.
type serveRPC func(backend, method string, params any) (any, error)

// serveMCP is the serveRPC of the real server. It needs the storages of
// startMCP.
func serveMCP(backend, method string, params any) (any, error) {
	server, err := mcp.NewServer(&mcp.ServerConfig{Backend: backend})
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return mcp.NewRPCHandler(server).Handle(context.Background(), nil,
		&jsonrpc2.Request{Method: method, Params: (*json.RawMessage)(&data)})
}

// servedTools returns the tools in the answer to tools/list. The server sends
// them in one answer. Any other field is an error, so a nextCursor, which
// announces another page, cannot hide the tools on it.
func servedTools(serve serveRPC) ([]mcp.Tool, error) {
	answer, err := serve(mcpFilled, "tools/list", map[string]any{})
	if err != nil {
		return nil, fmt.Errorf("tools/list: %w", err)
	}
	data, err := json.Marshal(answer)
	if err != nil {
		return nil, fmt.Errorf("tools/list: %w", err)
	}
	var list struct {
		Tools []mcp.Tool `json:"tools"`
	}
	if err := decodeStrict(data, &list); err != nil {
		return nil, fmt.Errorf("tools/list: %w", err)
	}
	return list.Tools, nil
}

// askTool makes a call and returns the text of the answer.
type askTool func(call mcpCall) (string, error)

// withoutPolicies is a storage that has no lifecycle policy.
type withoutPolicies struct{ *wire.Storage }

// GetPolicies implements common.LifecycleManager.
func (withoutPolicies) GetPolicies() ([]common.LifecyclePolicy, error) { return nil, nil }

// startMCP gives package objstore the storages of the calls and returns a
// function that sends a call through the server's JSON-RPC handler.
func startMCP() (askTool, error) {
	storage := wire.NewStorage()
	objstore.Reset()
	if err := objstore.Initialize(&objstore.FacadeConfig{
		Backends:       map[string]common.Storage{mcpFilled: storage, mcpEmpty: withoutPolicies{storage}},
		DefaultBackend: mcpFilled,
	}); err != nil {
		return nil, err
	}
	return func(call mcpCall) (string, error) {
		answer, err := serveMCP(call.backend, "tools/call",
			map[string]any{"name": call.tool, "arguments": json.RawMessage(call.arguments)})
		if err != nil {
			return "", err
		}
		return answerText(answer)
	}, nil
}

// answerText returns the text in the answer to tools/call. MCP itself defines
// the form around it, so any other form is an error.
func answerText(answer any) (string, error) {
	data, err := json.Marshal(answer)
	if err != nil {
		return "", err
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := decodeStrict(data, &result); err != nil {
		return "", err
	}
	if len(result.Content) != 1 || result.Content[0].Type != "text" {
		return "", fmt.Errorf("%w, got %s", errToolAnswer, data)
	}
	return result.Content[0].Text, nil
}

// mcpResults calls every tool and returns the fields of the answers with their
// JSON types, and without their values:
//
//	objstore_list.result object
//	objstore_list.result.keys field array
//	objstore_list.result.keys[] element string
func mcpResults(tools []mcp.Tool, ask askTool) ([]string, error) {
	var lines []string
	for _, tool := range tools {
		called := false
		for _, call := range mcpCalls {
			if call.tool != tool.Name {
				continue
			}
			called = true
			text, err := ask(call)
			if err != nil {
				return nil, fmt.Errorf("tool %s: %w", tool.Name, err)
			}
			var answer map[string]any
			if err := decodeStrict([]byte(text), &answer); err != nil {
				return nil, fmt.Errorf("tool %s: answer: %w", tool.Name, err)
			}
			symbol := tool.Name + "." + call.result
			if lines, err = addFields(append(lines, symbol+" object"), symbol, answer); err != nil {
				return nil, err
			}
		}
		if !called {
			return nil, fmt.Errorf("%s: %w", tool.Name, errNoCall)
		}
	}
	slices.Sort(lines)
	return slices.Compact(lines), nil // the elements of a list share their lines
}

func addFields(lines []string, parent string, object map[string]any) ([]string, error) {
	var err error
	for _, name := range slices.Sorted(maps.Keys(object)) {
		if lines, err = addField(lines, parent+"."+name, "field", object[name]); err != nil {
			return nil, err
		}
	}
	return lines, nil
}

func addField(lines []string, symbol, kind string, value any) ([]string, error) {
	line := symbol + " " + kind + " "
	switch value := value.(type) {
	case string:
		return append(lines, line+"string"), nil
	case float64:
		return append(lines, line+"number"), nil
	case bool:
		return append(lines, line+"boolean"), nil
	case map[string]any:
		return addFields(append(lines, line+"object"), symbol, value)
	case []any:
		if len(value) == 0 {
			break
		}
		lines = append(lines, line+"array")
		var err error
		for _, element := range value {
			if lines, err = addField(lines, symbol+"[]", "element", element); err != nil {
				return nil, err
			}
		}
		return lines, nil
	}
	return nil, fmt.Errorf("%s: %w", symbol, errNoType)
}

// checkListedOnce refuses sorted lines that give a symbol two lines.
func checkListedOnce(lines []string) error {
	for i, line := range lines[:max(len(lines)-1, 0)] {
		if symbolOf(line) == symbolOf(lines[i+1]) {
			return fmt.Errorf("%s %w", symbolOf(line), errListedTwice)
		}
	}
	return nil
}

// schema is the part of JSON Schema the tools use.
type schema struct {
	Type        string            `json:"type"`
	Description string            `json:"description"`
	Properties  map[string]schema `json:"properties"`
	Required    []string          `json:"required"`
	Enum        []string          `json:"enum"`
}

// MCPTools returns the tools with their input schemas, one sorted line per
// tool, argument and allowed value:
//
//	objstore_put tool
//	objstore_put.key required-argument string
//	objstore_put.metadata.content_type argument string
//	objstore_archive.destination_type.local value
//
// Descriptions are left out. A schema keyword it does not know is an error,
// so no part of a schema can change unseen.
func MCPTools(tools []mcp.Tool) ([]string, error) {
	var lines []string
	for _, tool := range tools {
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", tool.Name, err)
		}
		var input schema
		if err := decodeStrict(data, &input); err != nil {
			return nil, fmt.Errorf("tool %s: input schema: %w", tool.Name, err)
		}
		if input.Type != "object" {
			return nil, fmt.Errorf("tool %s: the input schema has type %q, %w", tool.Name, input.Type, errToolSchema)
		}
		lines = append(lines, tool.Name+" tool")
		if lines, err = addArguments(lines, tool.Name, input); err != nil {
			return nil, err
		}
	}
	slices.Sort(lines)
	if err := checkListedOnce(lines); err != nil {
		return nil, err
	}
	return lines, nil
}

func addArguments(lines []string, parent string, object schema) ([]string, error) {
	for _, name := range object.Required {
		if _, ok := object.Properties[name]; !ok {
			return nil, fmt.Errorf("%s: required argument %q %w", parent, name, errNoArgument)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(object.Properties)) {
		argument, symbol := object.Properties[name], parent+"."+name
		if argument.Type == "" {
			return nil, fmt.Errorf("%s: %w", symbol, errArgumentType)
		}
		kind := "argument"
		if slices.Contains(object.Required, name) {
			kind = requiredPrefix + kind
		}
		line := symbol + " " + kind + " " + argument.Type
		if len(argument.Enum) > 0 {
			line += " enum"
		}
		lines = append(lines, line)
		for _, value := range argument.Enum {
			lines = append(lines, symbol+"."+value+" value")
		}
		var err error
		if lines, err = addArguments(lines, symbol, argument); err != nil {
			return nil, err
		}
	}
	return lines, nil
}
