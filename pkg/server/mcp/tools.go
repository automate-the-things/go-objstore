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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/server/internal/keyref"
	"github.com/jeremyhahn/go-objstore/pkg/server/internal/putauth"
	"github.com/jeremyhahn/go-objstore/pkg/version"
)

// Constants
const (
	actionDelete  = "delete"
	actionArchive = "archive"
)

// Tool represents an MCP tool definition
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// ToolRegistry manages available tools
type ToolRegistry struct {
	tools map[string]Tool
}

// NewToolRegistry creates a new tool registry
func NewToolRegistry() *ToolRegistry {
	return &ToolRegistry{
		tools: make(map[string]Tool),
	}
}

// RegisterDefaultTools registers all default objstore tools
func (r *ToolRegistry) RegisterDefaultTools() {
	r.tools[putTool] = Tool{
		Name:        putTool,
		Description: "Upload an object to the object store. Stores data with a given key.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldKey: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The storage key/path for the object",
				},
				"data": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The content to store, base64-encoded (use standard base64 encoding; raw strings are rejected)",
				},
				"metadata": map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Optional metadata for the object",
					schemaProperties: map[string]any{
						"content_type": map[string]any{
							schemaType:        schemaString,
							schemaDescription: "MIME type of the content",
						},
						"content_encoding": map[string]any{
							schemaType:        schemaString,
							schemaDescription: "Content encoding (e.g., gzip)",
						},
						"custom": map[string]any{
							schemaType:        schemaObject,
							schemaDescription: "Custom metadata key-value pairs",
						},
					},
				},
			},
			schemaRequired: []string{fieldKey, "data"},
		},
	}

	r.tools["objstore_get"] = Tool{
		Name:        "objstore_get",
		Description: "Download an object from the object store. Retrieves data by key. Returns the object content base64-encoded in the data field.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldKey: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The storage key/path of the object to retrieve",
				},
			},
			schemaRequired: []string{fieldKey},
		},
	}

	r.tools["objstore_delete"] = Tool{
		Name:        "objstore_delete",
		Description: "Delete an object from the object store. Removes the object identified by key.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldKey: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The storage key/path of the object to delete",
				},
			},
			schemaRequired: []string{fieldKey},
		},
	}

	r.tools["objstore_list"] = Tool{
		Name:        "objstore_list",
		Description: "List objects in the object store. Returns objects matching the given prefix.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldPrefix: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Prefix to filter objects (empty string lists all)",
				},
				"max_results": map[string]any{
					schemaType:        "integer",
					schemaDescription: "Maximum number of results to return (0 for all)",
				},
				"continue_from": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Pagination token from previous list operation",
				},
			},
		},
	}

	r.tools["objstore_exists"] = Tool{
		Name:        "objstore_exists",
		Description: "Check if an object exists in the object store. Returns true if the object exists.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldKey: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The storage key/path to check",
				},
			},
			schemaRequired: []string{fieldKey},
		},
	}

	r.tools["objstore_get_metadata"] = Tool{
		Name:        "objstore_get_metadata",
		Description: "Get metadata for an object without downloading it. Returns size, content type, last modified, etc.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldKey: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The storage key/path of the object",
				},
			},
			schemaRequired: []string{fieldKey},
		},
	}

	r.tools[updateMetadataTool] = Tool{
		Name:        updateMetadataTool,
		Description: "Update metadata for an existing object. Allows updating content type, encoding, and custom metadata.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldKey: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The storage key/path of the object",
				},
				"metadata": map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Metadata to update",
					schemaProperties: map[string]any{
						"content_type": map[string]any{
							schemaType:        schemaString,
							schemaDescription: "MIME type of the content",
						},
						"content_encoding": map[string]any{
							schemaType:        schemaString,
							schemaDescription: "Content encoding (e.g., gzip)",
						},
						"custom": map[string]any{
							schemaType:        schemaObject,
							schemaDescription: "Custom metadata key-value pairs",
						},
					},
				},
			},
			schemaRequired: []string{fieldKey, "metadata"},
		},
	}

	r.tools["objstore_health"] = Tool{
		Name:        "objstore_health",
		Description: "Check the health status of the object store. Returns status and version information.",
		InputSchema: map[string]any{
			schemaType:       schemaObject,
			schemaProperties: map[string]any{},
		},
	}

	r.tools["objstore_archive"] = Tool{
		Name:        "objstore_archive",
		Description: "Archive an object to an archival storage backend (e.g., Glacier, Azure Archive). The object remains in the source but is also copied to long-term storage.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldKey: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The storage key/path of the object to archive",
				},
				"destination_type": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Type of archival backend (e.g., 'glacier', 'azurearchive')",
				},
				fieldDestinationSettings: map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Configuration settings for the archival backend",
				},
			},
			schemaRequired: []string{fieldKey, "destination_type"},
		},
	}

	r.tools["objstore_add_policy"] = Tool{
		Name:        "objstore_add_policy",
		Description: "Add a lifecycle policy for automatic object management. Policies can delete or archive objects after a retention period.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				"id": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Unique identifier for the policy",
				},
				fieldPrefix: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Key prefix to apply policy to (empty for all objects)",
				},
				"retention_seconds": map[string]any{
					schemaType:        "integer",
					schemaDescription: "Retention period in seconds before action is taken",
				},
				"action": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Action to take: 'delete' or 'archive'",
					"enum":            []string{"delete", "archive"},
				},
				"destination_type": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Required for 'archive' action. Type of archival backend.",
				},
				fieldDestinationSettings: map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Configuration settings for archival backend (for 'archive' action)",
				},
			},
			schemaRequired: []string{"id", "retention_seconds", "action"},
		},
	}

	r.tools["objstore_remove_policy"] = Tool{
		Name:        "objstore_remove_policy",
		Description: "Remove an existing lifecycle policy by its ID. This stops the policy from being applied to objects.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				"id": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The ID of the policy to remove",
				},
			},
			schemaRequired: []string{"id"},
		},
	}

	r.tools["objstore_get_policies"] = Tool{
		Name:        "objstore_get_policies",
		Description: "List all lifecycle policies with optional prefix filtering. Returns all configured policies and their settings.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldPrefix: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Optional prefix filter to show only policies matching this prefix",
				},
			},
		},
	}

	r.tools["objstore_apply_policies"] = Tool{
		Name:        "objstore_apply_policies",
		Description: "Apply all lifecycle policies immediately. Executes deletion or archival actions based on configured retention periods.",
		InputSchema: map[string]any{
			schemaType:       schemaObject,
			schemaProperties: map[string]any{},
		},
	}

	// Register replication tools
	r.RegisterReplicationTools()
}

