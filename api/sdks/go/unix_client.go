// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

// UnixClient implements the Client interface using a Unix domain socket with
// newline-delimited JSON-RPC 2.0 messages.  Auth is handled server-side via
// OS peercred; the client simply dials and sends requests.
type UnixClient struct {
	socketPath string
	config     *ClientConfig
	connect    func(ctx context.Context, network, address string) (net.Conn, error)

	// turn holds one token while a call or Close owns conn and reader, so that
	// requests and responses stay paired. Unlike a mutex, a call can stop
	// waiting for it.
	turn   chan struct{}
	conn   net.Conn
	reader *bufio.Reader // wraps conn; recreated together with it in dial

	// life ends when Close calls shut. A call that waits for its turn or dials
	// ends with it; an exchange in progress does not.
	life context.Context
	shut context.CancelFunc

	nextID atomic.Int64
}

// errUnixClientClosed is what a call returns once Close has been called.
var errUnixClientClosed = fmt.Errorf("%w: client is closed", ErrConnectionFailed)

// newUnixClient creates a new Unix-socket client.
func newUnixClient(config *ClientConfig) (*UnixClient, error) {
	if config == nil {
		return nil, ErrInvalidConfig
	}
	if config.Address == "" {
		return nil, fmt.Errorf("%w: socket path (Address) is required for unix protocol", ErrInvalidConfig)
	}

	life, shut := context.WithCancel(context.Background())
	c := &UnixClient{
		socketPath: config.Address,
		config:     config,
		connect:    (&net.Dialer{}).DialContext,
		turn:       make(chan struct{}, 1),
		life:       life,
		shut:       shut,
	}

	if err := c.dial(life); err != nil {
		shut()
		return nil, err
	}

	return c, nil
}

// dial establishes (or re-establishes) the connection. It stops at the
// connection timeout or when ctx ends, whichever comes first.
func (c *UnixClient) dial(ctx context.Context) error {
	timeout := 10 * time.Second
	if c.config.ConnectionTimeout > 0 {
		timeout = c.config.ConnectionTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	conn, err := c.connect(ctx, "unix", c.socketPath)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrConnectionFailed, err)
	}

	c.conn = conn
	c.reader = bufio.NewReader(conn)
	return nil
}

// acquire waits until no other call uses the connection, until ctx ends or until
// the client is closed.
func (c *UnixClient) acquire(ctx context.Context) error {
	const step = "wait for the connection"
	select {
	case c.turn <- struct{}{}:
	case <-c.life.Done():
		return errUnixClientClosed
	case <-ctx.Done():
		return c.failure(ctx, step, ctx.Err())
	}
	// The turn can come free at the moment the context or the client ends.
	if c.life.Err() != nil {
		c.release()
		return errUnixClientClosed
	}
	if err := ctx.Err(); err != nil {
		c.release()
		return c.failure(ctx, step, err)
	}
	return nil
}

// release hands the connection to the next call.
func (c *UnixClient) release() {
	<-c.turn
}

// redial replaces a connection that an earlier failure dropped. It fails when
// the client is closed before the new connection is there. Callers must hold the
// turn.
func (c *UnixClient) redial(ctx context.Context) error {
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(c.life, cancel)()

	err := c.dial(dialCtx)
	if c.life.Err() != nil {
		// Close has yet to get the turn, and then it closes a new connection.
		return errUnixClientClosed
	}
	if err != nil {
		return c.failure(ctx, "dial", err)
	}
	return nil
}

// failure returns the error of a step that failed with err. When ctx ended, that
// is the reason, and not what the step made of it.
func (c *UnixClient) failure(ctx context.Context, step string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	return fmt.Errorf("%s: %w", step, err)
}

// dropConn closes the current connection and marks it nil so the next call
// re-dials lazily.  The server closes idle connections (30s read deadline),
// so any write/read failure or protocol violation must not poison the client
// permanently.  Callers must hold the turn.
func (c *UnixClient) dropConn() {
	if c.conn != nil {
		// The connection is being dropped because it already failed; a
		// close error on it says nothing the caller can act on.
		_ = c.conn.Close()
	}
	c.conn = nil
	c.reader = nil
}

