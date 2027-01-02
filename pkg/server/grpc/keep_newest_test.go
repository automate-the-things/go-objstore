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
	"math"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// newKeepNewestServer is a server on a local store in dir.
func newKeepNewestServer(t *testing.T, dir string) (*Server, common.Storage) {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{"path": dir}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	server, err := newTestServer(t, store)
	if err != nil {
		t.Fatal(err)
	}
	return server, store
}

// keepNewestPolicy is a five-day policy that keeps the n newest sets under db/.
func keepNewestPolicy(n int32) *objstorepb.LifecyclePolicy {
	return &objstorepb.LifecyclePolicy{
		Id: "keep", Prefix: "db/", RetentionSeconds: 5 * 24 * 3600, Action: "delete", KeepNewest: n,
	}
}

// listOnePolicy returns the only policy the server lists.
func listOnePolicy(t *testing.T, server *Server) *objstorepb.LifecyclePolicy {
	t.Helper()
	listed, err := server.GetPolicies(t.Context(), &objstorepb.GetPoliciesRequest{})
	if err != nil || len(listed.Policies) != 1 {
		t.Fatalf("GetPolicies = %v, %v, want one policy", listed, err)
	}
	return listed.Policies[0]
}

// TestAddPolicy_KeepNewestRoundTrip: the count reaches the store and the
// listing, and a listed policy that is added again keeps it.
func TestAddPolicy_KeepNewestRoundTrip(t *testing.T) {
	server, store := newKeepNewestServer(t, t.TempDir())
	policy := keepNewestPolicy(3)
	for range 2 {
		if _, err := server.AddPolicy(t.Context(), &objstorepb.AddPolicyRequest{Policy: policy}); err != nil {
			t.Fatal(err)
		}
		if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
			t.Fatalf("policies = %+v, %v, want one that keeps 3", held, err)
		}
		if policy = listOnePolicy(t, server); policy.KeepNewest != 3 {
			t.Fatalf("listed policy = %v, want keep_newest 3", policy)
		}
	}
}

// TestAddPolicy_RefusesBadKeepNewest: a refused policy leaves the held one as
// it is.
func TestAddPolicy_RefusesBadKeepNewest(t *testing.T) {
	server, store := newKeepNewestServer(t, t.TempDir())
	if _, err := server.AddPolicy(t.Context(), &objstorepb.AddPolicyRequest{Policy: keepNewestPolicy(3)}); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		spoil func(p *objstorepb.LifecyclePolicy)
		want  string
	}{
		"negative count":   {func(p *objstorepb.LifecyclePolicy) { p.KeepNewest = -1 }, "keep_newest must not be negative"},
		"least count":      {func(p *objstorepb.LifecyclePolicy) { p.KeepNewest = math.MinInt32 }, "keep_newest must not be negative"},
		"prefix not a dir": {func(p *objstorepb.LifecyclePolicy) { p.Prefix = "db" }, ""},
		"overlap":          {func(p *objstorepb.LifecyclePolicy) { p.Id, p.Prefix = "other", "db/sub/" }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			policy := keepNewestPolicy(1)
			tc.spoil(policy)
			_, err := server.AddPolicy(t.Context(), &objstorepb.AddPolicyRequest{Policy: policy})
			if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("AddPolicy = %v, want InvalidArgument with %q", err, tc.want)
			}
			if held, err := store.GetPolicies(); err != nil || len(held) != 1 || held[0].KeepNewest != 3 {
				t.Errorf("policies = %+v, %v, want the one that keeps 3", held, err)
			}
		})
	}
}

// TestGetPolicies_OmitsKeepNewestWhenZero: a policy without the setting is
// listed without the field.
func TestGetPolicies_OmitsKeepNewestWhenZero(t *testing.T) {
	server, _ := newKeepNewestServer(t, t.TempDir())
	for n, want := range map[int32]bool{0: false, 1: true} {
		if _, err := server.AddPolicy(t.Context(), &objstorepb.AddPolicyRequest{Policy: keepNewestPolicy(n)}); err != nil {
			t.Fatal(err)
		}
		text, err := protojson.Marshal(listOnePolicy(t, server))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(text), "keepNewest"); got != want {
			t.Errorf("listed policy with a count of %d is %s, names keepNewest: %v, want %v", n, text, got, want)
		}
	}
}

// TestGetPolicies_KeepNewestAboveInt32: a count that the field cannot carry is
// listed as the largest one it can, not as another number.
func TestGetPolicies_KeepNewestAboveInt32(t *testing.T) {
	server, store := newKeepNewestServer(t, t.TempDir())
	if err := store.AddPolicy(common.LifecyclePolicy{
		ID: "keep", Prefix: "db/", Retention: time.Hour, Action: "delete", KeepNewest: math.MaxInt,
	}); err != nil {
		t.Fatal(err)
	}
	if got := listOnePolicy(t, server).KeepNewest; got != math.MaxInt32 {
		t.Errorf("keep_newest = %d, want %d", got, math.MaxInt32)
	}
}
