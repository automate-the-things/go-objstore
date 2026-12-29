// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RESTClient implements the Client interface using REST/HTTP protocol.
type RESTClient struct {
	baseURL    string
	httpClient *http.Client
	config     *ClientConfig
}

// newRESTClient creates a new REST client.
func newRESTClient(config *ClientConfig) (*RESTClient, error) {
	if config == nil {
		return nil, ErrInvalidConfig
	}

	scheme := "http"
	if config.UseTLS {
		scheme = "https"
	}

	baseURL := fmt.Sprintf("%s://%s", scheme, config.Address)

	// Build HTTP transport
	transport := &http.Transport{
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 10,
		IdleConnTimeout:     90 * time.Second,
	}

	// Configure TLS
	if config.UseTLS {
		tlsConfig, err := buildTLSConfig(config)
		if err != nil {
			return nil, fmt.Errorf("failed to build TLS config: %w", err)
		}
		transport.TLSClientConfig = tlsConfig
	}

	// Create HTTP client with timeout
	timeout := 30 * time.Second
	if config.RequestTimeout > 0 {
		timeout = config.RequestTimeout
	}

	httpClient := &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}

	return &RESTClient{
		baseURL:    baseURL,
		httpClient: httpClient,
		config:     config,
	}, nil
}

// Put stores an object.
func (c *RESTClient) Put(ctx context.Context, key string, data []byte, metadata *Metadata) (*PutResult, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/objects/%s", c.baseURL, url.PathEscape(key))

	req, err := http.NewRequestWithContext(ctx, "PUT", url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	// Set metadata headers if provided
	if metadata != nil {
		if metadata.ContentType != "" {
			req.Header.Set("Content-Type", metadata.ContentType)
		}
		if metadata.ContentEncoding != "" {
			req.Header.Set("Content-Encoding", metadata.ContentEncoding)
		}
		// Custom metadata as JSON in header
		if len(metadata.Custom) > 0 {
			customJSON, _ := json.Marshal(metadata.Custom)
			req.Header.Set("X-Object-Metadata", string(customJSON))
		}
	}
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("PUT", resp.StatusCode)
	}

	var result struct {
		Message string                 `json:"message"`
		Data    map[string]interface{} `json:"data,omitempty"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}

	// Try to get ETag from response header first
	etag := resp.Header.Get("ETag")

	// If not in header, check if it's in the response body data
	if etag == "" && result.Data != nil {
		if etagVal, ok := result.Data["etag"].(string); ok {
			etag = etagVal
		}
	}

	return &PutResult{
		Success: true,
		Message: result.Message,
		ETag:    etag,
	}, nil
}

// Get retrieves an object.
func (c *RESTClient) Get(ctx context.Context, key string) (*GetResult, error) {
	if err := validateKey(key); err != nil {
		return nil, err
	}
	url := fmt.Sprintf("%s/objects/%s", c.baseURL, url.PathEscape(key))

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("GET", resp.StatusCode)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	// Parse metadata from headers
	metadata := &Metadata{
		ContentType:     resp.Header.Get("Content-Type"),
		ContentEncoding: resp.Header.Get("Content-Encoding"),
		ETag:            resp.Header.Get("ETag"),
	}

	if contentLength := resp.Header.Get("Content-Length"); contentLength != "" {
		if size, err := strconv.ParseInt(contentLength, 10, 64); err == nil {
			metadata.Size = size
		}
	}

	if lastModified := resp.Header.Get("Last-Modified"); lastModified != "" {
		if t, err := http.ParseTime(lastModified); err == nil {
			metadata.LastModified = t
		}
	}

	// Parse custom metadata from header
	if customMetadata := resp.Header.Get("X-Object-Metadata"); customMetadata != "" {
		var custom map[string]string
		if err := json.Unmarshal([]byte(customMetadata), &custom); err == nil {
			metadata.Custom = custom
		}
	}

	return &GetResult{
		Data:     data,
		Metadata: metadata,
	}, nil
}

// Delete removes an object.
func (c *RESTClient) Delete(ctx context.Context, key string) error {
	url := fmt.Sprintf("%s/objects/%s", c.baseURL, url.PathEscape(key))

	req, err := http.NewRequestWithContext(ctx, "DELETE", url, nil)
	if err != nil {
		return err
	}
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// The server returns 204 No Content; tolerate 200 from older servers.
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return httpStatusError("DELETE", resp.StatusCode)
	}

	return nil
}

// List returns a list of objects.
func (c *RESTClient) List(ctx context.Context, opts *ListOptions) (*ListResult, error) {
	if opts == nil {
		opts = &ListOptions{}
	}

	listURL := fmt.Sprintf("%s/objects", c.baseURL)
	params := url.Values{}

	if opts.Prefix != "" {
		params.Add("prefix", opts.Prefix)
	}
	if opts.Delimiter != "" {
		params.Add("delimiter", opts.Delimiter)
	}
	if opts.MaxResults > 0 {
		params.Add("limit", strconv.Itoa(int(opts.MaxResults)))
	}
	if opts.ContinueFrom != "" {
		params.Add("token", opts.ContinueFrom)
	}

	if len(params) > 0 {
		listURL += "?" + params.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, "GET", listURL, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("LIST", resp.StatusCode)
	}

	var result struct {
		Objects        []restListEntry `json:"objects"`
		CommonPrefixes []string        `json:"common_prefixes,omitempty"`
		NextToken      string          `json:"next_token,omitempty"`
		Truncated      *bool           `json:"truncated"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}
	// An empty page has an empty list of objects.
	if result.Objects == nil {
		return nil, errNoObjectList
	}
	if result.Truncated == nil {
		return nil, errNoCompletionFlag
	}

	objects := make([]*ObjectInfo, len(result.Objects))
	for i, obj := range result.Objects {
		metadata := &Metadata{
			Size: obj.Size,
			ETag: obj.ETag,
		}

		if obj.Modified != "" {
			if t, err := time.Parse(time.RFC3339, obj.Modified); err == nil {
				metadata.LastModified = t
			}
		}

		objects[i] = &ObjectInfo{
			Key:      obj.Key,
			Metadata: metadata,
		}
	}

	return &ListResult{
		Objects:        objects,
		CommonPrefixes: result.CommonPrefixes,
		NextToken:      result.NextToken,
		Truncated:      *result.Truncated,
	}, nil
}

