// Copyright (c) 2026 Jeremy Hahn
// Copyright (c) 2026 Automate The Things, LLC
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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

const (
	encPolicyID  = "enc-policy"
	encPlaintext = "plaintext body"
	encBackend   = "backend"
	encSource    = "source"
	encDest      = "destination"
	encKeyA      = "key-a"
	encKeyB      = "key-b"
)

var errSecretInFactory = errors.New("vault token s3cr3t rejected")

// xorEncrypter flips every byte with a mask of its key, so ciphertext differs
// from plaintext and from the ciphertext of another key.
type xorEncrypter struct{ keyID string }

func (x xorEncrypter) apply(r io.Reader) (io.ReadCloser, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	mask := x.keyID[len(x.keyID)-1]
	for i := range data {
		data[i] ^= mask
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (x xorEncrypter) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return x.apply(r)
}

func (x xorEncrypter) Decrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return x.apply(r)
}

func (x xorEncrypter) Algorithm() string { return "xor" }
func (x xorEncrypter) KeyID() string     { return x.keyID }

// xorFactory knows the listed keys; the first one is its default, which an
// empty key ID selects.
type xorFactory []string

func (f xorFactory) GetEncrypter(keyID string) (common.Encrypter, error) {
	if keyID == "" {
		keyID = f[0]
	}
	for _, known := range f {
		if known == keyID {
			return xorEncrypter{keyID: keyID}, nil
		}
	}
	return nil, errSecretInFactory
}

func (f xorFactory) DefaultKeyID() string { return f[0] }
func (f xorFactory) Close() error         { return nil }

// nilFactory resolves every key to no encrypter.
type nilFactory struct{ xorFactory }

func (nilFactory) GetEncrypter(string) (common.Encrypter, error) { return nil, nil }

// losingFactory yields an encrypter once, for the check before the sync, and then what
// lost returns.
type losingFactory struct {
	xorFactory
	lookups *atomic.Int32
	lost    func() (common.Encrypter, error)
}

func (f losingFactory) GetEncrypter(keyID string) (common.Encrypter, error) {
	if f.lookups.Add(1) == 1 {
		return f.xorFactory.GetEncrypter(keyID)
	}
	return f.lost()
}

// A factory can lose its key between the check of the policy and the copy of an object.
// The copy then fails and writes no plaintext.
func TestSyncFailsWhenFactoryLosesKey(t *testing.T) {
	for name, lost := range map[string]func() (common.Encrypter, error){
		"no encrypter":   func() (common.Encrypter, error) { return nil, nil },
		"noop encrypter": func() (common.Encrypter, error) { return NewNoopEncrypterFactory().GetEncrypter("") },
		"error":          func() (common.Encrypter, error) { return nil, errSecretInFactory },
	} {
		for _, side := range []string{encBackend, encDest} {
			for _, key := range []string{encKeyA, ""} {
				t.Run(name+"/"+side+"/key "+key, func(t *testing.T) {
					policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Enabled: true, DefaultKey: key})
					mgr := encryptionManager(t)
					if err := mgr.AddPolicy(policy); err != nil {
						t.Fatal(err)
					}
					factory := losingFactory{xorFactory{encKeyA}, new(atomic.Int32), lost}
					setFactory(t, mgr, side, factory)
					result, err := mgr.SyncPolicy(context.Background(), encPolicyID)
					if err != nil || result.Synced != 0 || result.Failed != 1 {
						t.Errorf("SyncPolicy = %+v, %v; want one failed object", result, err)
					}
					if factory.lookups.Load() < 2 {
						t.Error("the sync did not look the key up again")
					}
					requireEmptyDestination(t, dst)
				})
			}
		}
	}
}

// logRecorder collects the text that a sync sends to its logger and its audit log.
type logRecorder struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logRecorder) add(args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = fmt.Fprintln(&l.text, args...)
}

// recordingLogger and recordingAudit are the two sides of one logRecorder.
type recordingLogger struct {
	mockLogger
	to *logRecorder
}

