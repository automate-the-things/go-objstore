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

package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/cli"
	"github.com/jeremyhahn/go-objstore/pkg/cli/client"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
	grpcserver "github.com/jeremyhahn/go-objstore/pkg/server/grpc"
	"github.com/jeremyhahn/go-objstore/pkg/server/quic"
	"github.com/jeremyhahn/go-objstore/pkg/server/unix"
)

// openAPIProperty is the part of a schema property that these tests read.
type openAPIProperty struct {
	Ref         string `yaml:"$ref"`
	Type        string `yaml:"type"`
	Description string `yaml:"description"`
	MinLength   int    `yaml:"minLength"`
	Minimum     *int   `yaml:"minimum"`
	Maximum     int64  `yaml:"maximum"`
	Enum        []any  `yaml:"enum"`
	Default     any    `yaml:"default"`
	Example     any    `yaml:"example"`
	Items       struct {
		Type string `yaml:"type"`
	} `yaml:"items"`
}

type openAPISchema struct {
	Description string                     `yaml:"description"`
	Required    []string                   `yaml:"required"`
	Properties  map[string]openAPIProperty `yaml:"properties"`
}

func openAPISchemaNamed(t *testing.T, name string) openAPISchema {
	t.Helper()
	raw, err := os.ReadFile("../../../api/openapi/objstore.yaml")
	require.NoError(t, err)
	var doc struct {
		Components struct {
			Schemas map[string]openAPISchema `yaml:"schemas"`
		} `yaml:"components"`
	}
	require.NoError(t, binding.YAML.BindBody(raw, &doc))
	schema, ok := doc.Components.Schemas[name]
	require.True(t, ok, "schema %s is missing", name)
	return schema
}

func postReplicationPolicy(t *testing.T, body map[string]any) int {
	t.Helper()
	return postReplicationPolicyTo(t, NewMockStorageWithReplication(), body)
}

func postReplicationPolicyTo(t *testing.T, storage *MockStorageWithReplication, body map[string]any) int {
	t.Helper()
	router, _ := setupTestRouter(t, storage)
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/replication/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

// TestReplicationPolicySchema_MatchesRequest compares the published schema
// with the type the handler decodes: the same fields, the same required ones.
func TestReplicationPolicySchema_MatchesRequest(t *testing.T) {
	schema := openAPISchemaNamed(t, "ReplicationPolicyRequest")

	var fields, required []string
	typ := reflect.TypeFor[AddReplicationPolicyRequest]()
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		fields = append(fields, name)
		if typ.Field(i).Tag.Get("binding") == "required" {
			required = append(required, name)
		}
	}
	var properties []string
	for name := range schema.Properties {
		properties = append(properties, name)
	}
	assert.ElementsMatch(t, fields, properties)
	assert.ElementsMatch(t, required, schema.Required)
	// The handler reads a missing "enabled" as false.
	assert.Equal(t, false, schema.Properties["enabled"].Default)
}

// TestReplicationPolicySchema_RequiredFieldsAreAccepted sends what a client
// generated from the schema sends: the required fields alone are accepted, and
// a request that breaks one of the published constraints answers 400.
func TestReplicationPolicySchema_RequiredFieldsAreAccepted(t *testing.T) {
	schema := openAPISchemaNamed(t, "ReplicationPolicyRequest")
	valid := func() map[string]any {
		body := map[string]any{}
		for _, name := range schema.Required {
			body[name] = schema.Properties[name].Example
		}
		return body
	}
	assert.Equal(t, http.StatusCreated, postReplicationPolicy(t, valid()))

	for _, name := range schema.Required {
		body := valid()
		delete(body, name)
		assert.Equal(t, http.StatusBadRequest, postReplicationPolicy(t, body), "without %s", name)

		property := schema.Properties[name]
		body = valid()
		if property.Type == "integer" {
			require.NotNil(t, property.Minimum, "minimum of %s", name)
			assert.Equal(t, 1, *property.Minimum, "minimum of %s", name)
			body[name] = *property.Minimum - 1
		} else {
			assert.Equal(t, 1, property.MinLength, "minLength of %s", name)
			body[name] = ""
		}
		assert.Equal(t, http.StatusBadRequest, postReplicationPolicy(t, body), "with an empty or zero %s", name)
	}
}

// TestReplicationPolicySchema_IntervalMaximum holds the published maximum at
// the last whole second a time.Duration can carry, and stores a policy with it.
func TestReplicationPolicySchema_IntervalMaximum(t *testing.T) {
	maximum := openAPISchemaNamed(t, "ReplicationPolicyRequest").Properties["check_interval_seconds"].Maximum
	require.Equal(t, int64(math.MaxInt64/time.Second), maximum)

	storage := NewMockStorageWithReplication()
	require.Equal(t, http.StatusCreated, postReplicationPolicyTo(t, storage, map[string]any{
		"id":                     "longest-interval",
		"source_backend":         "local",
		"destination_backend":    "s3",
		"check_interval_seconds": maximum,
	}))
	stored := storage.replicationMgr.policies["longest-interval"].CheckInterval
	assert.Equal(t, time.Duration(maximum)*time.Second, stored)
	assert.Positive(t, stored)
}

