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
	"io/fs"
	"os"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLocal_PolicyChangeSyncsDirectory: a policy change whose rename does not
// reach the disk is reported, and the policies stay as they were. A directory
// without read permission lets the rename through and cannot be opened to be
// synced.
func TestLocal_PolicyChangeSyncsDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a directory without read permission")
	}
	dir := t.TempDir()
	l := new(Local)
	if err := l.Configure(policySettings(dir, ""), noCreds); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	policy := func(id string) common.LifecyclePolicy {
		return common.LifecyclePolicy{ID: id, Prefix: id + "/", Retention: time.Hour, Action: "delete"}
	}
	if err := l.AddPolicy(policy("keep")); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(dir, 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if err := l.AddPolicy(policy("new")); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("AddPolicy() without a directory sync = %v, want ErrPermission", err)
	}
	if err := l.RemovePolicy("keep"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("RemovePolicy() without a directory sync = %v, want ErrPermission", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}

	policies, err := l.GetPolicies()
	if err != nil || len(policies) != 1 || policies[0].ID != "keep" {
		t.Errorf("GetPolicies() = %+v, %v; want the one policy \"keep\"", policies, err)
	}
}