func (l recordingLogger) Debug(_ context.Context, msg string, fields ...adapters.Field) {
	l.to.add(msg, fields)
}
func (l recordingLogger) Info(_ context.Context, msg string, fields ...adapters.Field) {
	l.to.add(msg, fields)
}
func (l recordingLogger) Warn(_ context.Context, msg string, fields ...adapters.Field) {
	l.to.add(msg, fields)
}
func (l recordingLogger) Error(_ context.Context, msg string, fields ...adapters.Field) {
	l.to.add(msg, fields)
}

type recordingAudit struct {
	mockAuditLogger
	to *logRecorder
}

func (l recordingAudit) LogObjectMutation(_ context.Context, event auditlog.EventType, _, _, _, key, _, _ string, _ int64, _ auditlog.Result, err error) error {
	l.to.add(event, key, err)
	return nil
}

// The error of a factory can name key material. When a lookup fails after the check of
// the policy, the result, the log and the audit log name the policy and the side only,
// and errors.Is still finds the error.
func TestSyncHidesFactoryErrorOfLaterLookup(t *testing.T) {
	syncs := map[string]func(*testing.T, *Syncer) (*common.SyncResult, error){
		"serial": func(t *testing.T, s *Syncer) (*common.SyncResult, error) {
			return s.SyncAll(t.Context())
		},
		"parallel": func(t *testing.T, s *Syncer) (*common.SyncResult, error) {
			return s.SyncAllParallel(t.Context(), 2)
		},
		"incremental": func(t *testing.T, s *Syncer) (*common.SyncResult, error) {
			cl, _ := openLogWith(t, "", 1<<20)
			if err := cl.RecordChange(ChangeEvent{Key: "obj", Operation: operationPut}); err != nil {
				t.Fatal(err)
			}
			return s.SyncIncremental(t.Context(), cl)
		},
	}
	for _, side := range []string{encBackend, encSource, encDest} {
		for mode, run := range syncs {
			t.Run(side+"/"+mode, func(t *testing.T) {
				policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
				factory := losingFactory{xorFactory{encKeyA}, new(atomic.Int32),
					func() (common.Encrypter, error) { return nil, errSecretInFactory }}
				syncer, err := directSyncer(policy, side, factory)
				if err != nil {
					t.Fatal(err)
				}
				recorder := &logRecorder{}
				syncer.logger, syncer.auditLog = &recordingLogger{to: recorder}, &recordingAudit{to: recorder}

				result, err := run(t, syncer)
				if err != nil || result.Failed != 1 || len(result.Errors) != 1 {
					t.Fatalf("the sync = %+v, %v; want one failed object", result, err)
				}
				for output, text := range map[string]string{
					"result": result.Errors[0],
					"logs":   recorder.text.String(),
				} {
					if strings.Contains(text, "s3cr3t") {
						t.Errorf("the %s show the error of the encrypter factory: %q", output, text)
					}
				}
				if want := side + " encryption, but its key cannot be resolved"; !strings.Contains(result.Errors[0], want) {
					t.Errorf("the result %q does not say %q", result.Errors[0], want)
				}
				if _, err := syncer.SyncObject(t.Context(), "obj"); !errors.Is(err, errSecretInFactory) {
					t.Errorf("SyncObject error %v does not wrap the error of the factory", err)
				}
				requireEmptyDestination(t, dst)
			})
		}
	}
}

