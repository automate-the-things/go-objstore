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
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// localHolder is a store of another type that takes an at-rest factory.
type localHolder struct{ *local.Local }

// localWithoutSetter is a local store that takes no at-rest factory.
type localWithoutSetter struct{ common.Storage }

// registerLocal gives the local backends the type that wrap returns until the test ends.
func registerLocal(t *testing.T, wrap func(common.Storage) common.Storage) {
	t.Helper()
	create := func(settings map[string]string, creds common.Credentials) (common.Storage, error) {
		store := local.New()
		return store, store.Configure(settings, creds)
	}
	factory.RegisterStorage(backendLocal, func(settings map[string]string, creds common.Credentials) (common.Storage, error) {
		store, err := create(settings, creds)
		if err != nil {
			return nil, err
		}
		return wrap(store), nil
	})
	t.Cleanup(func() { factory.RegisterStorage(backendLocal, create) })
}

// A registered local backend of another type encrypts too.
func TestBackendEncryptionOfRegisteredLocalType(t *testing.T) {
	registerLocal(t, func(store common.Storage) common.Storage { return localHolder{store.(*local.Local)} })
	policy, dst := encryptedPolicy(t, encBackend, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
	putSource(t, policy.SourceSettings[fieldPath], xorFactory{encKeyA})
	syncer, err := directSyncer(policy, encBackend, xorFactory{encKeyA})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := syncer.SyncAll(context.Background()); err != nil || result.Synced != 1 {
		t.Fatalf("SyncAll = %+v, %v; want one object", result, err)
	}
	requireEncryptedWith(t, filepath.Join(dst, "obj"), encKeyA)
}

// A backend that cannot take the at-rest factory would store plaintext, so the policy
// is refused before a copy.
func TestBackendEncryptionNeedsSetter(t *testing.T) {
	for _, side := range []TargetSide{SourceSide, DestinationSide} {
		t.Run(string(side), func(t *testing.T) {
			policy, dst := encryptedPolicy(t, encBackend, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
			refused := policy.SourceSettings[fieldPath]
			if side == DestinationSide {
				refused = dst
			}
			registerLocal(t, func(store common.Storage) common.Storage {
				if store.(*local.Local).LocalPath() == refused {
					return localWithoutSetter{store}
				}
				return store
			})
			if _, err := directSyncer(policy, encBackend, xorFactory{encKeyA}); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("NewSyncer error %v is not ErrInvalidArgument", err)
			}
			requireEmptyDestination(t, dst)
		})
	}
}
