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

package grpc

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/server/internal/policyrequest"
)

// wireCodec sends a []byte request as the bytes of the message.
type wireCodec struct{}

func (wireCodec) Name() string { return "proto" }

func (wireCodec) Marshal(v any) ([]byte, error) {
	raw, ok := v.([]byte)
	if !ok {
		return nil, fmt.Errorf("request is %T, want []byte", v)
	}
	return raw, nil
}

func (wireCodec) Unmarshal(data []byte, v any) error {
	message, ok := v.(proto.Message)
	if !ok {
		return fmt.Errorf("response is %T, want proto.Message", v)
	}
	return proto.Unmarshal(data, message)
}

// marshalPolicy returns the bytes of an AddPolicyRequest with policy.
func marshalPolicy(t *testing.T, policy *objstorepb.LifecyclePolicy) []byte {
	t.Helper()
	raw, err := proto.Marshal(&objstorepb.AddPolicyRequest{Policy: policy})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestAddPolicy_SizeLimitOfReceivedMessage: the size limit holds for the message
// as it was received, without compression. Two encoded requests in a row are one
// message, and its second policy replaces the padding in the first.
func TestAddPolicy_SizeLimitOfReceivedMessage(t *testing.T) {
	valid := func() *objstorepb.LifecyclePolicy {
		return &objstorepb.LifecyclePolicy{Id: "small", Prefix: "logs/", RetentionSeconds: 86400, Action: "delete"}
	}
	withSetting := valid()
	withSetting.DestinationSettings = map[string]string{"padding": ""}

	for _, repeated := range []struct {
		name string
		pad  func(padding string) *objstorepb.LifecyclePolicy
		last *objstorepb.LifecyclePolicy
	}{
		{"field", func(padding string) *objstorepb.LifecyclePolicy {
			return &objstorepb.LifecyclePolicy{Id: padding}
		}, valid()},
		{"map entry", func(padding string) *objstorepb.LifecyclePolicy {
			return &objstorepb.LifecyclePolicy{DestinationSettings: map[string]string{"padding": padding}}
		}, withSetting},
	} {
		for _, tc := range []struct {
			name string
			size int
			opts []grpc.CallOption
			want codes.Code
		}{
			{"at the limit", policyRequestLimit, nil, codes.OK},
			{"over the limit", policyRequestLimit + 1, nil, codes.InvalidArgument},
			{"over the limit, compressed", policyRequestLimit + 1, []grpc.CallOption{grpc.UseCompressor(gzip.Name)}, codes.InvalidArgument},
		} {
			t.Run(repeated.name+" "+tc.name, func(t *testing.T) {
				last := marshalPolicy(t, repeated.last)
				// The lengths in front of a value of this size keep their own size.
				frame := len(marshalPolicy(t, repeated.pad(strings.Repeat("p", tc.size/2)))) - tc.size/2
				raw := append(marshalPolicy(t, repeated.pad(strings.Repeat("p", tc.size-frame-len(last)))), last...)
				if len(raw) != tc.size {
					t.Fatalf("message has %d bytes, want %d", len(raw), tc.size)
				}
				var decoded objstorepb.AddPolicyRequest
				if err := proto.Unmarshal(raw, &decoded); err != nil {
					t.Fatal(err)
				}
				if got := proto.Size(&decoded); got > 100 {
					t.Fatalf("decoded request has %d bytes, want it small", got)
				}

				server, _, cleanup := setupTestServer(t)
				defer cleanup()
				storage := newMockLifecycleStorage()
				initTestFacade(t, storage) // in place of the store without policies
				conn, err := grpc.NewClient(server.GetAddress(), grpc.WithTransportCredentials(insecure.NewCredentials()))
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()

				opts := append([]grpc.CallOption{grpc.ForceCodec(wireCodec{})}, tc.opts...)
				err = conn.Invoke(context.Background(), objstorepb.ObjectStore_AddPolicy_FullMethodName, raw, &objstorepb.AddPolicyResponse{}, opts...)
				if got := status.Code(err); got != tc.want {
					t.Errorf("AddPolicy() = %v, want code %v", err, tc.want)
				}
				stored := 1
				if tc.want != codes.OK {
					stored = 0
					if got := status.Convert(err).Message(); got != policyrequest.ErrMalformed.Error() {
						t.Errorf("message = %q, want %q", got, policyrequest.ErrMalformed)
					}
				}
				if len(storage.policies) != stored {
					t.Errorf("%d policies stored, want %d", len(storage.policies), stored)
				}
			})
		}
	}
}
