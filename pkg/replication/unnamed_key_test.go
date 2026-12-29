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
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// unnamedFactory has no name for its default key, which changes from key-a to key-b
// after the first lookup of the default.
type unnamedFactory struct {
	xorFactory
	defaults *atomic.Int32
	nameless bool // the encrypters report no key ID
}

type namelessEncrypter struct{ xorEncrypter }

func (namelessEncrypter) KeyID() string { return "" }

func (unnamedFactory) DefaultKeyID() string { return "" }

func (f unnamedFactory) GetEncrypter(keyID string) (common.Encrypter, error) {
	if keyID == "" {
		keyID = encKeyB
		if f.defaults.Add(1) == 1 {
			keyID = encKeyA
		}
		if f.nameless {
			return namelessEncrypter{xorEncrypter{keyID: keyID}}, nil
		}
		return xorEncrypter{keyID: keyID}, nil
	}
	return f.xorFactory.GetEncrypter(keyID)
}

func newUnnamedFactory(nameless bool, known ...string) unnamedFactory {
	return unnamedFactory{xorFactory(known), new(atomic.Int32), nameless}
}

// A layer that writes is refused when nothing names its key, because the default key
// could change between two objects.
func TestSyncRefusesKeyWithoutName(t *testing.T) {
	for name, factory := range map[string]func() unnamedFactory{
		"encrypter without key ID": func() unnamedFactory { return newUnnamedFactory(true, encKeyA, encKeyB) },
		"key ID not resolved":      func() unnamedFactory { return newUnnamedFactory(false, "other") },
	} {
		for _, side := range []string{encBackend, encDest} {
			t.Run(name+"/"+side, func(t *testing.T) {
				policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Enabled: true})
				mgr := encryptionManager(t)
				if err := mgr.AddPolicy(policy); err != nil {
					t.Fatal(err)
				}
				setFactory(t, mgr, side, factory())
				_, err := mgr.SyncPolicy(t.Context(), encPolicyID)
				requireRefused(t, err, side)
				if !strings.Contains(err.Error(), "default_key") {
					t.Errorf("error %q does not say where to name the key", err)
				}
				_, err = directSyncer(policy, side, factory())
				requireRefused(t, err, side)
				requireEmptyDestination(t, dst)
			})
		}
	}
}

// The factory names no default key, but its encrypter reports the ID of one. The sync
// keeps that key when the default changes.
func TestSyncKeepsKeyReportedByEncrypter(t *testing.T) {
	for _, side := range []string{encBackend, encDest} {
		t.Run(side, func(t *testing.T) {
			policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Enabled: true})
			var atRest common.EncrypterFactory
			if side == encBackend {
				atRest = xorFactory{encKeyA}
			}
			for _, name := range []string{"obj", "obj2"} {
				putObject(t, policy.SourceSettings[fieldPath], name, atRest)
			}
			syncer, err := directSyncer(policy, side, newUnnamedFactory(false, encKeyA, encKeyB))
			if err != nil {
				t.Fatal(err)
			}
			result, err := syncer.SyncAll(context.Background())
			if err != nil || result.Synced != 2 {
				t.Fatalf("SyncAll = %+v, %v; want two objects", result, err)
			}
			for _, name := range []string{"obj", "obj2"} {
				requireEncryptedWith(t, filepath.Join(dst, name), encKeyA)
			}
		})
	}
}

// A layer that is only read, and one whose policy names the key, need no name from the
// factory.
func TestSyncAcceptsUnnamedDefaultKey(t *testing.T) {
	t.Run("source", func(t *testing.T) {
		policy, _ := encryptedPolicy(t, encSource, common.EncryptionConfig{Enabled: true})
		syncer, err := directSyncer(policy, encSource, newUnnamedFactory(true, encKeyA))
		if err != nil {
			t.Fatal(err)
		}
		if result, err := syncer.SyncAll(t.Context()); err != nil || result.Synced != 1 {
			t.Fatalf("SyncAll = %+v, %v; want one object", result, err)
		}
	})
	t.Run("backend of the source only", func(t *testing.T) {
		policy, _ := encryptedPolicy(t, encBackend, common.EncryptionConfig{Enabled: true})
		policy.DestinationBackend = "s3"
		factories := policyFactories{backend: newUnnamedFactory(true, encKeyA)}
		if err := checkPolicyEncryption(&policy, factories, true); err != nil {
			t.Errorf("a layer that is only read was refused: %v", err)
		}
	})
	t.Run("key of the policy", func(t *testing.T) {
		policy, dst := encryptedPolicy(t, encDest, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyB})
		syncer, err := directSyncer(policy, encDest, newUnnamedFactory(true, encKeyA, encKeyB))
		if err != nil {
			t.Fatal(err)
		}
		if result, err := syncer.SyncAll(t.Context()); err != nil || result.Synced != 1 {
			t.Fatalf("SyncAll = %+v, %v; want one object", result, err)
		}
		requireEncryptedWith(t, filepath.Join(dst, "obj"), encKeyB)
	})
}