// Exists checks if an object exists.
func (c *RESTClient) Exists(ctx context.Context, key string) (bool, error) {
	url := fmt.Sprintf("%s/objects/%s", c.baseURL, url.PathEscape(key))

	req, err := http.NewRequestWithContext(ctx, "HEAD", url, nil)
	if err != nil {
		return false, err
	}
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}

	if resp.StatusCode != http.StatusOK {
		return false, httpStatusError("HEAD", resp.StatusCode)
	}

	return true, nil
}

// existsAnswer is the answer to an existence check over QUIC, MCP or a Unix socket.
type existsAnswer struct {
	Exists *bool `json:"exists"`
}

// exists returns what the answer says. An answer that says nothing is an error, so
// that no caller takes it for a missing object.
func (a *existsAnswer) exists() (bool, error) {
	if a.Exists == nil {
		return false, fmt.Errorf("%w: existence answer without a value", ErrOperationFailed)
	}
	return *a.Exists, nil
}

// GetMetadata retrieves object metadata via GET /metadata/{key}. A HEAD request
// only tells that the object exists, not that its metadata is missing.
func (c *RESTClient) GetMetadata(ctx context.Context, key string) (*Metadata, error) {
	reqURL := fmt.Sprintf("%s/metadata/%s", c.baseURL, url.PathEscape(key))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("GET metadata", resp.StatusCode)
	}

	return decodeRESTMetadata(resp.Body)
}

// UpdateMetadata updates object metadata via PUT /metadata/{key}.
func (c *RESTClient) UpdateMetadata(ctx context.Context, key string, metadata *Metadata) error {
	reqURL := fmt.Sprintf("%s/metadata/%s", c.baseURL, url.PathEscape(key))

	body, err := json.Marshal(metadataToJSON(metadata))
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, "PUT", reqURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return httpStatusError("UPDATE metadata", resp.StatusCode)
	}

	return nil
}

// Health performs a health check.
func (c *RESTClient) Health(ctx context.Context) (*HealthStatus, error) {
	url := fmt.Sprintf("%s/health", c.baseURL)

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var result struct {
		Status  string `json:"status"`
		Version string `json:"version,omitempty"`
	}

	if err := decodeBodyFields(resp.Body, &result, "health answer", "status"); err != nil {
		return nil, err
	}

	return &HealthStatus{
		Status:  strings.ToUpper(result.Status),
		Message: result.Version,
	}, nil
}

