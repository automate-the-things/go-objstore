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

package unix

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

func addRetentionPolicy(t *testing.T, storage common.Storage, params PolicyParams) *Response {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return createTestHandler(t, storage).Handle(context.Background(), &Request{
		JSONRPC: jsonRPCVersion, Method: MethodAddPolicy, Params: raw, ID: 1,
	})
}

func TestAddPolicy_RefusesBadRetention(t *testing.T) {
	storage := memory.New()
	for _, action := range []string{"delete", "archive"} {
		for _, tt := range []struct {
			days    int
			seconds int64
		}{
			{0, 0},
			{-1, 0},
			{106752, 0},
			{0, -1},
			{0, 9223372037},
			{30, -1},
			{30, 9223372037},
		} {
			resp := addRetentionPolicy(t, storage, PolicyParams{
				ID: "p", Prefix: "a/", Action: action, AfterDays: tt.days, RetentionSeconds: tt.seconds,
			})
			if resp.Error == nil || resp.Error.Code != ErrCodeInvalidParams || !strings.Contains(resp.Error.Message, "retention") {
				t.Errorf("%s with %+v: error = %+v, want invalid params naming the retention", action, tt, resp.Error)
			}
		}
	}
	if got, err := storage.GetPolicies(); err != nil || len(got) != 0 {
		t.Errorf("policies = %+v, %v, want none", got, err)
	}
}

func TestAddPolicy_RetentionPrecedence(t *testing.T) {
	for _, tt := range []struct {
		days    int
		seconds int64
		want    time.Duration
	}{
		{days: 30, want: 720 * time.Hour},
		{seconds: 60, want: time.Minute},
		{days: 30, seconds: 60, want: time.Minute},
		{days: -1, seconds: 60, want: time.Minute},
	} {
		storage := memory.New()
		resp := addRetentionPolicy(t, storage, PolicyParams{
			ID: "p", Action: "delete", AfterDays: tt.days, RetentionSeconds: tt.seconds,
		})
		if resp.Error != nil {
			t.Errorf("%+v: %+v", tt, resp.Error)
			continue
		}
		if got, err := storage.GetPolicies(); err != nil || len(got) != 1 || got[0].Retention != tt.want {
			t.Errorf("%+v: policies = %+v, %v", tt, got, err)
		}
	}
}
