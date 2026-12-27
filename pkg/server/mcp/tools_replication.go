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
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
)

// RegisterReplicationTools registers replication-related MCP tools
func (r *ToolRegistry) RegisterReplicationTools() {
	r.tools["objstore_add_replication_policy"] = Tool{
		Name:        "objstore_add_replication_policy",
		Description: "Add a replication policy for automatic object replication between storage backends. Supports transparent and opaque replication modes with three-layer encryption.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				"id": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Unique identifier for the replication policy",
				},
				fieldSourceBackend: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Type of source storage backend (e.g., 'local', 's3', 'gcs', 'azure')",
				},
				"source_settings": map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Configuration settings for the source backend (e.g., bucket, path, region)",
				},
				"source_prefix": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Optional key prefix to filter objects for replication",
				},
				fieldDestinationBackend: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Type of destination storage backend (e.g., 'local', 's3', 'gcs', 'azure')",
				},
				fieldDestinationSettings: map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Configuration settings for the destination backend",
				},
				"check_interval": map[string]any{
					schemaType:        "integer",
					schemaDescription: "Check interval in seconds for periodic synchronization",
				},
				fieldEnabled: map[string]any{
					schemaType:        "boolean",
					schemaDescription: "Whether the policy is enabled",
				},
				"replication_mode": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Replication mode: 'transparent' (decrypt/re-encrypt) or 'opaque' (copy as-is)",
					"enum":            []string{"transparent", "opaque"},
				},
				"encryption": map[string]any{
					schemaType:        schemaObject,
					schemaDescription: "Three-layer encryption policy configuration",
					schemaProperties: map[string]any{
						"backend": map[string]any{
							schemaType:        schemaObject,
							schemaDescription: "Layer 1: Backend at-rest encryption config",
							schemaProperties: map[string]any{
								fieldEnabled:  map[string]any{schemaType: "boolean"},
								"provider":    map[string]any{schemaType: schemaString},
								"default_key": map[string]any{schemaType: schemaString},
							},
						},
						"source": map[string]any{
							schemaType:        schemaObject,
							schemaDescription: "Layer 2: Client-side source DEK config",
							schemaProperties: map[string]any{
								fieldEnabled:  map[string]any{schemaType: "boolean"},
								"provider":    map[string]any{schemaType: schemaString},
								"default_key": map[string]any{schemaType: schemaString},
							},
						},
						"destination": map[string]any{
							schemaType:        schemaObject,
							schemaDescription: "Layer 3: Client-side destination DEK config",
							schemaProperties: map[string]any{
								fieldEnabled:  map[string]any{schemaType: "boolean"},
								"provider":    map[string]any{schemaType: schemaString},
								"default_key": map[string]any{schemaType: schemaString},
							},
						},
					},
				},
			},
			schemaRequired: []string{"id", fieldSourceBackend, fieldDestinationBackend, "check_interval"},
		},
	}

	r.tools["objstore_remove_replication_policy"] = Tool{
		Name:        "objstore_remove_replication_policy",
		Description: "Remove an existing replication policy by its ID. This stops automatic replication for this policy.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				"id": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The ID of the replication policy to remove",
				},
			},
			schemaRequired: []string{"id"},
		},
	}

	r.tools["objstore_list_replication_policies"] = Tool{
		Name:        "objstore_list_replication_policies",
		Description: "List all replication policies. Returns policy configurations, sync status, and statistics.",
		InputSchema: map[string]any{
			schemaType:       schemaObject,
			schemaProperties: map[string]any{},
		},
	}

	r.tools["objstore_get_replication_policy"] = Tool{
		Name:        "objstore_get_replication_policy",
		Description: "Get details of a specific replication policy by ID. Returns full configuration and sync status.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				"id": map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The ID of the replication policy to retrieve",
				},
			},
			schemaRequired: []string{"id"},
		},
	}

	r.tools["objstore_trigger_replication"] = Tool{
		Name:        "objstore_trigger_replication",
		Description: "Manually trigger replication for all policies or a specific policy. Returns sync results including objects synced, failed, and bytes transferred.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldPolicyID: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "Optional policy ID to sync. If empty, syncs all enabled policies.",
				},
			},
		},
	}

	r.tools["objstore_get_replication_status"] = Tool{
		Name:        "objstore_get_replication_status",
		Description: "Get status and metrics for a specific replication policy. Returns comprehensive statistics including sync counts, errors, and performance metrics.",
		InputSchema: map[string]any{
			schemaType: schemaObject,
			schemaProperties: map[string]any{
				fieldPolicyID: map[string]any{
					schemaType:        schemaString,
					schemaDescription: "The ID of the replication policy to get status for",
				},
			},
			schemaRequired: []string{fieldPolicyID},
		},
	}
}