// Archive copies an object to archival storage via POST /archive.
func (c *RESTClient) Archive(ctx context.Context, key string, destinationType string, settings map[string]string) error {
	reqBody := map[string]interface{}{
		"key":                  key,
		"destination_type":     destinationType,
		"destination_settings": settings,
	}

	resp, err := c.doJSON(ctx, "POST", c.baseURL+"/archive", reqBody)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return httpStatusError("ARCHIVE", resp.StatusCode)
	}

	return nil
}

// AddPolicy adds a lifecycle policy via POST /policies.
func (c *RESTClient) AddPolicy(ctx context.Context, policy *LifecyclePolicy) error {
	if policy == nil {
		return ErrInvalidConfig
	}

	reqBody := map[string]interface{}{
		"id":                policy.ID,
		"prefix":            policy.Prefix,
		"retention_seconds": policy.RetentionSeconds,
		"action":            policy.Action,
	}
	if policy.DestinationType != "" {
		reqBody["destination_type"] = policy.DestinationType
	}
	if len(policy.DestinationSettings) > 0 {
		reqBody["destination_settings"] = policy.DestinationSettings
	}

	resp, err := c.doJSON(ctx, "POST", c.baseURL+"/policies", reqBody)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return httpStatusError("ADD policy", resp.StatusCode)
	}

	return nil
}

// RemovePolicy removes a lifecycle policy via DELETE /policies/{id}.
func (c *RESTClient) RemovePolicy(ctx context.Context, policyID string) error {
	reqURL := fmt.Sprintf("%s/policies/%s", c.baseURL, url.PathEscape(policyID))

	resp, err := c.doJSON(ctx, "DELETE", reqURL, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return httpStatusError("REMOVE policy", resp.StatusCode)
	}

	return nil
}

// decodeFields decodes the JSON object raw into dest. A field of names that raw does
// not have, or that is null, is an error: dest would keep the zero value, which
// reads like an answer.
func decodeFields(raw []byte, dest any, what string, names ...string) error {
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(raw, &sent); err != nil {
		return err
	}
	for _, name := range names {
		if value := sent[name]; len(value) == 0 || string(value) == "null" {
			return fmt.Errorf("%w: %s without the field %s", ErrOperationFailed, what, name)
		}
	}
	return json.Unmarshal(raw, dest)
}

// checkOptionalFields reports an error when raw is no JSON object, or when a field of
// names is null in it. A server leaves such a field out when it has no value for it.
func checkOptionalFields(raw []byte, what string, names ...string) error {
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(raw, &sent); err != nil {
		return err
	}
	if sent == nil {
		return fmt.Errorf("%w: %s is null", ErrOperationFailed, what)
	}
	for _, name := range names {
		if string(sent[name]) == "null" {
			return fmt.Errorf("%w: %s with null in the field %s", ErrOperationFailed, what, name)
		}
	}
	return nil
}

// decodeBodyFields is decodeFields for the body of an HTTP answer.
func decodeBodyFields(body io.Reader, dest any, what string, names ...string) error {
	var raw json.RawMessage
	if err := json.NewDecoder(body).Decode(&raw); err != nil {
		return err
	}
	return decodeFields(raw, dest, what, names...)
}

// checkListKey reports an error for entry i of an object list when it has no key, as
// a null entry has none.
func checkListKey(i int, key string) error {
	if key == "" {
		return fmt.Errorf("%w: entry %d of the object list has no key", ErrOperationFailed, i)
	}
	return nil
}

// syncAnswer is the answer to a replication trigger over REST, QUIC or MCP.
type syncAnswer struct {
	Result json.RawMessage `json:"result"`
}

// syncResult returns the result of the answer. An answer without a result, or with a
// result that lacks a field of names, is an error, so that no caller takes it for a
// run that had nothing to do.
func (a *syncAnswer) syncResult(names ...string) (*SyncResult, error) {
	if len(a.Result) == 0 || string(a.Result) == "null" {
		return nil, fmt.Errorf("%w: trigger replication answer without a sync result", ErrOperationFailed)
	}

	return decodeSyncResult(a.Result, names...)
}

// decodeSyncResult returns the sync result that the JSON object raw describes. A result
// that lacks a field of names is an error, and so is a null count: it would read as
// zero, such as a run without failures. A count that raw leaves out is zero, and null
// for the errors is a run without errors.
func decodeSyncResult(raw json.RawMessage, names ...string) (*SyncResult, error) {
	const what = "sync result"
	var sent syncFields
	if err := decodeFields(raw, &sent, what, names...); err != nil {
		return nil, err
	}
	if err := checkOptionalFields(raw, what, "synced", "deleted", "failed", "bytes_total"); err != nil {
		return nil, err
	}
	return sent.result(), nil
}

