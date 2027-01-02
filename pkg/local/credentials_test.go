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
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// A refused configuration leaves the store on its old directory, with its
// objects, policies and buckets.
func TestRefusedConfigureChangesNothing(t *testing.T) {
	old := t.TempDir()
	l := New().(*Local)
	if err := l.Configure(map[string]string{"path": old, "bucketRoot": filepath.Join(old, "buckets"), "multipartExpiry": "2h"}, noCreds); err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if err := l.Put("kept", strings.NewReader("content")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	expiry, buckets, manager := l.multipartExpiry, l.buckets, l.lifecycleManager

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	for name, tt := range map[string]struct {
		extra   map[string]string
		creates bool // refused only after the directory was opened
	}{
		"floor":             {extra: map[string]string{common.SettingRetentionFloorDays: "30"}},
		"expiry":            {extra: map[string]string{"multipartExpiry": "soon"}},
		"lifecycle manager": {extra: map[string]string{"lifecycleManagerType": "other"}},
		"bucket root":       {extra: map[string]string{"bucketRoot": file}, creates: true},
	} {
		path := filepath.Join(t.TempDir(), "new")
		settings := map[string]string{"path": path, "multipartExpiry": "3h"}
		for k, v := range tt.extra {
			settings[k] = v
		}
		if err := l.Configure(settings, noCreds); err == nil {
			t.Errorf("%s: Configure did not refuse", name)
		}
		if l.path != old || l.multipartExpiry != expiry || l.buckets != buckets || l.lifecycleManager != manager {
			t.Errorf("%s: the refused configuration changed the store: path %q, expiry %v", name, l.path, l.multipartExpiry)
		}
		if ok, err := l.Exists(context.Background(), "kept"); err != nil || !ok {
			t.Errorf("%s: Exists = %v, %v, want the object of the old directory", name, ok, err)
		}
		if _, err := os.Stat(path); !tt.creates && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: the refused configuration left its directory: %v", name, err)
		}
	}
}