// The metadata at the destination describes the bytes that are stored there: a decrypted
// copy names no key of the source, one that the destination encrypts names its key, and a
// copy as it is keeps the entries of the source.
func TestSyncRecordsEncryptionOfStoredBytes(t *testing.T) {
	key := func(id string) common.EncryptionConfig {
		return common.EncryptionConfig{Enabled: true, DefaultKey: id}
	}
	for name, test := range map[string]struct {
		mode         common.ReplicationMode
		source, dest common.EncryptionConfig
		want         map[string]string
		body         io.Reader
	}{
		"source encrypted, destination plain": {
			mode: common.ReplicationModeTransparent, source: key(encKeyA),
			want: map[string]string{"owner": "ops"},
			body: strings.NewReader(encPlaintext),
		},
		"both encrypted with different keys": {
			mode: common.ReplicationModeTransparent, source: key(encKeyA), dest: key(encKeyB),
			want: map[string]string{"owner": "ops", "encryption_algorithm": "xor", "encryption_key_id": encKeyB},
			body: mustEncrypt(t, encKeyB, encPlaintext),
		},
		"opaque": {
			mode: common.ReplicationModeOpaque,
			want: map[string]string{"owner": "ops", "encryption_algorithm": "xor", "encryption_key_id": encKeyA},
			body: mustEncrypt(t, encKeyA, encPlaintext),
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			policy, dst := encryptedPolicy(t, encSource, test.source)
			policy.ReplicationMode = test.mode
			policy.Encryption.Destination = &test.dest
			store := local.New()
			if err := store.Configure(policy.SourceSettings, common.Credentials{}); err != nil {
				t.Fatal(err)
			}
			err := common.NewEncryptedStorage(store, xorFactory{encKeyA}).PutWithMetadata(ctx, "obj",
				strings.NewReader(encPlaintext), &common.Metadata{Custom: map[string]string{"owner": "ops"}})
			if err != nil {
				t.Fatal(err)
			}
			syncer, err := NewSyncer(policy, nil, xorFactory{encKeyA}, xorFactory{encKeyB},
				adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := syncer.SyncObject(ctx, "obj"); err != nil {
				t.Fatal(err)
			}
			copied := local.New()
			if err := copied.Configure(map[string]string{fieldPath: dst}, common.Credentials{}); err != nil {
				t.Fatal(err)
			}
			metadata, err := copied.GetMetadata(ctx, "obj")
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(metadata.Custom, test.want) {
				t.Errorf("custom metadata %v, want %v", metadata.Custom, test.want)
			}
			got, err := os.ReadFile(filepath.Join(dst, "obj"))
			if err != nil {
				t.Fatal(err)
			}
			want, err := io.ReadAll(test.body)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("stored bytes %q, want %q", got, want)
			}
		})
	}
}

// A destination that does not encrypt at rest, such as a cloud store, keeps the entries it
// is given. They name the layers that are still on the bytes, and no layer that the source
// has taken off.
func TestSyncRecordsOnlyRemainingLayers(t *testing.T) {
	enabled := &common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA}
	sourceLayer := map[string]string{"encryption_algorithm": "xor", "encryption_key_id": encKeyA}
	atRest := map[string]string{"at_rest_encryption_algorithm": "xor", "at_rest_encryption_key_id": encKeyB}
	for name, test := range map[string]struct {
		mode            common.ReplicationMode
		backend, source *common.EncryptionConfig
		want            []map[string]string
	}{
		"both layers removed":    {common.ReplicationModeTransparent, enabled, enabled, nil},
		"at-rest layer removed":  {common.ReplicationModeTransparent, enabled, nil, []map[string]string{sourceLayer}},
		"opaque":                 {common.ReplicationModeOpaque, enabled, nil, []map[string]string{sourceLayer}},
		"no layer removed":       {common.ReplicationModeTransparent, nil, nil, []map[string]string{sourceLayer, atRest}},
		"opaque without at-rest": {common.ReplicationModeOpaque, nil, nil, []map[string]string{sourceLayer, atRest}},
	} {
		t.Run(name, func(t *testing.T) {
			policy, dst := encryptedPolicy(t, encBackend, common.EncryptionConfig{})
			policy.ReplicationMode = test.mode
			policy.Encryption.Backend, policy.Encryption.Source = test.backend, test.source
			if test.backend != nil {
				policy.Encryption.Backend = &common.EncryptionConfig{Enabled: true, DefaultKey: encKeyB}
			}
			store := local.New()
			if err := store.Configure(policy.SourceSettings, common.Credentials{}); err != nil {
				t.Fatal(err)
			}
			if err := setAtRestFactory(store, xorFactory{encKeyB}, policy.ID, SourceSide); err != nil {
				t.Fatal(err)
			}
			if err := common.NewEncryptedStorage(store, xorFactory{encKeyA}).PutWithMetadata(t.Context(), "obj",
				strings.NewReader(encPlaintext), &common.Metadata{Custom: map[string]string{"owner": "ops"}}); err != nil {
				t.Fatal(err)
			}
			syncer, err := NewSyncer(policy, xorFactory{encKeyB}, xorFactory{encKeyA}, nil,
				adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
			if err != nil {
				t.Fatal(err)
			}
			plain := local.New()
			if err := plain.Configure(map[string]string{fieldPath: dst}, common.Credentials{}); err != nil {
				t.Fatal(err)
			}
			syncer.dest = plain
			if _, err := syncer.SyncObject(t.Context(), "obj"); err != nil {
				t.Fatal(err)
			}
			metadata, err := plain.GetMetadata(t.Context(), "obj")
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"owner": "ops"}
			for _, layer := range test.want {
				maps.Copy(want, layer)
			}
			if !maps.Equal(metadata.Custom, want) {
				t.Errorf("custom metadata %v, want %v", metadata.Custom, want)
			}
		})
	}
}