// syncFields has the fields of a sync result as a server sends them.
type syncFields struct {
	PolicyID   string   `json:"policy_id"`
	Synced     int32    `json:"synced"`
	Deleted    int32    `json:"deleted"`
	Failed     int32    `json:"failed"`
	BytesTotal int64    `json:"bytes_total"`
	Duration   string   `json:"duration"`
	Errors     []string `json:"errors"`
}

// result returns the sync result that the fields describe.
func (f *syncFields) result() *SyncResult {
	result := &SyncResult{
		PolicyID:   f.PolicyID,
		Synced:     f.Synced,
		Deleted:    f.Deleted,
		Failed:     f.Failed,
		BytesTotal: f.BytesTotal,
		Errors:     f.Errors,
	}
	if d, err := time.ParseDuration(f.Duration); err == nil {
		result.DurationMs = d.Milliseconds()
	}
	return result
}

// decodeTriggerData returns the result in the data beside the message of a trigger
// answer. Data where synced is an integer is a sync result, and each of its fields must
// have the right type and no count may be null. The API document allows any other object, also one where synced
// has another meaning: none of its fields is of a result, so the result is empty. An
// error for it would have the caller repeat a run that the server has begun.
func decodeTriggerData(raw json.RawMessage) (*SyncResult, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if !isInteger(fields["synced"]) {
		return &SyncResult{}, nil
	}
	return decodeSyncResult(raw)
}

// isInteger reports whether a field of a JSON object is there and holds a number
// without a fraction or an exponent. The size of the number has no part in it: one that
// no integer type holds is an integer too, and its decode is then an error.
func isInteger(raw json.RawMessage) bool {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return false
	}
	return !bytes.ContainsAny(raw, ".eE")
}

