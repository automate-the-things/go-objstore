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
	"math"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/server/internal/policyrequest"
	"github.com/jeremyhahn/go-objstore/pkg/version"
)

// Constants
const (
	actionDelete  = "delete"
	actionArchive = "archive"

	fieldKeepNewest = "keep_newest"
)

// policiesLeftOutError marks the error of a policy pass that left policies out.
// Its text names only the backend and the policy IDs, so a client may see it.
type policiesLeftOutError struct {
	err error
}

func (e *policiesLeftOutError) Error() string { return e.err.Error() }

func (e *policiesLeftOutError) Unwrap() error { return e.err }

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
	r.tools["objstore_put"] = Tool{
		Name:        "objstore_put",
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

	r.tools["objstore_update_metadata"] = Tool{
		Name:        "objstore_update_metadata",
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
				fieldDestinationType: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Type of archival backend (e.g., 'glacier', 'azurearchive')",
				},
				fieldDestinationSettings: map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Configuration settings for the archival backend",
				},
			},
			schemaRequired: []string{fieldKey, fieldDestinationType},
		},
	}

	r.tools[toolAddPolicy] = Tool{
		Name:        toolAddPolicy,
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
				fieldDestinationType: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Required for 'archive' action. Type of archival backend.",
				},
				fieldDestinationSettings: map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Configuration settings for archival backend (for 'archive' action)",
				},
				fieldProviderOnly: map[string]any{
					schemaType:        schemaBoolean,
					schemaDescription: "Set on a listed policy that only the storage provider can apply. A policy with it set is refused.",
				},
				fieldKeepNewest: map[string]any{
					schemaType:        "integer",
					schemaDescription: "Number of backup sets. A 'delete' policy keeps this many of the newest complete sets under the prefix at any age. The prefix must be empty or end in '/'. Zero means not set.",
					"minimum":         0,
				},
			},
			schemaRequired: []string{"id", "retention_seconds", "action"},
		},
	}

	r.tools[toolRemovePolicy] = Tool{
		Name:        toolRemovePolicy,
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

	r.tools[toolGetPolicies] = Tool{
		Name:        toolGetPolicies,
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

	r.tools[toolApplyPolicies] = Tool{
		Name:        toolApplyPolicies,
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
	logger   adapters.Logger     // nil uses slog
}

// NewToolExecutor creates a new tool executor
func NewToolExecutor(backend string) *ToolExecutor {
	return &ToolExecutor{
		backend: backend,
	}
}

// keyRef builds a key reference with optional backend prefix.
func (e *ToolExecutor) keyRef(key string) string {
	if e.backend == "" {
		return key
	}
	return e.backend + ":" + key
}

// Execute executes a tool call
func (e *ToolExecutor) Execute(ctx context.Context, toolName string, args map[string]any) (string, error) {
	switch toolName {
	case "objstore_put":
		return e.executePut(ctx, args)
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
	case "objstore_update_metadata":
		return e.executeUpdateMetadata(ctx, args)
	case "objstore_health":
		return e.executeHealth(ctx, args)
	case "objstore_archive":
		return e.executeArchive(ctx, args)
	case toolAddPolicy:
		return e.executeAddPolicy(ctx, args)
	case toolRemovePolicy:
		return e.executeRemovePolicy(ctx, args)
	case toolGetPolicies:
		return e.executeGetPolicies(ctx, args)
	case toolApplyPolicies:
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

// executePut executes the objstore_put tool
func (e *ToolExecutor) executePut(ctx context.Context, args map[string]any) (string, error) {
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
	if metadata != nil {
		err = objstore.PutWithMetadata(ctx, e.keyRef(key), reader, metadata)
	} else {
		err = objstore.PutWithContext(ctx, e.keyRef(key), reader)
	}

	if err != nil {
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

	// Get object using facade
	reader, err := objstore.GetWithContext(ctx, e.keyRef(key))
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

	// Delete object using facade
	err := objstore.DeleteWithContext(ctx, e.keyRef(key))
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

	// Check existence using facade
	exists, err := objstore.Exists(ctx, e.keyRef(key))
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

	// Get metadata using facade
	metadata, err := objstore.GetMetadata(ctx, e.keyRef(key))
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

// executeUpdateMetadata executes the objstore_update_metadata tool
func (e *ToolExecutor) executeUpdateMetadata(ctx context.Context, args map[string]any) (string, error) {
	key, ok := args[fieldKey].(string)
	if !ok || key == "" {
		return "", ErrMissingParameter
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
	err := objstore.UpdateMetadata(ctx, e.keyRef(key), metadata)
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

	destinationType, ok := args[fieldDestinationType].(string)
	if !ok || destinationType == "" {
		return "", ErrMissingParameter
	}

	// Extract destination settings
	destinationSettings, err := settingsArg(args, fieldDestinationSettings)
	if err != nil {
		return "", err
	}

	// Create archiver from factory
	archiver, err := createArchiver(destinationType, destinationSettings, e.wireOpts)
	if err != nil {
		return "", err
	}

	// Perform archive operation using facade
	err = objstore.Archive(e.keyRef(key), archiver)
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
	if err := policyrequest.RefuseBucketName(args["bucket"]); err != nil {
		return "", err
	}

	// An argument of the wrong type is refused, never read as absent: a prefix
	// that is dropped makes a rule for every object of the store.
	id, err := requiredStringArg(args, "id")
	if err != nil {
		return "", err
	}
	action, err := requiredStringArg(args, "action")
	if err != nil {
		return "", err
	}
	prefix, err := stringArg(args, fieldPrefix)
	if err != nil {
		return "", err
	}
	destinationType, err := stringArg(args, fieldDestinationType)
	if err != nil {
		return "", err
	}
	destinationSettings, err := settingsArg(args, fieldDestinationSettings)
	if err != nil {
		return "", err
	}

	providerOnly, err := boolArg(args, fieldProviderOnly)
	if err != nil {
		return "", err
	}
	if providerOnly {
		return "", common.ErrProviderOnlyPolicy
	}
	keepNewest, err := countArg(args, fieldKeepNewest)
	if err != nil {
		return "", err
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
		// A fraction would be truncated to a shorter retention.
		if v != math.Trunc(v) {
			return "", fmt.Errorf("invalid retention_seconds: %w", ErrRetentionMustNotBeNegative)
		}
		retentionSeconds = int64(v)
	case int64:
		retentionSeconds = v
	case int:
		retentionSeconds = int64(v)
	default:
		return "", fmt.Errorf("%w: retention_seconds must be a number", ErrInvalidParameter)
	}

	retention, err := lifecycle.RetentionFromSeconds(retentionSeconds)
	if err != nil {
		// RetentionFromSeconds only refuses with common.ErrInvalidRetention,
		// which ErrRetentionMustNotBeNegative wraps.
		return "", fmt.Errorf("invalid retention_seconds: %w", ErrRetentionMustNotBeNegative)
	}

	// Build lifecycle policy
	policy := common.LifecyclePolicy{
		ID:         id,
		Prefix:     prefix,
		Retention:  retention,
		Action:     action,
		KeepNewest: keepNewest,
	}

	// Create archiver if action is "archive"
	if action == "archive" {
		if destinationType == "" {
			return "", ErrDestinationTypeRequired
		}

		archiver, err := createArchiver(destinationType, destinationSettings, e.wireOpts)
		if err != nil {
			return "", err
		}
		policy.Destination = archiver
	}

	// Add policy using facade
	err = objstore.AddPolicy(e.backend, policy)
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
	if err := policyrequest.RefuseBucketName(args["bucket"]); err != nil {
		return "", err
	}

	id, err := requiredStringArg(args, "id")
	if err != nil {
		return "", err
	}

	// Remove policy using facade
	err = objstore.RemovePolicy(e.backend, id)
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
	if err := policyrequest.RefuseBucketName(args["bucket"]); err != nil {
		return "", err
	}

	prefix, err := stringArg(args, fieldPrefix)
	if err != nil {
		return "", err
	}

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
			"retention_seconds": int64(policy.Retention.Seconds()),
			"action":            policy.Action,
		}
		if providerrule.Marked(&policy) {
			policyResults[i][fieldProviderOnly] = true
		}
		if policy.KeepNewest != 0 {
			policyResults[i][fieldKeepNewest] = policy.KeepNewest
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
	if err := policyrequest.RefuseBucketName(args["bucket"]); err != nil {
		return "", err
	}

	// The facade pages through the whole listing.
	applied, err := objstore.ApplyPolicies(ctx, e.backend, policyrequest.ErrorLogger(ctx, e.logger))
	// A pass that left policies out returns a result next to its error. The text
	// of that error is the facade's own: the backend label and the policy IDs.
	// Any other error, also one that stopped the pass, keeps the generic text.
	if applied != nil && errors.Is(err, common.ErrNotSupported) && !errors.Is(err, common.ErrUnavailable) {
		return "", &policiesLeftOutError{err: err}
	}
	if err != nil {
		return "", err
	}

	if applied.PoliciesCount == 0 {
		result := map[string]any{
			fieldSuccess:        true,
			fieldMessage:        "no lifecycle policies to apply",
			"policies_count":    0,
			"objects_processed": 0,
		}
		jsonResult, _ := json.MarshalIndent(result, "", "  ")
		return string(jsonResult), nil
	}

	result := map[string]any{
		fieldSuccess:        true,
		fieldMessage:        "lifecycle policies applied successfully",
		"policies_count":    applied.PoliciesCount,
		"objects_processed": applied.ObjectsProcessed,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// stringArg returns the string argument name, and "" when it is absent. A
// present argument of another type, null too, is refused.
func stringArg(args map[string]any, name string) (string, error) {
	raw, ok := args[name]
	if !ok {
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%w: %s must be a string", ErrInvalidParameter, name)
	}
	return value, nil
}

// boolArg is stringArg for a boolean, with false when the argument is absent.
func boolArg(args map[string]any, name string) (bool, error) {
	raw, ok := args[name]
	if !ok {
		return false, nil
	}
	value, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("%w: %s must be a boolean", ErrInvalidParameter, name)
	}
	return value, nil
}

// countArg is stringArg for a whole number from 0 to the largest the gRPC field
// can carry, with 0 when the argument is absent. The range is checked before the
// number is converted to an integer.
func countArg(args map[string]any, name string) (int, error) {
	raw, ok := args[name]
	if !ok {
		return 0, nil
	}
	value := math.NaN()
	switch v := raw.(type) {
	case float64:
		value = v
	case int64:
		value = float64(v)
	case int:
		value = float64(v)
	}
	if value != math.Trunc(value) || value < 0 || value > math.MaxInt32 {
		return 0, fmt.Errorf("%w: %s must be a whole number from 0 to %d", ErrInvalidParameter, name, math.MaxInt32)
	}
	return int(value), nil
}

// requiredStringArg is stringArg for an argument that must be there and not
// be empty.
func requiredStringArg(args map[string]any, name string) (string, error) {
	value, err := stringArg(args, name)
	if err == nil && value == "" {
		return "", ErrMissingParameter
	}
	return value, err
}

// objectArg returns the object argument name, and nil when it is absent. A
// present argument of another type, null too, is refused.
func objectArg(args map[string]any, name string) (map[string]any, error) {
	raw, ok := args[name]
	if !ok {
		return nil, nil
	}
	value, ok := raw.(map[string]any)
	if !ok || value == nil {
		return nil, fmt.Errorf("%w: %s must be an object", ErrInvalidParameter, name)
	}
	return value, nil
}

// settingsArg is objectArg for an object whose values are all strings.
func settingsArg(args map[string]any, name string) (map[string]string, error) {
	object, err := objectArg(args, name)
	if object == nil || err != nil {
		return nil, err
	}
	settings := make(map[string]string, len(object))
	for key := range object {
		if settings[key], err = stringArg(object, key); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return settings, nil
}

// createArchiver creates an archiver from factory based on destination type
func createArchiver(destinationType string, settings map[string]string, opts factory.WireOptions) (common.Archiver, error) {
	return factory.NewArchiverFromWireOpts(destinationType, settings, opts)
}
