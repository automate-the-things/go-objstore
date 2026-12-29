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
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQUICClient_NewClient(t *testing.T) {
	config := &ClientConfig{
		Protocol:           ProtocolQUIC,
		Address:            "localhost:4433",
		UseTLS:             true,
		InsecureSkipVerify: true,
		ConnectionTimeout:  10 * time.Second,
	}

	client, err := newQUICClient(config)
	require.NoError(t, err)
	assert.NotNil(t, client)
	assert.Equal(t, "https://localhost:4433", client.baseURL)
}

func TestQUICClient_NewClient_InvalidConfig(t *testing.T) {
	_, err := newQUICClient(nil)
	assert.Equal(t, ErrInvalidConfig, err)
}

func TestQUICClient_Close(t *testing.T) {
	config := &ClientConfig{
		Protocol:           ProtocolQUIC,
		Address:            "localhost:4433",
		UseTLS:             true,
		InsecureSkipVerify: true,
	}

	client, err := newQUICClient(config)
	require.NoError(t, err)

	err = client.Close()
	assert.NoError(t, err)
}

func TestQUICClient_Interface(t *testing.T) {
	// Verify QUICClient implements Client interface at compile time
	var _ Client = (*QUICClient)(nil)
}

// incompleteExists are existence answers, over QUIC, MCP or a Unix socket, that do
// not say whether the object exists.
var incompleteExists = map[string]string{
	"no value":   `{}`,
	"null value": `{"exists":null}`,
	"null":       `null`,
}

func TestQUICClient_Exists_Incomplete(t *testing.T) {
	for name, body := range incompleteExists {
		t.Run(name, func(t *testing.T) {
			exists, err := quicServer(t, answer(body)).Exists(context.Background(), "k")
			require.ErrorIs(t, err, ErrOperationFailed)
			assert.False(t, exists)
		})
	}
}

