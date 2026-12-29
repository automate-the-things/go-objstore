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

// Package lifecycle decides whether an action of a lifecycle policy failed. The
// servers, the command line and the background pass of the local backend use it.
package lifecycle

import (
	"errors"
	"io"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// destinationError marks an error that the destination of an archive returned.
type destinationError struct{ err error }

func (e *destinationError) Error() string { return e.err.Error() }

func (e *destinationError) Unwrap() error { return e.err }

// markedDestination marks the errors of its archiver.
type markedDestination struct{ common.Archiver }

func (d markedDestination) Put(key string, data io.Reader) error {
	if err := d.Archiver.Put(key, data); err != nil {
		return &destinationError{err}
	}
	return nil
}

// Destination returns the archiver to give to the Archive of a backend, so that
// Failed can tell an error of the destination from one of the source. Archive
// returns both, and both can wrap ErrKeyNotFound.
func Destination(destination common.Archiver) common.Archiver {
	if destination == nil {
		return nil
	}
	return markedDestination{destination}
}

// unrecordedError marks an error of the record of a change that is made.
type unrecordedError struct{ err error }

func (e *unrecordedError) Error() string { return e.err.Error() }

func (e *unrecordedError) Unwrap() error { return e.err }

// Unrecorded marks err as one of the record of a change that is made already. A
// change log of the application returns any error, also one that wraps
// ErrKeyNotFound, and Failed must not take that for an object that is gone.
func Unrecorded(err error) error {
	if err == nil {
		return nil
	}
	return &unrecordedError{err}
}

// Failed reports whether err means that the action on an object failed. An
// object that is gone already is no failure: an earlier policy or another caller
// removed it. A change that was made and not recorded is one. An archive must
// have had its destination from Destination.
func Failed(err error) bool {
	var refused *destinationError
	var unrecorded *unrecordedError
	if errors.As(err, &refused) || errors.As(err, &unrecorded) {
		return true
	}
	return err != nil && !errors.Is(err, common.ErrKeyNotFound)
}