// call sends a single JSON-RPC request and decodes the result into dest.
// Calls take turns on the connection, so multiple goroutines can share one
// UnixClient safely. The whole call, with the wait for its turn and a new dial,
// ends with ctx, or after the configured request timeout when ctx has no
// deadline. Close ends the wait and the dial, but not an exchange that has begun:
// the server can have done what the request asks for, and the caller gets its answer.
func (c *UnixClient) call(ctx context.Context, method string, params any, dest any) error {
	if _, ok := ctx.Deadline(); !ok && c.config.RequestTimeout > 0 {
		var cancelTimeout context.CancelFunc
		ctx, cancelTimeout = context.WithTimeout(ctx, c.config.RequestTimeout)
		defer cancelTimeout()
	}

	if err := c.acquire(ctx); err != nil {
		return err
	}
	defer c.release()

	// Re-dial lazily after a previous failure dropped the connection.
	if c.conn == nil {
		if err := c.redial(ctx); err != nil {
			return err
		}
	}

	// A blocked read or write does not see ctx: closing the connection ends it.
	conn := c.conn
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		if !stop() {
			c.dropConn()
		}
	}()

	return c.exchange(ctx, method, params, dest)
}

// callFields is call for a result that must have the fields of names, which the
// server sends for every success.
func (c *UnixClient) callFields(ctx context.Context, method string, params, dest any, names ...string) error {
	var raw json.RawMessage
	if err := c.call(ctx, method, params, &raw); err != nil {
		return err
	}
	return decodeFields(raw, dest, method+" answer", names...)
}

// exchange writes one request to the connection and reads its response. A
// response without a result is an error, also when dest is nil: nothing in it says
// that the server did what the request asks for. A null result is an error unless
// dest is nil. Callers must hold the turn.
func (c *UnixClient) exchange(ctx context.Context, method string, params any, dest any) error {
	id := c.nextID.Add(1)

	req := rpcRequest{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
		ID:      id,
	}

	data, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal request: %w", err)
	}
	data = append(data, '\n')

	if _, err = c.conn.Write(data); err != nil {
		c.dropConn()
		return c.failure(ctx, "write request", err)
	}

	// Read exactly one newline-delimited response.
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		c.dropConn()
		return c.failure(ctx, "read response", err)
	}

	var resp rpcResponse
	if err = json.Unmarshal(line, &resp); err != nil {
		c.dropConn()
		return fmt.Errorf("unmarshal response: %w", err)
	}

	// A response carrying a different ID means the connection is desynced
	// (e.g. a stale response from a timed-out call); it is poisoned and must
	// not be reused. Only an error may come without an ID: the server sends it so
	// when it cannot read the request. Such an error names no request, so its code
	// never becomes the outcome for the object of this call.
	if respID, ok := resp.ID.(float64); !ok || int64(respID) != id {
		c.dropConn()
		if resp.ID == nil && resp.Error != nil {
			return fmt.Errorf("%w: %s answer without a request ID: rpc error %d: %s",
				ErrOperationFailed, method, resp.Error.Code, resp.Error.Message)
		}
		return fmt.Errorf("response id %v does not match request id %d", resp.ID, id)
	}

	if resp.Error != nil {
		return resp.Error.asSDKError("rpc")
	}

	// Without a result, dest would keep its zero value, which reads like an
	// answer: an empty and complete list, for example.
	if len(resp.Result) == 0 || (dest != nil && string(resp.Result) == "null") {
		return fmt.Errorf("%w: %s answer without a result", ErrOperationFailed, method)
	}
	if dest == nil {
		return nil
	}
	if err = json.Unmarshal(resp.Result, dest); err != nil {
		return fmt.Errorf("unmarshal result: %w", err)
	}
	return nil
}

