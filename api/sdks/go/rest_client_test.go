// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRESTClient_NewClient(t *testing.T) {
	config := &ClientConfig{
		Protocol: ProtocolREST,
		Address:  "localhost:8080",
	}

	client, err := newRESTClient(config)
	require.NoError(t, err)
	assert.NotNil(t, client)
	assert.Equal(t, "http://localhost:8080", client.baseURL)
}

func TestRESTClient_NewClient_WithTLS(t *testing.T) {
	config := &ClientConfig{
		Protocol:           ProtocolREST,
		Address:            "localhost:8443",
		UseTLS:             true,
		InsecureSkipVerify: true,
	}

	client, err := newRESTClient(config)
	require.NoError(t, err)
	assert.NotNil(t, client)
	assert.Equal(t, "https://localhost:8443", client.baseURL)
}

func TestRESTClient_NewClient_InvalidConfig(t *testing.T) {
	_, err := newRESTClient(nil)
	assert.Equal(t, ErrInvalidConfig, err)
}

func TestRESTClient_Close(t *testing.T) {
	config := &ClientConfig{
		Protocol: ProtocolREST,
		Address:  "localhost:8080",
	}

	client, err := newRESTClient(config)
	require.NoError(t, err)

	err = client.Close()
	assert.NoError(t, err)
}

func TestRESTClient_Interface(t *testing.T) {
	// Verify RESTClient implements Client interface at compile time
	var _ Client = (*RESTClient)(nil)
}

// malformedPolicyLists are policy answers, over REST, QUIC or MCP, that can hide a
// policy.
var malformedPolicyLists = map[string]string{
	"no list and no count": `{}`,
	"no list":              `{"count":0}`,
	"null list":            `{"policies":null,"count":0}`,
	"null entry, no count": `{"policies":[null]}`,
	"empty with a count":   `{"count":1,"policies":[]}`,
	"shorter than count":   `{"count":2,"policies":[{"id":"p1","action":"delete"}]}`,
	"longer than count":    `{"count":0,"policies":[{"id":"p1","action":"delete"}]}`,
	"null entry":           `{"count":2,"policies":[{"id":"p1","action":"delete"},null]}`,
	"no action":            `{"count":1,"policies":[{"id":"p1","prefix":"packs/"}]}`,
	"empty action":         `{"count":1,"policies":[{"id":"p1","action":""}]}`,
}

// completePolicyLists are policy answers, over REST, QUIC or MCP, that the API document
// allows, with the IDs of their policies. The count is optional.
var completePolicyLists = map[string]struct {
	body string
	ids  []string
}{
	"empty, no count":   {`{"policies":[]}`, []string{}},
	"empty, null count": {`{"policies":[],"count":null}`, []string{}},
	"empty, counted":    {`{"policies":[],"count":0}`, []string{}},
	"two, no count":     {`{"policies":[{"id":"p1","action":"delete"},{"id":"p2","action":"archive"}]}`, []string{"p1", "p2"}},
	"two, counted":      {`{"policies":[{"id":"p1","action":"delete"},{"id":"p2","action":"archive"}],"count":2}`, []string{"p1", "p2"}},
}

// checkPolicyIDs reads the lifecycle policies of a client and compares their IDs.
func checkPolicyIDs(t *testing.T, c Client, want []string) {
	t.Helper()
	policies, err := c.GetPolicies(t.Context(), "")
	require.NoError(t, err)
	got := make([]string, len(policies))
	for i, p := range policies {
		got[i] = p.ID
	}
	assert.Equal(t, want, got)
}

