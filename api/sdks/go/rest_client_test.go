// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"context"
	"net/http"
	"testing"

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
	"no count":             `{"policies":[]}`,
	"empty with a count":   `{"count":1,"policies":[]}`,
	"shorter than count":   `{"count":2,"policies":[{"id":"p1","action":"delete"}]}`,
	"longer than count":    `{"count":0,"policies":[{"id":"p1","action":"delete"}]}`,
	"null entry":           `{"count":2,"policies":[{"id":"p1","action":"delete"},null]}`,
	"no action":            `{"count":1,"policies":[{"id":"p1","prefix":"packs/"}]}`,
	"empty action":         `{"count":1,"policies":[{"id":"p1","action":""}]}`,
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

func TestRESTClient_GetPolicies_Empty(t *testing.T) {
	policies, err := restServer(t, answer(`{"count":0,"policies":[]}`)).GetPolicies(context.Background(), "")
	require.NoError(t, err)
	assert.Empty(t, policies)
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
