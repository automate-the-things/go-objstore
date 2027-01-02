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

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"

	"google.golang.org/grpc/stats"
	"google.golang.org/protobuf/proto"
)

// policySizeKey is the context key of the received size of an AddPolicy message.
type policySizeKey struct{}

// policySizeHandler is a stats.Handler that keeps the received size of an
// AddPolicy message in the context of its call. The handler of the call sees
// only the decoded request, which can be smaller: a repeated field or map entry
// replaces the one before it.
type policySizeHandler struct{}

// TagRPC implements stats.Handler.
func (policySizeHandler) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	if info.FullMethodName != objstorepb.ObjectStore_AddPolicy_FullMethodName {
		return ctx
	}
	return context.WithValue(ctx, policySizeKey{}, new(int))
}

// HandleRPC implements stats.Handler. The message of a unary call is reported
// after it is decoded and before the interceptors and the handler run.
func (policySizeHandler) HandleRPC(ctx context.Context, event stats.RPCStats) {
	received, ok := event.(*stats.InPayload)
	if !ok {
		return
	}
	if size, ok := ctx.Value(policySizeKey{}).(*int); ok {
		*size = received.Length
	}
}

// TagConn implements stats.Handler.
func (policySizeHandler) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

// HandleConn implements stats.Handler.
func (policySizeHandler) HandleConn(context.Context, stats.ConnStats) {}

// addPolicySize returns the size of the message of req as it was received,
// without compression. A call that did not come through a server with a
// policySizeHandler has no received size: the encoded size of req stands in.
func addPolicySize(ctx context.Context, req *objstorepb.AddPolicyRequest) int {
	if size, ok := ctx.Value(policySizeKey{}).(*int); ok {
		return *size
	}
	return proto.Size(req)
}
