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

//go:build local

package replication

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestSyncer_SourceLayerRemovesSeek reads a local source as a sync does. The s3
// backend needs a reader that can seek, and the enabled source layer returns one
// that cannot, although the no-op decrypter hands on the file itself.
func TestSyncer_SourceLayerRemovesSeek(t *testing.T) {
	layer := &common.EncryptionConfig{Enabled: true}
	for name, tt := range map[string]struct {
		mode       common.ReplicationMode
		encryption *common.EncryptionPolicy
		seeks      bool
	}{
		"no layer":            {common.ReplicationModeTransparent, nil, true},
		"source, transparent": {common.ReplicationModeTransparent, &common.EncryptionPolicy{Source: layer}, false},
		"source, opaque":      {common.ReplicationModeOpaque, &common.EncryptionPolicy{Source: layer}, true},
		"backend":             {common.ReplicationModeTransparent, &common.EncryptionPolicy{Backend: layer}, true},
	} {
		t.Run(name, func(t *testing.T) {
			noop := NewNoopEncrypterFactory()
			syncer, err := NewSyncer(common.ReplicationPolicy{
				ID:                  "seek",
				SourceBackend:       "local",
				SourceSettings:      map[string]string{"path": t.TempDir()},
				DestinationBackend:  "local",
				DestinationSettings: map[string]string{"path": t.TempDir()},
				ReplicationMode:     tt.mode,
				Encryption:          tt.encryption,
			}, noop, noop, noop, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
			require.NoError(t, err)
			require.NoError(t, syncer.source.PutWithMetadata(t.Context(), "a.bin", strings.NewReader("data"), &common.Metadata{}))
			reader, err := syncer.source.GetWithContext(t.Context(), "a.bin")
			require.NoError(t, err)
			defer func() { _ = reader.Close() }()
			_, seeks := reader.(io.Seeker)
			assert.Equal(t, tt.seeks, seeks)
		})
	}

	guide, err := os.ReadFile("../../docs/replication/README.md")
	require.NoError(t, err)
	assert.Contains(t, string(guide), "**Leave the `source` [encryption](#encryption) layer disabled for a `transparent` copy from `local` to `s3`.**")
}

// TestSyncObject_LayersWithoutFactory copies an object that names its
// algorithm and key through enabled layers with the no-op factories that the
// replication manager uses for a policy without factories, as on a server: the
// bytes stay the same, and the metadata of the copy changes.
func TestSyncObject_LayersWithoutFactory(t *testing.T) {
	manager, err := NewPersistentReplicationManager(nil, filepath.Join(t.TempDir(), "policies.json"), 0, nil, nil)
	require.NoError(t, err)
	backendFactory, sourceFactory, destFactory := manager.getFactories("no-factory")
	for _, factory := range []common.EncrypterFactory{backendFactory, sourceFactory, destFactory} {
		require.IsType(t, &NoopEncrypterFactory{}, factory)
	}

	const ciphertext = "ciphertext of the source"
	layer := &common.EncryptionConfig{Enabled: true}
	for name, tt := range map[string]struct {
		mode       common.ReplicationMode
		encryption *common.EncryptionPolicy
		want       map[string]string
	}{
		"destination, transparent": {
			mode:       common.ReplicationModeTransparent,
			encryption: &common.EncryptionPolicy{Destination: layer},
			want:       map[string]string{"encryption_algorithm": "none", "encryption_key_id": ""},
		},
		"destination, opaque": {
			mode:       common.ReplicationModeOpaque,
			encryption: &common.EncryptionPolicy{Destination: layer},
			want:       map[string]string{"encryption_algorithm": "AES-256-GCM", "encryption_key_id": "key-1"},
		},
		"backend, opaque": {
			mode:       common.ReplicationModeOpaque,
			encryption: &common.EncryptionPolicy{Backend: layer},
			want: map[string]string{
				"encryption_algorithm": "AES-256-GCM", "encryption_key_id": "key-1",
				"at_rest_encryption_algorithm": "none", "at_rest_encryption_key_id": "",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			syncer, err := NewSyncer(common.ReplicationPolicy{
				ID:                  "no-factory",
				SourceBackend:       "local",
				SourceSettings:      map[string]string{"path": t.TempDir()},
				DestinationBackend:  "local",
				DestinationSettings: map[string]string{"path": t.TempDir()},
				ReplicationMode:     tt.mode,
				Encryption:          tt.encryption,
			}, backendFactory, sourceFactory, destFactory, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
			require.NoError(t, err)
			require.NoError(t, syncer.source.PutWithMetadata(t.Context(), "a.bin", strings.NewReader(ciphertext), &common.Metadata{
				Custom: map[string]string{"encryption_algorithm": "AES-256-GCM", "encryption_key_id": "key-1"},
			}))

			_, err = syncer.SyncObject(t.Context(), "a.bin")
			require.NoError(t, err)

			copied, err := syncer.dest.GetWithContext(t.Context(), "a.bin")
			require.NoError(t, err)
			defer func() { _ = copied.Close() }()
			body, err := io.ReadAll(copied)
			require.NoError(t, err)
			assert.Equal(t, ciphertext, string(body))

			metadata, err := syncer.dest.GetMetadata(t.Context(), "a.bin")
			require.NoError(t, err)
			for field, want := range tt.want {
				got, ok := metadata.Custom[field]
				assert.True(t, ok, "%s is missing", field)
				assert.Equal(t, want, got, field)
			}
		})
	}
}

// TestNewSyncer_NilFactory builds a syncer without the manager. The constructors
// take a nil factory as it is: they need one for an enabled source or
// destination layer in transparent mode, and an enabled backend layer without
// one stores the object as it is and records no key.
func TestNewSyncer_NilFactory(t *testing.T) {
	layer := &common.EncryptionConfig{Enabled: true}
	for name, tt := range map[string]struct {
		mode       common.ReplicationMode
		encryption *common.EncryptionPolicy
		panics     bool
	}{
		"source, transparent":      {common.ReplicationModeTransparent, &common.EncryptionPolicy{Source: layer}, true},
		"destination, transparent": {common.ReplicationModeTransparent, &common.EncryptionPolicy{Destination: layer}, true},
		"source, opaque":           {common.ReplicationModeOpaque, &common.EncryptionPolicy{Source: layer}, false},
		"destination, opaque":      {common.ReplicationModeOpaque, &common.EncryptionPolicy{Destination: layer}, false},
		"backend, transparent":     {common.ReplicationModeTransparent, &common.EncryptionPolicy{Backend: layer}, false},
		"backend, opaque":          {common.ReplicationModeOpaque, &common.EncryptionPolicy{Backend: layer}, false},
	} {
		t.Run(name, func(t *testing.T) {
			policy := common.ReplicationPolicy{
				ID:                  "nil-factory",
				SourceBackend:       "local",
				SourceSettings:      map[string]string{"path": t.TempDir()},
				DestinationBackend:  "local",
				DestinationSettings: map[string]string{"path": t.TempDir()},
				ReplicationMode:     tt.mode,
				Encryption:          tt.encryption,
			}
			build := func() (*Syncer, error) {
				return NewSyncer(policy, nil, nil, nil, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
			}
			if tt.panics {
				assert.Panics(t, func() { _, _ = build() })
				return
			}
			syncer, err := build()
			require.NoError(t, err)
			require.NoError(t, syncer.source.PutWithMetadata(t.Context(), "a.bin", strings.NewReader("data"), &common.Metadata{}))
			_, err = syncer.SyncObject(t.Context(), "a.bin")
			require.NoError(t, err)

			stored, err := os.ReadFile(filepath.Join(policy.DestinationSettings["path"], "a.bin"))
			require.NoError(t, err)
			assert.Equal(t, "data", string(stored))
			metadata, err := syncer.dest.GetMetadata(t.Context(), "a.bin")
			require.NoError(t, err)
			assert.NotContains(t, metadata.Custom, "at_rest_encryption_key_id")
			assert.NotContains(t, metadata.Custom, "encryption_key_id")
		})
	}

	page, err := os.ReadFile("../../docs/encryption/architecture.md")
	require.NoError(t, err)
	assert.Contains(t, string(page), "The replication manager uses a no-op encrypter for an enabled layer without a factory")
	assert.Contains(t, string(page), "**Pass a factory for every layer that the policy enables when you call `replication.NewSyncer` or `replication.NewSyncerWithProvider`.**")
}
