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
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
)

// keepNewestClients opens one client per transport. Each server lists the given
// policies and passes the add-policy arguments it receives to added.
func keepNewestClients(listing string, added func(args []byte)) map[string]func(t *testing.T) Client {
	overHTTP := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			added(body)
			w.WriteHeader(http.StatusCreated)
			return
		}
		writeJSON(w, map[string]any{"policies": json.RawMessage(listing)})
	}
	return map[string]func(t *testing.T) Client{
		"rest": func(t *testing.T) Client { return restServer(t, overHTTP) },
		"quic": func(t *testing.T) Client { return quicServer(t, overHTTP) },
		"grpc": func(t *testing.T) Client {
			c, mc := newGRPCMock()
			answer := &objstorepb.GetPoliciesResponse{}
			require.NoError(t, protojson.Unmarshal([]byte(`{"success":true,"policies":`+listing+`}`), answer))
			mc.On("GetPolicies", mock.Anything, mock.Anything).Return(answer, nil)
			mc.On("AddPolicy", mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
				body, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(args.Get(1).(*objstorepb.AddPolicyRequest).Policy)
				require.NoError(t, err)
				added(body)
			}).Return(&objstorepb.AddPolicyResponse{Success: true}, nil)
			return c
		},
		"mcp": func(t *testing.T) Client {
			answer := mcpTestHandler(t, "", `{"success":true,"policies":`+listing+`}`, "")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				var call struct {
					Params struct {
						Name      string          `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"params"`
				}
				if json.Unmarshal(body, &call) == nil && call.Params.Name == "objstore_add_policy" {
					added(call.Params.Arguments)
				}
				answer(w, r)
			}))
			t.Cleanup(srv.Close)
			return newMCPClientForTest(t, srv.URL)
		},
		"unix": func(t *testing.T) Client {
			_, path := newUnixTestServer(t, func(method string, params json.RawMessage) (any, error) {
				if method == "get_policies" {
					return json.RawMessage(listing), nil
				}
				added(params)
				return map[string]string{"status": "ok"}, nil
			})
			return newUnixClientForTest(t, path)
		},
	}
}

// TestAddPolicy_KeepNewest: every client sends the number of backup sets,
// leaves it out when it is zero, and sends nothing when it is negative.
func TestAddPolicy_KeepNewest(t *testing.T) {
	var sent []byte
	for name, open := range keepNewestClients(`[]`, func(args []byte) { sent = args }) {
		t.Run(name, func(t *testing.T) {
			c := open(t)
			t.Cleanup(func() { _ = c.Close() })
			policy := &LifecyclePolicy{ID: "p", Prefix: "backups/", RetentionSeconds: 3600, Action: "delete"}

			for _, count := range []int32{3, 0, 2147483647} {
				sent = nil
				policy.KeepNewest = count
				require.NoError(t, c.AddPolicy(context.Background(), policy))
				var args map[string]any
				require.NoError(t, json.Unmarshal(sent, &args))
				if count == 0 {
					assert.NotContains(t, args, "keep_newest")
				} else {
					assert.EqualValues(t, count, args["keep_newest"])
				}
			}

			sent = nil
			policy.KeepNewest = -1
			err := c.AddPolicy(context.Background(), policy)
			assert.ErrorIs(t, err, ErrInvalidKeepNewest)
			assert.ErrorIs(t, err, ErrInvalidArgument)
			assert.Nil(t, sent)
		})
	}
}

// TestGetPolicies_KeepNewest: every client reads the number of backup sets of a
// listed policy.
func TestGetPolicies_KeepNewest(t *testing.T) {
	const listing = `[{"id":"p","prefix":"backups/","retention_seconds":3600,"action":"delete","keep_newest":3}]`
	for name, open := range keepNewestClients(listing, func([]byte) {}) {
		t.Run(name, func(t *testing.T) {
			c := open(t)
			t.Cleanup(func() { _ = c.Close() })
			policies, err := c.GetPolicies(context.Background(), "")
			require.NoError(t, err)
			require.Len(t, policies, 1)
			assert.Equal(t, &LifecyclePolicy{
				ID: "p", Prefix: "backups/", RetentionSeconds: 3600, Action: "delete", KeepNewest: 3,
			}, policies[0])
		})
	}
}

// TestLifecyclePolicy_ReadsListingWithoutKeepNewest: a server leaves the count
// out of a listing when it is zero, and every client reads that as zero.
func TestLifecyclePolicy_ReadsListingWithoutKeepNewest(t *testing.T) {
	const listing = `[{"id":"p","prefix":"logs/","retention_seconds":3600,"action":"delete"}]`
	for name, open := range keepNewestClients(listing, func([]byte) {}) {
		t.Run(name, func(t *testing.T) {
			c := open(t)
			t.Cleanup(func() { _ = c.Close() })
			policies, err := c.GetPolicies(context.Background(), "")
			require.NoError(t, err)
			require.Len(t, policies, 1)
			assert.Equal(t, &LifecyclePolicy{
				ID: "p", Prefix: "logs/", RetentionSeconds: 3600, Action: "delete",
			}, policies[0])
		})
	}
}

// TestKeepNewest_MessageWithoutTheField: a message of a go-objstore module that
// does not know the count reads as zero, and a policy with a count is not sent.
func TestKeepNewest_MessageWithoutTheField(t *testing.T) {
	older := &objstorepb.Metadata{}
	assert.Zero(t, keepNewest(older))
	assert.NoError(t, checkKeepNewestCarried(&LifecyclePolicy{ID: "p"}, older))
	assert.ErrorIs(t, checkKeepNewestCarried(&LifecyclePolicy{ID: "p", KeepNewest: 3}, older), ErrNotSupported)
}
