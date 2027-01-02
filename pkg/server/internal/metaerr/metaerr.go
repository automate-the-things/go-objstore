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

// Package metaerr decides which error the transports report for a failed
// metadata read, so that all of them give the same answer for an object whose
// data is stored and whose metadata is not.
package metaerr

import (
	"errors"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// ErrObjectMetadataMissing reports an object whose data is stored and whose
// metadata is not. It is a backend fault, so common.Classify keeps it apart
// from an object that does not exist.
var ErrObjectMetadataMissing = errors.New("the metadata of a stored object is missing")

// NonNil returns the result of a metadata read as it is, except that nil
// metadata without an error becomes common.ErrMetadataNotFound. It wraps the
// read, so a caller that checks the error can use the metadata.
func NonNil(metadata *common.Metadata, err error) (*common.Metadata, error) {
	if err == nil && metadata == nil {
		return nil, common.ErrMetadataNotFound
	}
	return metadata, err
}

// MetadataError returns the error a transport reports when reading the
// metadata of an object failed with err. A backend can hold the data of an
// object without its metadata, for example after an interrupted write, and
// answer the read with common.ErrMetadataNotFound, common.ErrKeyNotFound or the
// fs.ErrNotExist of a missing file, so no error of the class common.CodeNotFound
// says on its own that the object is absent. MetadataError then calls exists: it
// returns ErrObjectMetadataMissing for an object that exists, err for one that
// does not, and the error of exists when that fails. Any other err is returned as
// it is, without a call to exists.
func MetadataError(err error, exists func() (bool, error)) error {
	if common.Classify(err) != common.CodeNotFound {
		return err
	}
	found, existsErr := exists()
	if existsErr != nil {
		return existsErr
	}
	if found {
		return ErrObjectMetadataMissing
	}
	return err
}