// TestReplicationPolicySchema_IntervalAboveMaximum shows why the schema names
// the maximum as a limit for the client: the server accepts one second more
// and stores a negative interval.
func TestReplicationPolicySchema_IntervalAboveMaximum(t *testing.T) {
	interval := openAPISchemaNamed(t, "ReplicationPolicyRequest").Properties["check_interval_seconds"]
	assert.Contains(t, interval.Description, "the client must keep to it")
	assert.Contains(t, interval.Description, "refuses zero and negative values only")
	assert.Contains(t, interval.Description, "stores a different interval, which can be negative")

	storage := NewMockStorageWithReplication()
	require.Equal(t, http.StatusCreated, postReplicationPolicyTo(t, storage, map[string]any{
		"id":                     "above-maximum",
		"source_backend":         "local",
		"destination_backend":    "s3",
		"check_interval_seconds": interval.Maximum + 1,
	}))
	assert.Negative(t, storage.replicationMgr.policies["above-maximum"].CheckInterval)

	maximum := strconv.FormatInt(interval.Maximum, 10)
	guide, err := os.ReadFile("../../../docs/servers/api.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "from 1 through "+maximum+". The client must check the upper bound")
	guide, err = os.ReadFile("../../../docs/replication/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "The largest safe value is "+maximum+" seconds; the client must keep to it")
}

// assertMatchesSchema compares a decoded JSON object that has every field set
// with the named schema: the same fields, each of the published type. It
// follows references, so the encryption layers are compared as well.
func assertMatchesSchema(t *testing.T, name string, object map[string]any) {
	t.Helper()
	schema := openAPISchemaNamed(t, name)
	assert.ElementsMatch(t, slices.Collect(maps.Keys(object)), slices.Collect(maps.Keys(schema.Properties)), "fields of %s", name)
	for field, value := range object {
		property := schema.Properties[field]
		if ref, ok := strings.CutPrefix(property.Ref, "#/components/schemas/"); ok {
			nested, isObject := value.(map[string]any)
			require.True(t, isObject, "%s.%s is not an object", name, field)
			assertMatchesSchema(t, ref, nested)
			continue
		}
		var want string
		switch value.(type) {
		case string:
			want = "string"
		case bool:
			want = "boolean"
		case float64:
			want = "integer"
		case map[string]any:
			want = "object"
		case []any:
			want = "array"
		}
		assert.Equal(t, want, property.Type, "type of %s.%s", name, field)
	}
}

// TestReplicationPolicyResponseSchema_MatchesResponse compares the published
// schema with what both read handlers send for a policy that has every field.
func TestReplicationPolicyResponseSchema_MatchesResponse(t *testing.T) {
	layer := &common.EncryptionConfig{Enabled: true, Provider: "custom", DefaultKey: "key-1"}
	storage := NewMockStorageWithReplication()
	storage.replicationMgr.policies["full"] = common.ReplicationPolicy{
		ID:                  "full",
		SourceBackend:       "local",
		SourceSettings:      map[string]string{"path": "/data"},
		SourcePrefix:        "data/",
		DestinationBackend:  "s3",
		DestinationSettings: map[string]string{"bucket": "backup"},
		CheckInterval:       5 * time.Minute,
		LastSyncTime:        time.Date(2025, 11, 5, 10, 0, 0, 0, time.UTC),
		Enabled:             true,
		ReplicationMode:     common.ReplicationModeTransparent,
		Encryption:          &common.EncryptionPolicy{Backend: layer, Source: layer, Destination: layer},
	}
	router, _ := setupTestRouter(t, storage)
	get := func(path string, into any) {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, http.NoBody))
		require.Equal(t, http.StatusOK, w.Code, path)
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), into), path)
	}

	var one map[string]any
	get("/api/v1/replication/policies/full", &one)
	assertMatchesSchema(t, "ReplicationPolicyResponse", one)

	var list struct {
		Policies []map[string]any `json:"policies"`
	}
	get("/api/v1/replication/policies", &list)
	require.Len(t, list.Policies, 1)
	assertMatchesSchema(t, "ReplicationPolicyResponse", list.Policies[0])

	// A field added to the Go type must be set above, or omitempty hides it.
	assert.Len(t, one, reflect.TypeFor[ReplicationPolicyResponse]().NumField())
}

// TestReplicationPolicyResponseSchema_UnixPolicyMode adds a policy through the
// Unix socket handler, which sets no mode, and reads it over REST: the value is
// empty, which the response schema describes.
func TestReplicationPolicyResponseSchema_UnixPolicyMode(t *testing.T) {
	router, _ := setupTestRouter(t, NewMockStorageWithReplication())
	params, err := json.Marshal(unix.ReplicationPolicyParams{
		ID:              "from-unix",
		DestinationType: "local",
		Destination:     map[string]string{"path": "/backup"},
		Schedule:        "5m",
		Enabled:         true,
	})
	require.NoError(t, err)
	added := unix.NewHandler("", adapters.NewNoOpLogger(), nil, nil).Handle(t.Context(), &unix.Request{
		Method: unix.MethodAddReplPolicy,
		Params: params,
	})
	require.Nil(t, added.Error)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/replication/policies/from-unix", http.NoBody))
	require.Equal(t, http.StatusOK, w.Code)
	var policy map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &policy))

	mode, ok := policy["replication_mode"]
	require.True(t, ok, "the response has no replication_mode")
	assert.Equal(t, "", mode)
	assert.Contains(t, openAPISchemaNamed(t, "ReplicationPolicyResponse").Properties["replication_mode"].Description, "The value is empty for a policy that was added over the Unix socket")
}

// TestReplicationPolicyResponseSchema_UnsupportedMode reads a stored policy
// whose mode is neither known value, as a policy file can hold it. REST answers
// the string as it is, so the response schema must not close the set of values.
func TestReplicationPolicyResponseSchema_UnsupportedMode(t *testing.T) {
	const mode = "mirror"
	storage := NewMockStorageWithReplication()
	storage.replicationMgr.policies["other"] = common.ReplicationPolicy{ID: "other", ReplicationMode: mode}
	assert.Equal(t, mode, readReplicationPolicy(t, storage, "other")["replication_mode"])

	property := openAPISchemaNamed(t, "ReplicationPolicyResponse").Properties["replication_mode"]
	assert.Equal(t, "string", property.Type)
	assert.Empty(t, property.Enum)
	for _, known := range []common.ReplicationMode{common.ReplicationModeTransparent, common.ReplicationModeOpaque} {
		assert.Contains(t, property.Description, strconv.Quote(string(known)))
	}

	// A request with the same mode is refused.
	assert.Equal(t, http.StatusBadRequest, postReplicationPolicy(t, map[string]any{
		"id":                     "other",
		"source_backend":         "local",
		"destination_backend":    "s3",
		"check_interval_seconds": 300,
		"replication_mode":       mode,
	}))
}

