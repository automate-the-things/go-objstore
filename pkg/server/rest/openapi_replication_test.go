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
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin/binding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openAPIProperty is the part of a schema property that these tests read.
type openAPIProperty struct {
	Type        string `yaml:"type"`
	Description string `yaml:"description"`
	MinLength   int    `yaml:"minLength"`
	Minimum     int    `yaml:"minimum"`
	Maximum     int64  `yaml:"maximum"`
	Default     any    `yaml:"default"`
	Example     any    `yaml:"example"`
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
			assert.Equal(t, 1, property.Minimum, "minimum of %s", name)
			body[name] = property.Minimum - 1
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

// TestReplicationEncryptionSchema_NamesEncrypterFactory holds the condition of
// the encryption block in the API reference: a server accepts the block, but
// only an encrypter factory set by a Go application makes it encrypt.
func TestReplicationEncryptionSchema_NamesEncrypterFactory(t *testing.T) {
	policy := openAPISchemaNamed(t, "ReplicationEncryptionPolicy")
	assert.Contains(t, policy.Description, "only in a Go application that sets an encrypter factory")
	assert.Contains(t, policy.Description, "server binaries do not set factories")

	layer := openAPISchemaNamed(t, "ReplicationEncryptionConfig")
	assert.Contains(t, layer.Description, "the factory chooses the key")
	assert.Contains(t, layer.Properties["default_key"].Description, "the encrypter factory chooses the key")
}