// ListTools returns all registered tools
func (r *ToolRegistry) ListTools() []Tool {
	tools := make([]Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		tools = append(tools, tool)
	}
	return tools
}

// GetTool retrieves a tool by name
func (r *ToolRegistry) GetTool(name string) (Tool, bool) {
	tool, ok := r.tools[name]
	return tool, ok
}

// ToolExecutor executes tool calls
type ToolExecutor struct {
	backend  string              // Backend name (empty = default)
	wireOpts factory.WireOptions // How client-supplied archive destinations are treated
	// authorizer returns the server's authorizer, which the put and the metadata
	// update tool ask for the overwrite permission; nil means allow-all, like the NoOp default.
	authorizer func() adapters.Authorizer
	// logger records puts refused because the backend has no atomic create, and
	// refused metadata updates (nil = none).
	logger adapters.Logger
}

// NewToolExecutor creates a new tool executor
func NewToolExecutor(backend string) *ToolExecutor {
	return &ToolExecutor{
		backend: backend,
	}
}

// keyRef returns the facade key reference for a key or a list prefix a client
// sent. A server without a backend name takes plain keys only.
func (e *ToolExecutor) keyRef(key string) (string, error) {
	return keyref.Ref(e.backend, key)
}

// Execute executes a tool call that passed no transport gate.
func (e *ToolExecutor) Execute(ctx context.Context, toolName string, args map[string]any) (string, error) {
	return e.execute(ctx, gateNone, toolName, args)
}

