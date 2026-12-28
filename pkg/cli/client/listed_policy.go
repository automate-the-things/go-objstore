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
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle/providerrule"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// listedPolicy returns a policy of a server's list. With providerOnly the
// policy does not state its rule in full, so it is marked, and AddPolicy
// refuses it with common.ErrProviderOnlyPolicy.
func listedPolicy(id, prefix string, retentionSeconds int64, action string, providerOnly bool) common.LifecyclePolicy {
	policy := common.LifecyclePolicy{
		ID:        id,
		Prefix:    prefix,
		Retention: time.Duration(retentionSeconds) * time.Second,
		Action:    action,
	}
	if providerOnly {
		providerrule.Mark(&policy)
	}
	return policy
}
