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
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testRPCError lets a test handler return a JSON-RPC error with a specific
// application error code.
type testRPCError struct {
	code int
	msg  string
}

func (e *testRPCError) Error() string { return e.msg }

// unixTestServer is a minimal JSON-RPC 2.0 server listening on a Unix socket
// used only for unit tests.  handler is called for each incoming request and
// must return (result, error).
type unixTestServer struct {
	listener net.Listener
	handler  func(method string, params json.RawMessage) (any, error)
}

func newUnixTestServer(t *testing.T, handler func(method string, params json.RawMessage) (any, error)) (*unixTestServer, string) {
	t.Helper()

	dir := t.TempDir()
	sockPath := filepath.Join(dir, "test.sock")

	ln, err := net.Listen("unix", sockPath)
	require.NoError(t, err)

	srv := &unixTestServer{listener: ln, handler: handler}
	go srv.serve()

	t.Cleanup(func() { ln.Close() })

	return srv, sockPath
}

func (s *unixTestServer) serve() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return // listener closed
		}
		go s.handleConn(conn)
	}
}

func (s *unixTestServer) handleConn(conn net.Conn) {
	defer conn.Close()

	scanner := bufio.NewScanner(conn)
	for scanner.Scan() {
		line := scanner.Bytes()

		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params,omitempty"`
			ID      any             `json:"id"`
		}

		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}

		result, rpcErr := s.handler(req.Method, req.Params)

		resp := map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
		}
		if rpcErr != nil {
			code := -32603
			var coded *testRPCError
			if errors.As(rpcErr, &coded) {
				code = coded.code
			}
			resp["error"] = map[string]any{
				"code":    code,
				"message": rpcErr.Error(),
			}
		} else if result != nil {
			resp["result"] = result
		}

		data, _ := json.Marshal(resp)
		data = append(data, '\n')
		_, _ = conn.Write(data)
	}
}

func newUnixClientForTest(t *testing.T, sockPath string) *UnixClient {
	t.Helper()
	client, err := newUnixClient(&ClientConfig{
		Protocol: ProtocolUnix,
		Address:  sockPath,
	})
	require.NoError(t, err)
	return client
}

// TestUnixClient_Interface verifies compile-time interface satisfaction.
func TestUnixClient_Interface(t *testing.T) {
	var _ Client = (*UnixClient)(nil)
}

// TestUnixClient_NewClient_InvalidConfig checks nil-config guard.
func TestUnixClient_NewClient_InvalidConfig(t *testing.T) {
	_, err := newUnixClient(nil)
	assert.Equal(t, ErrInvalidConfig, err)
}

// TestUnixClient_NewClient_MissingAddress checks empty socket path guard.
func TestUnixClient_NewClient_MissingAddress(t *testing.T) {
	_, err := newUnixClient(&ClientConfig{Protocol: ProtocolUnix, Address: ""})
	assert.ErrorIs(t, err, ErrInvalidConfig)
}

// TestUnixClient_NewClient_DialFailure checks connection failure when socket does not exist.
func TestUnixClient_NewClient_DialFailure(t *testing.T) {
	_, err := newUnixClient(&ClientConfig{
		Protocol: ProtocolUnix,
		Address:  filepath.Join(t.TempDir(), "no-such.sock"),
	})
	assert.ErrorIs(t, err, ErrConnectionFailed)
}

// TestUnixClient_Health exercises the health call.
func TestUnixClient_Health(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "health", method)
		return map[string]any{"status": "healthy", "version": "1.0.0"}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	health, err := client.Health(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "healthy", health.Status)
	assert.Equal(t, "1.0.0", health.Message)
}

