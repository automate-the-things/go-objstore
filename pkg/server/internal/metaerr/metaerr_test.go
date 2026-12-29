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

package metaerr

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestMetadataError checks which error stands for a failed metadata read, and
// that the backend is asked about the object only when its metadata is absent.
func TestMetadataError(t *testing.T) {
	notFound := fmt.Errorf("%w: k", common.ErrMetadataNotFound)
	keyNotFound := fmt.Errorf("%w: k", common.ErrKeyNotFound)
	noFile := fmt.Errorf("read metadata: %w", &fs.PathError{Op: "open", Path: "k.metadata.json", Err: fs.ErrNotExist})
	errQuestion := errors.New("question failed")
	errOther := errors.New("read failed")

	tests := []struct {
		name      string
		err       error
		exists    bool
		existsErr error
		want      error
		wantAsked bool
	}{
		{"the object exists", notFound, true, nil, ErrObjectMetadataMissing, true},
		{"the object is absent", notFound, false, nil, notFound, true},
		{"the question fails", notFound, false, errQuestion, errQuestion, true},
		{"the key is not found, the object exists", keyNotFound, true, nil, ErrObjectMetadataMissing, true},
		{"the key is not found, the object is absent", keyNotFound, false, nil, keyNotFound, true},
		{"the key is not found, the question fails", keyNotFound, false, errQuestion, errQuestion, true},
		{"the file is not found, the object exists", noFile, true, nil, ErrObjectMetadataMissing, true},
		{"the file is not found, the object is absent", noFile, false, nil, noFile, true},
		{"the file is not found, the question fails", noFile, false, errQuestion, errQuestion, true},
		{"another error", errOther, true, nil, errOther, false},
		{"no error", nil, true, nil, nil, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			asked := false
			got := MetadataError(tt.err, func() (bool, error) {
				asked = true
				return tt.exists, tt.existsErr
			})
			if !errors.Is(got, tt.want) {
				t.Errorf("MetadataError = %v, want %v", got, tt.want)
			}
			if asked != tt.wantAsked {
				t.Errorf("asked = %v, want %v", asked, tt.wantAsked)
			}
		})
	}
}

// TestNonNil checks that only nil metadata without an error is changed, into
// an error that says that the metadata is not found.
func TestNonNil(t *testing.T) {
	errRead := errors.New("read failed")
	stored := &common.Metadata{Size: 4}

	tests := []struct {
		name     string
		metadata *common.Metadata
		err      error
		wantErr  error
	}{
		{"metadata", stored, nil, nil},
		{"nil metadata", nil, nil, common.ErrMetadataNotFound},
		{"an error", nil, errRead, errRead},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NonNil(tt.metadata, tt.err)
			if got != tt.metadata || !errors.Is(err, tt.wantErr) {
				t.Errorf("NonNil = %v, %v, want %v, %v", got, err, tt.metadata, tt.wantErr)
			}
		})
	}
}