// Put stores an object.
func (c *UnixClient) Put(ctx context.Context, key string, data []byte, metadata *Metadata) (*PutResult, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	if err := validateData(data); err != nil {
		return nil, err
	}

	params := map[string]any{
		"key":  key,
		"data": base64.StdEncoding.EncodeToString(data),
	}
	if metadata != nil {
		params["metadata"] = rpcMetadataParams(metadata)
	}

	// The Unix server returns a generic success/message map for put; the
	// payload carries nothing the SDK surfaces, so it is discarded.
	if err := c.call(ctx, "put", params, nil); err != nil {
		return nil, err
	}

	return &PutResult{
		Success: true,
	}, nil
}

// Get retrieves an object.
func (c *UnixClient) Get(ctx context.Context, key string) (*GetResult, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}

	params := map[string]string{"key": key}

	var result struct {
		Data     string `json:"data"`
		Metadata *struct {
			ContentType     string            `json:"content_type"`
			ContentEncoding string            `json:"content_encoding"`
			Custom          map[string]string `json:"custom"`
		} `json:"metadata"`
	}

	if err := c.callFields(ctx, "get", params, &result, "data"); err != nil {
		return nil, err
	}

	raw, err := base64.StdEncoding.DecodeString(result.Data)
	if err != nil {
		return nil, fmt.Errorf("decode object data: %w", err)
	}

	var meta *Metadata
	if result.Metadata != nil {
		meta = &Metadata{
			ContentType:     result.Metadata.ContentType,
			ContentEncoding: result.Metadata.ContentEncoding,
			Custom:          result.Metadata.Custom,
		}
	}

	return &GetResult{
		Data:     raw,
		Metadata: meta,
	}, nil
}

// Delete removes an object.
func (c *UnixClient) Delete(ctx context.Context, key string) error {
	if err := validateKey(key); err != nil {
		return err
	}

	params := map[string]string{"key": key}
	return c.call(ctx, "delete", params, nil)
}

// List returns a list of objects.
func (c *UnixClient) List(ctx context.Context, opts *ListOptions) (*ListResult, error) {
	if opts == nil {
		opts = &ListOptions{}
	}

	params := map[string]any{
		"prefix":        opts.Prefix,
		"delimiter":     opts.Delimiter,
		"max_results":   int(opts.MaxResults),
		"continue_from": opts.ContinueFrom,
	}

	var result struct {
		Objects     []unixListEntry `json:"objects"`
		NextCursor  string          `json:"next_cursor"`
		IsTruncated *bool           `json:"is_truncated"`
	}

	if err := c.call(ctx, "list", params, &result); err != nil {
		return nil, err
	}
	// An empty page has an empty list of objects.
	if result.Objects == nil {
		return nil, errNoObjectList
	}
	if result.IsTruncated == nil {
		return nil, errNoCompletionFlag
	}

	objects := make([]*ObjectInfo, len(result.Objects))
	for i, obj := range result.Objects {
		meta := &Metadata{
			Size: obj.Size,
			ETag: obj.ETag,
		}
		if obj.LastModified != "" {
			if t, err := time.Parse(time.RFC3339, obj.LastModified); err == nil {
				meta.LastModified = t
			}
		}
		objects[i] = &ObjectInfo{
			Key:      obj.Key,
			Metadata: meta,
		}
	}

	return &ListResult{
		Objects:   objects,
		NextToken: result.NextCursor,
		Truncated: *result.IsTruncated,
	}, nil
}

// Exists checks if an object exists.
func (c *UnixClient) Exists(ctx context.Context, key string) (bool, error) {
	if err := validateKey(key); err != nil {
		return false, err
	}

	params := map[string]string{"key": key}

	var result existsAnswer

	if err := c.call(ctx, "exists", params, &result); err != nil {
		return false, err
	}

	return result.exists()
}

// GetMetadata retrieves object metadata.
func (c *UnixClient) GetMetadata(ctx context.Context, key string) (*Metadata, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}

	params := map[string]string{"key": key}

	var result struct {
		ContentType     string            `json:"content_type"`
		ContentEncoding string            `json:"content_encoding"`
		Custom          map[string]string `json:"custom"`
	}

	if err := c.call(ctx, "get_metadata", params, &result); err != nil {
		return nil, err
	}

	return &Metadata{
		ContentType:     result.ContentType,
		ContentEncoding: result.ContentEncoding,
		Custom:          result.Custom,
	}, nil
}