// encryptedPolicy returns a policy between two local stores that holds one
// source object and enables encryption on the given side.
func encryptedPolicy(t *testing.T, side string, config common.EncryptionConfig) (common.ReplicationPolicy, string) {
	t.Helper()
	src, dst := t.TempDir(), t.TempDir()
	putSource(t, src, nil)
	policy := common.ReplicationPolicy{
		ID:                  encPolicyID,
		SourceBackend:       backendLocal,
		SourceSettings:      map[string]string{fieldPath: src},
		DestinationBackend:  backendLocal,
		DestinationSettings: map[string]string{fieldPath: dst},
		CheckInterval:       time.Minute,
		Enabled:             true,
		ReplicationMode:     common.ReplicationModeTransparent,
		Encryption:          &common.EncryptionPolicy{},
	}
	switch side {
	case encBackend:
		policy.Encryption.Backend = &config
	case encSource:
		policy.Encryption.Source = &config
	case encDest:
		policy.Encryption.Destination = &config
	}
	return policy, dst
}

// putSource stores the source object in the local store at dir.
func putSource(t *testing.T, dir string, atRest common.EncrypterFactory) {
	t.Helper()
	putObject(t, dir, "obj", atRest)
}

// putObject stores an object with the plaintext body in the local store at dir.
func putObject(t *testing.T, dir, key string, atRest common.EncrypterFactory) {
	t.Helper()
	store := local.New()
	if err := store.Configure(map[string]string{fieldPath: dir}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	if concrete, ok := store.(*local.Local); ok && atRest != nil {
		concrete.SetAtRestEncrypterFactory(atRest)
	}
	if err := store.Put(key, strings.NewReader(encPlaintext)); err != nil {
		t.Fatal(err)
	}
}

func encryptionManager(t *testing.T) *PersistentReplicationManager {
	t.Helper()
	mgr, err := NewPersistentReplicationManager(nil, filepath.Join(t.TempDir(), "policies.json"),
		time.Minute, nil, nil, WithClientLocalBackends(true))
	if err != nil {
		t.Fatal(err)
	}
	return mgr
}

func setFactory(t *testing.T, mgr *PersistentReplicationManager, side string, factory common.EncrypterFactory) {
	t.Helper()
	set := map[string]func(string, common.EncrypterFactory) error{
		encBackend: mgr.SetBackendEncrypterFactory,
		encSource:  mgr.SetSourceEncrypterFactory,
		encDest:    mgr.SetDestinationEncrypterFactory,
	}[side]
	if err := set(encPolicyID, factory); err != nil {
		t.Fatal(err)
	}
}

// requireRefused checks that err names the policy and the side, tells the
// caller that the request is at fault and shows nothing of the factory error.
func requireRefused(t *testing.T, err error, side string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the policy with unusable %s encryption was accepted", side)
	}
	if !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("error %v is not ErrInvalidArgument", err)
	}
	if !strings.Contains(err.Error(), encPolicyID) || !strings.Contains(err.Error(), side+" encryption") {
		t.Errorf("error %q does not name the policy and the %s side", err, side)
	}
	if strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("error %q shows the error of the encrypter factory", err)
	}
}