func answer(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

func TestRESTClient_GetPolicies_Malformed(t *testing.T) {
	for name, body := range malformedPolicyLists {
		t.Run(name, func(t *testing.T) {
			policies, err := restServer(t, answer(body)).GetPolicies(context.Background(), "")
			require.ErrorIs(t, err, ErrOperationFailed)
			assert.Nil(t, policies)
		})
	}
}

func TestRESTClient_GetPolicies_Complete(t *testing.T) {
	for name, tc := range completePolicyLists {
		t.Run(name, func(t *testing.T) {
			checkPolicyIDs(t, restServer(t, answer(tc.body)), tc.ids)
		})
	}
}

func TestRESTClient_List_Page(t *testing.T) {
	for name, tc := range map[string]struct {
		body  string
		valid bool
	}{
		"empty page":       {`{"objects":[],"truncated":false}`, true},
		"no objects":       {`{"truncated":false}`, false},
		"null objects":     {`{"objects":null,"truncated":false}`, false},
		"null":             {`null`, false},
		"no flag":          {`{"objects":[]}`, false},
		"no flag, token":   {`{"objects":[{"key":"a"}],"next_token":"t"}`, false},
		"null flag, token": {`{"objects":[{"key":"a"}],"next_token":"t","truncated":null}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			page, err := restServer(t, answer(tc.body)).List(context.Background(), nil)
			if !tc.valid {
				require.ErrorIs(t, err, ErrOperationFailed)
				assert.Nil(t, page)
				return
			}
			require.NoError(t, err)
			assert.Empty(t, page.Objects)
			assert.False(t, page.Truncated)
		})
	}
}

// replicationCalls has the calls that read replication answers.
var replicationCalls = map[string]func(context.Context, Client) error{
	"GetReplicationPolicies": func(ctx context.Context, c Client) error {
		_, err := c.GetReplicationPolicies(ctx)
		return err
	},
	"GetReplicationPolicy": func(ctx context.Context, c Client) error {
		_, err := c.GetReplicationPolicy(ctx, "r")
		return err
	},
	"TriggerReplication": func(ctx context.Context, c Client) error {
		_, err := c.TriggerReplication(ctx, nil)
		return err
	},
}

// answerCase is an answer to a call and the error it must give, or "" for a valid
// answer.
type answerCase struct{ call, body, want string }

// replicationAnswers has answers with and without the fields that a REST or QUIC
// server always sends for the calls of replicationCalls.
// fieldCalls are the other calls that return an answer with fields.
var fieldCalls = map[string]func(context.Context, Client) error{
	"Health": func(ctx context.Context, c Client) error {
		_, err := c.Health(ctx)
		return err
	},
	"GetReplicationStatus": func(ctx context.Context, c Client) error {
		_, err := c.GetReplicationStatus(ctx, "r")
		return err
	},
	"List": func(ctx context.Context, c Client) error {
		_, err := c.List(ctx, nil)
		return err
	},
}

var fieldAnswers = []answerCase{
	{"Health", `{}`, "without the field status"},
	{"Health", `{"status":null}`, "without the field status"},
	{"GetReplicationStatus", `{}`, "without the field policy_id"},
	{"GetReplicationStatus", `{"source_backend":"local","destination_backend":"s3","total_objects_synced":0,"average_sync_duration":"0s"}`, "without the field policy_id"},
	{"GetReplicationStatus", `{"policy_id":"r","average_sync_duration":null}`, "null in the field average_sync_duration"},
	{"GetReplicationStatus", `{"policy_id":"r","source_backend":"local","destination_backend":"s3","average_sync_duration":"0s"}`, ""},
	{"GetReplicationStatus", `{"policy_id":"r","source_backend":"local","destination_backend":"s3","total_objects_synced":0,"average_sync_duration":"0s"}`, ""},
	{"List", `{"objects":[],"truncated":false}`, ""},
	{"List", `{"objects":[{"key":"k","size":0}],"truncated":false}`, ""},
}

var replicationAnswers = []answerCase{
	{"GetReplicationPolicies", `{"count":0}`, "without a policy list"},
	{"GetReplicationPolicies", `{"policies":null,"count":0}`, "without a policy list"},
	{"GetReplicationPolicies", `{"policies":[],"count":1}`, "0 policies and a count of 1"},
	{"GetReplicationPolicies", `{"policies":[null],"count":1}`, "replication policy is null"},
	{"GetReplicationPolicies", `{"policies":[{"id":"r","source_backend":"local"}],"count":1}`, ""},
	{"GetReplicationPolicies", `{"policies":[],"count":0}`, ""},
	{"GetReplicationPolicy", `{}`, ""},
	{"GetReplicationPolicy", `{"id":"r"}`, ""},
	{"GetReplicationPolicy", `null`, "replication policy is null"},
	{"GetReplicationPolicy", `{"id":null}`, "null in the field id"},
	{"GetReplicationPolicy", `{"id":"r","destination_backend":null}`, "null in the field destination_backend"},
	{"GetReplicationPolicy", `{"id":"r","source_backend":null,"destination_backend":"s3"}`, "null in the field source_backend"},
	{"TriggerReplication", `{"success":true}`, "without a sync result"},
	{"TriggerReplication", `{"success":true,"result":null}`, "without a sync result"},
	{"TriggerReplication", `{"success":true,"result":{}}`, "without the field policy_id"},
	{"TriggerReplication", `{"result":{"policy_id":"r","duration":"1s"}}`, "without the field synced"},
	{"TriggerReplication", `{"result":{"policy_id":"","synced":0,"deleted":0,"failed":0,"bytes_total":0,"duration":"0s"}}`, ""},
}

// checkTriggerAnswers triggers a replication of the policy r on a client of a server
// that sends each form of answer that the API document allows, and some that are no
// success answer.
func checkTriggerAnswers(t *testing.T, client func(*testing.T, http.HandlerFunc) Client) {
	t.Helper()
	for name, tc := range map[string]struct {
		body string
		want *SyncResult
	}{
		"message only":         {`{"message":"replication triggered"}`, &SyncResult{PolicyID: "r"}},
		"message and success":  {`{"success":true,"message":"replication triggered"}`, &SyncResult{PolicyID: "r"}},
		"null data":            {`{"message":"replication triggered","data":null}`, &SyncResult{PolicyID: "r"}},
		"data without counts":  {`{"message":"replication triggered","data":{"job":"j1"}}`, &SyncResult{PolicyID: "r"}},
		"counts in data":       {`{"message":"replication triggered","data":{"synced":3,"failed":1,"bytes_total":9,"duration":"2s"}}`, &SyncResult{PolicyID: "r", Synced: 3, Failed: 1, BytesTotal: 9, DurationMs: 2000}},
		"number as duration":   {`{"message":"replication triggered","data":{"duration":1.5}}`, &SyncResult{PolicyID: "r"}},
		"other field types":    {`{"message":"replication triggered","data":{"policy_id":7,"deleted":true,"errors":"none","bytes_total":"9"}}`, &SyncResult{PolicyID: "r"}},
		"failures, no synced":  {`{"message":"replication triggered","data":{"duration":1.5,"failed":2,"errors":["no route"]}}`, &SyncResult{PolicyID: "r"}},
		"failed beside bool":   {`{"message":"queued","data":{"synced":false,"failed":2}}`, &SyncResult{PolicyID: "r"}},
		"failed, no synced":    {`{"message":"queued","data":{"policy_id":"q","failed":2}}`, &SyncResult{PolicyID: "r"}},
		"result, bad duration": {`{"message":"replication triggered","data":{"synced":3,"duration":1.5}}`, nil},
		"list as data":         {`{"message":"replication triggered","data":[1]}`, nil},
		"failure with data":    {`{"success":false,"message":"replication failed","data":{"duration":1.5}}`, nil},
		"counts in the result": {`{"message":"replication triggered","result":{"policy_id":"r","synced":3,"duration":"2s"}}`, &SyncResult{PolicyID: "r", Synced: 3, DurationMs: 2000}},
		"empty object":         {`{}`, nil},
		"null":                 {`null`, nil},
		"empty message":        {`{"message":""}`, nil},
		"message of a number":  {`{"message":1}`, nil},
		"no success":           {`{"success":false,"message":"replication failed"}`, nil},
		"error answer":         {`{"error":"Internal Server Error","code":500,"message":"replication failed"}`, nil},
		"synced of a string":   {`{"message":"replication triggered","data":{"synced":"3"}}`, &SyncResult{PolicyID: "r"}},
		"synced of a boolean":  {`{"message":"queued","data":{"synced":false}}`, &SyncResult{PolicyID: "r"}},
		"synced of an object":  {`{"message":"queued","data":{"synced":{"at":"now"},"duration":1.5}}`, &SyncResult{PolicyID: "r"}},
		"synced of null":       {`{"message":"queued","data":{"synced":null,"duration":1.5}}`, &SyncResult{PolicyID: "r"}},
		"synced, bad count":    {`{"message":"replication triggered","data":{"synced":3,"failed":"1"}}`, nil},
		"synced out of range":  {`{"message":"replication triggered","data":{"synced":3000000000}}`, nil},
		"synced over 64 bits":  {`{"message":"replication triggered","data":{"synced":9223372036854775808}}`, nil},
		"synced under 64 bits": {`{"message":"replication triggered","data":{"synced":-9223372036854775809}}`, nil},
		"synced of a fraction": {`{"message":"queued","data":{"synced":3.5,"duration":1.5}}`, &SyncResult{PolicyID: "r"}},
		"synced, an exponent":  {`{"message":"queued","data":{"synced":3e2,"duration":1.5}}`, &SyncResult{PolicyID: "r"}},
		"result with a string": {`{"message":"replication triggered","result":{"policy_id":"r","synced":"3","duration":"2s"}}`, nil},
		"result, null synced":  {`{"message":"queued","result":{"policy_id":"r","synced":null,"duration":"2s"}}`, nil},
		"data, null errors":    {`{"message":"queued","data":{"synced":3,"errors":null}}`, &SyncResult{PolicyID: "r", Synced: 3}},
		"result, null errors":  {`{"message":"queued","result":{"policy_id":"r","synced":3,"duration":"2s","errors":null}}`, &SyncResult{PolicyID: "r", Synced: 3, DurationMs: 2000}},
		"data of a string":     {`{"message":"replication triggered","data":"3"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := client(t, answer(tc.body)).TriggerReplication(t.Context(), &TriggerReplicationOptions{PolicyID: "r"})
			if tc.want == nil {
				require.Error(t, err)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	for _, form := range []string{
		`{"message":"queued","data":{"synced":3,"%s":null}}`,
		`{"message":"queued","result":{"policy_id":"r","synced":3,"duration":"2s","%s":null}}`,
		`{"result":{"policy_id":"r","synced":3,"duration":"2s","%s":null}}`,
	} {
		for _, count := range []string{"deleted", "failed", "bytes_total"} {
			body := fmt.Sprintf(form, count)
			t.Run("null count "+body, func(t *testing.T) {
				got, err := client(t, answer(body)).TriggerReplication(t.Context(), &TriggerReplicationOptions{PolicyID: "r"})
				require.ErrorIs(t, err, ErrOperationFailed)
				require.ErrorContains(t, err, "sync result with null in the field "+count)
				assert.Nil(t, got)
			})
		}
	}
}

func TestRESTClient_TriggerReplication_Answers(t *testing.T) {
	checkTriggerAnswers(t, func(t *testing.T, h http.HandlerFunc) Client { return restServer(t, h) })
}

// checkDefaultSource reads policies without a source backend, and one with only the
// fields id and enabled, alone and in a list, on a client of a server that sends them.
// A field of the wrong type is an error.
func checkDefaultSource(t *testing.T, client func(*testing.T, http.HandlerFunc) Client) {
	t.Helper()
	const first, second = `{"id":"r","destination_backend":"s3","enabled":true}`, `{"id":"q","source_backend":"local","destination_backend":"gcs"}`
	want := &ReplicationPolicy{ID: "r", DestinationBackend: "s3", Enabled: true}

	t.Run("policy", func(t *testing.T) {
		got, err := client(t, answer(first)).GetReplicationPolicy(t.Context(), "r")
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})
	for name, enabled := range map[string]bool{"disabled": false, "enabled": true} {
		t.Run("only id and "+name, func(t *testing.T) {
			short := fmt.Sprintf(`{"id":"r","enabled":%t}`, enabled)
			want := &ReplicationPolicy{ID: "r", Enabled: enabled}
			got, err := client(t, answer(short)).GetReplicationPolicy(t.Context(), "r")
			require.NoError(t, err)
			assert.Equal(t, want, got)

			list, err := client(t, answer(`{"policies":[`+second+`,`+short+`],"count":2}`)).GetReplicationPolicies(t.Context())
			require.NoError(t, err)
			assert.Equal(t, []*ReplicationPolicy{{ID: "q", SourceBackend: "local", DestinationBackend: "gcs"}, want}, list)
		})
	}
	for _, bad := range []string{`{"id":7}`, `{"id":"r","destination_backend":["s3"]}`, `{"id":"r","enabled":"no"}`} {
		t.Run("wrong type "+bad, func(t *testing.T) {
			var wrong *json.UnmarshalTypeError
			_, err := client(t, answer(bad)).GetReplicationPolicy(t.Context(), "r")
			require.ErrorAs(t, err, &wrong)
			_, err = client(t, answer(`{"policies":[`+second+`,`+bad+`],"count":2}`)).GetReplicationPolicies(t.Context())
			require.ErrorAs(t, err, &wrong)
		})
	}
	t.Run("list", func(t *testing.T) {
		got, err := client(t, answer(`{"policies":[`+first+`,`+second+`],"count":2}`)).GetReplicationPolicies(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []*ReplicationPolicy{want, {ID: "q", SourceBackend: "local", DestinationBackend: "gcs"}}, got)
	})
}

func TestRESTClient_ReplicationPolicy_DefaultSource(t *testing.T) {
	checkDefaultSource(t, func(t *testing.T, h http.HandlerFunc) Client { return restServer(t, h) })
}

// checkApplyAnswers applies the policies on a client of a server that sends each form of
// answer that the API document allows, and some that are no success answer.
func checkApplyAnswers(t *testing.T, client func(*testing.T, http.HandlerFunc) Client) {
	t.Helper()
	for name, tc := range map[string]struct {
		body string
		want *ApplyPoliciesResult
	}{
		"message only":         {`{"message":"applied"}`, &ApplyPoliciesResult{Success: true, Message: "applied"}},
		"message and success":  {`{"success":true,"message":"applied"}`, &ApplyPoliciesResult{Success: true, Message: "applied"}},
		"policies only":        {`{"policies_count":2}`, &ApplyPoliciesResult{Success: true, PoliciesCount: 2}},
		"objects only":         {`{"objects_processed":5}`, &ApplyPoliciesResult{Success: true, ObjectsProcessed: 5}},
		"empty object":         {`{}`, &ApplyPoliciesResult{Success: true}},
		"both counts":          {`{"message":"applied","policies_count":2,"objects_processed":5}`, &ApplyPoliciesResult{Success: true, PoliciesCount: 2, ObjectsProcessed: 5, Message: "applied"}},
		"null":                 {`null`, nil},
		"list":                 {`[]`, nil},
		"message of a number":  {`{"message":1}`, nil},
		"policies of a string": {`{"message":"applied","policies_count":"2"}`, nil},
		"objects of a string":  {`{"message":"applied","objects_processed":"5"}`, nil},
		"null policies":        {`{"message":"applied","policies_count":null}`, nil},
		"null objects":         {`{"message":"applied","objects_processed":null}`, nil},
		"no success":           {`{"success":false,"policies_count":2,"objects_processed":0}`, nil},
		"error answer":         {`{"error":"Internal Server Error","policies_count":2,"objects_processed":0}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := client(t, answer(tc.body)).ApplyPolicies(t.Context())
			if tc.want == nil {
				require.Error(t, err)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRESTClient_ApplyPolicies_Answers(t *testing.T) {
	checkApplyAnswers(t, func(t *testing.T, h http.HandlerFunc) Client { return restServer(t, h) })
}

// checkStatusAnswers asks for the status of the policy r on a client of a server that
// sends the answer of the API document, that of the servers of this project, and some
// that are neither.
func checkStatusAnswers(t *testing.T, client func(*testing.T, http.HandlerFunc) Client) {
	t.Helper()
	last := time.Date(2025, 11, 5, 10, 0, 0, 0, time.UTC)
	count := func(n int64) *int64 { return &n }
	for name, tc := range map[string]struct {
		body string
		want *ReplicationStatus
	}{
		"documented": {
			`{"policy_id":"r","status":"completed","objects_replicated":42,"last_run":"2025-11-05T10:00:00Z","error":""}`,
			&ReplicationStatus{PolicyID: "r", State: "completed", LastRunObjectsSynced: count(42), LastSyncTime: last},
		},
		"documented without a policy": {
			`{"status":"completed","objects_replicated":42,"last_run":"2025-11-05T10:00:00Z"}`,
			&ReplicationStatus{PolicyID: "r", State: "completed", LastRunObjectsSynced: count(42), LastSyncTime: last},
		},
		"documented with an error": {
			`{"policy_id":"r","status":"failed","objects_replicated":0,"error":"no route"}`,
			&ReplicationStatus{PolicyID: "r", State: "failed", LastRunObjectsSynced: count(0), LastRunError: "no route"},
		},
		"running":    {`{"status":"running"}`, &ReplicationStatus{PolicyID: "r", State: "running"}},
		"completed":  {`{"status":"completed"}`, &ReplicationStatus{PolicyID: "r", State: "completed"}},
		"failed":     {`{"status":"failed"}`, &ReplicationStatus{PolicyID: "r", State: "failed"}},
		"count only": {`{"policy_id":"r","objects_replicated":42}`, &ReplicationStatus{PolicyID: "r", LastRunObjectsSynced: count(42)}},
		"time only":  {`{"last_run":"2025-11-05T10:00:00Z"}`, &ReplicationStatus{PolicyID: "r", LastSyncTime: last}},
		"error only": {`{"error":"no route"}`, &ReplicationStatus{PolicyID: "r", LastRunError: "no route"}},
		"totals": {
			`{"success":true,"policy_id":"r","source_backend":"local","destination_backend":"s3","enabled":true,"total_objects_synced":7,"total_objects_deleted":1,"total_bytes_synced":9,"total_errors":2,"last_sync_time":"2025-11-05T10:00:00Z","average_sync_duration":"2s","sync_count":3}`,
			&ReplicationStatus{
				PolicyID: "r", SourceBackend: "local", DestinationBackend: "s3", Enabled: true,
				TotalObjectsSynced: 7, TotalObjectsDeleted: 1, TotalBytesSynced: 9, TotalErrors: 2,
				LastSyncTime: last, AverageSyncDurationMs: 2000, SyncCount: 3,
			},
		},
		"totals and the last run": {
			`{"policy_id":"r","status":"failed","objects_replicated":4,"error":"no route","total_objects_synced":7,"total_errors":2,"average_sync_duration":"2s"}`,
			&ReplicationStatus{
				PolicyID: "r", TotalObjectsSynced: 7, TotalErrors: 2, AverageSyncDurationMs: 2000,
				State: "failed", LastRunObjectsSynced: count(4), LastRunError: "no route",
			},
		},
		"policy only": {`{"policy_id":"r"}`, &ReplicationStatus{PolicyID: "r"}},
		"policy and backends": {
			`{"policy_id":"r","source_backend":"local","destination_backend":"s3","enabled":true}`,
			&ReplicationStatus{PolicyID: "r", SourceBackend: "local", DestinationBackend: "s3", Enabled: true},
		},
		"empty object":      {`{}`, nil},
		"null policy":       {`{"policy_id":null}`, nil},
		"no run, bad total": {`{"policy_id":"r","total_objects_synced":"7"}`, nil},
		"null":              {`null`, nil},
		"null status":       {`{"policy_id":"r","status":null,"objects_replicated":42}`, nil},
		"list":              {`[]`, nil},
		"null count":        {`{"policy_id":"r","status":"completed","objects_replicated":null}`, nil},
		"null total":        {`{"policy_id":"r","status":"completed","total_objects_synced":null}`, nil},
		"total of a string": {`{"policy_id":"r","status":"completed","total_objects_synced":"7"}`, nil},
		"count of a string": {`{"policy_id":"r","status":"completed","objects_replicated":"42"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := client(t, answer(tc.body)).GetReplicationStatus(t.Context(), "r")
			if tc.want == nil {
				require.Error(t, err)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestRESTClient_GetReplicationStatus_Answers(t *testing.T) {
	checkStatusAnswers(t, func(t *testing.T, h http.HandlerFunc) Client { return restServer(t, h) })
}

// checkAnswers gives each answer to its call on a client of a server that sends it.
func checkAnswers(t *testing.T, calls map[string]func(context.Context, Client) error, answers []answerCase, client func(*testing.T, http.HandlerFunc) Client) {
	t.Helper()
	for _, tc := range answers {
		t.Run(tc.call+" "+tc.body, func(t *testing.T) {
			err := calls[tc.call](t.Context(), client(t, answer(tc.body)))
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrOperationFailed)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestRESTClient_FieldMissing(t *testing.T) {
	answers := append([]answerCase{
		{"Health", `{"status":"healthy"}`, ""},
		{"List", `{"objects":[null],"truncated":false}`, "without the field key"},
		{"List", `{"objects":[{"size":1}],"truncated":false}`, "without the field key"},
		{"List", `{"objects":[{"key":"k"}],"truncated":false}`, "without the field size"},
	}, fieldAnswers...)
	checkAnswers(t, fieldCalls, answers, func(t *testing.T, h http.HandlerFunc) Client { return restServer(t, h) })
}

func TestRESTClient_ReplicationFieldMissing(t *testing.T) {
	checkAnswers(t, replicationCalls, replicationAnswers, func(t *testing.T, h http.HandlerFunc) Client { return restServer(t, h) })
}