// UpdateMetadata updates object metadata.
func (c *UnixClient) UpdateMetadata(ctx context.Context, key string, metadata *Metadata) error {
	if err := validateKey(key); err != nil {
		return err
	}
	if err := validateMetadata(metadata); err != nil {
		return err
	}

	params := map[string]any{
		"key":      key,
		"metadata": rpcMetadataParams(metadata),
	}

	return c.call(ctx, "update_metadata", params, nil)
}

// Health performs a health check.
func (c *UnixClient) Health(ctx context.Context) (*HealthStatus, error) {
	var result struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}

	if err := c.callFields(ctx, "health", map[string]any{}, &result, "status", "version"); err != nil {
		return nil, err
	}

	return &HealthStatus{
		Status:  result.Status,
		Message: result.Version,
	}, nil
}

// Archive copies an object to archival storage.
func (c *UnixClient) Archive(ctx context.Context, key string, destinationType string, settings map[string]string) error {
	params := map[string]any{
		"key":                  key,
		"destination_type":     destinationType,
		"destination_settings": settings,
	}

	return c.call(ctx, "archive", params, nil)
}

// AddPolicy adds a lifecycle policy.
func (c *UnixClient) AddPolicy(ctx context.Context, policy *LifecyclePolicy) error {
	if err := validateLifecyclePolicy(policy); err != nil {
		return err
	}

	// retention_seconds carries the exact retention and takes precedence
	// server-side; after_days is sent rounded down for older servers.
	params := map[string]any{
		"id":                policy.ID,
		"prefix":            policy.Prefix,
		"action":            policy.Action,
		"after_days":        policy.RetentionSeconds / 86400,
		"retention_seconds": policy.RetentionSeconds,
	}

	return c.call(ctx, "add_policy", params, nil)
}

// RemovePolicy removes a lifecycle policy.
func (c *UnixClient) RemovePolicy(ctx context.Context, policyID string) error {
	if err := validatePolicyID(policyID); err != nil {
		return err
	}

	params := map[string]string{"id": policyID}
	return c.call(ctx, "remove_policy", params, nil)
}

// GetPolicies retrieves lifecycle policies.
func (c *UnixClient) GetPolicies(ctx context.Context, prefix string) ([]*LifecyclePolicy, error) {
	// The unix server returns policies as a BARE JSON array, and does not
	// filter by prefix server-side; filter client-side. The array has no count.
	var result []unixLifecyclePolicy
	if err := c.call(ctx, "get_policies", map[string]any{}, &result); err != nil {
		return nil, err
	}

	policies := make([]*LifecyclePolicy, 0, len(result))
	for i := range result {
		// Before the filter: a null entry has no prefix to compare.
		if err := checkPolicyAction(i, result[i].ID, result[i].Action); err != nil {
			return nil, err
		}
		if result[i].AfterDays == nil {
			return nil, fmt.Errorf("%w: lifecycle policy %q without the field after_days", ErrOperationFailed, result[i].ID)
		}
		if prefix != "" && result[i].Prefix != prefix {
			continue
		}
		policies = append(policies, result[i].toModel())
	}

	return policies, nil
}

// ApplyPolicies executes all lifecycle policies.
func (c *UnixClient) ApplyPolicies(ctx context.Context) (*ApplyPoliciesResult, error) {
	var result struct {
		PoliciesCount    int `json:"policies_count"`
		ObjectsProcessed int `json:"objects_processed"`
	}

	if err := c.callFields(ctx, "apply_policies", map[string]any{}, &result, "policies_count", "objects_processed"); err != nil {
		return nil, err
	}

	return &ApplyPoliciesResult{
		Success:          true,
		PoliciesCount:    int32(result.PoliciesCount),
		ObjectsProcessed: int32(result.ObjectsProcessed),
	}, nil
}

