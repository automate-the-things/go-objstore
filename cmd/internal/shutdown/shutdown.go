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

// Package shutdown closes the storage a server command owns. The commands call
// it after their transports have stopped and before they exit.
package shutdown

import (
	"errors"
	"log/slog"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

// storeWait is how long a command waits for its storage to close. The lifecycle
// pass of a local store ends first, and that can take as long as the transfer of
// one object to an archive.
const storeWait = 30 * time.Second

// errStoreBusy reports a storage that was still closing at the end of the wait.
var errStoreBusy = errors.New("the storage is still busy")

// Store closes storage, which ends its lifecycle worker, and waits for that up
// to storeWait. A storage without a Close method has nothing to end.
func Store(storage common.Storage) {
	if err := closeWithin(storage, storeWait); err != nil {
		slog.Error("Failed to close the storage", "error", err)
	}
}

// DefaultStore closes the default backend of the objstore facade like Store.
func DefaultStore() {
	storage, err := objstore.DefaultBackend()
	if err != nil {
		slog.Error("Failed to close the storage", "error", err)
		return
	}
	Store(storage)
}

// closeWithin closes storage and returns errStoreBusy when that takes longer
// than wait. The close then goes on in the background.
func closeWithin(storage common.Storage, wait time.Duration) error {
	var closeStorage func() error
	switch s := storage.(type) {
	case interface{ Close() error }:
		closeStorage = s.Close
	case interface{ Close() }:
		closeStorage = func() error {
			s.Close()
			return nil
		}
	default:
		return nil
	}

	closed := make(chan error, 1)
	go func() { closed <- closeStorage() }()

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case err := <-closed:
		return err
	case <-timer.C:
		return errStoreBusy
	}
}
