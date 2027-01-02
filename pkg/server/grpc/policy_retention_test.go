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
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

func TestAddPolicy_RefusesBadRetention(t *testing.T) {
	storage := memory.New()
	server, err := newTestServer(t, storage)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"delete", "archive"} {
		for _, seconds := range []int64{0, -1, 9223372037} {
			_, err := server.AddPolicy(context.Background(), &objstorepb.AddPolicyRequest{
				Policy: &objstorepb.LifecyclePolicy{
					Id: "p", Prefix: "a/", RetentionSeconds: seconds, Action: action, DestinationType: "local",
				},
			})
			if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "retention") {
				t.Errorf("%s with %d seconds: %v, want InvalidArgument naming the retention", action, seconds, err)
			}
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}