// triggerAnswer is the answer to a replication trigger over REST or QUIC. The API
// document promises only the message, and allows data beside it. The servers of this
// project send the result of the run too.
type triggerAnswer struct {
	syncAnswer
	Success *bool           `json:"success"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// decodeTriggerAnswer returns the result in the answer to a trigger of the policy
// policyID. A success message without a sync result gives a result with that policy and
// no counts, also when it has other data beside it. An answer that reports a failure, or that has neither a result nor a
// message, is an error.
func decodeTriggerAnswer(body io.Reader, policyID string) (*SyncResult, error) {
	var sent triggerAnswer
	if err := json.NewDecoder(body).Decode(&sent); err != nil {
		return nil, err
	}
	if sent.Error != "" || (sent.Success != nil && !*sent.Success) {
		return nil, fmt.Errorf("%w: trigger replication answer reports a failure: %s %s", ErrOperationFailed, sent.Error, sent.Message)
	}
	hasResult := len(sent.Result) > 0 && string(sent.Result) != "null"
	if hasResult || sent.Message == "" {
		return sent.syncResult("policy_id", "synced", "duration")
	}
	result := &SyncResult{}
	if len(sent.Data) > 0 && string(sent.Data) != "null" {
		var err error
		if result, err = decodeTriggerData(sent.Data); err != nil {
			return nil, err
		}
	}
	if result.PolicyID == "" {
		result.PolicyID = policyID
	}
	return result, nil
}

// decodeApplyAnswer returns the result in the answer to a request to apply the
// lifecycle policies over REST or QUIC. Every field of the API document is optional: a
// count that the server does not send is zero. An answer that reports a failure is an
// error, and so is a count that is no number.
func decodeApplyAnswer(body io.Reader) (*ApplyPoliciesResult, error) {
	const what = "apply policies answer"
	var raw json.RawMessage
	if err := json.NewDecoder(body).Decode(&raw); err != nil {
		return nil, err
	}
	if err := checkOptionalFields(raw, what, "policies_count", "objects_processed"); err != nil {
		return nil, err
	}
	var sent struct {
		Success          *bool  `json:"success"`
		Error            string `json:"error"`
		Message          string `json:"message"`
		PoliciesCount    int32  `json:"policies_count"`
		ObjectsProcessed int32  `json:"objects_processed"`
	}
	if err := json.Unmarshal(raw, &sent); err != nil {
		return nil, err
	}
	if sent.Error != "" || (sent.Success != nil && !*sent.Success) {
		return nil, fmt.Errorf("%w: %s reports a failure: %s %s", ErrOperationFailed, what, sent.Error, sent.Message)
	}
	return &ApplyPoliciesResult{
		Success:          true,
		PoliciesCount:    sent.PoliciesCount,
		ObjectsProcessed: sent.ObjectsProcessed,
		Message:          sent.Message,
	}, nil
}

// statusAnswer is the answer to a request for the status of a replication policy over
// REST or QUIC. The API document describes the last run. The servers of this project
// send the totals of every run instead.
type statusAnswer struct {
	PolicyID string `json:"policy_id"`

	Status            string `json:"status"`
	ObjectsReplicated *int64 `json:"objects_replicated"`
	LastRun           string `json:"last_run"`
	Error             string `json:"error"`

	SourceBackend       string `json:"source_backend"`
	DestinationBackend  string `json:"destination_backend"`
	Enabled             bool   `json:"enabled"`
	TotalObjectsSynced  int64  `json:"total_objects_synced"`
	TotalObjectsDeleted int64  `json:"total_objects_deleted"`
	TotalBytesSynced    int64  `json:"total_bytes_synced"`
	TotalErrors         int64  `json:"total_errors"`
	LastSyncTime        string `json:"last_sync_time"`
	AverageSyncDuration string `json:"average_sync_duration"`
	SyncCount           int64  `json:"sync_count"`
}

// tellsLastRun reports whether the answer has a documented field about the last run.
func (a *statusAnswer) tellsLastRun() bool {
	return a.Status != "" || a.ObjectsReplicated != nil || a.LastRun != "" || a.Error != ""
}

// decodeStatusAnswer returns the status in the answer to a request for the policy
// policyID. An answer that tells of the last run needs no other field, and what it says
// of that run never stands in for a total. An answer that does not must name the policy:
// without totals too, it is the status of a policy that has never run.
func decodeStatusAnswer(body io.Reader, policyID string) (*ReplicationStatus, error) {
	const what = "replication status answer"
	var raw json.RawMessage
	if err := json.NewDecoder(body).Decode(&raw); err != nil {
		return nil, err
	}
	if err := checkOptionalFields(raw, what, "status", "objects_replicated",
		"total_objects_synced", "total_objects_deleted", "total_bytes_synced", "total_errors",
		"average_sync_duration", "sync_count"); err != nil {
		return nil, err
	}
	var sent statusAnswer
	if err := json.Unmarshal(raw, &sent); err != nil {
		return nil, err
	}
	if !sent.tellsLastRun() {
		if err := decodeFields(raw, &sent, what, "policy_id"); err != nil {
			return nil, err
		}
	} else if sent.PolicyID == "" {
		sent.PolicyID = policyID
	}

	status := &ReplicationStatus{
		PolicyID:             sent.PolicyID,
		SourceBackend:        sent.SourceBackend,
		DestinationBackend:   sent.DestinationBackend,
		Enabled:              sent.Enabled,
		TotalObjectsSynced:   sent.TotalObjectsSynced,
		TotalObjectsDeleted:  sent.TotalObjectsDeleted,
		TotalBytesSynced:     sent.TotalBytesSynced,
		TotalErrors:          sent.TotalErrors,
		SyncCount:            sent.SyncCount,
		State:                sent.Status,
		LastRunObjectsSynced: sent.ObjectsReplicated,
		LastRunError:         sent.Error,
	}
	if d, err := time.ParseDuration(sent.AverageSyncDuration); err == nil {
		status.AverageSyncDurationMs = d.Milliseconds()
	}
	last := sent.LastSyncTime
	if last == "" {
		last = sent.LastRun
	}
	if t, err := time.Parse(time.RFC3339, last); err == nil {
		status.LastSyncTime = t
	}
	return status, nil
}

// errNoObjectList is the error for a list answer that has no list. Such an answer
// does not say that the page is empty.
var errNoObjectList = fmt.Errorf("%w: list answer without a list of objects", ErrOperationFailed)

// errNoCompletionFlag is the error for a list answer that does not say whether
// more pages follow. Every server sends the flag on every page.
var errNoCompletionFlag = fmt.Errorf("%w: list answer without a completion flag", ErrOperationFailed)

// errNoPolicyList is the error for a policy answer that has no list. Such an answer
// does not say that the server has no policies.
var errNoPolicyList = fmt.Errorf("%w: policy answer without a policy list", ErrOperationFailed)

// policyAnswer is the answer to a request for the lifecycle policies over REST,
// QUIC or MCP.
type policyAnswer struct {
	Count    *int `json:"count"`
	Policies []struct {
		ID               string `json:"id"`
		Prefix           string `json:"prefix"`
		Action           string `json:"action"`
		DestinationType  string `json:"destination_type"`
		RetentionSeconds int64  `json:"retention_seconds"`
	} `json:"policies"`
}

// checkPolicyAction reports an error for entry i of a policy list when it has no
// action, as a null entry has none. Nobody can tell what such a policy does.
func checkPolicyAction(i int, id, action string) error {
	if action == "" {
		return fmt.Errorf("%w: policy %q, entry %d of the policy list, has no action", ErrOperationFailed, id, i)
	}
	return nil
}

// policies returns the policies of the answer. An answer without a list, or with a
// count that does not match the list, is an error, so that no caller takes it for a
// server without policies. So is an entry without an action. The API document makes the
// count optional: a list without one is complete.
func (a *policyAnswer) policies() ([]*LifecyclePolicy, error) {
	if a.Policies == nil {
		return nil, errNoPolicyList
	}
	if a.Count != nil && *a.Count != len(a.Policies) {
		return nil, fmt.Errorf("%w: policy answer with %d policies and a count of %d", ErrOperationFailed, len(a.Policies), *a.Count)
	}

	policies := make([]*LifecyclePolicy, len(a.Policies))
	for i, p := range a.Policies {
		if err := checkPolicyAction(i, p.ID, p.Action); err != nil {
			return nil, err
		}
		policies[i] = &LifecyclePolicy{
			ID:               p.ID,
			Prefix:           p.Prefix,
			RetentionSeconds: p.RetentionSeconds,
			Action:           p.Action,
			DestinationType:  p.DestinationType,
		}
	}
	return policies, nil
}

// GetPolicies retrieves lifecycle policies via GET /policies.
func (c *RESTClient) GetPolicies(ctx context.Context, prefix string) ([]*LifecyclePolicy, error) {
	reqURL := c.baseURL + "/policies"
	if prefix != "" {
		params := url.Values{}
		params.Add("prefix", prefix)
		reqURL += "?" + params.Encode()
	}

	resp, err := c.doJSON(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("GET policies", resp.StatusCode)
	}

	var result policyAnswer
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}

	return result.policies()
}

// ApplyPolicies executes all lifecycle policies via POST /policies/apply.
// A count of the result is zero when the server does not send it.
func (c *RESTClient) ApplyPolicies(ctx context.Context) (*ApplyPoliciesResult, error) {
	resp, err := c.doJSON(ctx, "POST", c.baseURL+"/policies/apply", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("APPLY policies", resp.StatusCode)
	}

	return decodeApplyAnswer(resp.Body)
}

// AddReplicationPolicy adds a replication policy via POST /replication/policies.
func (c *RESTClient) AddReplicationPolicy(ctx context.Context, policy *ReplicationPolicy) error {
	if policy == nil {
		return ErrInvalidConfig
	}

	resp, err := c.doJSON(ctx, "POST", c.baseURL+"/replication/policies", replicationPolicyToJSON(policy))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return httpStatusError("ADD replication policy", resp.StatusCode)
	}

	return nil
}

// RemoveReplicationPolicy removes a replication policy via DELETE /replication/policies/{id}.
func (c *RESTClient) RemoveReplicationPolicy(ctx context.Context, policyID string) error {
	reqURL := fmt.Sprintf("%s/replication/policies/%s", c.baseURL, url.PathEscape(policyID))

	resp, err := c.doJSON(ctx, "DELETE", reqURL, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return httpStatusError("REMOVE replication policy", resp.StatusCode)
	}

	return nil
}

// GetReplicationPolicies retrieves all replication policies via GET /replication/policies.
func (c *RESTClient) GetReplicationPolicies(ctx context.Context) ([]*ReplicationPolicy, error) {
	resp, err := c.doJSON(ctx, "GET", c.baseURL+"/replication/policies", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("GET replication policies", resp.StatusCode)
	}

	var result struct {
		Policies []restReplicationPolicy `json:"policies"`
		Count    *int                    `json:"count"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}

	// The server sends an empty list when it has no policies.
	if result.Policies == nil {
		return nil, errNoPolicyList
	}
	if result.Count != nil && *result.Count != len(result.Policies) {
		return nil, fmt.Errorf("%w: policy answer with %d policies and a count of %d", ErrOperationFailed, len(result.Policies), *result.Count)
	}

	policies := make([]*ReplicationPolicy, len(result.Policies))
	for i := range result.Policies {
		policies[i] = result.Policies[i].toModel()
	}

	return policies, nil
}