// TestUnixClient_Put exercises the put call.
func TestUnixClient_Put(t *testing.T) {
	payload := []byte("hello unix")

	_, sockPath := newUnixTestServer(t, func(method string, params json.RawMessage) (any, error) {
		assert.Equal(t, "put", method)

		var p map[string]any
		require.NoError(t, json.Unmarshal(params, &p))
		assert.Equal(t, "test-key", p["key"])

		decoded, err := base64.StdEncoding.DecodeString(p["data"].(string))
		require.NoError(t, err)
		assert.Equal(t, payload, decoded)

		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	result, err := client.Put(context.Background(), "test-key", payload, nil)
	require.NoError(t, err)
	assert.True(t, result.Success)
}

// TestUnixClient_Put_EmptyKey validates key check.
func TestUnixClient_Put_EmptyKey(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	_, err := client.Put(context.Background(), "", []byte("data"), nil)
	assert.Equal(t, ErrInvalidKey, err)
}

// TestUnixClient_Put_NilData validates data check.
func TestUnixClient_Put_NilData(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	_, err := client.Put(context.Background(), "k", nil, nil)
	assert.Equal(t, ErrInvalidData, err)
}

// TestUnixClient_Get exercises the get call.
func TestUnixClient_Get(t *testing.T) {
	expected := []byte("retrieved data")

	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "get", method)
		return map[string]any{
			"data": base64.StdEncoding.EncodeToString(expected),
			"metadata": map[string]any{
				"content_type": "text/plain",
			},
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	result, err := client.Get(context.Background(), "my-key")
	require.NoError(t, err)
	assert.Equal(t, expected, result.Data)
	require.NotNil(t, result.Metadata)
	assert.Equal(t, "text/plain", result.Metadata.ContentType)
}

// TestUnixClient_Get_EmptyKey validates key check.
func TestUnixClient_Get_EmptyKey(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	_, err := client.Get(context.Background(), "")
	assert.Equal(t, ErrInvalidKey, err)
}

// TestUnixClient_Delete exercises the delete call.
func TestUnixClient_Delete(t *testing.T) {
	called := false

	_, sockPath := newUnixTestServer(t, func(method string, params json.RawMessage) (any, error) {
		assert.Equal(t, "delete", method)
		called = true

		var p map[string]string
		require.NoError(t, json.Unmarshal(params, &p))
		assert.Equal(t, "del-key", p["key"])

		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.Delete(context.Background(), "del-key")
	require.NoError(t, err)
	assert.True(t, called)
}

// TestUnixClient_Delete_EmptyKey validates key check.
func TestUnixClient_Delete_EmptyKey(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.Delete(context.Background(), "")
	assert.Equal(t, ErrInvalidKey, err)
}

func TestUnixClient_Exists_Incomplete(t *testing.T) {
	results := map[string]any{"no result": nil}
	for name, body := range incompleteExists {
		results[name] = json.RawMessage(body)
	}
	for name, result := range results {
		t.Run(name, func(t *testing.T) {
			_, sockPath := newUnixTestServer(t, func(string, json.RawMessage) (any, error) { return result, nil })
			client := newUnixClientForTest(t, sockPath)
			defer client.Close()

			exists, err := client.Exists(context.Background(), "k")
			require.ErrorIs(t, err, ErrOperationFailed)
			assert.False(t, exists)
		})
	}
}

// TestUnixClient_Exists exercises the exists call.
func TestUnixClient_Exists(t *testing.T) {
	tests := []struct {
		name   string
		exists bool
	}{
		{"found", true},
		{"not found", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
				return map[string]any{"exists": tc.exists}, nil
			})

			client := newUnixClientForTest(t, sockPath)
			defer client.Close()

			exists, err := client.Exists(context.Background(), "k")
			require.NoError(t, err)
			assert.Equal(t, tc.exists, exists)
		})
	}
}

// TestUnixClient_Exists_EmptyKey validates key check.
func TestUnixClient_Exists_EmptyKey(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	_, err := client.Exists(context.Background(), "")
	assert.Equal(t, ErrInvalidKey, err)
}

// TestUnixClient_List exercises the list call.
func TestUnixClient_List(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "list", method)
		return map[string]any{
			"objects": []map[string]any{
				{"key": "a/1", "size": int64(100), "last_modified": "2025-01-01T00:00:00Z"},
				{"key": "a/2", "size": int64(200), "last_modified": "2025-01-02T00:00:00Z"},
			},
			"next_cursor":  "",
			"is_truncated": false,
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	result, err := client.List(context.Background(), &ListOptions{Prefix: "a/"})
	require.NoError(t, err)
	assert.Len(t, result.Objects, 2)
	assert.Equal(t, "a/1", result.Objects[0].Key)
	assert.Equal(t, int64(100), result.Objects[0].Metadata.Size)
	assert.False(t, result.Truncated)
}

// TestUnixClient_NoResult has the server leave the result out. A call that
// returns something fails, and the connection serves the next call.
func TestUnixClient_NoResult(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(*UnixClient) (any, error){
		"get":                      func(c *UnixClient) (any, error) { return c.Get(ctx, "k") },
		"list":                     func(c *UnixClient) (any, error) { return c.List(ctx, nil) },
		"exists":                   func(c *UnixClient) (any, error) { return c.Exists(ctx, "k") },
		"get_metadata":             func(c *UnixClient) (any, error) { return c.GetMetadata(ctx, "k") },
		"health":                   func(c *UnixClient) (any, error) { return c.Health(ctx) },
		"get_policies":             func(c *UnixClient) (any, error) { return c.GetPolicies(ctx, "") },
		"apply_policies":           func(c *UnixClient) (any, error) { return c.ApplyPolicies(ctx) },
		"get_replication_policies": func(c *UnixClient) (any, error) { return c.GetReplicationPolicies(ctx) },
		"get_replication_policy":   func(c *UnixClient) (any, error) { return c.GetReplicationPolicy(ctx, "p") },
		"trigger_replication":      func(c *UnixClient) (any, error) { return c.TriggerReplication(ctx, nil) },
		"get_replication_status":   func(c *UnixClient) (any, error) { return c.GetReplicationStatus(ctx, "p") },
	}
	for method, call := range calls {
		for name, result := range map[string]any{"missing": nil, "null": json.RawMessage("null")} {
			t.Run(method+" "+name, func(t *testing.T) {
				_, sockPath := newUnixTestServer(t, func(got string, _ json.RawMessage) (any, error) {
					if got == "delete" {
						return map[string]string{"status": "ok"}, nil
					}
					assert.Equal(t, method, got)
					return result, nil
				})
				client := newUnixClientForTest(t, sockPath)
				defer client.Close()
				conn := client.conn

				_, err := call(client)
				require.ErrorIs(t, err, ErrOperationFailed)
				assert.ErrorContains(t, err, method+" answer without a result")

				require.NoError(t, client.Delete(ctx, "k"))
				assert.Same(t, conn, client.conn)
			})
		}
	}
}

// TestUnixClient_NoResultNeeded has the server answer calls that return only an
// error. A null result is an answer. Without a result member the call fails, and the
// connection serves the next call.
func TestUnixClient_NoResultNeeded(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(*UnixClient) error{
		"put": func(c *UnixClient) error {
			res, err := c.Put(ctx, "k", []byte("v"), nil)
			if err != nil && res != nil {
				return fmt.Errorf("result %v with error %v", res, err)
			}
			return err
		},
		"delete":          func(c *UnixClient) error { return c.Delete(ctx, "k") },
		"update_metadata": func(c *UnixClient) error { return c.UpdateMetadata(ctx, "k", &Metadata{}) },
		"archive":         func(c *UnixClient) error { return c.Archive(ctx, "k", "local", nil) },
		"add_policy": func(c *UnixClient) error {
			return c.AddPolicy(ctx, &LifecyclePolicy{ID: "p", Action: "delete", RetentionSeconds: 60})
		},
		"remove_policy": func(c *UnixClient) error { return c.RemovePolicy(ctx, "p") },
		"add_replication_policy": func(c *UnixClient) error {
			return c.AddReplicationPolicy(ctx, &ReplicationPolicy{ID: "p", SourceBackend: "local", DestinationBackend: "local"})
		},
		"remove_replication_policy": func(c *UnixClient) error { return c.RemoveReplicationPolicy(ctx, "p") },
	}
	for method, call := range calls {
		t.Run(method, func(t *testing.T) {
			// The server leaves out a nil result.
			var result any
			_, sockPath := newUnixTestServer(t, func(got string, _ json.RawMessage) (any, error) {
				assert.Equal(t, method, got)
				return result, nil
			})
			client := newUnixClientForTest(t, sockPath)
			defer client.Close()
			conn := client.conn

			err := call(client)
			require.ErrorIs(t, err, ErrOperationFailed)
			require.ErrorContains(t, err, method+" answer without a result")

			result = json.RawMessage("null")
			require.NoError(t, call(client))
			assert.Same(t, conn, client.conn)
		})
	}
}

// TestUnixClient_List_Page tells an empty page, which has an empty list of
// objects, from an answer without that list or without the completion flag.
func TestUnixClient_List_Page(t *testing.T) {
	for name, tc := range map[string]struct {
		result string
		valid  bool
	}{
		"empty page":       {`{"objects":[],"is_truncated":false}`, true},
		"no objects":       {`{"is_truncated":false}`, false},
		"null objects":     {`{"objects":null,"is_truncated":false}`, false},
		"no flag":          {`{"objects":[]}`, false},
		"no flag, token":   {`{"objects":[{"key":"a"}],"next_cursor":"t"}`, false},
		"null flag, token": {`{"objects":[{"key":"a"}],"next_cursor":"t","is_truncated":null}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, sockPath := newUnixTestServer(t, func(string, json.RawMessage) (any, error) {
				return json.RawMessage(tc.result), nil
			})
			client := newUnixClientForTest(t, sockPath)
			defer client.Close()

			page, err := client.List(context.Background(), nil)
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

// TestUnixClient_GetMetadata exercises the get_metadata call.
func TestUnixClient_GetMetadata(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "get_metadata", method)
		return map[string]any{
			"content_type":     "application/json",
			"content_encoding": "gzip",
			"custom":           map[string]any{"env": "prod"},
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	meta, err := client.GetMetadata(context.Background(), "obj")
	require.NoError(t, err)
	assert.Equal(t, "application/json", meta.ContentType)
	assert.Equal(t, "gzip", meta.ContentEncoding)
	assert.Equal(t, "prod", meta.Custom["env"])
}

// TestUnixClient_UpdateMetadata exercises the update_metadata call.
func TestUnixClient_UpdateMetadata(t *testing.T) {
	called := false

	_, sockPath := newUnixTestServer(t, func(method string, params json.RawMessage) (any, error) {
		assert.Equal(t, "update_metadata", method)
		called = true

		var p map[string]any
		require.NoError(t, json.Unmarshal(params, &p))
		assert.Equal(t, "obj", p["key"])

		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.UpdateMetadata(context.Background(), "obj", &Metadata{ContentType: "text/html"})
	require.NoError(t, err)
	assert.True(t, called)
}

// TestUnixClient_UpdateMetadata_NilMetadata validates metadata nil check.
func TestUnixClient_UpdateMetadata_NilMetadata(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.UpdateMetadata(context.Background(), "k", nil)
	assert.Equal(t, ErrInvalidMetadata, err)
}

// TestUnixClient_Archive exercises the archive call.
func TestUnixClient_Archive(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "archive", method)
		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.Archive(context.Background(), "obj", "glacier", map[string]string{"vault": "v1"})
	require.NoError(t, err)
}

// TestUnixClient_AddPolicy exercises add_policy.
func TestUnixClient_AddPolicy(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "add_policy", method)
		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.AddPolicy(context.Background(), &LifecyclePolicy{
		ID:               "p1",
		Action:           "delete",
		RetentionSeconds: 86400,
	})
	require.NoError(t, err)
}

// TestUnixClient_AddPolicy_SendsRetentionSeconds pins the wire shape: the
// exact retention_seconds is sent (server-side it takes precedence) alongside
// after_days rounded down for older servers.
func TestUnixClient_AddPolicy_SendsRetentionSeconds(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, params json.RawMessage) (any, error) {
		assert.Equal(t, "add_policy", method)
		var p map[string]any
		require.NoError(t, json.Unmarshal(params, &p))
		assert.Equal(t, float64(2*86400), p["retention_seconds"])
		assert.Equal(t, float64(2), p["after_days"])
		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.AddPolicy(context.Background(), &LifecyclePolicy{
		ID:               "p1",
		Action:           "delete",
		RetentionSeconds: 2 * 86400,
	})
	require.NoError(t, err)
}

// TestUnixClient_AddPolicy_SubDayRetention verifies sub-day retention is sent
// exactly via retention_seconds instead of being rejected or truncated.
func TestUnixClient_AddPolicy_SubDayRetention(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, params json.RawMessage) (any, error) {
		assert.Equal(t, "add_policy", method)
		var p map[string]any
		require.NoError(t, json.Unmarshal(params, &p))
		assert.Equal(t, float64(3600), p["retention_seconds"])
		assert.Equal(t, float64(0), p["after_days"])
		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.AddPolicy(context.Background(), &LifecyclePolicy{
		ID:               "p1",
		Action:           "delete",
		RetentionSeconds: 3600,
	})
	require.NoError(t, err)
}

// TestUnixClient_RemovePolicy exercises remove_policy.
func TestUnixClient_RemovePolicy(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "remove_policy", method)
		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.RemovePolicy(context.Background(), "p1")
	require.NoError(t, err)
}

// TestUnixClient_RemovePolicy_EmptyID validates policy ID check.
func TestUnixClient_RemovePolicy_EmptyID(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.RemovePolicy(context.Background(), "")
	assert.Equal(t, ErrInvalidPolicyID, err)
}

// TestUnixClient_GetPolicies exercises get_policies, pinning the wire shape
// (the unix server returns a BARE JSON array, not an enclosing object) and
// the retention round trip: retention_seconds is preferred when present,
// after_days*86400 is the fallback for older servers.
func TestUnixClient_GetPolicies(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "get_policies", method)
		return []map[string]any{
			{"id": "p1", "prefix": "logs/", "action": "delete", "after_days": float64(30)},
			{"id": "p2", "prefix": "tmp/", "action": "delete", "after_days": float64(1), "retention_seconds": float64(90000)},
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	policies, err := client.GetPolicies(context.Background(), "")
	require.NoError(t, err)
	require.Len(t, policies, 2)
	assert.Equal(t, "p1", policies[0].ID)
	assert.Equal(t, int64(30*86400), policies[0].RetentionSeconds, "after_days fallback")
	assert.Equal(t, "p2", policies[1].ID)
	assert.Equal(t, int64(90000), policies[1].RetentionSeconds, "exact retention_seconds preferred over after_days")
}

// TestUnixClient_GetPolicies_PropagatesError verifies an RPC failure is
// returned to the caller rather than being swallowed as an empty result.
func TestUnixClient_GetPolicies_PropagatesError(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		return nil, fmt.Errorf("backend unavailable")
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	policies, err := client.GetPolicies(context.Background(), "")
	require.Error(t, err)
	assert.Nil(t, policies)
}

// unixPolicies asks a unix server that answers result for its policies.
func unixPolicies(t *testing.T, result any, prefix string) ([]*LifecyclePolicy, error) {
	t.Helper()
	_, sockPath := newUnixTestServer(t, func(string, json.RawMessage) (any, error) { return result, nil })
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()
	return client.GetPolicies(context.Background(), prefix)
}

// TestUnixClient_GetPolicies_NoList has the server leave the list out. That is not a
// server without policies, which answers an empty list.
func TestUnixClient_GetPolicies_NoList(t *testing.T) {
	for name, result := range map[string]any{"no result": nil, "null list": json.RawMessage("null")} {
		t.Run(name, func(t *testing.T) {
			policies, err := unixPolicies(t, result, "")
			require.ErrorIs(t, err, ErrOperationFailed)
			assert.Nil(t, policies)
		})
	}
}

// TestUnixClient_GetPolicies_NoAction asks for one prefix, so that the filter cannot
// drop the bad entry unseen.
func TestUnixClient_GetPolicies_NoAction(t *testing.T) {
	for name, entry := range map[string]any{
		"null entry":   nil,
		"no action":    map[string]any{"id": "p2", "prefix": "tmp/", "after_days": 1},
		"empty action": map[string]any{"id": "p2", "prefix": "tmp/", "action": "", "after_days": 1},
	} {
		t.Run(name, func(t *testing.T) {
			good := map[string]any{"id": "p1", "prefix": "logs/", "action": "delete", "after_days": 30}
			policies, err := unixPolicies(t, []any{good, entry}, "logs/")
			require.ErrorIs(t, err, ErrOperationFailed)
			require.ErrorContains(t, err, "entry 1 of the policy list, has no action")
			assert.Nil(t, policies)
		})
	}
}

func TestUnixClient_GetPolicies_Empty(t *testing.T) {
	policies, err := unixPolicies(t, []any{}, "")
	require.NoError(t, err)
	assert.Empty(t, policies)
}

// TestUnixClient_ApplyPolicies exercises apply_policies.
func TestUnixClient_ApplyPolicies(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "apply_policies", method)
		return map[string]any{
			"policies_count":    2,
			"objects_processed": 5,
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	result, err := client.ApplyPolicies(context.Background())
	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.Equal(t, int32(2), result.PoliciesCount)
	assert.Equal(t, int32(5), result.ObjectsProcessed)
}

// TestUnixClient_AddReplicationPolicy exercises add_replication_policy.
func TestUnixClient_AddReplicationPolicy(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "add_replication_policy", method)
		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.AddReplicationPolicy(context.Background(), &ReplicationPolicy{
		ID:                 "rp1",
		DestinationBackend: "s3",
		Enabled:            true,
	})
	require.NoError(t, err)
}

// TestUnixClient_RemoveReplicationPolicy exercises remove_replication_policy.
func TestUnixClient_RemoveReplicationPolicy(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "remove_replication_policy", method)
		return map[string]any{"success": true}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	err := client.RemoveReplicationPolicy(context.Background(), "rp1")
	require.NoError(t, err)
}

// TestUnixClient_GetReplicationPolicies exercises get_replication_policies.
func TestUnixClient_GetReplicationPolicies(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "get_replication_policies", method)
		return []map[string]any{
			{
				"id":               "rp1",
				"source_prefix":    "",
				"destination_type": "s3",
				"enabled":          true,
				"replication_mode": "transparent",
			},
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	policies, err := client.GetReplicationPolicies(context.Background())
	require.NoError(t, err)
	require.Len(t, policies, 1)
	assert.Equal(t, "rp1", policies[0].ID)
	assert.True(t, policies[0].Enabled)
}

// TestUnixClient_GetReplicationPolicy exercises get_replication_policy.
func TestUnixClient_GetReplicationPolicy(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "get_replication_policy", method)
		return map[string]any{
			"id":               "rp1",
			"source_prefix":    "",
			"destination_type": "s3",
			"enabled":          true,
			"replication_mode": "opaque",
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	policy, err := client.GetReplicationPolicy(context.Background(), "rp1")
	require.NoError(t, err)
	assert.Equal(t, "rp1", policy.ID)
	assert.Equal(t, ReplicationModeOpaque, policy.ReplicationMode)
}

func TestUnixClient_FieldMissing(t *testing.T) {
	policy := map[string]any{"id": "p", "source_prefix": "", "destination_type": "s3", "enabled": false}
	inPolicies := func(v map[string]any) any { return []any{v} }
	for name, tc := range map[string]struct {
		full map[string]any
		wrap func(map[string]any) any
		call func(context.Context, *UnixClient) error
	}{
		"Get": {
			full: map[string]any{"data": ""},
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.Get(ctx, "k"); return err },
		},
		"Health": {
			full: map[string]any{"status": "healthy", "version": ""},
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.Health(ctx); return err },
		},
		"List": {
			full: map[string]any{"key": "k", "size": 0, "last_modified": ""},
			wrap: func(v map[string]any) any { return map[string]any{"objects": []any{v}, "is_truncated": false} },
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.List(ctx, nil); return err },
		},
		"ApplyPolicies": {
			full: map[string]any{"policies_count": 0, "objects_processed": 0},
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.ApplyPolicies(ctx); return err },
		},
		"GetPolicies": {
			full: map[string]any{"after_days": 0},
			wrap: func(v map[string]any) any {
				v = maps.Clone(v)
				v["id"], v["action"] = "p", "delete"
				return []any{v}
			},
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.GetPolicies(ctx, ""); return err },
		},
		"GetReplicationPolicies": {
			full: policy,
			wrap: inPolicies,
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.GetReplicationPolicies(ctx); return err },
		},
		"GetReplicationPolicy": {
			full: policy,
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.GetReplicationPolicy(ctx, "p"); return err },
		},
		"TriggerReplication": {
			full: map[string]any{"objects_synced": 0, "objects_failed": 0, "bytes_transferred": 0},
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.TriggerReplication(ctx, nil); return err },
		},
		"GetReplicationStatus": {
			full: map[string]any{"policy_id": "p", "objects_synced": 0, "objects_failed": 0},
			call: func(ctx context.Context, c *UnixClient) error { _, err := c.GetReplicationStatus(ctx, "p"); return err },
		},
	} {
		check := func(t *testing.T, value map[string]any) error {
			t.Helper()
			var result any = value
			if tc.wrap != nil {
				result = tc.wrap(value)
			}
			_, sockPath := newUnixTestServer(t, func(string, json.RawMessage) (any, error) { return result, nil })
			client := newUnixClientForTest(t, sockPath)
			defer client.Close()
			return tc.call(t.Context(), client)
		}

		t.Run(name, func(t *testing.T) {
			require.NoError(t, check(t, tc.full))
			for field := range tc.full {
				value := maps.Clone(tc.full)
				value[field] = nil
				err := check(t, value)
				require.ErrorIs(t, err, ErrOperationFailed, "null %s", field)
				require.ErrorContains(t, err, "without the field "+field)

				delete(value, field)
				err = check(t, value)
				require.ErrorIs(t, err, ErrOperationFailed, "no %s", field)
				require.ErrorContains(t, err, "without the field "+field)
			}
		})
	}
}

func TestUnixClient_EmptyAnswers(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "get":
			return map[string]any{"data": "", "metadata": nil}, nil
		case "list":
			return map[string]any{"objects": []any{}, "is_truncated": false}, nil
		default:
			return []any{}, nil
		}
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	got, err := client.Get(t.Context(), "empty")
	require.NoError(t, err)
	assert.Empty(t, got.Data)
	list, err := client.List(t.Context(), nil)
	require.NoError(t, err)
	assert.Empty(t, list.Objects)
	policies, err := client.GetReplicationPolicies(t.Context())
	require.NoError(t, err)
	assert.Empty(t, policies)
}

// TestUnixClient_TriggerReplication exercises trigger_replication and pins the
// wire contract: the policy is identified by "id" (not "policy_id"), matching
// the server's ReplicationPolicyIDParams.
func TestUnixClient_TriggerReplication(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, params json.RawMessage) (any, error) {
		assert.Equal(t, "trigger_replication", method)
		var p map[string]any
		require.NoError(t, json.Unmarshal(params, &p))
		assert.Equal(t, "rp1", p["id"], "trigger_replication must send the policy id as %q", "id")
		assert.NotContains(t, p, "policy_id")
		return map[string]any{
			"objects_synced":    10,
			"objects_failed":    1,
			"bytes_transferred": int64(1024),
			"errors":            []string{},
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	result, err := client.TriggerReplication(context.Background(), &TriggerReplicationOptions{PolicyID: "rp1"})
	require.NoError(t, err)
	assert.Equal(t, int32(10), result.Synced)
	assert.Equal(t, int32(1), result.Failed)
	assert.Equal(t, int64(1024), result.BytesTotal)
}

// TestUnixClient_GetReplicationStatus exercises get_replication_status.
func TestUnixClient_GetReplicationStatus(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		assert.Equal(t, "get_replication_status", method)
		return map[string]any{
			"policy_id":       "rp1",
			"status":          "active",
			"objects_synced":  int64(50),
			"objects_pending": 0,
			"objects_failed":  0,
			"last_sync_time":  "2025-01-01T00:00:00Z",
		}, nil
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	status, err := client.GetReplicationStatus(context.Background(), "rp1")
	require.NoError(t, err)
	assert.Equal(t, "rp1", status.PolicyID)
	assert.Equal(t, int64(50), status.TotalObjectsSynced)
	assert.False(t, status.LastSyncTime.IsZero())
}

// TestUnixClient_RPCError ensures that a server-side RPC error is surfaced.
func TestUnixClient_RPCError(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, os.ErrPermission
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	_, err := client.Health(context.Background())
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "rpc error")
}

// TestUnixClient_RPCError_NotFoundSentinel verifies the JSON-RPC NotFound
// code (-32004) maps to the ErrObjectNotFound sentinel.
func TestUnixClient_RPCError_NotFoundSentinel(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, &testRPCError{code: -32004, msg: "object not found: nope"}
	})

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	_, err := client.Get(context.Background(), "nope")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrObjectNotFound)
	assert.Contains(t, err.Error(), "rpc error -32004")
}

// TestUnixClient_RPCError_SentinelMapping verifies every row of the canonical
// JSON-RPC error-code table maps to the matching SDK sentinel via errors.Is.
func TestUnixClient_RPCError_SentinelMapping(t *testing.T) {
	cases := []struct {
		code     int
		sentinel error
	}{
		{-32602, ErrInvalidArgument},
		{-32002, ErrUnauthenticated},
		{-32001, ErrPermissionDenied},
		{-32004, ErrObjectNotFound},
		{-32005, ErrAlreadyExists},
		{-32029, ErrRateLimited},
	}

	for _, tc := range cases {
		_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
			return nil, &testRPCError{code: tc.code, msg: "boom"}
		})

		client := newUnixClientForTest(t, sockPath)

		_, err := client.Get(context.Background(), "k")
		require.Error(t, err, "code %d", tc.code)
		assert.ErrorIs(t, err, tc.sentinel, "code %d", tc.code)
		assert.NoError(t, client.Close())
	}

	// Rate limiting keeps the retryable temporary-failure contract.
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, &testRPCError{code: -32029, msg: "slow down"}
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	_, err := client.Get(context.Background(), "k")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrTemporaryFailure)
}

// TestUnixClient_ResponseIDMismatch verifies a response carrying the wrong ID
// poisons the connection: the call errors and the conn is dropped so the next
// call re-dials.
func TestUnixClient_ResponseIDMismatch(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.Listen("unix", sockPath)
	require.NoError(t, err)
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				for {
					if _, err := reader.ReadBytes('\n'); err != nil {
						return
					}
					// Always answer with an ID that cannot match.
					_, _ = conn.Write([]byte(`{"jsonrpc":"2.0","result":{},"id":999999}` + "\n"))
				}
			}(conn)
		}
	}()

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	_, err = client.Health(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match request id")

	// The poisoned connection must have been dropped.
	assert.Nil(t, client.conn)
	assert.Nil(t, client.reader)
}

// TestUnixClient_NullID has the server answer with a null ID. An error comes so when
// the server cannot read the request, and the caller gets it as a failed operation,
// whatever its code is: it does not name the request, so it says nothing about the
// object. A result without an ID is not for the call. Both drop the connection.
func TestUnixClient_NullID(t *testing.T) {
	for name, tc := range map[string]struct{ answer, want string }{
		"error, null ID":  {`{"jsonrpc":"2.0","error":{"code":-32700,"message":"parse error"},"id":null}`, "operation failed: delete answer without a request ID: rpc error -32700: parse error"},
		"error, no ID":    {`{"jsonrpc":"2.0","error":{"code":-32700,"message":"parse error"}}`, "operation failed: delete answer without a request ID: rpc error -32700: parse error"},
		"not found":       {`{"jsonrpc":"2.0","error":{"code":-32004,"message":"no such key"},"id":null}`, "operation failed: delete answer without a request ID: rpc error -32004: no such key"},
		"already exists":  {`{"jsonrpc":"2.0","error":{"code":-32005,"message":"key exists"}}`, "operation failed: delete answer without a request ID: rpc error -32005: key exists"},
		"error, other ID": {`{"jsonrpc":"2.0","error":{"code":-32700,"message":"parse error"},"id":7}`, "response id 7 does not match request id 1"},
		"result, null ID": {`{"jsonrpc":"2.0","result":{},"id":null}`, "response id <nil> does not match request id 1"},
	} {
		t.Run(name, func(t *testing.T) {
			sockPath := filepath.Join(t.TempDir(), "test.sock")
			ln, err := net.Listen("unix", sockPath)
			require.NoError(t, err)
			defer ln.Close()
			client := newUnixClientForTest(t, sockPath)
			defer client.Close()
			conn, err := ln.Accept()
			require.NoError(t, err)
			defer conn.Close()

			// The answer waits in the socket until the client has sent its request.
			_, err = conn.Write([]byte(tc.answer + "\n"))
			require.NoError(t, err)

			err = client.Delete(t.Context(), "k")
			require.EqualError(t, err, tc.want)
			require.NotErrorIs(t, err, ErrObjectNotFound)
			require.NotErrorIs(t, err, ErrAlreadyExists)
			assert.Nil(t, client.conn)
		})
	}
}

// TestUnixClient_ReconnectsAfterConnectionLoss verifies the client re-dials
// lazily after the server closes the connection (e.g. the 30s idle read
// deadline), instead of failing every subsequent call.
func TestUnixClient_ReconnectsAfterConnectionLoss(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "test.sock")
	ln, err := net.Listen("unix", sockPath)
	require.NoError(t, err)
	defer ln.Close()

	var connCount atomic.Int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if connCount.Add(1) == 1 {
				// Simulate the server's idle timeout: close without responding.
				conn.Close()
				continue
			}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				for {
					line, err := reader.ReadBytes('\n')
					if err != nil {
						return
					}
					var req struct {
						ID any `json:"id"`
					}
					_ = json.Unmarshal(line, &req)
					resp, _ := json.Marshal(map[string]any{
						"jsonrpc": "2.0",
						"result":  map[string]any{"status": "healthy", "version": "1.0.0"},
						"id":      req.ID,
					})
					_, _ = conn.Write(append(resp, '\n'))
				}
			}(conn)
		}
	}()

	client := newUnixClientForTest(t, sockPath)
	defer client.Close()

	// First call fails: the server closed the connection.
	_, err = client.Health(context.Background())
	require.Error(t, err)

	// The next call must transparently re-dial and succeed.
	health, err := client.Health(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "healthy", health.Status)
	assert.GreaterOrEqual(t, connCount.Load(), int64(2), "client must have re-dialled")
}

// TestUnixClient_Close verifies Close is idempotent and that a closed client
// rejects further calls instead of re-dialling.
func TestUnixClient_Close(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})
	client := newUnixClientForTest(t, sockPath)
	assert.NoError(t, client.Close())
	assert.NoError(t, client.Close())

	_, err := client.Health(context.Background())
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrConnectionFailed)
}

// newStalledUnixServer starts a server that answers a get only once release is
// called, and every other method at once. entered receives one value for each
// get that arrived.
func newStalledUnixServer(t *testing.T) (sockPath string, entered <-chan struct{}, release func()) {
	t.Helper()
	arrived := make(chan struct{}, 4)
	gate := make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)

	_, sockPath = newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "get":
			arrived <- struct{}{}
			<-gate
			return map[string]any{"data": base64.StdEncoding.EncodeToString([]byte("late"))}, nil
		case "get_policies":
			return []any{}, nil
		default:
			return map[string]any{"status": "healthy", "version": "1.0.0"}, nil
		}
	})
	return sockPath, arrived, release
}

// inBackground runs fn and returns the channel that receives its error.
func inBackground(fn func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	return done
}

// receive returns the next value of ch and fails the test when none comes.
func receive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		require.FailNow(t, "still waiting for "+what)
		panic("unreachable")
	}
}

// unixCallEnds lists the ways in which a call ends before its answer comes.
var unixCallEnds = []struct {
	name           string
	requestTimeout time.Duration
	context        func() (context.Context, context.CancelFunc)
	want           error
}{
	{
		name: "deadline",
		context: func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 250*time.Millisecond)
		},
		want: context.DeadlineExceeded,
	},
	{
		name:           "request timeout",
		requestTimeout: 250 * time.Millisecond,
		context: func() (context.Context, context.CancelFunc) {
			return context.WithCancel(context.Background())
		},
		want: context.DeadlineExceeded,
	},
	{
		name: "canceled",
		context: func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(250*time.Millisecond, cancel)
			return ctx, cancel
		},
		want: context.Canceled,
	},
}

// TestUnixClient_WaitEndsWithContext checks that a call queued behind a stalled
// request ends with its context, and that the stalled request still gets its
// own answer.
func TestUnixClient_WaitEndsWithContext(t *testing.T) {
	for _, tc := range unixCallEnds {
		t.Run(tc.name, func(t *testing.T) {
			sockPath, entered, release := newStalledUnixServer(t)
			client, err := newUnixClient(&ClientConfig{Protocol: ProtocolUnix, Address: sockPath, RequestTimeout: tc.requestTimeout})
			require.NoError(t, err)

			var got *GetResult
			stalled := inBackground(func() error {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				var err error
				got, err = client.Get(ctx, "slow")
				return err
			})
			receive(t, entered, "the stalled request")

			ctx, cancel := tc.context()
			defer cancel()
			queued := inBackground(func() error {
				_, err := client.GetPolicies(ctx, "")
				return err
			})
			require.ErrorIs(t, receive(t, queued, "the queued call"), tc.want)

			release()
			require.NoError(t, receive(t, stalled, "the stalled call"))
			assert.Equal(t, "late", string(got.Data))
			later, cancelLater := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelLater()
			_, err = client.GetPolicies(later, "")
			require.NoError(t, err)
			require.NoError(t, client.Close())
		})
	}
}

// TestUnixClient_DialEndsWithContext checks that a call that has to dial again
// ends with its context when the dial does not get through.
func TestUnixClient_DialEndsWithContext(t *testing.T) {
	for _, tc := range unixCallEnds {
		t.Run(tc.name, func(t *testing.T) {
			sockPath, _, _ := newStalledUnixServer(t)
			client, err := newUnixClient(&ClientConfig{
				Protocol: ProtocolUnix, Address: sockPath,
				ConnectionTimeout: time.Minute, RequestTimeout: tc.requestTimeout,
			})
			require.NoError(t, err)
			client.dropConn()
			working := client.connect
			client.connect = func(ctx context.Context, _, _ string) (net.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}

			ctx, cancel := tc.context()
			defer cancel()
			dialling := inBackground(func() error {
				_, err := client.GetPolicies(ctx, "")
				return err
			})
			require.ErrorIs(t, receive(t, dialling, "the call that dials"), tc.want)

			client.connect = working
			later, cancelLater := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelLater()
			_, err = client.GetPolicies(later, "")
			require.NoError(t, err)
			require.NoError(t, client.Close())
		})
	}
}

// TestUnixClient_RequestEndsWithContext checks that a call without an answer
// ends with its context, and that its connection is not used again.
func TestUnixClient_RequestEndsWithContext(t *testing.T) {
	for _, tc := range unixCallEnds {
		t.Run(tc.name, func(t *testing.T) {
			sockPath, entered, _ := newStalledUnixServer(t)
			client, err := newUnixClient(&ClientConfig{Protocol: ProtocolUnix, Address: sockPath, RequestTimeout: tc.requestTimeout})
			require.NoError(t, err)

			ctx, cancel := tc.context()
			defer cancel()
			stalled := inBackground(func() error {
				_, err := client.Get(ctx, "slow")
				return err
			})
			receive(t, entered, "the stalled request")
			require.ErrorIs(t, receive(t, stalled, "the stalled call"), tc.want)
			assert.Nil(t, client.conn)

			// The server still holds the old connection: only a new one answers.
			later, cancelLater := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelLater()
			health, err := client.Health(later)
			require.NoError(t, err)
			assert.Equal(t, "healthy", health.Status)
			require.NoError(t, client.Close())
		})
	}
}

// TestUnixClient_EndedContextSendsNothing checks that a call whose context has
// already ended sends no request and leaves the connection in use.
func TestUnixClient_EndedContextSendsNothing(t *testing.T) {
	var requests atomic.Int64
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		requests.Add(1)
		return map[string]any{"status": "healthy", "version": "1.0.0"}, nil
	})
	client := newUnixClientForTest(t, sockPath)
	defer client.Close()
	conn := client.conn

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, client.Delete(ctx, "k"), context.Canceled)

	_, err := client.Health(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int64(1), requests.Load())
	assert.Same(t, conn, client.conn)
}

// TestUnixClient_CloseFinishesExchange closes the client while the server has a
// request and has not answered it. The call gets its answer, or ends with its own
// context, and Close waits for that. The call queued behind it and a later one fail.
func TestUnixClient_CloseFinishesExchange(t *testing.T) {
	for name, tc := range map[string]struct {
		finish func(release func(), cancel context.CancelFunc)
		want   error
	}{
		"answered": {func(release func(), _ context.CancelFunc) { release() }, nil},
		"canceled": {func(_ func(), cancel context.CancelFunc) { cancel() }, context.Canceled},
	} {
		t.Run(name, func(t *testing.T) {
			sockPath, entered, release := newStalledUnixServer(t)
			client := newUnixClientForTest(t, sockPath)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var got *GetResult
			active := inBackground(func() error {
				var err error
				got, err = client.Get(ctx, "slow")
				return err
			})
			receive(t, entered, "the active request")
			queued := inBackground(func() error {
				_, err := client.GetPolicies(context.Background(), "")
				return err
			})

			closed := inBackground(client.Close)
			require.ErrorIs(t, receive(t, queued, "the queued call"), ErrConnectionFailed)
			_, err := client.Health(context.Background())
			require.ErrorIs(t, err, ErrConnectionFailed)
			select {
			case err := <-active:
				require.FailNow(t, "Close ended the active call", "error: %v", err)
			case <-closed:
				require.FailNow(t, "Close did not wait for the active call")
			case <-time.After(100 * time.Millisecond):
			}

			tc.finish(release, cancel)
			require.ErrorIs(t, receive(t, active, "the active call"), tc.want)
			if tc.want == nil {
				assert.Equal(t, "late", string(got.Data))
			}
			require.NoError(t, receive(t, closed, "Close"))
			assert.Nil(t, client.conn)
		})
	}
}

// TestUnixClient_CloseEndsDial checks that Close ends a call that dials, also when
// the connection comes at that moment, and that the call then sends no request.
func TestUnixClient_CloseEndsDial(t *testing.T) {
	for name, connected := range map[string]bool{"no connection": false, "connected": true} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int64
			_, sockPath := newUnixTestServer(t, func(string, json.RawMessage) (any, error) {
				requests.Add(1)
				return map[string]any{"status": "healthy", "version": "1.0.0"}, nil
			})
			client := newUnixClientForTest(t, sockPath)
			client.dropConn()
			working, dialling := client.connect, make(chan struct{})
			client.connect = func(ctx context.Context, network, address string) (net.Conn, error) {
				close(dialling)
				<-ctx.Done()
				if connected {
					return working(context.Background(), network, address)
				}
				return nil, ctx.Err()
			}

			call := inBackground(func() error {
				_, err := client.Health(context.Background())
				return err
			})
			receive(t, dialling, "the dial")
			require.NoError(t, receive(t, inBackground(client.Close), "Close"))
			require.ErrorIs(t, receive(t, call, "the call that dials"), errUnixClientClosed)
			assert.Zero(t, requests.Load())
			assert.Nil(t, client.conn)
		})
	}
}

// TestNewClient_Unix verifies the factory dispatches to UnixClient.
func TestNewClient_Unix(t *testing.T) {
	_, sockPath := newUnixTestServer(t, func(_ string, _ json.RawMessage) (any, error) {
		return nil, nil
	})

	client, err := NewClient(&ClientConfig{
		Protocol: ProtocolUnix,
		Address:  sockPath,
	})
	require.NoError(t, err)
	assert.NotNil(t, client)
	_, ok := client.(*UnixClient)
	assert.True(t, ok)
	client.Close()
}