// triggerRecorder records which sync a trigger starts.
// openAPIReplySchema names the schema of the 200 reply of an operation.
func openAPIReplySchema(t *testing.T, path, method string) string {
	t.Helper()
	raw, err := os.ReadFile("../../../api/openapi/objstore.yaml")
	require.NoError(t, err)
	type operation struct {
		Responses map[string]struct {
			Content map[string]struct {
				Schema openAPIProperty `yaml:"schema"`
			} `yaml:"content"`
		} `yaml:"responses"`
	}
	var doc struct {
		Paths map[string]struct {
			Get  operation `yaml:"get"`
			Post operation `yaml:"post"`
		} `yaml:"paths"`
	}
	require.NoError(t, binding.YAML.BindBody(raw, &doc))
	op := doc.Paths[path].Get
	if method == http.MethodPost {
		op = doc.Paths[path].Post
	}
	name, ok := strings.CutPrefix(op.Responses["200"].Content["application/json"].Schema.Ref, "#/components/schemas/")
	require.True(t, ok, "%s %s has no reply schema", method, path)
	return name
}

// replicationReply sends a request without a body and decodes the 200 reply.
func replicationReply(t *testing.T, storage *MockStorageWithReplication, method, path string) map[string]any {
	t.Helper()
	router, _ := setupTestRouter(t, storage)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(method, path, http.NoBody))
	require.Equal(t, http.StatusOK, w.Code)
	var reply map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
	return reply
}

// TestReplicationTriggerResponseSchema_FailedObject compares the published
// reply of a trigger with what the server sends for a sync with a failed
// object, and the required fields with the reply of a sync without one.
func TestReplicationTriggerResponseSchema_FailedObject(t *testing.T) {
	const path = "/api/v1/replication/trigger?policy_id=to-dr"
	name := openAPIReplySchema(t, "/replication/trigger", http.MethodPost)
	storage := NewMockStorageWithReplication()
	storage.replicationMgr.policies["to-dr"] = common.ReplicationPolicy{ID: "to-dr"}
	storage.replicationMgr.syncPolicyResult = &common.SyncResult{
		PolicyID:   "to-dr",
		Synced:     2,
		Failed:     1,
		BytesTotal: 10,
		Duration:   time.Second,
		Errors:     []string{"data/report.csv: access denied"},
	}
	reply := replicationReply(t, storage, http.MethodPost, path)
	assertMatchesSchema(t, name, reply)
	result, ok := reply["result"].(map[string]any)
	require.True(t, ok)
	assert.EqualValues(t, 1, result["failed"])
	assert.Equal(t, []any{"data/report.csv: access denied"}, result["errors"])
	resultSchema := openAPISchemaNamed(t, "SyncResultResponse")
	assert.Equal(t, "string", resultSchema.Properties["errors"].Items.Type)

	storage.replicationMgr.syncPolicyResult = &common.SyncResult{}
	reply = replicationReply(t, storage, http.MethodPost, path)
	assert.ElementsMatch(t, openAPISchemaNamed(t, name).Required, slices.Collect(maps.Keys(reply)))
	result, ok = reply["result"].(map[string]any)
	require.True(t, ok)
	assert.ElementsMatch(t, resultSchema.Required, slices.Collect(maps.Keys(result)))
}

// TestReplicationStatusResponseSchema_MatchesResponse compares the published
// status with what the server sends for a policy that ran, and the required
// fields with the status of one that did not.
func TestReplicationStatusResponseSchema_MatchesResponse(t *testing.T) {
	name := openAPIReplySchema(t, "/replication/status/{id}", http.MethodGet)
	storage := NewMockStorageWithReplication()
	storage.replicationMgr.replicationStatuses["ran"] = &replication.ReplicationStatus{
		PolicyID:     "ran",
		TotalErrors:  3,
		LastSyncTime: time.Date(2025, 11, 5, 10, 0, 0, 0, time.UTC),
		SyncCount:    1,
	}
	storage.replicationMgr.replicationStatuses["new"] = &replication.ReplicationStatus{PolicyID: "new"}

	reply := replicationReply(t, storage, http.MethodGet, "/api/v1/replication/status/ran")
	assertMatchesSchema(t, name, reply)
	assert.EqualValues(t, 3, reply["total_errors"])

	reply = replicationReply(t, storage, http.MethodGet, "/api/v1/replication/status/new")
	assert.ElementsMatch(t, openAPISchemaNamed(t, name).Required, slices.Collect(maps.Keys(reply)))
}

type triggerRecorder struct {
	common.ReplicationManager
	calls []string
}

func (r *triggerRecorder) SyncAll(context.Context) (*common.SyncResult, error) {
	r.calls = append(r.calls, "all")
	return &common.SyncResult{}, nil
}

func (r *triggerRecorder) SyncPolicy(_ context.Context, id string) (*common.SyncResult, error) {
	r.calls = append(r.calls, id)
	return &common.SyncResult{}, nil
}

func (r *triggerRecorder) SyncPolicyParallel(_ context.Context, id string, workers int) (*common.SyncResult, error) {
	r.calls = append(r.calls, id+" with "+strconv.Itoa(workers)+" workers")
	return &common.SyncResult{}, nil
}

type triggerStorage struct {
	*MockStorageWithReplication
	recorder *triggerRecorder
}

func (s *triggerStorage) GetReplicationManager() (common.ReplicationManager, error) {
	return s.recorder, nil
}