// GetReplicationPolicy retrieves a specific replication policy via GET /replication/policies/{id}.
func (c *RESTClient) GetReplicationPolicy(ctx context.Context, policyID string) (*ReplicationPolicy, error) {
	reqURL := fmt.Sprintf("%s/replication/policies/%s", c.baseURL, url.PathEscape(policyID))

	resp, err := c.doJSON(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("GET replication policy", resp.StatusCode)
	}

	var policy restReplicationPolicy
	if err := json.NewDecoder(resp.Body).Decode(&policy); err != nil {
		return nil, err
	}

	return policy.toModel(), nil
}

// TriggerReplication triggers replication synchronization via POST /replication/trigger.
// The counts of the result are zero when the server answers with only a success message.
func (c *RESTClient) TriggerReplication(ctx context.Context, opts *TriggerReplicationOptions) (*SyncResult, error) {
	if opts == nil {
		opts = &TriggerReplicationOptions{}
	}

	reqBody := map[string]interface{}{
		"policy_id":    opts.PolicyID,
		"parallel":     opts.Parallel,
		"worker_count": opts.WorkerCount,
	}

	resp, err := c.doJSON(ctx, "POST", c.baseURL+"/replication/trigger", reqBody)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("TRIGGER replication", resp.StatusCode)
	}

	return decodeTriggerAnswer(resp.Body, opts.PolicyID)
}

