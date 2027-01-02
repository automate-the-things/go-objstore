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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package serverconfig

import (
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// TestStorageSettings_LocalHoldsStore: the store a server builds from a settings
// file with the local backend holds its directory, so a store without the setting
// changes no policy there until the server's store is closed. The settings of
// another backend have no holdStore.
func TestStorageSettings_LocalHoldsStore(t *testing.T) {
	dir := t.TempDir()
	cfg := mustLoad(t, []string{"--config", writeConfig(t, "backend: local\n"), "--path", dir}, Defaults(), BindServerFlags)
	server, err := factory.NewStorage(cfg.Backend, cfg.StorageSettings(), common.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	closer, ok := server.(interface{ Close() })
	if !ok {
		t.Fatalf("%T has no Close", server)
	}
	t.Cleanup(closer.Close)
	policy := common.LifecyclePolicy{ID: "expire", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete"}
	if err := server.AddPolicy(policy); err != nil {
		t.Fatalf("AddPolicy of the server: %v", err)
	}

	other := local.New()
	if err := other.Configure(map[string]string{"path": dir, "lifecycleManagerType": "persistent"}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	added := policy
	added.ID = "added"
	if err := other.AddPolicy(added); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("AddPolicy beside the server = %v, want %v", err, common.ErrUnavailable)
	}
	if err := other.RemovePolicy(policy.ID); !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("RemovePolicy beside the server = %v, want %v", err, common.ErrUnavailable)
	}

	closer.Close()
	if err := other.AddPolicy(added); err != nil {
		t.Errorf("AddPolicy after the server closed: %v", err)
	}
	if err := other.RemovePolicy(policy.ID); err != nil {
		t.Errorf("RemovePolicy after the server closed: %v", err)
	}

	for _, backend := range []string{"memory", "s3", "gcs", "azure"} {
		cfg := mustLoad(t, []string{"--config", writeConfig(t, "backend: "+backend+"\n")}, Defaults(), BindServerFlags)
		if got, ok := cfg.StorageSettings()["holdStore"]; ok {
			t.Errorf("StorageSettings()[holdStore] of %s = %q, want it absent", backend, got)
		}
	}
}