// TestReplicationTrigger_PolicySelection sends the triggers that the guide and
// the API reference describe, and records which policies they run.
func TestReplicationTrigger_PolicySelection(t *testing.T) {
	for name, tt := range map[string]struct{ query, body, want string }{
		"nothing":                             {"", "", "all"},
		"empty body ID":                       {"", `{"policy_id": ""}`, "all"},
		"query only":                          {"?policy_id=from-query", "", "from-query"},
		"body only":                           {"", `{"policy_id": "from-body"}`, "from-body"},
		"body before query":                   {"?policy_id=from-query", `{"policy_id": "from-body"}`, "from-body"},
		"invalid JSON":                        {"", `{"policy_id": "from-body"`, "all"},
		"invalid JSON with query":             {"?policy_id=from-query", `{"policy_id": "from-body"`, "from-query"},
		"trailing data":                       {"?policy_id=from-query", `{"policy_id": "from-body"} trailing`, "from-body"},
		"trailing data without a body ID":     {"?policy_id=from-query", `{} trailing`, "from-query"},
		"wrong type of another field":         {"?policy_id=from-query", `{"policy_id": "to-dr", "parallel": "yes"}`, "to-dr"},
		"wrong type of the field before it":   {"", `{"parallel": "yes", "policy_id": "to-dr"}`, "to-dr"},
		"wrong type of the policy ID":         {"?policy_id=from-query", `{"policy_id": 5}`, "from-query"},
		"wrong type of the only policy ID":    {"", `{"policy_id": 5}`, "all"},
		"parallel sync as the guide shows it": {"", `{"policy_id": "to-dr", "parallel": true, "worker_count": 8}`, "to-dr with 8 workers"},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := &triggerRecorder{}
			router, _ := setupTestRouter(t, &triggerStorage{NewMockStorageWithReplication(), recorder})
			req := httptest.NewRequest(http.MethodPost, "/api/v1/replication/trigger"+tt.query, strings.NewReader(tt.body))
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Equal(t, []string{tt.want}, recorder.calls)
		})
	}

	guide, err := os.ReadFile("../../../docs/replication/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "It runs every enabled policy only when both are empty.")
	assert.Contains(t, string(guide), "`{\"policy_id\": \"to-dr\", \"parallel\": \"yes\"}` runs `to-dr`, one object at a time")
	assert.NotContains(t, string(guide), "So does a trigger whose JSON body cannot be parsed")
	assert.Contains(t, string(guide), "`{\"policy_id\": \"to-dr\"} trailing` runs `to-dr`, also when the query parameter names another policy")
	assert.NotContains(t, string(guide), "A body that is not valid JSON gives no value")

	raw, err := os.ReadFile("../../../api/openapi/objstore.yaml")
	require.NoError(t, err)
	reference := strings.Join(strings.Fields(string(raw)), " ")
	assert.Contains(t, reference, "policy_id of a complete object selects the policy even when trailing data makes the body invalid JSON")
	assert.NotContains(t, reference, "a body that is not valid JSON counts as empty")
}

// TestReplicationTriggerSchema_MatchesRequest compares the published body of a
// trigger with the type the handler decodes, which requires no field.
func TestReplicationTriggerSchema_MatchesRequest(t *testing.T) {
	schema := openAPISchemaNamed(t, "TriggerReplicationRequest")
	var fields []string
	typ := reflect.TypeFor[TriggerReplicationRequest]()
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		fields = append(fields, name)
	}
	assert.ElementsMatch(t, fields, slices.Collect(maps.Keys(schema.Properties)))
	assert.Empty(t, schema.Required)
}

// TestReplicationPolicySchema_ModesAreAccepted posts every published mode and
// reads it back: the empty one is stored as "transparent".
func TestReplicationPolicySchema_ModesAreAccepted(t *testing.T) {
	property := openAPISchemaNamed(t, "ReplicationPolicyRequest").Properties["replication_mode"]
	assert.ElementsMatch(t, []any{"transparent", "opaque", ""}, property.Enum)
	assert.Contains(t, property.Description, "stores an empty value as transparent")

	for _, mode := range property.Enum {
		storage := NewMockStorageWithReplication()
		require.Equal(t, http.StatusCreated, postReplicationPolicyTo(t, storage, map[string]any{
			"id":                     "mode",
			"source_backend":         "local",
			"destination_backend":    "s3",
			"check_interval_seconds": 300,
			"replication_mode":       mode,
		}), "mode %q", mode)
		want := mode
		if mode == "" {
			want = "transparent"
		}
		assert.Equal(t, want, readReplicationPolicy(t, storage, "mode")["replication_mode"], "mode %q", mode)
	}
}

// readReplicationPolicy returns a policy as the REST API answers it.
func readReplicationPolicy(t *testing.T, storage *MockStorageWithReplication, id string) map[string]any {
	t.Helper()
	router, _ := setupTestRouter(t, storage)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/replication/policies/"+id, http.NoBody))
	require.Equal(t, http.StatusOK, w.Code)
	var policy map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &policy))
	return policy
}

// TestReplicationPolicyResponseSchema_LastSyncTime reads two policies that
// never ran: REST answers the timestamp stored in one, and leaves it out of the
// other, where it is zero.
func TestReplicationPolicyResponseSchema_LastSyncTime(t *testing.T) {
	description := openAPISchemaNamed(t, "ReplicationPolicyResponse").Properties["last_sync_time"].Description
	assert.Contains(t, description, "timestamp stored in the policy; absent when it is zero")
	assert.Contains(t, description, "does not prove that a sync ran")

	storage := NewMockStorageWithReplication()
	storage.replicationMgr.policies["set"] = common.ReplicationPolicy{
		ID:           "set",
		LastSyncTime: time.Date(2025, 11, 5, 10, 0, 0, 0, time.UTC),
	}
	storage.replicationMgr.policies["zero"] = common.ReplicationPolicy{ID: "zero"}
	assert.Equal(t, "2025-11-05T10:00:00Z", readReplicationPolicy(t, storage, "set")["last_sync_time"])
	assert.NotContains(t, readReplicationPolicy(t, storage, "zero"), "last_sync_time")
}