// GetReplicationStatus retrieves replication status and metrics via GET /replication/status/{id}.
// An answer in the form of the API document tells only of the last run: its state, number
// of objects and error are in fields of their own, and the totals are zero.
func (c *RESTClient) GetReplicationStatus(ctx context.Context, policyID string) (*ReplicationStatus, error) {
	reqURL := fmt.Sprintf("%s/replication/status/%s", c.baseURL, url.PathEscape(policyID))

	resp, err := c.doJSON(ctx, "GET", reqURL, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, httpStatusError("GET replication status", resp.StatusCode)
	}

	return decodeStatusAnswer(resp.Body, policyID)
}

// Close closes any resources held by the client.
func (c *RESTClient) Close() error {
	// HTTP client doesn't need explicit closing, but we close idle connections
	c.httpClient.CloseIdleConnections()
	return nil
}

// applyAuthHeaders adds Authorization, custom headers, and X-Tenant-ID to req
// when they are configured.
func (c *RESTClient) applyAuthHeaders(req *http.Request) {
	applyAuthHeaders(req, c.config)
}

// doJSON performs an HTTP request with an optional JSON body and returns the response.
// The caller is responsible for closing the response body.
func (c *RESTClient) doJSON(ctx context.Context, method, reqURL string, body interface{}) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.applyAuthHeaders(req)

	return c.httpClient.Do(req)
}

// GetStream retrieves an object as a streaming io.ReadCloser.
// The caller must close the returned reader when done.
func (c *RESTClient) GetStream(ctx context.Context, key string) (io.ReadCloser, *Metadata, error) {
	return httpGetStream(ctx, c.httpClient, c.baseURL, key, c.config, func(header http.Header) *Metadata {
		metadata := &Metadata{
			ContentType:     header.Get("Content-Type"),
			ContentEncoding: header.Get("Content-Encoding"),
			ETag:            header.Get("ETag"),
		}
		if cl := header.Get("Content-Length"); cl != "" {
			if size, err := strconv.ParseInt(cl, 10, 64); err == nil {
				metadata.Size = size
			}
		}
		if lm := header.Get("Last-Modified"); lm != "" {
			if t, err := http.ParseTime(lm); err == nil {
				metadata.LastModified = t
			}
		}
		return metadata
	})
}

// PutStream stores an object from an io.Reader.
// size is the Content-Length hint; pass -1 when unknown.
func (c *RESTClient) PutStream(ctx context.Context, key string, r io.Reader, size int64, metadata *Metadata) (*PutResult, error) {
	// REST carries custom metadata as a JSON object in X-Object-Metadata.
	return httpPutStream(ctx, c.httpClient, c.baseURL, key, r, size, metadata, c.config, func(req *http.Request, custom map[string]string) {
		customJSON, _ := json.Marshal(custom)
		req.Header.Set("X-Object-Metadata", string(customJSON))
	})
}

