// Copyright (c) 2025 Jeremy Hahn
// Copyright (c) 2025 Automate The Things, LLC
//
// This file is part of go-objstore.
//
// go-objstore is dual-licensed under AGPL-3.0 and a Commercial License.

package objstore

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestApplyPoliciesOutcome reads the outcome of a run from the answer of the server.
// An answer without the field comes from an older server and is a success.
func TestApplyPoliciesOutcome(t *testing.T) {
	for name, tc := range map[string]struct {
		answer map[string]any
		want   bool
	}{
		"failed":    {map[string]any{"policies_count": 1, "objects_processed": 2, "success": false, "failed_actions": 3}, false},
		"succeeded": {map[string]any{"policies_count": 1, "objects_processed": 2, "success": true, "failed_actions": 0}, true},
		"no field":  {map[string]any{"policies_count": 1, "objects_processed": 2}, true},
	} {
		answer := func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, tc.answer) }
		for transport, client := range map[string]Client{"rest": restServer(t, answer), "quic": quicServer(t, answer)} {
			t.Run(transport+" "+name, func(t *testing.T) {
				result, err := client.ApplyPolicies(context.Background())
				require.NoError(t, err)
				assert.Equal(t, tc.want, result.Success)
				assert.Equal(t, int32(2), result.ObjectsProcessed)
			})
		}
	}
}