func TestQUICClient_Exists_NotFound(t *testing.T) {
	exists, err := quicServer(t, answer(`{"exists":false}`)).Exists(context.Background(), "k")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestQUICClient_GetPolicies_Malformed(t *testing.T) {
	for name, body := range malformedPolicyLists {
		t.Run(name, func(t *testing.T) {
			policies, err := quicServer(t, answer(body)).GetPolicies(context.Background(), "")
			require.ErrorIs(t, err, ErrOperationFailed)
			assert.Nil(t, policies)
		})
	}
}

func TestQUICClient_GetPolicies_Empty(t *testing.T) {
	policies, err := quicServer(t, answer(`{"count":0,"policies":[]}`)).GetPolicies(context.Background(), "")
	require.NoError(t, err)
	assert.Empty(t, policies)
}

// TestQUICClient_List_Page tells an empty page from an answer without the list
// or without the completion flag, which no server sends. The QUIC server
// sends null for the empty page of a local or memory backend.
func TestQUICClient_List_Page(t *testing.T) {
	for name, tc := range map[string]struct {
		body  string
		valid bool
	}{
		"empty page":       {`{"objects":[],"truncated":false}`, true},
		"null objects":     {`{"objects":null,"truncated":false}`, true},
		"no objects":       {`{"truncated":false}`, false},
		"null":             {`null`, false},
		"no flag":          {`{"objects":[]}`, false},
		"no flag, token":   {`{"objects":[{"key":"a"}],"next_token":"t"}`, false},
		"null flag, token": {`{"objects":[{"key":"a"}],"next_token":"t","truncated":null}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			page, err := quicServer(t, answer(tc.body)).List(context.Background(), nil)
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

func TestQUICClient_FieldMissing(t *testing.T) {
	answers := append([]answerCase{
		{"Health", `{"status":"healthy"}`, "without the field protocol"},
		{"Health", `{"status":"healthy","protocol":"h3"}`, ""},
		{"List", `{"objects":[null],"truncated":false}`, "has no key"},
		{"List", `{"objects":[{"metadata":{"size":1}}],"truncated":false}`, "has no key"},
	}, fieldAnswers...)
	checkAnswers(t, fieldCalls, answers, func(t *testing.T, h http.HandlerFunc) Client { return quicServer(t, h) })
}

func TestQUICClient_ReplicationFieldMissing(t *testing.T) {
	checkAnswers(t, replicationCalls, replicationAnswers, func(t *testing.T, h http.HandlerFunc) Client { return quicServer(t, h) })
}

func TestQUICClient_TriggerReplication_Answers(t *testing.T) {
	checkTriggerAnswers(t, func(t *testing.T, h http.HandlerFunc) Client { return quicServer(t, h) })
}

func TestQUICClient_ApplyPolicies_Answers(t *testing.T) {
	checkApplyAnswers(t, func(t *testing.T, h http.HandlerFunc) Client { return quicServer(t, h) })
}

func TestQUICClient_ReplicationPolicy_DefaultSource(t *testing.T) {
	checkDefaultSource(t, func(t *testing.T, h http.HandlerFunc) Client { return quicServer(t, h) })
}

func TestQUICClient_GetReplicationStatus_Answers(t *testing.T) {
	checkStatusAnswers(t, func(t *testing.T, h http.HandlerFunc) Client { return quicServer(t, h) })
}

// quicCalls sends one request with each public method of QUICClient.
var quicCalls = map[string]func(context.Context, *QUICClient) error{
	"Put": func(ctx context.Context, c *QUICClient) error {
		_, err := c.Put(ctx, "k", []byte("d"), &Metadata{ContentType: "text/plain"})
		return err
	},
	"PutStream": func(ctx context.Context, c *QUICClient) error {
		_, err := c.PutStream(ctx, "k", bytes.NewReader([]byte("d")), 1, nil)
		return err
	},
	"Get": func(ctx context.Context, c *QUICClient) error {
		_, err := c.Get(ctx, "k")
		return err
	},
	"GetStream": func(ctx context.Context, c *QUICClient) error {
		body, _, err := c.GetStream(ctx, "k")
		if err != nil {
			return err
		}
		return body.Close()
	},
	"Delete": func(ctx context.Context, c *QUICClient) error { return c.Delete(ctx, "k") },
	"List": func(ctx context.Context, c *QUICClient) error {
		_, err := c.List(ctx, nil)
		return err
	},
	"Exists": func(ctx context.Context, c *QUICClient) error {
		_, err := c.Exists(ctx, "k")
		return err
	},
	"GetMetadata": func(ctx context.Context, c *QUICClient) error {
		_, err := c.GetMetadata(ctx, "k")
		return err
	},
	"UpdateMetadata": func(ctx context.Context, c *QUICClient) error {
		return c.UpdateMetadata(ctx, "k", &Metadata{ContentType: "text/plain"})
	},
	"Health": func(ctx context.Context, c *QUICClient) error {
		_, err := c.Health(ctx)
		return err
	},
	"Archive": func(ctx context.Context, c *QUICClient) error { return c.Archive(ctx, "k", "local", nil) },
	"AddPolicy": func(ctx context.Context, c *QUICClient) error {
		return c.AddPolicy(ctx, &LifecyclePolicy{ID: "p", Action: "delete"})
	},
	"RemovePolicy": func(ctx context.Context, c *QUICClient) error { return c.RemovePolicy(ctx, "p") },
	"GetPolicies": func(ctx context.Context, c *QUICClient) error {
		_, err := c.GetPolicies(ctx, "")
		return err
	},
	"ApplyPolicies": func(ctx context.Context, c *QUICClient) error {
		_, err := c.ApplyPolicies(ctx)
		return err
	},
	"AddReplicationPolicy": func(ctx context.Context, c *QUICClient) error {
		return c.AddReplicationPolicy(ctx, &ReplicationPolicy{ID: "p"})
	},
	"RemoveReplicationPolicy": func(ctx context.Context, c *QUICClient) error {
		return c.RemoveReplicationPolicy(ctx, "p")
	},
	"GetReplicationPolicies": func(ctx context.Context, c *QUICClient) error {
		_, err := c.GetReplicationPolicies(ctx)
		return err
	},
	"GetReplicationPolicy": func(ctx context.Context, c *QUICClient) error {
		_, err := c.GetReplicationPolicy(ctx, "p")
		return err
	},
	"TriggerReplication": func(ctx context.Context, c *QUICClient) error {
		_, err := c.TriggerReplication(ctx, nil)
		return err
	},
	"GetReplicationStatus": func(ctx context.Context, c *QUICClient) error {
		_, err := c.GetReplicationStatus(ctx, "p")
		return err
	},
}

// TestQUICClient_SendsConfiguredHeaders checks that every public method sends
// the token, the tenant and the custom headers. The server refuses a request
// without them, and a method that quicCalls does not call fails the test.
func TestQUICClient_SendsConfiguredHeaders(t *testing.T) {
	methods := reflect.TypeFor[*QUICClient]()
	for i := range methods.NumMethod() {
		name := methods.Method(i).Name
		if name == "Close" { // sends no request
			continue
		}
		t.Run(name, func(t *testing.T) {
			call, ok := quicCalls[name]
			require.True(t, ok, "add %s to quicCalls", name)

			var sent []http.Header
			c := quicServer(t, func(w http.ResponseWriter, r *http.Request) {
				sent = append(sent, r.Header.Clone())
				if r.Header.Get("Authorization") != "Bearer secret" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(http.StatusTeapot)
			})
			c.config.Token = "secret"
			c.config.TenantID = "tenant-a"
			c.config.Headers = map[string]string{"X-Correlation-ID": "req-1"}

			err := call(context.Background(), c)
			require.ErrorContains(t, err, "418", "the server did not accept the credentials")
			require.Len(t, sent, 1)
			assert.Equal(t, "Bearer secret", sent[0].Get("Authorization"))
			assert.Equal(t, "tenant-a", sent[0].Get("X-Tenant-ID"))
			assert.Equal(t, "req-1", sent[0].Get("X-Correlation-ID"))
		})
	}
}

// TestQUICClient_Exists_Authenticated checks that a server that wants
// credentials answers an existence check.
func TestQUICClient_Exists_Authenticated(t *testing.T) {
	c := quicServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" || r.Header.Get("X-Tenant-ID") != "tenant-a" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		answer(`{"exists":true}`)(w, r)
	})
	c.config.Token = "secret"
	c.config.TenantID = "tenant-a"

	exists, err := c.Exists(context.Background(), "packs/p")
	require.NoError(t, err)
	assert.True(t, exists)
}