// TestReplicationPolicyResponseSchema_RequiredFields reads a policy without any
// value over both read handlers: the fields that remain in the replies are the
// ones a client can rely on, and the schema requires exactly these.
func TestReplicationPolicyResponseSchema_RequiredFields(t *testing.T) {
	required := openAPISchemaNamed(t, "ReplicationPolicyResponse").Required
	assert.ElementsMatch(t, []string{
		"id", "source_backend", "destination_backend", "check_interval_seconds", "enabled", "replication_mode",
	}, required)

	storage := NewMockStorageWithReplication()
	storage.replicationMgr.policies["zero"] = common.ReplicationPolicy{}
	assert.ElementsMatch(t, required, slices.Collect(maps.Keys(readReplicationPolicy(t, storage, "zero"))))

	policies, ok := replicationReply(t, storage, http.MethodGet, "/api/v1/replication/policies")["policies"].([]any)
	require.True(t, ok)
	require.Len(t, policies, 1)
	listed, ok := policies[0].(map[string]any)
	require.True(t, ok)
	assert.ElementsMatch(t, required, slices.Collect(maps.Keys(listed)))
}

// TestReplicationEncryptionSchema_NamesEncrypterFactory holds the condition of
// the encryption block in the API reference: a server accepts the block, but
// only an encrypter factory set by a Go application makes it encrypt. What a
// layer without a factory does is shown in pkg/replication by
// TestSyncObject_LayersWithoutFactory, and which backends store the two keys in
// pkg/s3, pkg/gcs and pkg/azure by their PutWithMetadata_EncryptionKeys tests.
func TestReplicationEncryptionSchema_NamesEncrypterFactory(t *testing.T) {
	policy := openAPISchemaNamed(t, "ReplicationEncryptionPolicy")
	assert.Contains(t, policy.Description, "only in a Go application that sets an encrypter factory")
	assert.Contains(t, policy.Description, "server binaries do not set factories")
	assert.Contains(t, policy.Description, "leaves the bytes of the objects unchanged")
	assert.Contains(t, policy.Description, `On a local or s3 destination, the destination layer, in transparent mode, sets encryption_algorithm to "none" and encryption_key_id to an empty value`)
	assert.Contains(t, policy.Description, "A gcs or azure destination stores no custom metadata with a copy, so the copy has neither key")
	assert.Contains(t, policy.Description, "replaces the values copied from the source")

	layer := openAPISchemaNamed(t, "ReplicationEncryptionConfig")
	assert.Contains(t, layer.Description, "the factory chooses the key")
	assert.Contains(t, layer.Properties["default_key"].Description, "the encrypter factory chooses the key")
}

// TestReplicationEncryption_SDKGuidesNameTheMetadataChange holds the same
// condition in the SDK guides that describe the encryption block.
func TestReplicationEncryption_SDKGuidesNameTheMetadataChange(t *testing.T) {
	for _, sdk := range []string{"python", "typescript"} {
		raw, err := os.ReadFile("../../../api/sdks/" + sdk + "/README.md")
		require.NoError(t, err)
		guide := string(raw)
		assert.Contains(t, guide, "On a `local` or `s3` destination, the destination layer, in `transparent` mode, replaces the copied `encryption_algorithm` with `none` and the copied `encryption_key_id` with an empty value", sdk)
		assert.Contains(t, guide, "A `gcs` or `azure` destination stores no custom metadata with a copy", sdk)
		assert.NotContains(t, guide, "store it without applying it", sdk)
	}
	raw, err := os.ReadFile("../../../docs/replication/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(raw), "to an empty value on a `local` or `s3` destination")
	assert.Contains(t, string(raw), "A `gcs` or `azure` destination stores no custom metadata with a copy")
}

// TestRetentionDays_GuidesNameTheRange adds policies through the CLI command:
// the last number of days the guides allow is stored as it is, and one day more
// is stored as a negative retention.
func TestRetentionDays_GuidesNameTheRange(t *testing.T) {
	const day = 24 * time.Hour
	last := int64(math.MaxInt64 / day)
	for _, path := range []string{"../../../docs/cli/cli.md", "../../../docs/lifecycle/user.md"} {
		guide, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(guide), "`<retention-days>` is a whole number from 1 through "+strconv.FormatInt(last, 10)+".")
	}

	stored := func(days int64) time.Duration {
		storage := memory.New()
		ctx := &cli.CommandContext{Storage: storage}
		require.NoError(t, ctx.AddPolicyCommand("range", "logs/", strconv.FormatInt(days, 10), "delete"))
		policies, err := storage.GetPolicies()
		require.NoError(t, err)
		require.Len(t, policies, 1)
		return policies[0].Retention
	}
	assert.Equal(t, time.Duration(last)*day, stored(last))
	assert.Negative(t, stored(last+1))
}

