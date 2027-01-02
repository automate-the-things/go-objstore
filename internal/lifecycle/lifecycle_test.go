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

package lifecycle

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
)

// archive is a destination that answers each copy with err.
type archive struct{ err error }

func (a archive) Put(string, io.Reader) error { return a.err }

func TestFailed(t *testing.T) {
	broken := errors.New("disk error")
	missing := fmt.Errorf("%w: a", common.ErrKeyNotFound)
	for name, tt := range map[string]struct {
		stored bool  // the source exists
		answer error // what the destination returns
		want   bool
	}{
		"copied":                             {true, nil, false},
		"destination broken":                 {true, broken, true},
		"destination says key not found":     {true, missing, true},
		"source gone":                        {false, nil, false},
		"source gone, destination would not": {false, broken, false},
	} {
		t.Run(name, func(t *testing.T) {
			store := memory.New()
			if tt.stored {
				if err := store.Put("a", strings.NewReader("data")); err != nil {
					t.Fatal(err)
				}
			}
			err := store.Archive("a", Destination(archive{tt.answer}))
			if got := Failed(err); got != tt.want {
				t.Errorf("Failed(%v) = %v, want %v", err, got, tt.want)
			}
			if tt.stored && !errors.Is(err, tt.answer) {
				t.Errorf("error = %v, want one that wraps %v", err, tt.answer)
			}
		})
	}
	if Failed(missing) || !Failed(broken) {
		t.Error("an object that is gone must be no failure of a delete, any other error must be one")
	}
}

// The error of the record of a change is a failure whatever it wraps, also next
// to another error of the same call, and it stays visible to the caller.
func TestFailedUnrecorded(t *testing.T) {
	missing := fmt.Errorf("log: %w", common.ErrKeyNotFound)
	flush := errors.New("flush")
	for name, err := range map[string]error{
		"alone":             Unrecorded(missing),
		"with a flush":      errors.Join(flush, Unrecorded(missing)),
		"with a gone one":   errors.Join(missing, Unrecorded(flush)),
		"wrapped once more": fmt.Errorf("delete: %w", Unrecorded(missing)),
	} {
		if !Failed(err) {
			t.Errorf("%s: Failed(%v) = false, want true", name, err)
		}
	}
	if err := Unrecorded(missing); !errors.Is(err, common.ErrKeyNotFound) || err.Error() != missing.Error() {
		t.Errorf("error = %v, want one that wraps %v", err, missing)
	}
	if err := Unrecorded(nil); err != nil {
		t.Errorf("Unrecorded(nil) = %v, want nil", err)
	}
}

// A policy without a destination keeps the error that the backend has for it.
func TestDestinationWithoutArchiver(t *testing.T) {
	if err := memory.New().Archive("a", Destination(nil)); !errors.Is(err, common.ErrArchiveDestinationNil) {
		t.Errorf("error = %v, want %v", err, common.ErrArchiveDestinationNil)
	}
}