func requireEmptyDestination(t *testing.T, dst string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dst, "obj")); !os.IsNotExist(err) {
		t.Errorf("the refused sync wrote to the destination: stat error %v", err)
	}
}

func TestSyncRefusesEncryptionWithoutUsableKey(t *testing.T) {
	config := common.EncryptionConfig{Enabled: true, Provider: "custom", DefaultKey: encKeyA}
	factories := map[string]common.EncrypterFactory{
		"no factory":      nil,
		"noop factory":    NewNoopEncrypterFactory(),
		"unknown key":     xorFactory{encKeyB},
		"nil encrypter":   nilFactory{xorFactory{encKeyA}},
		"cleared factory": common.EncrypterFactory(nil),
	}
	syncs := map[string]func(*PersistentReplicationManager) (*common.SyncResult, error){
		"serial": func(m *PersistentReplicationManager) (*common.SyncResult, error) {
			return m.SyncPolicy(context.Background(), encPolicyID)
		},
		"parallel": func(m *PersistentReplicationManager) (*common.SyncResult, error) {
			return m.SyncPolicyParallel(context.Background(), encPolicyID, 2)
		},
	}
	for _, side := range []string{encBackend, encSource, encDest} {
		for name, factory := range factories {
			for mode, sync := range syncs {
				t.Run(side+"/"+name+"/"+mode, func(t *testing.T) {
					policy, dst := encryptedPolicy(t, side, config)
					mgr := encryptionManager(t)
					if err := mgr.AddPolicy(policy); err != nil {
						t.Fatalf("AddPolicy before its factory is set: %v", err)
					}
					if name != "no factory" {
						setFactory(t, mgr, side, factory)
					}
					_, err := sync(mgr)
					requireRefused(t, err, side)
					requireEmptyDestination(t, dst)
				})
			}
		}
	}
}