// TestRetentionDays_AboveTheRange adds policies with more days than the
// retention can hold, in local mode and over each transport of the CLI, and
// compares what the store then has with the table of the CLI page.
func TestRetentionDays_AboveTheRange(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/cli/cli.md")
	require.NoError(t, err)
	page := string(raw)
	assert.Contains(t, page, "| `policy add` | 106752 days | 213504 days |")
	assert.Contains(t, page, "The CLI has no setting for the path of a Unix socket")
	_, err = client.NewClient(&client.Config{ServerURL: "127.0.0.1:1", Protocol: "unix"})
	require.ErrorIs(t, err, client.ErrUnixSocketRequired)

	local := "| Local mode, `grpc` | accepted, stored as a negative retention | accepted, stored as 25 minutes |"
	for name, tt := range map[string]struct {
		row              string
		negative, refuse bool
		short            time.Duration
	}{
		"local": {row: local, negative: true, short: 25 * time.Minute},
		"grpc":  {row: local, negative: true, short: 25 * time.Minute},
		"quic":  {row: "| `quic` | refused with `400` | accepted, stored as 25 minutes |", refuse: true, short: 25 * time.Minute},
		"rest":  {row: "| `rest` | accepted, stored as 0 | accepted, stored as 0 |"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Contains(t, page, tt.row)
			storage := memory.New()
			ctx := &cli.CommandContext{Storage: storage}
			if name != "local" {
				ctx = &cli.CommandContext{Client: policyClient(t, name, storage)}
			}
			retention := func(id string) time.Duration {
				policies, err := storage.GetPolicies()
				require.NoError(t, err)
				for _, policy := range policies {
					if policy.ID == id {
						return policy.Retention
					}
				}
				require.Fail(t, "the store has no policy "+id)
				return 0
			}

			err := ctx.AddPolicyCommand("negative", "logs/", "106752", "delete")
			if tt.refuse {
				require.ErrorContains(t, err, "400")
				policies, err := storage.GetPolicies()
				require.NoError(t, err)
				assert.Empty(t, policies)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.negative, retention("negative") < 0)
				if !tt.negative {
					assert.Zero(t, retention("negative"))
				}
			}

			require.NoError(t, ctx.AddPolicyCommand("short", "logs/", "213504", "delete"))
			assert.Equal(t, tt.short, retention("short").Truncate(time.Minute))
		})
	}
}

// policyClient starts a server for the storage and returns a CLI client of the
// protocol that is connected to it.
func policyClient(t *testing.T, protocol string, storage common.Storage) client.Client {
	t.Helper()
	router, _ := setupTestRouter(t, storage)
	config := &client.Config{Protocol: protocol}
	switch protocol {
	case "rest":
		server := httptest.NewServer(router)
		t.Cleanup(server.Close)
		config.ServerURL = server.URL
	case "grpc":
		handler, err := grpcserver.NewServer()
		require.NoError(t, err)
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		server := grpc.NewServer()
		objstorepb.RegisterObjectStoreServer(server, handler)
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(server.Stop)
		config.ServerURL = listener.Addr().String()
	case "quic":
		cert, err := quic.GenerateSelfSignedCert()
		require.NoError(t, err)
		server, err := quic.New(quic.DefaultOptions().WithAddr("127.0.0.1:0").WithTLSConfig(cert).WithLogger(adapters.NewNoOpLogger()))
		require.NoError(t, err)
		require.NoError(t, server.Start())
		t.Cleanup(func() { _ = server.Stop(context.Background()) })
		config.ServerURL = "https://" + server.Addr().String()
		config.InsecureSkipVerify = true
	}
	remote, err := client.NewClient(config)
	require.NoError(t, err)
	t.Cleanup(func() { _ = remote.Close() })
	return remote
}

