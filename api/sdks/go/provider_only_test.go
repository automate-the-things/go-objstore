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
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
)

// TestPolicyRoundTrip_ProviderOnly: a listed policy that only the provider can
// apply keeps its mark, and no client sends it under another ID. A plain policy
// can be added again.
func TestPolicyRoundTrip_ProviderOnly(t *testing.T) {
	const listing = `[{"id":"tagged","prefix":"logs/","retention_seconds":3600,"action":"delete","provider_only":true},` +
		`{"id":"plain","prefix":"tmp/","retention_seconds":3600,"action":"delete"}]`
	overHTTP := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			return
		}
		writeJSON(w, map[string]any{"policies": json.RawMessage(listing), "count": 2})
	}
	for name, open := range map[string]func(t *testing.T) Client{
		"rest": func(t *testing.T) Client { return restServer(t, overHTTP) },
		"quic": func(t *testing.T) Client { return quicServer(t, overHTTP) },
		"grpc": func(t *testing.T) Client {
			c, mc := newGRPCMock()
			// The mark arrives on the wire, whether or not the message has a
			// field for it.
			tagged := &objstorepb.LifecyclePolicy{Id: "tagged", Prefix: "logs/", RetentionSeconds: 3600, Action: "delete"}
			require.NoError(t, proto.UnmarshalOptions{Merge: true}.Unmarshal(appendProviderOnly(nil, true), tagged))
			mc.On("GetPolicies", mock.Anything, mock.Anything).Return(&objstorepb.GetPoliciesResponse{
				Success: true, Policies: []*objstorepb.LifecyclePolicy{
					tagged,
					{Id: "plain", Prefix: "tmp/", RetentionSeconds: 3600, Action: "delete"},
				},
			}, nil)
			mc.On("AddPolicy", mock.Anything, mock.Anything).Return(&objstorepb.AddPolicyResponse{Success: true}, nil)
			return c
		},
		"mcp": func(t *testing.T) Client {
			srv := httptest.NewServer(mcpTestHandler(t, "", `{"success":true,"policies":`+listing+`}`, ""))
			t.Cleanup(srv.Close)
			return newMCPClientForTest(t, srv.URL)
		},
		"unix": func(t *testing.T) Client {
			_, path := newUnixTestServer(t, func(method string, _ json.RawMessage) (any, error) {
				if method == "get_policies" {
					return json.RawMessage(listing), nil
				}
				return map[string]string{"status": "ok"}, nil
			})
			return newUnixClientForTest(t, path)
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := open(t)
			t.Cleanup(func() { _ = c.Close() })
			policies, err := c.GetPolicies(context.Background(), "")
			require.NoError(t, err)
			require.Len(t, policies, 2)
			for _, policy := range policies {
				tagged := policy.ID == "tagged"
				assert.Equal(t, tagged, policy.ProviderOnly, policy.ID)
				policy.ID += "-copy"
				err := c.AddPolicy(context.Background(), policy)
				if tagged {
					assert.ErrorIs(t, err, ErrProviderOnlyPolicy)
					assert.ErrorIs(t, err, ErrInvalidArgument)
				} else {
					assert.NoError(t, err)
				}
			}
		})
	}
}

// TestLifecyclePolicyToProto_ProviderOnly: the mark is part of the message, and
// a plain policy has none.
func TestLifecyclePolicyToProto_ProviderOnly(t *testing.T) {
	for _, mark := range []bool{true, false} {
		data, err := protojson.Marshal(lifecyclePolicyToProto(&LifecyclePolicy{ID: "p", ProviderOnly: mark}))
		require.NoError(t, err)
		if mark {
			assert.JSONEq(t, `{"id":"p","providerOnly":true}`, string(data))
		} else {
			assert.JSONEq(t, `{"id":"p"}`, string(data))
		}
	}
}

// TestProviderOnly_MessageWithoutTheField: a message of a go-objstore module
// that does not know the mark has none.
func TestProviderOnly_MessageWithoutTheField(t *testing.T) {
	assert.False(t, providerOnly(&objstorepb.Metadata{}))
}

// appendProviderOnly appends the provider-only mark of a policy as a server
// sends it.
func appendProviderOnly(data []byte, value bool) []byte {
	return protowire.AppendVarint(protowire.AppendTag(data, 7, protowire.VarintType), protowire.EncodeBool(value))
}

// pinnedPolicy returns an empty policy message as the go-objstore module of the
// SDK's go.mod describes it, which ends at field 6.
func pinnedPolicy(t *testing.T) proto.Message {
	t.Helper()
	file := protodesc.ToFileDescriptorProto((&objstorepb.LifecyclePolicy{}).ProtoReflect().Descriptor().ParentFile())
	for _, message := range file.GetMessageType() {
		if message.GetName() == "LifecyclePolicy" {
			message.Field = slices.DeleteFunc(message.Field, func(field *descriptorpb.FieldDescriptorProto) bool {
				return field.GetNumber() > 6
			})
			require.Len(t, message.Field, 6)
		}
	}
	pinned, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	require.NoError(t, err)
	return dynamicpb.NewMessage(pinned.Messages().ByName("LifecyclePolicy"))
}

// TestProviderOnly_UnknownField: the mark of a server's answer is seen with a
// go-objstore module whose policy message has no field for it.
func TestProviderOnly_UnknownField(t *testing.T) {
	plain := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), "p")
	mark := appendProviderOnly
	// A field that a later server adds, before and after the mark.
	later := protowire.AppendString(protowire.AppendTag(nil, 8, protowire.BytesType), "later")
	for name, tc := range map[string]struct {
		data []byte
		want bool
	}{
		"plain":            {plain, false},
		"marked":           {mark(slices.Clone(plain), true), true},
		"marked false":     {mark(slices.Clone(plain), false), false},
		"last value":       {mark(mark(slices.Clone(plain), true), false), false},
		"among others":     {append(mark(slices.Concat(plain, later), true), later...), true},
		"not a bool field": {protowire.AppendString(protowire.AppendTag(slices.Clone(plain), 7, protowire.BytesType), "x"), false},
	} {
		t.Run(name, func(t *testing.T) {
			policy := pinnedPolicy(t)
			require.NoError(t, proto.Unmarshal(tc.data, policy))
			assert.Equal(t, tc.want, providerOnly(policy))
		})
	}
}
