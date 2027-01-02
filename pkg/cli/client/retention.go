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

package client

import (
	"fmt"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// requireWholeSeconds refuses a lifecycle retention that the wire cannot
// carry. Every protocol sends the retention as whole seconds, so a fraction
// would be cut off and an object could expire too early.
func requireWholeSeconds(retention time.Duration) error {
	if retention%time.Second != 0 {
		return fmt.Errorf("%w: retention %s is not a whole number of seconds", common.ErrInvalidArgument, retention)
	}
	return nil
}
