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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/replication"
)

// apiSchema is a schema of the OpenAPI document.
type apiSchema struct {
	Ref         string               `yaml:"$ref"`
	Type        string               `yaml:"type"`
	Description string               `yaml:"description"`
	Required    []string             `yaml:"required"`
	Properties  map[string]apiSchema `yaml:"properties"`
	Items       *apiSchema           `yaml:"items"`
	Values      *apiSchema           `yaml:"additionalProperties"`
	Example     any                  `yaml:"example"`
	Default     any                  `yaml:"default"`
}

// apiBody is a request body or a response.
type apiBody struct {
	Required bool `yaml:"required"`
	Content  map[string]struct {
		Schema apiSchema `yaml:"schema"`
	} `yaml:"content"`
}

type apiOperation struct {
	Description string             `yaml:"description"`
	RequestBody apiBody            `yaml:"requestBody"`
	Responses   map[string]apiBody `yaml:"responses"`
}

type apiDocument struct {
	schemas map[string]apiSchema
	paths   map[string]map[string]apiOperation
}

func readAPIDocument(t *testing.T) apiDocument {
	t.Helper()
	data, err := os.ReadFile(openAPIFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths      map[string]map[string]yaml.Node `yaml:"paths"`
		Components struct {
			Schemas map[string]yaml.Node `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	d := apiDocument{schemas: map[string]apiSchema{}, paths: map[string]map[string]apiOperation{}}
	// Only the policies, the object and the replication part are read: other schemas
	// have forms that apiSchema does not hold, such as "additionalProperties: true".
	for path, item := range doc.Paths {
		if path != "/policies" && path != "/objects/{key}" && !strings.HasPrefix(path, "/replication/") {
			continue
		}
		d.paths[path] = map[string]apiOperation{}
		for method, node := range item {
			var op apiOperation
			if err := node.Decode(&op); err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			d.paths[path][method] = op
		}
	}
	for name, node := range doc.Components.Schemas {
		if !strings.Contains(name, "Replication") && name != "ErrorResponse" {
			continue
		}
		var schema apiSchema
		if err := node.Decode(&schema); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		d.schemas[name] = schema
	}
	return d
}

// resolve follows a reference to a component.
func (d apiDocument) resolve(t testing.TB, schema apiSchema) apiSchema {
	t.Helper()
	if schema.Ref == "" {
		return schema
	}
	target, ok := d.schemas[strings.TrimPrefix(schema.Ref, "#/components/schemas/")]
	if !ok {
		t.Fatalf("%s is not a schema that is read from %s", schema.Ref, openAPIFile)
	}
	return target
}

func (d apiDocument) request(t *testing.T, method, path string) apiSchema {
	t.Helper()
	return d.resolve(t, d.paths[path][method].RequestBody.Content["application/json"].Schema)
}

func (d apiDocument) response(t *testing.T, method, path, code string) apiSchema {
	t.Helper()
	return d.resolve(t, d.paths[path][method].Responses[code].Content["application/json"].Schema)
}

// compare reports each difference between a decoded JSON value and its schema.
// A full value holds every property. Any other value holds only the properties
// that are always there, so its keys are the required ones.
func (d apiDocument) compare(t testing.TB, at string, schema apiSchema, value any, full bool) {
	t.Helper()
	schema = d.resolve(t, schema)
	switch v := value.(type) {
	case map[string]any:
		if schema.Type != "object" {
			t.Errorf("%s is an object, the document says %q", at, schema.Type)
			return
		}
		if schema.Values != nil {
			for key := range v {
				d.compare(t, at+"."+key, *schema.Values, v[key], full)
			}
			return
		}
		want := slices.Sorted(maps.Keys(schema.Properties))
		if !full {
			want = slices.Sorted(slices.Values(schema.Required))
		}
		if got := slices.Sorted(maps.Keys(v)); !slices.Equal(got, want) {
			t.Errorf("%s has the keys %q, the document says %q", at, got, want)
		}
		for key := range v {
			if property, ok := schema.Properties[key]; ok {
				d.compare(t, at+"."+key, property, v[key], full)
			}
		}
	case []any:
		if schema.Type != "array" || schema.Items == nil {
			t.Errorf("%s is an array, the document says %q", at, schema.Type)
			return
		}
		for i := range v {
			d.compare(t, fmt.Sprintf("%s[%d]", at, i), *schema.Items, v[i], full)
		}
	case json.Number:
		// A client decodes an integer into an integer type, which takes neither
		// a fraction nor an exponent.
		if _, err := strconv.ParseInt(v.String(), 10, 64); schema.Type != "integer" || err != nil {
			t.Errorf("%s is the number %s, the document says %q", at, v, schema.Type)
		}
	default:
		want := map[string]string{"string": "string", "boolean": "bool"}[schema.Type]
		if got := fmt.Sprintf("%T", value); got != want {
			t.Errorf("%s is a %s, the document says %q", at, got, schema.Type)
		}
	}
}

// fill gives every field in v a value that is not zero, so no field is left out
// of the JSON.
func fill(t *testing.T, v reflect.Value) {
	t.Helper()
	if v.Type() == reflect.TypeFor[time.Time]() {
		v.Set(reflect.ValueOf(time.Date(2025, 11, 5, 10, 0, 0, 0, time.UTC)))
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.String:
		v.SetString("x")
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0))
	case reflect.Map:
		value := reflect.New(v.Type().Elem()).Elem()
		fill(t, value)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(reflect.ValueOf("k"), value)
	case reflect.Struct:
		for i := range v.NumField() {
			fill(t, v.Field(i))
		}
	default:
		t.Fatalf("fill does not know %s", v.Type())
	}
}

func filled[T any](t *testing.T) T {
	t.Helper()
	var v T
	fill(t, reflect.ValueOf(&v).Elem())
	return v
}

// serve sends one request to the real routes and handlers over storage.
func serve(t *testing.T, storage common.Storage, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	router, _ := setupTestRouter(t, storage)
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(string(data)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// decodeJSON keeps each number as it is written, so a fraction is not lost.
func decodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("%s: more than one JSON value", data)
	}
	return value
}

// errorRecorder keeps the errors that compare reports.
type errorRecorder struct {
	testing.TB
	errors []string
}

func (r *errorRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// TestOpenAPIReplicationIntegers changes each integer of a real response to
// another number.
func TestOpenAPIReplicationIntegers(t *testing.T) {
	d := readAPIDocument(t)
	const id, path = "p", "/replication/status/{id}"
	storage := NewMockStorageWithReplication()
	storage.replicationMgr.policies[id] = filled[common.ReplicationPolicy](t)
	status := filled[replication.ReplicationStatus](t)
	storage.replicationMgr.replicationStatuses[id] = &status
	w := serve(t, storage, http.MethodGet, strings.Replace(path, "{id}", id, 1), struct{}{})
	schema := d.response(t, "get", path, "200")
	response, ok := decodeJSON(t, w.Body.Bytes()).(map[string]any)
	if !ok {
		t.Fatalf("%d %s is not an object", w.Code, w.Body)
	}

	integers := 0
	for name, property := range schema.Properties {
		if property.Type != "integer" {
			continue
		}
		integers++
		for number, valid := range map[string]bool{"2": true, "-2": true, "1.5": false, "1e-1": false, "1e30": false} {
			changed := maps.Clone(response)
			changed[name] = decodeJSON(t, []byte(number))
			recorder := &errorRecorder{TB: t}
			d.compare(recorder, "response", schema, changed, true)
			if got := len(recorder.errors) == 0; got != valid {
				t.Errorf("%s = %s is accepted: %t, want %t (%q)", name, number, got, valid, recorder.errors)
			}
		}
	}
	if integers == 0 {
		t.Errorf("GET %s has no integer", path)
	}
}

// TestOpenAPIReplicationPolicyRequest sends exactly the required properties of
// the document, which the server accepts, and then leaves each of them out.
func TestOpenAPIReplicationPolicyRequest(t *testing.T) {
	d := readAPIDocument(t)
	const path = "/replication/policies"
	schema := d.request(t, "post", path)

	body := map[string]any{}
	for _, name := range schema.Required {
		if body[name] = schema.Properties[name].Example; body[name] == nil {
			t.Fatalf("the required property %q has no example", name)
		}
	}
	storage := NewMockStorageWithReplication()
	if w := serve(t, storage, http.MethodPost, path, body); w.Code != http.StatusCreated {
		t.Errorf("only the required properties %q: %d %s", schema.Required, w.Code, w.Body)
	}
	for _, policy := range storage.replicationMgr.policies {
		if want := schema.Properties["enabled"].Default; policy.Enabled != want {
			t.Errorf("enabled is %v when it is absent, the document says %v", policy.Enabled, want)
		}
		if want := schema.Properties["replication_mode"].Default; string(policy.ReplicationMode) != want {
			t.Errorf("replication_mode is %q when it is absent, the document says %v", policy.ReplicationMode, want)
		}
	}

	for _, name := range schema.Required {
		less := maps.Clone(body)
		delete(less, name)
		if w := serve(t, NewMockStorageWithReplication(), http.MethodPost, path, less); w.Code != http.StatusBadRequest {
			t.Errorf("without the required property %q: %d, want 400", name, w.Code)
		}
	}

	request := filled[AddReplicationPolicyRequest](t)
	request.ReplicationMode = common.ReplicationModeOpaque
	if w := serve(t, NewMockStorageWithReplication(), http.MethodPost, path, request); w.Code != http.StatusCreated {
		t.Errorf("every property: %d %s", w.Code, w.Body)
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	d.compare(t, "request", schema, decodeJSON(t, data), true)
}

// TestOpenAPIReplicationTriggerRequest does the same for a trigger, which needs
// no property and no body.
func TestOpenAPIReplicationTriggerRequest(t *testing.T) {
	d := readAPIDocument(t)
	const path = "/replication/trigger"
	schema := d.request(t, "post", path)
	if len(schema.Required) != 0 || d.paths[path]["post"].RequestBody.Required {
		t.Errorf("the document requires a body or the properties %q, the server does not", schema.Required)
	}

	router, _ := setupTestRouter(t, NewMockStorageWithReplication())
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1"+path, http.NoBody))
	if w.Code != http.StatusOK {
		t.Errorf("no body: %d %s", w.Code, w.Body)
	}

	request := filled[TriggerReplicationRequest](t)
	storage := NewMockStorageWithReplication()
	storage.replicationMgr.policies[request.PolicyID] = common.ReplicationPolicy{ID: request.PolicyID}
	if w := serve(t, storage, http.MethodPost, path, request); w.Code != http.StatusOK {
		t.Errorf("every property: %d %s", w.Code, w.Body)
	}
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	d.compare(t, "request", schema, decodeJSON(t, data), true)
}

// TestOpenAPIReplicationTriggerInvalidRequest sends bodies that the document
// does not allow. The answer is the documented 400 and nothing is synced. A body
// that is absent or empty is allowed.
func TestOpenAPIReplicationTriggerInvalidRequest(t *testing.T) {
	d := readAPIDocument(t)
	const path = "/replication/trigger"
	for name, tt := range map[string]struct {
		body  string
		code  int
		calls int
	}{
		"numeric policy":   {`{"policy_id":5}`, http.StatusBadRequest, 0},
		"text for a flag":  {`{"policy_id":"p","parallel":"yes"}`, http.StatusBadRequest, 0},
		"no JSON":          {`policy_id=p`, http.StatusBadRequest, 0},
		"incomplete JSON":  {`{"policy_id":"p"`, http.StatusBadRequest, 0},
		"an array":         {`[]`, http.StatusBadRequest, 0},
		"null":             {`null`, http.StatusBadRequest, 0},
		"null policy":      {`{"policy_id":null}`, http.StatusBadRequest, 0},
		"null flag":        {`{"policy_id":"p","parallel":null}`, http.StatusBadRequest, 0},
		"null count":       {`{"policy_id":"p","worker_count":null}`, http.StatusBadRequest, 0},
		"two values":       {`{} {"policy_id":"p"}`, http.StatusBadRequest, 0},
		"empty body":       {"", http.StatusOK, 1},
		"empty object":     {`{}`, http.StatusOK, 1},
		"a line end alone": {"\n", http.StatusOK, 1},
	} {
		t.Run(name, func(t *testing.T) {
			storage := NewMockStorageWithReplication()
			router, _ := setupTestRouter(t, storage)
			req := httptest.NewRequest(http.MethodPost, "/api/v1"+path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tt.code {
				t.Errorf("%q: %d %s, want %d", tt.body, w.Code, w.Body, tt.code)
			}
			if storage.replicationMgr.syncCalls != tt.calls {
				t.Errorf("%q: %d sync calls, want %d", tt.body, storage.replicationMgr.syncCalls, tt.calls)
			}
			if w.Code == http.StatusBadRequest {
				d.compare(t, "response", d.response(t, "post", path, "400"), decodeJSON(t, w.Body.Bytes()), true)
			}
		})
	}
}

// TestOpenAPIMultipartUpload sends each field of the multipart form, and then
// leaves each of them out. The server refuses exactly the forms that the
// document does not allow, with the documented 400, and stores nothing then.
func TestOpenAPIMultipartUpload(t *testing.T) {
	d := readAPIDocument(t)
	const path = "/objects/{key}"
	schema := d.paths[path]["put"].RequestBody.Content["multipart/form-data"].Schema
	names := slices.Sorted(maps.Keys(schema.Properties))
	if want := []string{"file", "metadata"}; !slices.Equal(names, want) {
		t.Fatalf("the form has the fields %q, want %q", names, want)
	}
	for _, absent := range append(names, "") {
		t.Run("without "+absent, func(t *testing.T) {
			var form bytes.Buffer
			writer := multipart.NewWriter(&form)
			if absent != "file" {
				part, err := writer.CreateFormFile("file", "a.txt")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := part.Write([]byte("a report")); err != nil {
					t.Fatal(err)
				}
			}
			if absent != "metadata" {
				if err := writer.WriteField("metadata", `{"content_type":"text/plain"}`); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			storage := NewMockStorage()
			router, _ := setupTestRouter(t, storage)
			req := httptest.NewRequest(http.MethodPut, "/api/v1/objects/a.txt", &form)
			req.Header.Set("Content-Type", writer.FormDataContentType())
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			want := http.StatusCreated
			if slices.Contains(schema.Required, absent) {
				want = http.StatusBadRequest
			}
			if w.Code != want {
				t.Fatalf("%d %s, but the document requires %q", w.Code, w.Body, schema.Required)
			}
			stored, err := storage.Exists(t.Context(), "a.txt")
			if err != nil {
				t.Fatal(err)
			}
			if stored != (want == http.StatusCreated) {
				t.Errorf("the object is stored: %t, but the answer is %d", stored, w.Code)
			}
			if want == http.StatusBadRequest {
				d.compare(t, "response", d.response(t, "put", path, "400"), decodeJSON(t, w.Body.Bytes()), true)
			}
		})
	}
}

// TestOpenAPIReplicationResponses compares the keys of real responses with
// their schemas: all keys when every field has a value, and the required keys
// when none has.
func TestOpenAPIReplicationResponses(t *testing.T) {
	d := readAPIDocument(t)
	const id = "p"
	for _, full := range []bool{true, false} {
		var policy common.ReplicationPolicy
		var status replication.ReplicationStatus
		var result common.SyncResult
		name := "no field has a value"
		if full {
			name = "every field has a value"
			policy = filled[common.ReplicationPolicy](t)
			status = filled[replication.ReplicationStatus](t)
			result = filled[common.SyncResult](t)
		}
		storage := NewMockStorageWithReplication()
		storage.replicationMgr.policies[id] = policy
		storage.replicationMgr.replicationStatuses[id] = &status
		storage.replicationMgr.syncAllResult = &result

		t.Run(name, func(t *testing.T) {
			for _, op := range []struct{ method, path string }{
				{http.MethodGet, "/replication/policies"},
				{http.MethodGet, "/replication/policies/{id}"},
				{http.MethodGet, "/replication/status/{id}"},
				{http.MethodPost, "/replication/trigger"},
			} {
				at := op.method + " " + op.path
				w := serve(t, storage, op.method, strings.Replace(op.path, "{id}", id, 1), struct{}{})
				if w.Code != http.StatusOK {
					t.Errorf("%s: %d %s", at, w.Code, w.Body)
					continue
				}
				schema := d.response(t, strings.ToLower(op.method), op.path, "200")
				d.compare(t, at, schema, decodeJSON(t, w.Body.Bytes()), full)
			}
		})
	}
}

// TestOpenAPIReplicationErrors checks that the document has the status code of
// a policy that does not exist.
func TestOpenAPIReplicationErrors(t *testing.T) {
	d := readAPIDocument(t)
	storage, _ := persistentReplication(t, time.Hour)
	const path = "/replication/trigger"
	w := serve(t, storage, http.MethodPost, path, TriggerReplicationRequest{PolicyID: "absent"})
	if w.Code != http.StatusNotFound {
		t.Errorf("POST %s: %d, want 404", path, w.Code)
	}
	if _, ok := d.paths[path]["post"].Responses["404"]; !ok {
		t.Errorf("POST %s answers 404, which is not in the document", path)
	}
}

// persistentReplication returns a storage with the replication manager that
// the servers use.
func persistentReplication(t *testing.T, interval time.Duration) (common.Storage, *replication.PersistentReplicationManager) {
	t.Helper()
	manager, err := replication.NewPersistentReplicationManager(nil,
		filepath.Join(t.TempDir(), "policies.json"), interval, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &realReplicationStorage{MockStorageWithReplication: NewMockStorageWithReplication(), mgr: manager}, manager
}

// checkSameID checks that the document says what a second policy with the same
// ID does with a backend that replaces the first and with one that refuses the
// second.
func (d apiDocument) checkSameID(t *testing.T, path string) {
	t.Helper()
	op := d.paths[path]["post"]
	for _, want := range []string{"replaces the stored one and the answer is 201", "the answer is 409 and the stored one stays"} {
		if !strings.Contains(op.Description, want) {
			t.Errorf("the description of POST %s does not say %q: %q", path, want, op.Description)
		}
	}
	for _, code := range []string{"201", "409"} {
		if _, ok := op.Responses[code]; !ok {
			t.Errorf("POST %s answers %s, which is not in the document", path, code)
		}
	}
}

// TestOpenAPIReplicationPolicyReplaced adds two policies with the same ID.
func TestOpenAPIReplicationPolicyReplaced(t *testing.T) {
	const path = "/replication/policies"
	storage, manager := persistentReplication(t, time.Hour)
	for _, bucket := range []string{"first", "second"} {
		w := serve(t, storage, http.MethodPost, path, AddReplicationPolicyRequest{
			ID: "p", SourceBackend: "memory", DestinationBackend: "s3",
			DestinationSettings: map[string]string{"bucket": bucket}, CheckIntervalSeconds: 300,
		})
		if w.Code != http.StatusCreated {
			t.Fatalf("destination %s: %d %s", bucket, w.Code, w.Body)
		}
	}
	policies, err := manager.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(policies) != 1 || policies[0].DestinationSettings["bucket"] != "second" {
		t.Errorf("the policies are %+v, want only the second one", policies)
	}
	readAPIDocument(t).checkSameID(t, path)
}

// TestOpenAPIReplicationRuns lets the manager run policies whose own interval
// is a day, and triggers a policy that is not enabled. The document must say
// which policies run, and when.
func TestOpenAPIReplicationRuns(t *testing.T) {
	const path, trigger = "/replication/policies", "/replication/trigger"
	storage, manager := persistentReplication(t, 5*time.Millisecond)
	for id, enabled := range map[string]bool{"a": true, "b": true, "off": false} {
		w := serve(t, storage, http.MethodPost, path, AddReplicationPolicyRequest{
			ID: id, SourceBackend: "memory", DestinationBackend: "memory", CheckIntervalSeconds: 86400, Enabled: enabled,
		})
		if w.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
	}
	lastRun := func(id string) time.Time {
		policy, err := manager.GetPolicy(id)
		if err != nil {
			t.Fatal(err)
		}
		if policy.CheckInterval != 24*time.Hour {
			t.Errorf("%s has the interval %s, want a day", id, policy.CheckInterval)
		}
		return policy.LastSyncTime
	}

	var running sync.WaitGroup
	running.Go(func() { manager.Run(t.Context()) })
	t.Cleanup(func() {
		manager.Stop()
		running.Wait()
	})
	for _, id := range []string{"a", "b"} {
		var last time.Time
		for run := range 2 {
			deadline := time.Now().Add(10 * time.Second)
			for !lastRun(id).After(last) {
				if time.Now().After(deadline) {
					t.Fatalf("%s had %d runs, want 2", id, run)
				}
				time.Sleep(time.Millisecond)
			}
			last = lastRun(id)
		}
	}

	for _, tt := range []struct {
		request TriggerReplicationRequest
		runs    bool
	}{
		{TriggerReplicationRequest{}, false},
		{TriggerReplicationRequest{PolicyID: "off"}, true},
	} {
		if w := serve(t, storage, http.MethodPost, trigger, tt.request); w.Code != http.StatusOK {
			t.Fatalf("%+v: %d %s", tt.request, w.Code, w.Body)
		}
		if ran := !lastRun("off").IsZero(); ran != tt.runs {
			t.Errorf("%+v: the policy that is not enabled ran: %t, want %t", tt.request, ran, tt.runs)
		}
	}

	d := readAPIDocument(t)
	policy := d.schemas["ReplicationPolicyRequest"].Properties
	answer := d.schemas["ReplicationPolicyResponse"].Properties
	for _, tt := range []struct{ at, description, want string }{
		{"the interval of a request", policy["check_interval_seconds"].Description, "on the interval of the server"},
		{"the interval of a response", answer["check_interval_seconds"].Description, "on the interval of the server"},
		{"enabled of a request", policy["enabled"].Description, "a trigger that names it runs it anyway"},
		{"enabled of a response", answer["enabled"].Description, "a trigger that names it runs it anyway"},
		{"a trigger", d.paths[trigger]["post"].Description, "every enabled policy"},
		{"the policy of a trigger", d.request(t, "post", trigger).Properties["policy_id"].Description, "every enabled policy"},
	} {
		if !strings.Contains(tt.description, tt.want) {
			t.Errorf("the description of %s is %q, want one with %q", tt.at, tt.description, tt.want)
		}
	}
}

// TestOpenAPILifecyclePolicyReplaced does the same for lifecycle policies.
func TestOpenAPILifecyclePolicyReplaced(t *testing.T) {
	const path = "/policies"
	storage := memory.New()
	for _, prefix := range []string{"first/", "second/"} {
		w := serve(t, storage, http.MethodPost, path, AddPolicyRequest{
			ID: "p", Prefix: prefix, RetentionSeconds: 60, Action: "delete",
		})
		if w.Code != http.StatusCreated {
			t.Fatalf("prefix %s: %d %s", prefix, w.Code, w.Body)
		}
	}
	policies, err := storage.GetPolicies()
	if err != nil {
		t.Fatal(err)
	}
	if len(policies) != 1 || policies[0].Prefix != "second/" {
		t.Errorf("the policies are %+v, want only the second one", policies)
	}
	readAPIDocument(t).checkSameID(t, path)
}

// TestOpenAPIPolicyRefused adds two policies with the same ID to backends that
// refuse the second one, and compares the answer with the document.
func TestOpenAPIPolicyRefused(t *testing.T) {
	d := readAPIDocument(t)
	lifecycle, replicated := newMockLifecycleStorage(), NewMockStorageWithReplication()
	for _, tc := range []struct {
		path          string
		storage       common.Storage
		first, second any
		stored        func() string // the destination or the prefix of the policy that is stored
	}{
		{
			"/policies", lifecycle,
			AddPolicyRequest{ID: "p", Prefix: "first", RetentionSeconds: 60, Action: "delete"},
			AddPolicyRequest{ID: "p", Prefix: "second", RetentionSeconds: 60, Action: "delete"},
			func() string { return lifecycle.policies[0].Prefix },
		},
		{
			"/replication/policies", replicated,
			AddReplicationPolicyRequest{ID: "p", SourceBackend: "memory", DestinationBackend: "first", CheckIntervalSeconds: 300},
			AddReplicationPolicyRequest{ID: "p", SourceBackend: "memory", DestinationBackend: "second", CheckIntervalSeconds: 300},
			func() string { return replicated.replicationMgr.policies["p"].DestinationBackend },
		},
	} {
		t.Run(tc.path, func(t *testing.T) {
			if w := serve(t, tc.storage, http.MethodPost, tc.path, tc.first); w.Code != http.StatusCreated {
				t.Fatalf("the first policy: %d %s", w.Code, w.Body)
			}
			w := serve(t, tc.storage, http.MethodPost, tc.path, tc.second)
			if w.Code != http.StatusConflict {
				t.Fatalf("the second policy: %d %s, want 409", w.Code, w.Body)
			}
			if got := tc.stored(); got != "first" {
				t.Errorf("the stored policy is the one of %q, want the first", got)
			}
			d.checkSameID(t, tc.path)
			d.compare(t, "POST "+tc.path, d.response(t, "post", tc.path, "409"), decodeJSON(t, w.Body.Bytes()), true)
		})
	}
}
