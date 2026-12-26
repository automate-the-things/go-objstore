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
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/listtest"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestListPages(t *testing.T) {
	listtest.Run(t, func(t *testing.T) common.Storage {
		return newConfigured(t, t.TempDir())
	})
}