// directSyncer calls the exported constructor with factory on one side and none on the
// others.
func directSyncer(policy common.ReplicationPolicy, side string, factory common.EncrypterFactory) (*Syncer, error) {
	var factories policyFactories
	switch side {
	case encBackend:
		factories.backend = factory
	case encSource:
		factories.source = factory
	case encDest:
		factories.dest = factory
	}
	return NewSyncer(policy, factories.backend, factories.source, factories.dest,
		adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
}

// The exported constructor makes the checks of the manager itself.
func TestNewSyncerRefusesEncryptionWithoutUsableKey(t *testing.T) {
	config := common.EncryptionConfig{Enabled: true, Provider: "custom", DefaultKey: encKeyA}
	for _, side := range []string{encBackend, encSource, encDest} {
		for name, factory := range map[string]common.EncrypterFactory{
			"no factory":    nil,
			"noop factory":  NewNoopEncrypterFactory(),
			"unknown key":   xorFactory{encKeyB},
			"nil encrypter": nilFactory{xorFactory{encKeyA}},
		} {
			t.Run(side+"/"+name, func(t *testing.T) {
				policy, _ := encryptedPolicy(t, side, config)
				syncer, err := directSyncer(policy, side, factory)
				requireRefused(t, err, side)
				if syncer != nil {
					t.Error("the refused constructor returned a syncer")
				}
			})
		}
	}
	t.Run("opaque mode", func(t *testing.T) {
		policy, _ := encryptedPolicy(t, encDest, config)
		policy.ReplicationMode = common.ReplicationModeOpaque
		_, err := directSyncer(policy, encDest, xorFactory{encKeyA})
		requireRefused(t, err, encDest)
	})
}

// A syncer from the exported constructor encrypts with the key of the policy and not
// with another default of the factory.
func TestNewSyncerEncryptsWithKeyOfPolicy(t *testing.T) {
	for _, side := range []string{encBackend, encDest} {
		t.Run(side, func(t *testing.T) {
			policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
			if side == encBackend {
				putSource(t, policy.SourceSettings[fieldPath], xorFactory{encKeyA})
			}
			syncer, err := directSyncer(policy, side, xorFactory{encKeyB, encKeyA})
			if err != nil {
				t.Fatal(err)
			}
			result, err := syncer.SyncAll(context.Background())
			if err != nil || result.Synced != 1 {
				t.Fatalf("SyncAll = %+v, %v; want one object", result, err)
			}
			requireEncryptedWith(t, filepath.Join(dst, "obj"), encKeyA)
		})
	}
}

func TestSyncRefusalKeepsFactoryErrorReachable(t *testing.T) {
	policy, _ := encryptedPolicy(t, encDest, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
	mgr := encryptionManager(t)
	if err := mgr.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	setFactory(t, mgr, encDest, xorFactory{encKeyB})
	if _, err := mgr.SyncPolicy(context.Background(), encPolicyID); !errors.Is(err, errSecretInFactory) {
		t.Fatalf("SyncPolicy error %v does not wrap the error of the factory", err)
	}
}

// The policy reports its own key, so the stored bytes must be encrypted with
// that key and not with another default of the factory.
func TestSyncEncryptsWithKeyOfPolicy(t *testing.T) {
	for _, side := range []string{encBackend, encDest} {
		t.Run(side, func(t *testing.T) {
			policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
			mgr := encryptionManager(t)
			if err := mgr.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
			setFactory(t, mgr, side, xorFactory{encKeyB, encKeyA})
			if side == encBackend {
				// The source store is encrypted at rest too.
				putSource(t, policy.SourceSettings[fieldPath], xorFactory{encKeyA})
			}
			result, err := mgr.SyncPolicy(context.Background(), encPolicyID)
			if err != nil || result.Synced != 1 {
				t.Fatalf("SyncPolicy = %+v, %v; want one object", result, err)
			}
			requireEncryptedWith(t, filepath.Join(dst, "obj"), encKeyA)
			reported, err := mgr.GetPolicy(encPolicyID)
			if err != nil {
				t.Fatal(err)
			}
			if side == encDest && reported.Encryption.Destination.DefaultKey != encKeyA {
				t.Errorf("policy reports key %q, want %q", reported.Encryption.Destination.DefaultKey, encKeyA)
			}
		})
	}
}

// rotatingFactory makes key-b its default key after the lookup with the given number.
type rotatingFactory struct {
	xorFactory
	lookups *atomic.Int32
	last    int32
}

func (f rotatingFactory) DefaultKeyID() string {
	if f.lookups.Load() < f.last {
		return encKeyA
	}
	return encKeyB
}

func (f rotatingFactory) GetEncrypter(keyID string) (common.Encrypter, error) {
	if keyID == "" {
		keyID = f.DefaultKeyID()
	}
	f.lookups.Add(1)
	return f.xorFactory.GetEncrypter(keyID)
}

// The policy names no key, and the default key of the factory changes after the check
// of the policy or between the writes of two objects. Both objects are encrypted with the default key of the start.
func TestSyncKeepsKeyWhenDefaultRotates(t *testing.T) {
	for _, test := range []struct {
		side       string
		afterCheck bool // the key changes after the check and not after the first write
	}{{encBackend, false}, {encDest, false}, {encBackend, true}, {encDest, true}} {
		side := test.side
		t.Run(fmt.Sprintf("%s/after check %t", side, test.afterCheck), func(t *testing.T) {
			policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Enabled: true})
			var atRest common.EncrypterFactory
			firstWrite := int32(2) // lookup 1 is the check of the policy
			if side == encBackend {
				// The source store is encrypted at rest too, so a read is a lookup.
				atRest = xorFactory{encKeyA}
				firstWrite++
			}
			last := firstWrite
			if test.afterCheck {
				last = 1
			}
			for _, name := range []string{"obj", "obj2"} {
				putObject(t, policy.SourceSettings[fieldPath], name, atRest)
			}
			mgr := encryptionManager(t)
			if err := mgr.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
			factory := rotatingFactory{xorFactory{encKeyA, encKeyB}, new(atomic.Int32), last}
			setFactory(t, mgr, side, factory)
			result, err := mgr.SyncPolicy(context.Background(), encPolicyID)
			if err != nil || result.Synced != 2 {
				t.Fatalf("SyncPolicy = %+v, %v; want two objects", result, err)
			}
			if factory.DefaultKeyID() != encKeyB {
				t.Error("the default key did not change during the sync")
			}
			for _, name := range []string{"obj", "obj2"} {
				requireEncryptedWith(t, filepath.Join(dst, name), encKeyA)
			}
		})
	}
}