// executeAddReplicationPolicy executes the objstore_add_replication_policy tool
func (e *ToolExecutor) executeAddReplicationPolicy(ctx context.Context, args map[string]any) (string, error) {
	id, ok := args["id"].(string)
	if !ok || id == "" {
		return "", ErrMissingParameter
	}

	sourceBackend, ok := args[fieldSourceBackend].(string)
	if !ok || sourceBackend == "" {
		return "", ErrMissingParameter
	}

	destinationBackend, ok := args[fieldDestinationBackend].(string)
	if !ok || destinationBackend == "" {
		return "", ErrMissingParameter
	}

	checkIntervalRaw, ok := args["check_interval"]
	if !ok {
		return "", ErrMissingParameter
	}

	// Handle both integer and float64 from JSON
	var checkIntervalSeconds int64
	switch v := checkIntervalRaw.(type) {
	case float64:
		checkIntervalSeconds = int64(v)
	case int64:
		checkIntervalSeconds = v
	case int:
		checkIntervalSeconds = int64(v)
	default:
		return "", ErrInvalidParameter
	}

	if checkIntervalSeconds <= 0 {
		return "", ErrInvalidParameter
	}

	// Extract optional settings
	sourceSettings, err := settingsArg(args, "source_settings")
	if err != nil {
		return "", err
	}

	destinationSettings, err := settingsArg(args, fieldDestinationSettings)
	if err != nil {
		return "", err
	}

	// A dropped prefix would replicate every object of the source.
	sourcePrefix, err := stringArg(args, "source_prefix")
	if err != nil {
		return "", err
	}
	enabled, err := boolArg(args, fieldEnabled)
	if err != nil {
		return "", err
	}
	replicationModeStr, err := stringArg(args, "replication_mode")
	if err != nil {
		return "", err
	}
	replicationMode := common.ReplicationMode(replicationModeStr)
	if replicationMode == "" {
		replicationMode = common.ReplicationModeTransparent
	}

	// Validate replication mode
	if replicationMode != common.ReplicationModeTransparent &&
		replicationMode != common.ReplicationModeOpaque {
		return "", ErrInvalidParameter
	}

	encryptionPolicy, err := encryptionPolicyArg(args, "encryption")
	if err != nil {
		return "", err
	}

	// Build replication policy
	policy := common.ReplicationPolicy{
		ID:                  id,
		SourceBackend:       sourceBackend,
		SourceSettings:      sourceSettings,
		SourcePrefix:        sourcePrefix,
		DestinationBackend:  destinationBackend,
		DestinationSettings: destinationSettings,
		CheckInterval:       time.Duration(checkIntervalSeconds) * time.Second,
		Enabled:             enabled,
		ReplicationMode:     replicationMode,
		Encryption:          encryptionPolicy,
	}

	// Get replication manager from facade
	repMgr, err := objstore.GetReplicationManager(e.backend)
	if err != nil {
		return "", err
	}

	// Add policy
	err = repMgr.AddPolicy(policy)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		"id":         id,
		fieldMessage: "replication policy added successfully",
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeRemoveReplicationPolicy executes the objstore_remove_replication_policy tool
func (e *ToolExecutor) executeRemoveReplicationPolicy(ctx context.Context, args map[string]any) (string, error) {
	id, ok := args["id"].(string)
	if !ok || id == "" {
		return "", ErrMissingParameter
	}

	// Get replication manager from facade
	repMgr, err := objstore.GetReplicationManager(e.backend)
	if err != nil {
		return "", err
	}

	// Remove policy
	err = repMgr.RemovePolicy(id)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		"id":         id,
		fieldMessage: "replication policy removed successfully",
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeListReplicationPolicies executes the objstore_list_replication_policies tool
func (e *ToolExecutor) executeListReplicationPolicies(ctx context.Context, args map[string]any) (string, error) {
	// Get replication manager from facade
	repMgr, err := objstore.GetReplicationManager(e.backend)
	if err != nil {
		return "", err
	}

	// Get all policies
	policies, err := repMgr.GetPolicies()
	if err != nil {
		return "", err
	}

	// Convert policies to JSON-friendly format
	policyResults := make([]map[string]any, len(policies))
	for i, policy := range policies {
		policyResults[i] = map[string]any{
			"id":                     policy.ID,
			fieldSourceBackend:       policy.SourceBackend,
			"source_settings":        policy.SourceSettings,
			"source_prefix":          policy.SourcePrefix,
			fieldDestinationBackend:  policy.DestinationBackend,
			fieldDestinationSettings: policy.DestinationSettings,
			"check_interval":         int64(policy.CheckInterval.Seconds()),
			"last_sync_time":         policy.LastSyncTime.Format(time.RFC3339),
			fieldEnabled:             policy.Enabled,
			"replication_mode":       policy.ReplicationMode,
			"encryption":             policy.Encryption,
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

// executeGetReplicationPolicy executes the objstore_get_replication_policy tool
func (e *ToolExecutor) executeGetReplicationPolicy(ctx context.Context, args map[string]any) (string, error) {
	id, ok := args["id"].(string)
	if !ok || id == "" {
		return "", ErrMissingParameter
	}

	// Get replication manager from facade
	repMgr, err := objstore.GetReplicationManager(e.backend)
	if err != nil {
		return "", err
	}

	// Get policy
	policy, err := repMgr.GetPolicy(id)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess:             true,
		"id":                     policy.ID,
		fieldSourceBackend:       policy.SourceBackend,
		"source_settings":        policy.SourceSettings,
		"source_prefix":          policy.SourcePrefix,
		fieldDestinationBackend:  policy.DestinationBackend,
		fieldDestinationSettings: policy.DestinationSettings,
		"check_interval":         int64(policy.CheckInterval.Seconds()),
		"last_sync_time":         policy.LastSyncTime.Format(time.RFC3339),
		fieldEnabled:             policy.Enabled,
		"replication_mode":       policy.ReplicationMode,
		"encryption":             policy.Encryption,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeTriggerReplication executes the objstore_trigger_replication tool
func (e *ToolExecutor) executeTriggerReplication(ctx context.Context, args map[string]any) (string, error) {
	// A dropped ID would sync every policy.
	policyID, err := stringArg(args, fieldPolicyID)
	if err != nil {
		return "", err
	}

	// Get replication manager from facade
	repMgr, err := objstore.GetReplicationManager(e.backend)
	if err != nil {
		return "", err
	}

	var syncResult *common.SyncResult

	// Trigger sync
	if policyID == "" {
		// Sync all policies
		syncResult, err = repMgr.SyncAll(ctx)
	} else {
		// Sync specific policy
		syncResult, err = repMgr.SyncPolicy(ctx, policyID)
	}

	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess: true,
		"result": map[string]any{
			fieldPolicyID: syncResult.PolicyID,
			"synced":      syncResult.Synced,
			"deleted":     syncResult.Deleted,
			"failed":      syncResult.Failed,
			"bytes_total": syncResult.BytesTotal,
			"duration":    syncResult.Duration.String(),
			"errors":      syncResult.Errors,
		},
		fieldMessage: "replication triggered successfully",
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// executeGetReplicationStatus executes the objstore_get_replication_status tool
func (e *ToolExecutor) executeGetReplicationStatus(ctx context.Context, args map[string]any) (string, error) {
	policyID, ok := args[fieldPolicyID].(string)
	if !ok || policyID == "" {
		return "", ErrMissingParameter
	}

	// Get replication manager from facade
	repMgr, err := objstore.GetReplicationManager(e.backend)
	if err != nil {
		return "", err
	}

	// Get replication status
	replicationStatus, err := repMgr.(interface {
		GetReplicationStatus(id string) (*replication.ReplicationStatus, error)
	}).GetReplicationStatus(policyID)
	if err != nil {
		return "", err
	}

	result := map[string]any{
		fieldSuccess:            true,
		fieldPolicyID:           replicationStatus.PolicyID,
		fieldSourceBackend:      replicationStatus.SourceBackend,
		fieldDestinationBackend: replicationStatus.DestinationBackend,
		fieldEnabled:            replicationStatus.Enabled,
		"total_objects_synced":  replicationStatus.TotalObjectsSynced,
		"total_objects_deleted": replicationStatus.TotalObjectsDeleted,
		"total_bytes_synced":    replicationStatus.TotalBytesSynced,
		"total_errors":          replicationStatus.TotalErrors,
		"last_sync_time":        replicationStatus.LastSyncTime.Format(time.RFC3339),
		"average_sync_duration": replicationStatus.AverageSyncDuration.String(),
		"sync_count":            replicationStatus.SyncCount,
	}

	jsonResult, _ := json.MarshalIndent(result, "", "  ")
	return string(jsonResult), nil
}

// encryptionPolicyArg returns the encryption policy in the object argument
// name, and nil when it is absent. A part of the wrong type is refused: read as
// absent, it would replicate without the encryption asked for.
func encryptionPolicyArg(args map[string]any, name string) (*common.EncryptionPolicy, error) {
	object, err := objectArg(args, name)
	if object == nil || err != nil {
		return nil, err
	}
	policy := &common.EncryptionPolicy{}
	for part, config := range map[string]**common.EncryptionConfig{
		"backend": &policy.Backend, "source": &policy.Source, "destination": &policy.Destination,
	} {
		if *config, err = encryptionConfigArg(object, part); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return policy, nil
}

// encryptionConfigArg returns the encryption config in the object argument
// name, and nil when it is absent.
func encryptionConfigArg(args map[string]any, name string) (*common.EncryptionConfig, error) {
	object, err := objectArg(args, name)
	if object == nil || err != nil {
		return nil, err
	}
	config := &common.EncryptionConfig{}
	if config.Enabled, err = boolArg(object, fieldEnabled); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if config.Provider, err = stringArg(object, "provider"); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if config.DefaultKey, err = stringArg(object, "default_key"); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return config, nil
}
