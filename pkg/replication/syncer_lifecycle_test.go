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

package replication

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestNewSyncer_BackendsRunNoLifecycle: a sync opens both backends without the
// setting that starts the lifecycle worker, since nobody would stop it. The
// other settings arrive, and the policy keeps its own map.
func TestNewSyncer_BackendsRunNoLifecycle(t *testing.T) {
	const source, destination = "lifecycle-probe-source", "lifecycle-probe-destination"
	settings := func(path string) map[string]string {
		return map[string]string{
			"path":                 path,
			"runLifecycle":         "true",
			"lifecycleManagerType": "persistent",
			"lifecycleInterval":    "20ms",
			"lifecyclePolicyFile":  "policies.json",
		}
	}
	policy := common.ReplicationPolicy{
		ID:                  "p1",
		SourceBackend:       source,
		SourceSettings:      settings("/source"),
		DestinationBackend:  destination,
		DestinationSettings: settings("/destination"),
		ReplicationMode:     common.ReplicationModeTransparent,
	}
	recorders := map[string]*backendRecorder{
		"/source":      registerRecorder(source),
		"/destination": registerRecorder(destination),
	}

	if _, err := NewSyncer(policy, nil, nil, nil, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger()); err != nil {
		t.Fatalf("NewSyncer: %v", err)
	}

	for path, recorder := range recorders {
		calls := recorder.snapshot()
		if len(calls) != 1 {
			t.Fatalf("%s: %d backends opened, want one", path, len(calls))
		}
		want := settings(path)
		delete(want, "runLifecycle")
		if !maps.Equal(calls[0].settings, want) {
			t.Errorf("%s: backend settings = %v, want %v", path, calls[0].settings, want)
		}
	}
	if want := settings("/source"); !maps.Equal(policy.SourceSettings, want) {
		t.Errorf("source settings of the policy = %v, want %v", policy.SourceSettings, want)
	}
	if want := settings("/destination"); !maps.Equal(policy.DestinationSettings, want) {
		t.Errorf("destination settings of the policy = %v, want %v", policy.DestinationSettings, want)
	}
}

// TestNewSyncer_RefusesFormerPolicyFile: a target with a policy file at the
// place an older release used does not open, as it does not outside replication.
func TestNewSyncer_RefusesFormerPolicyFile(t *testing.T) {
	for _, side := range []string{"source", "destination"} {
		t.Run(side, func(t *testing.T) {
			dirs := map[string]string{"source": t.TempDir(), "destination": t.TempDir()}
			settings := func(side string) map[string]string {
				return map[string]string{
					"path":                 dirs[side],
					"runLifecycle":         "true",
					"lifecycleManagerType": "persistent",
					"lifecyclePolicyFile":  "policies.json",
				}
			}
			if err := os.WriteFile(filepath.Join(dirs[side], "policies.json"), []byte(`{"policies":[]}`), 0600); err != nil {
				t.Fatal(err)
			}
			policy := common.ReplicationPolicy{
				ID:                  "p1",
				SourceBackend:       "local",
				SourceSettings:      settings("source"),
				DestinationBackend:  "local",
				DestinationSettings: settings("destination"),
				ReplicationMode:     common.ReplicationModeTransparent,
			}
			_, err := NewSyncer(policy, nil, nil, nil, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
			if !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("NewSyncer() = %v, want ErrInvalidArgument for the policy file at its former place", err)
			}
		})
	}
}