// addPolicyOverREST adds a lifecycle policy with the given retention, or without
// the field when it is nil, and returns the retention that the server stored.
func addPolicyOverREST(t *testing.T, retention any) time.Duration {
	t.Helper()
	body := map[string]any{"id": "range", "prefix": "logs/", "action": "delete"}
	if retention != nil {
		body["retention_seconds"] = retention
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	storage := memory.New()
	router, _ := setupTestRouter(t, storage)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/policies", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code)
	policies, err := storage.GetPolicies()
	require.NoError(t, err)
	require.Len(t, policies, 1)
	return policies[0].Retention
}

// TestPolicySchema_RetentionSeconds holds the published limits of a lifecycle
// policy's age at what the handler does: a missing age is stored as zero, the
// maximum as it is, and one second more as a negative age.
func TestPolicySchema_RetentionSeconds(t *testing.T) {
	schema := openAPISchemaNamed(t, "PolicyRequest")
	retention := schema.Properties["retention_seconds"]
	assert.ElementsMatch(t, []string{"id", "action"}, schema.Required)
	assert.EqualValues(t, 0, retention.Default)
	require.NotNil(t, retention.Minimum, "the schema publishes no minimum")
	assert.Zero(t, *retention.Minimum)
	require.Equal(t, int64(math.MaxInt64/time.Second), retention.Maximum)

	assert.Zero(t, addPolicyOverREST(t, nil))
	assert.Equal(t, time.Duration(retention.Maximum)*time.Second, addPolicyOverREST(t, retention.Maximum))
	assert.Negative(t, addPolicyOverREST(t, retention.Maximum+1))

	guide, err := os.ReadFile("../../../docs/lifecycle/user.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "The largest safe `retention_seconds` is "+strconv.FormatInt(retention.Maximum, 10)+". Callers must not send more")
}

// unlistedMetadataStorage lists objects without their metadata.
type unlistedMetadataStorage struct{ common.Storage }

func (s unlistedMetadataStorage) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	result, err := s.Storage.ListWithOptions(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, object := range result.Objects {
		object.Metadata = nil
	}
	return result, nil
}

// TestApplyPolicies_ZeroRetentionReachesOnePage shows what the retention of the
// API reference says of zero: the apply deletes a new object on the first
// listing page, and leaves the same object when keys outside the prefix fill
// that page or when the listing has no metadata.
func TestApplyPolicies_ZeroRetentionReachesOnePage(t *testing.T) {
	const page = 1000
	previous := log.Writer()
	log.SetOutput(io.Discard) // the local backend logs every put
	t.Cleanup(func() { log.SetOutput(previous) })
	for backend, open := range map[string]func(t *testing.T) common.Storage{
		"memory": func(*testing.T) common.Storage { return memory.New() },
		"local": func(t *testing.T) common.Storage {
			t.Helper()
			disk := local.New()
			require.NoError(t, disk.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
			return disk
		},
	} {
		for name, tt := range map[string]struct {
			earlier  int
			unlisted bool
			remains  bool
		}{
			"last of the page":        {earlier: page - 1},
			"first after the page":    {earlier: page, remains: true},
			"listed without metadata": {unlisted: true, remains: true},
		} {
			t.Run(backend+", "+name, func(t *testing.T) {
				storage := open(t)
				for i := range tt.earlier {
					key := "data/" + strconv.Itoa(page+i)
					require.NoError(t, storage.PutWithMetadata(t.Context(), key, strings.NewReader("x"), &common.Metadata{}))
				}
				require.NoError(t, storage.PutWithMetadata(t.Context(), "logs/a", strings.NewReader("x"), &common.Metadata{}))
				require.NoError(t, storage.AddPolicy(common.LifecyclePolicy{ID: "zero", Prefix: "logs/", Action: "delete"}))
				time.Sleep(10 * time.Millisecond)
				served := storage
				if tt.unlisted {
					served = unlistedMetadataStorage{storage}
				}
				router, _ := setupTestRouter(t, served)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/policies/apply", http.NoBody))
				require.Equal(t, http.StatusOK, w.Code)
				exists, err := storage.Exists(t.Context(), "logs/a")
				require.NoError(t, err)
				assert.Equal(t, tt.remains, exists)
			})
		}
	}

	description := openAPISchemaNamed(t, "PolicyRequest").Properties["retention_seconds"].Description
	assert.Contains(t, description, "Zero removes the age requirement")
	assert.Contains(t, description, "one listing page of the whole store, at most "+strconv.Itoa(page)+" objects across all prefixes")
	assert.Contains(t, description, "skips an object that is listed without metadata")
	assert.NotContains(t, description, "acts on every object under the prefix")
	for _, path := range []string{"../../../docs/cli/cli.md", "../../../docs/lifecycle/user.md"} {
		guide, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(guide), "every object under the prefix", path)
	}
}

// TestApplyPolicies_S3RuleFilters sends an apply request to a server on the s3
// backend, for each way a bucket rule can select objects. The object on the
// listing page is old and matches none of the rules, and yet only a plain
// prefix protects it. The architecture page warns of this.
func TestApplyPolicies_S3RuleFilters(t *testing.T) {
	page, err := os.ReadFile("../../../docs/lifecycle/architecture.md")
	require.NoError(t, err)
	assert.Contains(t, string(page), "send no apply request when the bucket has a rule whose filter is anything but a plain prefix")
	cliPage, err := os.ReadFile("../../../docs/cli/cli.md")
	require.NoError(t, err)
	assert.Contains(t, string(cliPage), "**Do not run `policy apply --server` against a server that your application embeds with the `s3` backend when the bucket has a rule whose filter is anything but a plain prefix.**")

	const tag = "<Tag><Key>class</Key><Value>scratch</Value></Tag>"
	for name, tt := range map[string]struct {
		selection string
		row       string
		deleted   bool
	}{
		"prefix": {"<Filter><Prefix>logs/</Prefix></Filter>", "| `Filter.Prefix` | The same prefix |", false},
		"tag":    {"<Filter>" + tag + "</Filter>", "| `Filter.Tag` | Empty |", true},
		"larger than": {
			"<Filter><ObjectSizeGreaterThan>1000</ObjectSizeGreaterThan></Filter>",
			"| `Filter.ObjectSizeGreaterThan`, `Filter.ObjectSizeLessThan` | Empty |", true,
		},
		"smaller than": {
			"<Filter><ObjectSizeLessThan>2</ObjectSizeLessThan></Filter>",
			"| `Filter.ObjectSizeGreaterThan`, `Filter.ObjectSizeLessThan` | Empty |", true,
		},
		"and": {
			"<Filter><And><Prefix>logs/</Prefix>" + tag + "</And></Filter>",
			"| `Filter.And` | Empty, also when the `And` contains a prefix |", true,
		},
		"prefix without a filter": {
			"<Prefix>logs/</Prefix>",
			"| `Prefix` of the rule itself, the older form without a filter | Empty |", true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Contains(t, string(page), tt.row)

			var deleted atomic.Bool
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml")
				switch {
				case r.Method == http.MethodDelete:
					deleted.Store(r.URL.Path == "/bucket/docs/keep")
					w.WriteHeader(http.StatusNoContent)
				case r.URL.Query().Has("lifecycle"):
					_, _ = io.WriteString(w, "<LifecycleConfiguration><Rule><ID>rule</ID><Status>Enabled</Status>"+
						tt.selection+"<Expiration><Days>30</Days></Expiration></Rule></LifecycleConfiguration>")
				default:
					_, _ = io.WriteString(w, "<ListBucketResult><Name>bucket</Name><IsTruncated>false</IsTruncated><Contents>"+
						"<Key>docs/keep</Key><LastModified>2025-01-01T00:00:00.000Z</LastModified><Size>4</Size></Contents></ListBucketResult>")
				}
			}))
			defer service.Close()

			t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "example-secret-access-key")
			storage, err := factory.NewStorage("s3", map[string]string{
				"bucket": "bucket", "region": "us-east-1", "endpoint": service.URL, "forcePathStyle": "true",
			}, common.Credentials{})
			if errors.Is(err, factory.ErrUnknownBackend) {
				t.Skip("built without the s3 backend")
			}
			require.NoError(t, err)

			router, _ := setupTestRouter(t, storage)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/policies/apply", http.NoBody))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, tt.deleted, deleted.Load())
		})
	}
}

// managedStorage serves a replication manager of the replication package.
type managedStorage struct {
	*MockStorageWithReplication
	manager common.ReplicationManager
}

func (s *managedStorage) GetReplicationManager() (common.ReplicationManager, error) {
	return s.manager, nil
}

