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
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

// noopForOldKey encrypts with key A and answers a lookup of key B with an encrypter that
// returns the ciphertext as it is.
type noopForOldKey struct{ xorFactory }

func (f noopForOldKey) GetEncrypter(keyID string) (common.Encrypter, error) {
	if keyID == encKeyB {
		return NewNoopEncrypterFactory().GetEncrypter("")
	}
	return f.xorFactory.GetEncrypter(keyID)
}

// The key of the policy resolves, but the one of a stored object resolves to an encrypter
// that does not decrypt. Its ciphertext is not copied as if it were the content, and the
// change stays in the log.
func TestSyncRefusesUndecryptedObject(t *testing.T) {
	for _, side := range []string{encBackend, encSource} {
		t.Run(side, func(t *testing.T) {
			policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
			dir := policy.SourceSettings[fieldPath]
			if side == encBackend {
				putSource(t, dir, xorFactory{encKeyB})
			} else {
				store, err := factory.NewStorage(backendLocal, map[string]string{fieldPath: dir}, common.Credentials{})
				if err != nil {
					t.Fatal(err)
				}
				encrypted := common.NewEncryptedStorage(store, xorFactory{encKeyB})
				if err := encrypted.Put("obj", strings.NewReader(encPlaintext)); err != nil {
					t.Fatal(err)
				}
			}
			syncer, err := directSyncer(policy, side, noopForOldKey{xorFactory{encKeyA}})
			if err != nil {
				t.Fatal(err)
			}

			result, err := syncer.SyncAll(context.Background())
			if err != nil || result.Synced != 0 || result.Failed != 1 {
				t.Errorf("SyncAll = %+v, %v; want one failed object", result, err)
			}
			cl, _ := openLogWith(t, "", 1<<20)
			if err := cl.RecordChange(ChangeEvent{Key: "obj", Operation: "put"}); err != nil {
				t.Fatal(err)
			}
			result, err = syncer.SyncIncremental(context.Background(), cl)
			if err != nil || result.Synced != 0 || result.Failed != 1 {
				t.Errorf("SyncIncremental = %+v, %v; want one failed object", result, err)
			}
			if events, err := cl.GetUnprocessed(encPolicyID); err != nil || len(events) != 1 {
				t.Errorf("unprocessed changes %v, %v; want the one of the object", events, err)
			}
			requireEmptyDestination(t, dst)
		})
	}
}
