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

package policyfs_test

import (
	"errors"
	"os"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/policyfs"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/memory"
	"github.com/jeremyhahn/go-objstore/pkg/storagefs"
)

func TestNew_ForwardsReplacesInPlace(t *testing.T) {
	fs, ok := policyfs.New(storagefs.New(memory.New())).(interface{ ReplacesInPlace() bool })
	if !ok || !fs.ReplacesInPlace() {
		t.Fatal("the file system does not declare ReplacesInPlace")
	}
}

// TestNew_OpenError: a failed open returns a nil file, not an interface that
// holds a nil one.
func TestNew_OpenError(t *testing.T) {
	f, err := policyfs.New(storagefs.New(memory.New())).OpenFile("missing.json", os.O_RDONLY, 0)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenFile error = %v, want os.ErrNotExist", err)
	}
	if f != nil {
		t.Fatalf("OpenFile file = %v, want nil", f)
	}
}

func TestNew_Nil(t *testing.T) {
	if _, err := common.NewPersistentLifecycleManager(policyfs.New(nil), ""); !errors.Is(err, common.ErrFileSystemNil) {
		t.Fatalf("manager over a nil StorageFS: error = %v, want ErrFileSystemNil", err)
	}
}