// TestReplicationTrigger_DeletesNothing removes a replicated object from the
// source and triggers again: the copy stays, both replies and the status count
// no deletion as their examples say, and only the reply for one policy is timed.
func TestReplicationTrigger_DeletesNothing(t *testing.T) {
	source := local.New()
	sourcePath, copyPath := t.TempDir(), t.TempDir()
	require.NoError(t, source.Configure(map[string]string{"path": sourcePath}, common.Credentials{}))
	manager, err := replication.NewPersistentReplicationManager(nil, filepath.Join(t.TempDir(), "policies.json"),
		time.Hour, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger(), replication.WithClientLocalBackends(true))
	require.NoError(t, err)
	require.NoError(t, manager.AddPolicy(common.ReplicationPolicy{
		ID:                  "to-dr",
		SourceBackend:       "local",
		SourceSettings:      map[string]string{"path": sourcePath},
		DestinationBackend:  "local",
		DestinationSettings: map[string]string{"path": copyPath},
		CheckInterval:       time.Hour,
		ReplicationMode:     common.ReplicationModeTransparent,
		Enabled:             true,
	}))
	router, _ := setupTestRouter(t, &managedStorage{NewMockStorageWithReplication(), manager})
	request := func(method, path, body string) map[string]any {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/replication/"+path, strings.NewReader(body)))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var reply map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reply))
		return reply
	}
	trigger := func(body string) map[string]any {
		result, ok := request(http.MethodPost, "trigger", body)["result"].(map[string]any)
		require.True(t, ok)
		return result
	}

	resultSchema := openAPISchemaNamed(t, "SyncResultResponse")
	for name, tt := range map[string]struct {
		body  string
		timed bool
	}{
		"one":           {body: `{"policy_id": "to-dr"}`, timed: true},
		"one, parallel": {body: `{"policy_id": "to-dr", "parallel": true}`, timed: true},
		"all":           {},
		"all, parallel": {body: `{"parallel": true}`},
	} {
		key := strings.ReplaceAll(name, ", ", "-") + ".txt"
		require.NoError(t, source.PutWithMetadata(t.Context(), key, strings.NewReader("data"), &common.Metadata{}))
		result := trigger(tt.body)
		require.EqualValues(t, 1, result["synced"], name)
		assert.Equal(t, tt.timed, result["duration"] != "0s", "%s: duration %v", name, result["duration"])

		require.NoError(t, source.DeleteWithContext(t.Context(), key))
		result = trigger(tt.body)
		assert.EqualValues(t, 0, result["failed"], name)
		assert.EqualValues(t, resultSchema.Properties["deleted"].Example, result["deleted"], name)
		assert.FileExists(t, filepath.Join(copyPath, key), name)
	}
	status := request(http.MethodGet, "status/to-dr", "")
	assert.EqualValues(t, openAPISchemaNamed(t, "ReplicationStatusResponse").Properties["total_objects_deleted"].Example, status["total_objects_deleted"])

	assert.Contains(t, resultSchema.Properties["deleted"].Description, "Always 0 in the reply to a trigger")
	assert.Contains(t, resultSchema.Properties["duration"].Description, `Always "0s" when every enabled policy ran`)
}

// TestGuides_RubyKeyCheck deletes with the key the Ruby guide warns of, which
// removes another object, and holds the pattern of the guide's check at
// refusing such keys.
func TestGuides_RubyKeyCheck(t *testing.T) {
	storage := memory.New()
	require.NoError(t, storage.PutWithMetadata(t.Context(), "report", strings.NewReader("data"), &common.Metadata{}))
	router, _ := setupTestRouter(t, storage)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/objects/default:report", http.NoBody))
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	exists, err := storage.Exists(t.Context(), "report")
	require.NoError(t, err)
	assert.False(t, exists)

	raw, err := os.ReadFile("../../../api/sdks/ruby/README.md")
	require.NoError(t, err)
	guide := string(raw)
	assert.Contains(t, guide, "`client.delete(\"default:report\")` deletes the object `report`")
	assert.NotContains(t, guide, "The server refuses any other key")
	_, rest, found := strings.Cut(guide, "KEY_PATTERN = %r{")
	require.True(t, found, "the guide has no key check")
	expression, _, found := strings.Cut(rest, "}\n")
	require.True(t, found)
	pattern, err := regexp.Compile(expression)
	require.NoError(t, err)
	for _, key := range []string{"default:report", "a b", "a?b", "a#b", "a%2Fb", "a//b", "/a", "a/", "a\n", ""} {
		assert.False(t, pattern.MatchString(key), "key %q", key)
	}
	for _, key := range []string{"report", "documents/report.pdf", "a-b_c.D9"} {
		assert.True(t, pattern.MatchString(key), "key %q", key)
	}
	assert.Contains(t, guide, `[".", ".."].include?(part)`)
	assert.Contains(t, guide, "client.delete(check_key(")
}

// TestArchivePolicy_CopiesOnLocalAndMemory applies an archive policy on the two
// backends that the guide names: the object is in the destination and the
// source stays in place.
func TestArchivePolicy_CopiesOnLocalAndMemory(t *testing.T) {
	disk := local.New()
	require.NoError(t, disk.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}))
	for name, storage := range map[string]common.Storage{"local": disk, "memory": memory.New()} {
		destination := memory.New()
		require.NoError(t, storage.PutWithMetadata(t.Context(), "logs/a", strings.NewReader("data"), &common.Metadata{}))
		require.NoError(t, storage.AddPolicy(common.LifecyclePolicy{
			ID: "archive", Prefix: "logs/", Retention: time.Nanosecond, Action: "archive", Destination: destination,
		}))
		time.Sleep(10 * time.Millisecond)
		router, _ := setupTestRouter(t, storage)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/policies/apply", http.NoBody))
		require.Equal(t, http.StatusOK, w.Code, name)
		for place, store := range map[string]common.Storage{"source": storage, "destination": destination} {
			exists, err := store.Exists(t.Context(), "logs/a")
			require.NoError(t, err, name)
			assert.True(t, exists, "%s: %s", name, place)
		}
	}

	guide, err := os.ReadFile("../../../docs/lifecycle/user.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "`local` and `memory` copy the object to the destination and leave the source in place")
	assert.Contains(t, string(guide), "`s3`, `gcs` and `azure` do not use the destination")
}
