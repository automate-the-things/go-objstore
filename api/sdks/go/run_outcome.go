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

package objstore

// runSucceeded reports the outcome of a policy run from the answer of a server. A run with
// failed actions is a failure, also when the answer has no success field. An older server
// sends neither field, and its answer counts as a success.
func runSucceeded(success *bool, failedActions int64) bool {
	return failedActions <= 0 && (success == nil || *success)
}
