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
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

func TestAddPolicy_RefusesInvalidPolicy(t *testing.T) {
	storage := local.New()
	if err := storage.Configure(map[string]string{"path": t.TempDir()}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	server, err := newTestServer(t, storage)
	if err != nil {
		t.Fatal(err)
	}
	for name, policy := range map[string]*objstorepb.LifecyclePolicy{
		"empty ID":       {Prefix: "a/", RetentionSeconds: 3600, Action: "delete"},
		"unknown action": {Id: "p", Prefix: "a/", RetentionSeconds: 3600, Action: "compress"},
	} {
		_, err := server.AddPolicy(t.Context(), &objstorepb.AddPolicyRequest{Policy: policy})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v, want InvalidArgument", name, err)
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}
