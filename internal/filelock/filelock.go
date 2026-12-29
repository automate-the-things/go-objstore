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

// Package filelock locks files and directories between the processes of one host.
package filelock

import (
	"context"
	"errors"
	"time"
)

// ErrLocked is the error of Lock when it does not wait and another open file has
// the lock. HoldDir and CheckDir return it when somebody holds the directory.
var ErrLocked = errors.New("the lock file is locked")

// The pause between two attempts of Wait grows from the first of these to the second.
const (
	minPause = time.Millisecond
	maxPause = 50 * time.Millisecond
)

// Wait calls try again and again for as long as it returns ErrLocked, and returns its
// other result. When the context ends first, Wait returns the error of the context. The
// system cannot end a wait for a file lock with a context, so try must not wait itself.
func Wait(ctx context.Context, try func() error) error {
	for pause := minPause; ; pause = min(2*pause, maxPause) {
		if err := try(); !errors.Is(err, ErrLocked) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}