// execute executes a tool call about which a transport gate decided as passed
// says.
func (e *ToolExecutor) execute(ctx context.Context, passed gate, toolName string, args map[string]any) (string, error) {
	switch toolName {
	case putTool:
		return e.executePut(ctx, passed, args)
	case "objstore_get":
		return e.executeGet(ctx, args)
	case "objstore_delete":
		return e.executeDelete(ctx, args)
	case "objstore_list":
		return e.executeList(ctx, args)
	case "objstore_exists":
		return e.executeExists(ctx, args)
	case "objstore_get_metadata":
		return e.executeGetMetadata(ctx, args)
	case updateMetadataTool:
		return e.executeUpdateMetadata(ctx, passed, args)
	case "objstore_health":
		return e.executeHealth(ctx, args)
	case "objstore_archive":
		return e.executeArchive(ctx, args)
	case "objstore_add_policy":
		return e.executeAddPolicy(ctx, args)
	case "objstore_remove_policy":
		return e.executeRemovePolicy(ctx, args)
	case "objstore_get_policies":
		return e.executeGetPolicies(ctx, args)
	case "objstore_apply_policies":
		return e.executeApplyPolicies(ctx, args)
	case "objstore_add_replication_policy":
		return e.executeAddReplicationPolicy(ctx, args)
	case "objstore_remove_replication_policy":
		return e.executeRemoveReplicationPolicy(ctx, args)
	case "objstore_list_replication_policies":
		return e.executeListReplicationPolicies(ctx, args)
	case "objstore_get_replication_policy":
		return e.executeGetReplicationPolicy(ctx, args)
	case "objstore_trigger_replication":
		return e.executeTriggerReplication(ctx, args)
	case "objstore_get_replication_status":
		return e.executeGetReplicationStatus(ctx, args)
	default:
		return "", ErrUnknownTool
	}
}

// putTool is the name of the tool that stores an object.
const putTool = "objstore_put"

// updateMetadataTool is the name of the tool that changes the metadata of an
// object.
const updateMetadataTool = "objstore_update_metadata"

// gate says what a transport gate decided about a tool call. The transport
// handlers pass it down as an argument: a context reaches the backend, which can
// use it for another call.
type gate int

const (
	// gateNone: no gate decided, as for a direct call of Server.CallTool.
	gateNone gate = iota
	// gateAuthorized: the gate authorized the principal in the context.
	gateAuthorized
	// gateExempt: a stdio call of a server without EnforceStdioAuthz, the only
	// calls that are not authorized.
	gateExempt
)

// storeObject makes the storage call of a put to key. A call that passed no gate
// is asked for the write permission first. Then, a principal that may
// overwrite gets the plain put. Any other gets the create-only put (#238): the
// backend decides whether the key is free, and refuses if it cannot decide that
// atomically.
func (e *ToolExecutor) storeObject(ctx context.Context, passed gate, key string, data io.Reader, metadata *common.Metadata) error {
	if passed == gateNone {
		if err := e.authorizeDirectWrite(ctx, putTool); err != nil {
			return err
		}
	}
	ref, err := e.keyRef(key)
	if err != nil {
		return err
	}
	if passed != gateExempt && !e.mayOverwrite(ctx, key) {
		err := objstore.PutIfAbsent(ctx, ref, data, metadata)
		if errors.Is(err, common.ErrNotSupported) && e.logger != nil {
			e.logger.Warn(ctx, "MCP put without the overwrite permission refused",
				adapters.Field{Key: fieldError, Value: err.Error()},
				adapters.Field{Key: fieldKey, Value: key},
			)
		}
		return err
	}
	if metadata != nil {
		return objstore.PutWithMetadata(ctx, ref, data, metadata)
	}
	return objstore.PutWithContext(ctx, ref, data)
}

