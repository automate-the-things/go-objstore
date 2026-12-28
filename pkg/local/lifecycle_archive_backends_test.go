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

//go:build awss3 && azurearchive && azureblob && gcpstorage && glacier

package local

import (
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/azure"
	"github.com/jeremyhahn/go-objstore/pkg/azurearchive"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/gcs"
	"github.com/jeremyhahn/go-objstore/pkg/glacier"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/s3"
)

// TestIsApart_ShippedBackends: every backend of this module is known to be
// another store, also behind the client-side encryption.
func TestIsApart_ShippedBackends(t *testing.T) {
	stores := map[string]common.Storage{
		"azure": azure.New(), "gcs": gcs.New(), "local": New(), "memory": memory.New(), "s3": s3.New(),
	}
	for name, store := range stores {
		if !isApart(store) {
			t.Errorf("isApart(%s) = false, want true", name)
		}
		if !isApart(common.NewEncryptedStorage(store, rotatedFactory("first"))) {
			t.Errorf("isApart(encrypted %s) = false, want true", name)
		}
	}
	for name, archiver := range map[string]common.Archiver{"azurearchive": azurearchive.New(), "glacier": glacier.New()} {
		if !isApart(archiver) {
			t.Errorf("isApart(%s) = false, want true", name)
		}
	}
}