// metadataToJSON converts a Metadata value into the server's common.Metadata JSON shape.
func metadataToJSON(m *Metadata) map[string]interface{} {
	out := map[string]interface{}{}
	if m == nil {
		return out
	}
	if m.ContentType != "" {
		out["content_type"] = m.ContentType
	}
	if m.ContentEncoding != "" {
		out["content_encoding"] = m.ContentEncoding
	}
	if m.Size != 0 {
		out["size"] = m.Size
	}
	if len(m.Custom) > 0 {
		out["custom"] = m.Custom
	}
	return out
}

// replicationPolicyToJSON converts a ReplicationPolicy into the REST request shape.
func replicationPolicyToJSON(p *ReplicationPolicy) map[string]interface{} {
	out := map[string]interface{}{
		"id":                     p.ID,
		"source_backend":         p.SourceBackend,
		"destination_backend":    p.DestinationBackend,
		"check_interval_seconds": p.CheckIntervalSeconds,
		"enabled":                p.Enabled,
	}
	if len(p.SourceSettings) > 0 {
		out["source_settings"] = p.SourceSettings
	}
	if p.SourcePrefix != "" {
		out["source_prefix"] = p.SourcePrefix
	}
	if len(p.DestinationSettings) > 0 {
		out["destination_settings"] = p.DestinationSettings
	}
	switch p.ReplicationMode {
	case ReplicationModeOpaque:
		out["replication_mode"] = "opaque"
	case ReplicationModeTransparent:
		out["replication_mode"] = "transparent"
	}
	return out
}

// restObjectInfo matches the REST API's ObjectResponse schema.
type restObjectInfo struct {
	Key      string            `json:"key"`
	Size     int64             `json:"size"`
	Modified string            `json:"modified,omitempty"`
	ETag     string            `json:"etag,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// restListEntry is an object in a list answer.
type restListEntry restObjectInfo

// UnmarshalJSON decodes a list entry and fails when it has no key or no size.
func (e *restListEntry) UnmarshalJSON(raw []byte) error {
	return decodeFields(raw, (*restObjectInfo)(e), "list entry", "key", "size")
}

// restReplicationPolicy matches the REST API's ReplicationPolicyResponse schema.
type restReplicationPolicy struct {
	ID                   string            `json:"id"`
	SourceBackend        string            `json:"source_backend"`
	SourceSettings       map[string]string `json:"source_settings,omitempty"`
	SourcePrefix         string            `json:"source_prefix,omitempty"`
	DestinationBackend   string            `json:"destination_backend"`
	DestinationSettings  map[string]string `json:"destination_settings,omitempty"`
	CheckIntervalSeconds int64             `json:"check_interval_seconds"`
	LastSyncTime         string            `json:"last_sync_time,omitempty"`
	Enabled              bool              `json:"enabled"`
	ReplicationMode      string            `json:"replication_mode"`
}

// UnmarshalJSON decodes a replication policy. The API document requires no field of it,
// so one that the server leaves out keeps its zero value. A null policy, as an entry of
// a list can be, and a null ID or backend are errors.
func (p *restReplicationPolicy) UnmarshalJSON(raw []byte) error {
	type plain restReplicationPolicy
	if err := checkOptionalFields(raw, "replication policy", "id", "source_backend", "destination_backend"); err != nil {
		return err
	}
	return json.Unmarshal(raw, (*plain)(p))
}

// toModel converts the wire representation into the SDK ReplicationPolicy type.
func (p *restReplicationPolicy) toModel() *ReplicationPolicy {
	policy := &ReplicationPolicy{
		ID:                   p.ID,
		SourceBackend:        p.SourceBackend,
		SourceSettings:       p.SourceSettings,
		SourcePrefix:         p.SourcePrefix,
		DestinationBackend:   p.DestinationBackend,
		DestinationSettings:  p.DestinationSettings,
		CheckIntervalSeconds: p.CheckIntervalSeconds,
		Enabled:              p.Enabled,
	}
	if p.ReplicationMode == "opaque" {
		policy.ReplicationMode = ReplicationModeOpaque
	}
	if p.LastSyncTime != "" {
		if t, err := time.Parse(time.RFC3339, p.LastSyncTime); err == nil {
			policy.LastSyncTime = t
		}
	}
	return policy
}

// Ensure RESTClient implements Client interface
var _ Client = (*RESTClient)(nil)
