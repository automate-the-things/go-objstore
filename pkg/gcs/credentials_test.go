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

//go:build gcpstorage

package gcs

import (
	"context"
	"errors"
	"testing"

	"cloud.google.com/go/storage"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// A credential never travels in the settings map, even for a backend that
// ignores the Credentials argument.
func TestConfigureRejectsCredentialInSettings(t *testing.T) {
	for _, k := range []string{"accessKey", "secretKey", "accountKey", "sasToken", "secret_access_key"} {
		settings := map[string]string{"bucket": "b", "project": "p", "skip_client": "true", k: "v"}
		if err := New().Configure(settings, noCreds); !errors.Is(err, common.ErrCredentialInSettings) {
			t.Errorf("Configure with %q in settings: err = %v, want ErrCredentialInSettings", k, err)
		}
		if _, err := NewManager(settings); !errors.Is(err, common.ErrCredentialInSettings) {
			t.Errorf("NewManager with %q in settings: err = %v, want ErrCredentialInSettings", k, err)
		}
	}
}

// The backend cannot hold a retention floor, so it does not open with one.
func TestConfigureRefusesRetentionFloor(t *testing.T) {
	for value, want := range map[string]error{
		"30":   common.ErrRetentionFloorNotSupported,
		"soon": common.ErrInvalidArgument,
	} {
		settings := map[string]string{"bucket": "b", "project": "p", "skip_client": "true", common.SettingRetentionFloorDays: value}
		if err := New().Configure(settings, noCreds); !errors.Is(err, want) {
			t.Errorf("Configure with the floor %q: err = %v, want %v", value, err, want)
		}
		if _, err := NewManager(settings); !errors.Is(err, want) {
			t.Errorf("NewManager with the floor %q: err = %v, want %v", value, err, want)
		}
	}
}

// A refused configuration leaves the backend on its old bucket and project.
func TestRefusedConfigureChangesNothing(t *testing.T) {
	g := New().(*GCS)
	if err := g.Configure(map[string]string{"bucket": "old", "project": "old", "skip_client": "true", "multipartExpiry": "2h"}, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	expiry := g.multipartExpiry

	newClient := gcsNewClient
	t.Cleanup(func() { gcsNewClient = newClient })
	gcsNewClient = func(context.Context) (*storage.Client, error) { return nil, errors.New("no client") }

	for name, extra := range map[string]map[string]string{
		"floor":           {common.SettingRetentionFloorDays: "30"},
		"malformed floor": {common.SettingRetentionFloorDays: "soon"},
		"expiry":          {"multipartExpiry": "soon"},
		"no bucket":       {"bucket": ""},
		"credential":      {"accessKey": "v"},
		"client":          {"skip_client": "false"},
	} {
		settings := map[string]string{"bucket": "new", "project": "new", "skip_client": "true", "multipartExpiry": "3h"}
		for k, v := range extra {
			settings[k] = v
		}
		if err := g.Configure(settings, noCreds); err == nil {
			t.Errorf("%s: Configure did not refuse", name)
		}
		if g.bucket != "old" || g.project != "old" || g.multipartExpiry != expiry || g.client != nil {
			t.Errorf("%s: the refused configuration changed the backend: bucket %q, project %q, expiry %v", name, g.bucket, g.project, g.multipartExpiry)
		}
	}
}
