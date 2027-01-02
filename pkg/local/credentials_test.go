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

package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// A credential never travels in the settings map, even for a backend that
// ignores the Credentials argument.
func TestConfigureRejectsCredentialInSettings(t *testing.T) {
	for _, k := range []string{"accessKey", "secretKey", "accountKey", "sasToken", "secret_access_key"} {
		settings := map[string]string{"path": t.TempDir(), k: "v"}
		if err := New().Configure(settings, noCreds); !errors.Is(err, common.ErrCredentialInSettings) {
			t.Errorf("Configure with %q in settings: err = %v, want ErrCredentialInSettings", k, err)
		}
	}
}

// The backend cannot hold a retention floor, so it does not open with one and
// creates nothing.
func TestConfigureRefusesRetentionFloor(t *testing.T) {
	for value, want := range map[string]error{
		"30":   common.ErrRetentionFloorNotSupported,
		"soon": common.ErrInvalidArgument,
	} {
		path := filepath.Join(t.TempDir(), "store")
		settings := map[string]string{"path": path, common.SettingRetentionFloorDays: value}
		if err := New().Configure(settings, noCreds); !errors.Is(err, want) {
			t.Errorf("Configure with the floor %q: err = %v, want %v", value, err, want)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the refused store left its directory: %v", err)
		}
	}
}
