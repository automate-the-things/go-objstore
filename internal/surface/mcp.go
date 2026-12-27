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
	"fmt"
	"maps"
	"slices"

	"github.com/jeremyhahn/go-objstore/pkg/server/mcp"
)

// MCPFile is the MCP baseline's path from the repository root.
const MCPFile = "api/surface/mcp-tools.txt"

// MCPGuard compares the tools the MCP server offers with MCPFile.
func MCPGuard() (Guard, error) {
	registry := mcp.NewToolRegistry()
	registry.RegisterDefaultTools()
	lines, err := MCPTools(registry.ListTools())
	if err != nil {
		return Guard{}, err
	}
	return LineGuard("MCP tool list", MCPFile, lines), nil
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
	for i, line := range lines[:max(len(lines)-1, 0)] {
		if symbolOf(line) == symbolOf(lines[i+1]) {
			return nil, fmt.Errorf("%s %w", symbolOf(line), errListedTwice)
		}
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
