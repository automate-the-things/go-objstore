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

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package local

import (
	"errors"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestPublishLock_ASCIISpellingWaits: while one store writes under a name that
// has a character outside ASCII, another store waits with the plain ASCII name
// that a file system may take for the same, and the other way round.
func TestPublishLock_ASCIISpellingWaits(t *testing.T) {
	stores := openStores(t, t.TempDir(), 2)
	setStoreLockWait(t, 50*time.Millisecond)
	for held, wanted := range map[string]string{sharpKey: plainKey, plainKey: sharpKey} {
		release, err := stores[0].lockToPublish(t.Context(), held)
		if err != nil {
			t.Fatal(err)
		}
		if err := putNamed(t, stores[1], wanted, "new"); !errors.Is(err, common.ErrUnavailable) {
			t.Errorf("Put of %+q while %+q is published = %v, want ErrUnavailable", wanted, held, err)
		}
		release()
		if err := putNamed(t, stores[1], wanted, "new"); err != nil {
			t.Errorf("Put of %+q after the release = %v", wanted, err)
		}
	}
	requireNoTempFiles(t, stores[1].path)
}