// AddReplicationPolicy adds a replication policy.
func (c *UnixClient) AddReplicationPolicy(ctx context.Context, policy *ReplicationPolicy) error {
	if err := validateReplicationPolicy(policy); err != nil {
		return err
	}

	mode := "transparent"
	if policy.ReplicationMode == ReplicationModeOpaque {
		mode = "opaque"
	}

	params := map[string]any{
		"id":               policy.ID,
		"source_prefix":    policy.SourcePrefix,
		"destination_type": policy.DestinationBackend,
		"destination":      policy.DestinationSettings,
		"enabled":          policy.Enabled,
		"replication_mode": mode,
	}

	return c.call(ctx, "add_replication_policy", params, nil)
}

// RemoveReplicationPolicy removes a replication policy.
func (c *UnixClient) RemoveReplicationPolicy(ctx context.Context, policyID string) error {
	if err := validatePolicyID(policyID); err != nil {
		return err
	}

	params := map[string]string{"id": policyID}
	return c.call(ctx, "remove_replication_policy", params, nil)
}

// GetReplicationPolicies retrieves all replication policies.
func (c *UnixClient) GetReplicationPolicies(ctx context.Context) ([]*ReplicationPolicy, error) {
	// Returned as a BARE JSON array (see pkg/server/unix/handlers.go).
	var result []unixReplicationPolicy
	if err := c.call(ctx, "get_replication_policies", map[string]any{}, &result); err != nil {
		return nil, err
	}

	policies := make([]*ReplicationPolicy, len(result))
	for i := range result {
		policies[i] = result[i].toModel()
	}

	return policies, nil
}

// GetReplicationPolicy retrieves a specific replication policy.
func (c *UnixClient) GetReplicationPolicy(ctx context.Context, policyID string) (*ReplicationPolicy, error) {
	if err := validatePolicyID(policyID); err != nil {
		return nil, err
	}

	params := map[string]string{"id": policyID}

	var result unixReplicationPolicy
	if err := c.call(ctx, "get_replication_policy", params, &result); err != nil {
		return nil, err
	}

	return result.toModel(), nil
}

// TriggerReplication triggers replication synchronization.
func (c *UnixClient) TriggerReplication(ctx context.Context, opts *TriggerReplicationOptions) (*SyncResult, error) {
	if opts == nil {
		opts = &TriggerReplicationOptions{}
	}

	// The unix protocol identifies the policy with "id" (see
	// pkg/server/unix/protocol.go ReplicationPolicyIDParams); an empty id
	// triggers all policies.
	params := map[string]any{
		"id": opts.PolicyID,
	}

	var result struct {
		ObjectsSynced    int      `json:"objects_synced"`
		ObjectsFailed    int      `json:"objects_failed"`
		BytesTransferred int64    `json:"bytes_transferred"`
		Errors           []string `json:"errors"`
	}

	if err := c.callFields(ctx, "trigger_replication", params, &result, "objects_synced", "objects_failed", "bytes_transferred"); err != nil {
		return nil, err
	}

	return &SyncResult{
		PolicyID:   opts.PolicyID,
		Synced:     int32(result.ObjectsSynced),
		Failed:     int32(result.ObjectsFailed),
		BytesTotal: result.BytesTransferred,
		Errors:     result.Errors,
	}, nil
}

// GetReplicationStatus retrieves replication status.
func (c *UnixClient) GetReplicationStatus(ctx context.Context, policyID string) (*ReplicationStatus, error) {
	if err := validatePolicyID(policyID); err != nil {
		return nil, err
	}

	params := map[string]string{"id": policyID}

	var result struct {
		PolicyID       string `json:"policy_id"`
		Status         string `json:"status"`
		LastSyncTime   string `json:"last_sync_time"`
		ObjectsSynced  int    `json:"objects_synced"`
		ObjectsPending int    `json:"objects_pending"`
		ObjectsFailed  int    `json:"objects_failed"`
	}

	if err := c.callFields(ctx, "get_replication_status", params, &result, "policy_id", "objects_synced", "objects_failed"); err != nil {
		return nil, err
	}

	status := &ReplicationStatus{
		PolicyID:           result.PolicyID,
		TotalObjectsSynced: int64(result.ObjectsSynced),
		TotalErrors:        int64(result.ObjectsFailed),
	}
	if result.LastSyncTime != "" {
		if t, err := time.Parse(time.RFC3339, result.LastSyncTime); err == nil {
			status.LastSyncTime = t
		}
	}

	return status, nil
}

