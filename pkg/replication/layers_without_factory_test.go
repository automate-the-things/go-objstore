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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/auditlog"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestSyncObject_LayersWithoutFactory copies an object that names its
// algorithm and key through enabled layers for which nobody set a factory, as
// on a server: the bytes stay the same, and the metadata of the copy changes.
func TestSyncObject_LayersWithoutFactory(t *testing.T) {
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
			noop := NewNoopEncrypterFactory()
			syncer, err := NewSyncer(common.ReplicationPolicy{
				ID:                  "no-factory",
				SourceBackend:       "local",
				SourceSettings:      map[string]string{"path": t.TempDir()},
				DestinationBackend:  "local",
				DestinationSettings: map[string]string{"path": t.TempDir()},
				ReplicationMode:     tt.mode,
				Encryption:          tt.encryption,
			}, noop, noop, noop, adapters.NewNoOpLogger(), auditlog.NewNoOpAuditLogger())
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
