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

package errors

import (
	"context"
	"log/slog"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

// PolicyErrorLogger returns the callback a transport gives to
// objstore.ApplyPolicies. It logs each object a policy could not act on. Without
// a logger it uses slog, which writes to stderr: the default logger of the
// adapters writes to stdout, where MCP in stdio mode sends its answers.
func PolicyErrorLogger(ctx context.Context, logger adapters.Logger) func(key, action string, err error) {
	return func(key, action string, err error) {
		msg := "Failed to delete object during policy application"
		if action == "archive" {
			msg = "Failed to archive object during policy application"
		}
		if logger == nil {
			slog.ErrorContext(ctx, msg, "key", key, "error", err)
			return
		}
		logger.Error(ctx, msg,
			adapters.Field{Key: "key", Value: key},
			adapters.Field{Key: "error", Value: err.Error()},
		)
	}
}