// Close marks the client closed and closes the connection. Calls that wait for
// their turn or dial fail at once, and later calls fail instead of re-dialling. A
// request that has been sent, or is being sent, still gets its answer: Close waits
// for that call, until it ends or its context or request timeout ends it. A call
// with neither can hold Close for as long as the server does not answer. Idempotent.
func (c *UnixClient) Close() error {
	c.shut()

	// Only the call whose exchange is in progress can still hold the turn for long.
	c.turn <- struct{}{}
	defer c.release()

	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	c.reader = nil
	return err
}

// unixListEntry matches the unix protocol ObjectInfo shape returned by list.
type unixListEntry struct {
	Key          string `json:"key"`
	Size         int64  `json:"size"`
	LastModified string `json:"last_modified"`
	ETag         string `json:"etag"`
}

// UnmarshalJSON decodes a list entry and fails when a field is missing. The server
// leaves out an empty ETag.
func (e *unixListEntry) UnmarshalJSON(raw []byte) error {
	type plain unixListEntry
	return decodeFields(raw, (*plain)(e), "list entry", "key", "size", "last_modified")
}

// unixLifecyclePolicy matches the unix protocol PolicyParams shape returned
// by get_policies.
type unixLifecyclePolicy struct {
	ID               string `json:"id"`
	Prefix           string `json:"prefix"`
	Action           string `json:"action"`
	AfterDays        *int64 `json:"after_days"`
	RetentionSeconds int64  `json:"retention_seconds"`
}

// toModel converts the unix wire representation into the SDK LifecyclePolicy
// type, preferring the exact retention_seconds over the rounded after_days, which
// must not be nil.
func (p *unixLifecyclePolicy) toModel() *LifecyclePolicy {
	retention := p.RetentionSeconds
	if retention == 0 {
		retention = *p.AfterDays * 86400
	}
	return &LifecyclePolicy{
		ID:               p.ID,
		Prefix:           p.Prefix,
		RetentionSeconds: retention,
		Action:           p.Action,
	}
}

// unixReplicationPolicy matches the unix protocol ReplicationPolicyParams
// shape returned by get_replication_policy / get_replication_policies.
type unixReplicationPolicy struct {
	ID              string            `json:"id"`
	SourcePrefix    string            `json:"source_prefix"`
	DestinationType string            `json:"destination_type"`
	Destination     map[string]string `json:"destination"`
	Enabled         bool              `json:"enabled"`
	ReplicationMode string            `json:"replication_mode"`
}

// UnmarshalJSON decodes a replication policy and fails when a field is missing. The
// server sends null for a destination without settings, and no replication mode.
func (p *unixReplicationPolicy) UnmarshalJSON(raw []byte) error {
	type plain unixReplicationPolicy
	return decodeFields(raw, (*plain)(p), "replication policy", "id", "source_prefix", "destination_type", "enabled")
}

// toModel converts the unix wire representation into the SDK ReplicationPolicy type.
func (p *unixReplicationPolicy) toModel() *ReplicationPolicy {
	mode := ReplicationModeTransparent
	if p.ReplicationMode == "opaque" {
		mode = ReplicationModeOpaque
	}
	return &ReplicationPolicy{
		ID:                  p.ID,
		SourcePrefix:        p.SourcePrefix,
		DestinationBackend:  p.DestinationType,
		DestinationSettings: p.Destination,
		Enabled:             p.Enabled,
		ReplicationMode:     mode,
	}
}

// Ensure UnixClient implements Client interface.
var _ Client = (*UnixClient)(nil)
