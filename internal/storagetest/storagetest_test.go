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

package storagetest_test

import (
	"errors"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/storagetest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// silentDelete is memory with the S3 behavior for an absent key: Delete
// succeeds instead of reporting ErrKeyNotFound.
type silentDelete struct{ common.Storage }

func (s silentDelete) Delete(key string) error {
	if err := s.Storage.Delete(key); !errors.Is(err, common.ErrKeyNotFound) {
		return err
	}
	return nil
}

func TestSilentDeleteContract(t *testing.T) {
	storagetest.Run(t, func(t *testing.T) common.Storage {
		return silentDelete{memory.New()}
	})
}

func TestMemoryContract(t *testing.T) {
	storagetest.Run(t, func(t *testing.T) common.Storage {
		s := memory.New()
		if err := s.Configure(map[string]string{}, common.Credentials{}); err != nil {
			t.Fatalf("Configure: %v", err)
		}
		return s
	})
}