// callPrincipal returns the principal a call acts for: the one an HTTP or stdio
// gate stored in the context, else the anonymous one. It says who calls, not that
// a gate decided about this call.
func callPrincipal(ctx context.Context) *adapters.Principal {
	if principal := principalFromContext(ctx); principal != nil {
		return principal
	}
	return anonymousMCPPrincipal()
}

// authorizeDirectWrite asks the authorizer whether the principal of a call of
// tool that passed no gate may write. The question is the one a gate asks.
func (e *ToolExecutor) authorizeDirectWrite(ctx context.Context, tool string) error {
	if e.authorizer == nil {
		return nil
	}
	authz := e.authorizer()
	if authz == nil {
		return nil
	}
	if err := authz.Authorize(ctx, callPrincipal(ctx), mcpToolActions[tool], tool); err != nil {
		return fmt.Errorf("%w: %w", common.ErrPermissionDenied, err)
	}
	return nil
}

// mayOverwrite reports whether the principal of the call may change the object of
// key with a put or a metadata update.
func (e *ToolExecutor) mayOverwrite(ctx context.Context, key string) bool {
	return e.authorizer == nil || putauth.MayOverwrite(ctx, e.authorizer(), callPrincipal(ctx), key)
}

// executePut executes the objstore_put tool
func (e *ToolExecutor) executePut(ctx context.Context, passed gate, args map[string]any) (string, error) {
	key, ok := args[fieldKey].(string)
	if !ok || key == "" {
		return "", ErrMissingParameter
	}

	data, ok := args["data"].(string)
	if !ok {
		return "", ErrMissingParameter
	}

	// Object data travels base64-encoded inside the JSON-RPC payload so the
	// transport is binary-safe.
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return "", ErrInvalidBase64Data
	}

	reader := bytes.NewReader(decoded)

	// Check for metadata
	var metadata *common.Metadata
	if metaRaw, ok := args["metadata"]; ok {
		if metaMap, ok := metaRaw.(map[string]any); ok {
			metadata = &common.Metadata{}

			if ct, ok := metaMap["content_type"].(string); ok {
				metadata.ContentType = ct
			}
			if ce, ok := metaMap["content_encoding"].(string); ok {
				metadata.ContentEncoding = ce
			}
			if customRaw, ok := metaMap["custom"].(map[string]any); ok {
				metadata.Custom = make(map[string]string)
				for k, v := range customRaw {
					if strVal, ok := v.(string); ok {
						metadata.Custom[k] = strVal
					}
				}
			}
		}
	}

	// Store the object using facade
	if err := e.storeObject(ctx, passed, key, reader, metadata); err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		fieldKey:     key,
		"size":       len(decoded),
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeGet executes the objstore_get tool
func (e *ToolExecutor) executeGet(ctx context.Context, args map[string]any) (string, error) {
	key, ok := args[fieldKey].(string)
	if !ok || key == "" {
		return "", ErrMissingParameter
	}

	ref, err := e.keyRef(key)
	if err != nil {
		return "", err
	}

	// Get object using facade
	reader, err := objstore.GetWithContext(ctx, ref)
	if err != nil {
		return "", err
	}
	defer func() { _ = reader.Close() }()

	var buf bytes.Buffer
	size, err := io.Copy(&buf, reader)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		fieldKey:     key,
		"size":       size,
		"data":       base64.StdEncoding.EncodeToString(buf.Bytes()),
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeDelete executes the objstore_delete tool
func (e *ToolExecutor) executeDelete(ctx context.Context, args map[string]any) (string, error) {
	key, ok := args[fieldKey].(string)
	if !ok || key == "" {
		return "", ErrMissingParameter
	}

	ref, err := e.keyRef(key)
	if err != nil {
		return "", err
	}

	// Delete object using facade
	err = objstore.DeleteWithContext(ctx, ref)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		fieldKey:     key,
		"deleted":    true,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeList executes the objstore_list tool
func (e *ToolExecutor) executeList(ctx context.Context, args map[string]any) (string, error) {
	prefix, _ := args[fieldPrefix].(string)

	if _, err := e.keyRef(prefix); err != nil {
		return "", err
	}

	opts := &common.ListOptions{
		Prefix: prefix,
	}

	if maxResults, ok := args["max_results"].(float64); ok {
		opts.MaxResults = int(maxResults)
	}

	if continueFrom, ok := args["continue_from"].(string); ok {
		opts.ContinueFrom = continueFrom
	}

	// List objects using facade
	listResult, err := objstore.ListWithOptions(ctx, e.backend, opts)
	if err != nil {
		return "", err
	}

	keys := make([]string, len(listResult.Objects))
	for i, obj := range listResult.Objects {
		keys[i] = obj.Key
	}

	result := map[string]any{
		fieldSuccess: true,
		fieldPrefix:  prefix,
		"count":      len(keys),
		"keys":       keys,
		"truncated":  listResult.Truncated,
		"next_token": listResult.NextToken,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeExists executes the objstore_exists tool
func (e *ToolExecutor) executeExists(ctx context.Context, args map[string]any) (string, error) {
	key, ok := args[fieldKey].(string)
	if !ok || key == "" {
		return "", ErrMissingParameter
	}

	ref, err := e.keyRef(key)
	if err != nil {
		return "", err
	}

	// Check existence using facade
	exists, err := objstore.Exists(ctx, ref)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		fieldKey:     key,
		"exists":     exists,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeGetMetadata executes the objstore_get_metadata tool
func (e *ToolExecutor) executeGetMetadata(ctx context.Context, args map[string]any) (string, error) {
	key, ok := args[fieldKey].(string)
	if !ok || key == "" {
		return "", ErrMissingParameter
	}

	ref, err := e.keyRef(key)
	if err != nil {
		return "", err
	}

	// Get metadata using facade
	metadata, err := objstore.GetMetadata(ctx, ref)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess:       true,
		fieldKey:           key,
		"size":             metadata.Size,
		"content_type":     metadata.ContentType,
		"content_encoding": metadata.ContentEncoding,
		"last_modified":    metadata.LastModified.Format("2006-01-02T15:04:05Z07:00"),
		"etag":             metadata.ETag,
		"custom":           metadata.Custom,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// authorizeUpdate refuses a metadata update of key unless the principal may write
// and overwrite: the update changes an existing object and has no create-only
// form. It does not look at the storage, so the answer does not tell whether the
// key has an object.
func (e *ToolExecutor) authorizeUpdate(ctx context.Context, passed gate, key string) error {
	if passed == gateNone {
		if err := e.authorizeDirectWrite(ctx, updateMetadataTool); err != nil {
			return err
		}
	}
	if passed == gateExempt || e.mayOverwrite(ctx, key) {
		return nil
	}
	if e.logger != nil {
		e.logger.Warn(ctx, "MCP metadata update without the overwrite permission refused",
			adapters.Field{Key: fieldKey, Value: key},
		)
	}
	return fmt.Errorf("%w: a metadata update needs the overwrite permission", common.ErrPermissionDenied)
}

// executeUpdateMetadata executes the objstore_update_metadata tool
func (e *ToolExecutor) executeUpdateMetadata(ctx context.Context, passed gate, args map[string]any) (string, error) {
	key, ok := args[fieldKey].(string)
	if !ok || key == "" {
		return "", ErrMissingParameter
	}

	ref, err := e.keyRef(key)
	if err != nil {
		return "", err
	}

	if err := e.authorizeUpdate(ctx, passed, key); err != nil {
		return "", err
	}

	metaRaw, ok := args["metadata"]
	if !ok {
		return "", ErrMissingParameter
	}

	metaMap, ok := metaRaw.(map[string]any)
	if !ok {
		return "", ErrInvalidParameter
	}

	metadata := &common.Metadata{}

	if ct, ok := metaMap["content_type"].(string); ok {
		metadata.ContentType = ct
	}
	if ce, ok := metaMap["content_encoding"].(string); ok {
		metadata.ContentEncoding = ce
	}
	if customRaw, ok := metaMap["custom"].(map[string]any); ok {
		metadata.Custom = make(map[string]string)
		for k, v := range customRaw {
			if strVal, ok := v.(string); ok {
				metadata.Custom[k] = strVal
			}
		}
	}

	// Update metadata using facade
	err = objstore.UpdateMetadata(ctx, ref, metadata)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		fieldKey:     key,
		"updated":    true,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeHealth executes the objstore_health tool
func (e *ToolExecutor) executeHealth(ctx context.Context, args map[string]any) (string, error) {
	result := map[string]any{
		"status":  "healthy",
		"version": version.Get(),
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeArchive executes the objstore_archive tool
func (e *ToolExecutor) executeArchive(ctx context.Context, args map[string]any) (string, error) {
	key, ok := args[fieldKey].(string)
	if !ok || key == "" {
		return "", ErrMissingParameter
	}

	ref, err := e.keyRef(key)
	if err != nil {
		return "", err
	}

	destinationType, ok := args["destination_type"].(string)
	if !ok || destinationType == "" {
		return "", ErrMissingParameter
	}

	// Extract destination settings
	var destinationSettings map[string]string
	if settingsRaw, ok := args[fieldDestinationSettings]; ok {
		if settingsMap, ok := settingsRaw.(map[string]any); ok {
			destinationSettings = make(map[string]string)
			for k, v := range settingsMap {
				if strVal, ok := v.(string); ok {
					destinationSettings[k] = strVal
				}
			}
		}
	}

	// Create archiver from factory
	archiver, err := createArchiver(destinationType, destinationSettings, e.wireOpts)
	if err != nil {
		return "", err
	}

	// Perform archive operation using facade
	err = objstore.Archive(ref, archiver)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess:  true,
		fieldKey:      key,
		"destination": destinationType,
		"archived":    true,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeAddPolicy executes the objstore_add_policy tool
func (e *ToolExecutor) executeAddPolicy(ctx context.Context, args map[string]any) (string, error) {
	id, ok := args["id"].(string)
	if !ok || id == "" {
		return "", ErrMissingParameter
	}

	action, ok := args["action"].(string)
	if !ok || action == "" {
		return "", ErrMissingParameter
	}

	if action != actionDelete && action != actionArchive {
		return "", ErrInvalidAction
	}

	retentionRaw, ok := args["retention_seconds"]
	if !ok {
		return "", ErrMissingParameter
	}

	// Handle both integer and float64 from JSON
	var retentionSeconds int64
	switch v := retentionRaw.(type) {
	case float64:
		retentionSeconds = int64(v)
	case int64:
		retentionSeconds = v
	case int:
		retentionSeconds = int64(v)
	default:
		return "", ErrInvalidParameter
	}

	if retentionSeconds < 0 {
		return "", ErrRetentionMustNotBeNegative
	}

	prefix, _ := args[fieldPrefix].(string)

	// Build lifecycle policy
	policy := common.LifecyclePolicy{
		ID:        id,
		Prefix:    prefix,
		Retention: time.Duration(retentionSeconds) * time.Second,
		Action:    action,
	}

	// Create archiver if action is "archive"
	if action == "archive" {
		destinationType, ok := args["destination_type"].(string)
		if !ok || destinationType == "" {
			return "", ErrDestinationTypeRequired
		}

		var destinationSettings map[string]string
		if settingsRaw, ok := args[fieldDestinationSettings]; ok {
			if settingsMap, ok := settingsRaw.(map[string]any); ok {
				destinationSettings = make(map[string]string)
				for k, v := range settingsMap {
					if strVal, ok := v.(string); ok {
						destinationSettings[k] = strVal
					}
				}
			}
		}

		archiver, err := createArchiver(destinationType, destinationSettings, e.wireOpts)
		if err != nil {
			return "", err
		}
		policy.Destination = archiver
	}

	// Add policy using facade
	err := objstore.AddPolicy(e.backend, policy)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		"id":         id,
		"added":      true,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeRemovePolicy executes the objstore_remove_policy tool
func (e *ToolExecutor) executeRemovePolicy(ctx context.Context, args map[string]any) (string, error) {
	id, ok := args["id"].(string)
	if !ok || id == "" {
		return "", ErrMissingParameter
	}

	// Remove policy using facade
	err := objstore.RemovePolicy(e.backend, id)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		"id":         id,
		"removed":    true,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeGetPolicies executes the objstore_get_policies tool
func (e *ToolExecutor) executeGetPolicies(ctx context.Context, args map[string]any) (string, error) {
	prefix, _ := args[fieldPrefix].(string)

	// Get policies using facade
	policies, err := objstore.GetPolicies(e.backend)
	if err != nil {
		return "", err
	}

	// Filter by prefix if specified
	var filteredPolicies []common.LifecyclePolicy
	for _, policy := range policies {
		if prefix == "" || policy.Prefix == prefix {
			filteredPolicies = append(filteredPolicies, policy)
		}
	}

	// Convert policies to JSON-friendly format
	policyResults := make([]map[string]any, len(filteredPolicies))
	for i, policy := range filteredPolicies {
		policyResults[i] = map[string]any{
			"id":                policy.ID,
			fieldPrefix:         policy.Prefix,
			"retention_seconds": int64(policy.Retention),
			"action":            policy.Action,
		}
	}

	result := map[string]any{
		fieldSuccess: true,
		"policies":   policyResults,
		"count":      len(policyResults),
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

func (e *ToolExecutor) executeApplyPolicies(ctx context.Context, args map[string]any) (string, error) {
	// Get policies using facade
	policies, err := objstore.GetPolicies(e.backend)
	if err != nil {
		return "", err
	}

	if len(policies) == 0 {
		result := map[string]any{
			fieldSuccess:        true,
			fieldMessage:        "no lifecycle policies to apply",
			"policies_count":    0,
			"objects_processed": 0,
		}
		jsonResult, _ := json.MarshalIndent(result, "", "  ")
		return string(jsonResult), nil
	}

	// Apply policies by listing objects and checking retention
	objectsProcessed := 0
	opts := &common.ListOptions{
		Prefix: "",
	}
	// List objects using facade
	listResult, err := objstore.ListWithOptions(ctx, e.backend, opts)
	if err != nil {
		return "", err
	}

	for _, policy := range policies {
		for _, obj := range listResult.Objects {
			// Check if object matches policy prefix
			if policy.Prefix != "" && !strings.HasPrefix(obj.Key, policy.Prefix) {
				continue
			}

			// Get metadata to check last modified time
			if obj.Metadata == nil {
				continue
			}

			// Check if object is older than retention period
			age := time.Since(obj.Metadata.LastModified)
			if age <= policy.Retention {
				continue
			}

			ref, err := e.keyRef(obj.Key)
			if err != nil {
				continue
			}

			// Apply action using facade
			switch policy.Action {
			case "delete":
				if err := objstore.DeleteWithContext(ctx, ref); err != nil {
					// Log error but continue
					continue
				}
				objectsProcessed++
			case "archive":
				if policy.Destination != nil {
					if err := objstore.Archive(ref, policy.Destination); err != nil {
						// Log error but continue
						continue
					}
					objectsProcessed++
				}
			}
		}
	}

	result := map[string]any{
		fieldSuccess:        true,
		fieldMessage:        "lifecycle policies applied successfully",
		"policies_count":    len(policies),
		"objects_processed": objectsProcessed,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// createArchiver creates an archiver from factory based on destination type
func createArchiver(destinationType string, settings map[string]string, opts factory.WireOptions) (common.Archiver, error) {
	return factory.NewArchiverFromWireOpts(destinationType, settings, opts)
}