// requireEncryptedWith checks that the file at path is the body encrypted with keyID.
func requireEncryptedWith(t *testing.T, path, keyID string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want, err := io.ReadAll(mustEncrypt(t, keyID, encPlaintext))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("stored bytes %q, want the body encrypted with %s", got, keyID)
	}
}

func mustEncrypt(t *testing.T, keyID, body string) io.Reader {
	t.Helper()
	r, err := xorEncrypter{keyID: keyID}.Encrypt(context.Background(), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAddPolicyRefusesEncryptionThatIsNotDone(t *testing.T) {
	custom := common.EncryptionConfig{Enabled: true, Provider: "custom", DefaultKey: encKeyA}
	opaque := func(p *common.ReplicationPolicy) { p.ReplicationMode = common.ReplicationModeOpaque }
	tests := map[string]struct {
		side   string
		config common.EncryptionConfig
		change func(*common.ReplicationPolicy)
	}{
		"noop backend":       {encBackend, common.EncryptionConfig{Enabled: true, Provider: "noop"}, nil},
		"noop source":        {encSource, common.EncryptionConfig{Enabled: true, Provider: "noop"}, nil},
		"noop destination":   {encDest, common.EncryptionConfig{Enabled: true, Provider: "noop"}, nil},
		"opaque source":      {encSource, custom, opaque},
		"opaque destination": {encDest, custom, opaque},
		"no local backend": {encBackend, custom, func(p *common.ReplicationPolicy) {
			p.SourceBackend, p.DestinationBackend = "s3", "gcs"
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			policy, _ := encryptedPolicy(t, tt.side, tt.config)
			if tt.change != nil {
				tt.change(&policy)
			}
			mgr := encryptionManager(t)
			requireRefused(t, mgr.AddPolicy(policy), tt.side)
			if _, err := mgr.GetPolicy(encPolicyID); !errors.Is(err, common.ErrPolicyNotFound) {
				t.Errorf("GetPolicy after the refusal = %v, want ErrPolicyNotFound", err)
			}
		})
	}
}

// A factory that is registered already is known when its policy is replaced.
func TestAddPolicyChecksRegisteredFactory(t *testing.T) {
	policy, _ := encryptedPolicy(t, encDest, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
	mgr := encryptionManager(t)
	if err := mgr.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	setFactory(t, mgr, encDest, xorFactory{encKeyA})

	changed := policy
	changed.Encryption = &common.EncryptionPolicy{
		Destination: &common.EncryptionConfig{Enabled: true, DefaultKey: encKeyB},
	}
	requireRefused(t, mgr.AddPolicy(changed), encDest)

	kept, err := mgr.GetPolicy(encPolicyID)
	if err != nil {
		t.Fatal(err)
	}
	if kept.Encryption.Destination.DefaultKey != encKeyA {
		t.Errorf("the refused policy replaced the stored one: key %q", kept.Encryption.Destination.DefaultKey)
	}
}

// callbackFactory runs a function of the application each time it resolves a key.
type callbackFactory struct {
	common.EncrypterFactory
	resolve func()
}

func (f callbackFactory) GetEncrypter(keyID string) (common.Encrypter, error) {
	f.resolve()
	return f.EncrypterFactory.GetEncrypter(keyID)
}

// within returns the error of call, and fails the test when call does not
// return, as it does when a factory waits for a lock the manager holds.
func within(t *testing.T, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the call did not return: a factory waits for the lock of the manager")
		return nil
	}
}

// The destination factory is registered while the sync checks the source side.
// The sync started without it, so it must be refused and not write plaintext.
func TestSyncUsesOnlyTheFactoriesItChecked(t *testing.T) {
	syncs := map[string]func(*PersistentReplicationManager) error{
		"serial": func(m *PersistentReplicationManager) error {
			_, err := m.SyncPolicy(context.Background(), encPolicyID)
			return err
		},
		"parallel": func(m *PersistentReplicationManager) error {
			_, err := m.SyncPolicyParallel(context.Background(), encPolicyID, 2)
			return err
		},
	}
	for mode, sync := range syncs {
		t.Run(mode, func(t *testing.T) {
			policy, dst := encryptedPolicy(t, encDest, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
			policy.Encryption.Source = &common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA}
			mgr := encryptionManager(t)
			if err := mgr.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
			setFactory(t, mgr, encSource, callbackFactory{xorFactory{encKeyA}, func() {
				if err := mgr.SetDestinationEncrypterFactory(encPolicyID, xorFactory{encKeyA}); err != nil {
					t.Error(err)
				}
			}})
			requireRefused(t, within(t, func() error { return sync(mgr) }), encDest)
			requireEmptyDestination(t, dst)
		})
	}
}

func TestAddPolicyLetsFactoryUseTheManager(t *testing.T) {
	policy, _ := encryptedPolicy(t, encDest, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
	mgr := encryptionManager(t)
	if err := mgr.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	setFactory(t, mgr, encDest, callbackFactory{xorFactory{encKeyA}, func() {
		if _, err := mgr.GetPolicy(encPolicyID); err != nil {
			t.Error(err)
		}
	}})
	policy.CheckInterval = time.Hour
	if err := within(t, func() error { return mgr.AddPolicy(policy) }); err != nil {
		t.Fatal(err)
	}
	stored, err := mgr.GetPolicy(encPolicyID)
	if err != nil || stored.CheckInterval != time.Hour {
		t.Errorf("GetPolicy = %+v, %v; want the replaced policy", stored, err)
	}
}

// A factory that is replaced while AddPolicy checks the old one is checked too,
// so the policy is not stored with a key that its factory does not know.
func TestAddPolicyChecksFactoryRegisteredMeanwhile(t *testing.T) {
	policy, _ := encryptedPolicy(t, encDest, common.EncryptionConfig{Enabled: true, DefaultKey: encKeyA})
	mgr := encryptionManager(t)
	if err := mgr.AddPolicy(policy); err != nil {
		t.Fatal(err)
	}
	setFactory(t, mgr, encDest, callbackFactory{xorFactory{encKeyA}, func() {
		if err := mgr.SetDestinationEncrypterFactory(encPolicyID, xorFactory{encKeyB}); err != nil {
			t.Error(err)
		}
	}})
	policy.CheckInterval = time.Hour
	requireRefused(t, within(t, func() error { return mgr.AddPolicy(policy) }), encDest)
	stored, err := mgr.GetPolicy(encPolicyID)
	if err != nil || stored.CheckInterval != time.Minute {
		t.Errorf("GetPolicy = %+v, %v; want the policy as it was", stored, err)
	}
}

// Guard: encryption that is configured but not enabled needs no factory.
func TestSyncWithoutEnabledEncryptionNeedsNoFactory(t *testing.T) {
	for _, side := range []string{encBackend, encSource, encDest} {
		t.Run(side, func(t *testing.T) {
			policy, dst := encryptedPolicy(t, side, common.EncryptionConfig{Provider: "noop", DefaultKey: encKeyA})
			mgr := encryptionManager(t)
			if err := mgr.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}
			if _, err := mgr.SyncPolicy(context.Background(), encPolicyID); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dst, "obj"))
			if err != nil || string(got) != encPlaintext {
				t.Errorf("stored bytes %q, %v; want the body as it is", got, err)
			}
		})
	}
}
