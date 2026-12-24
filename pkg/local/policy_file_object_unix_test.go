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
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLocal_ConfigureObjectUnderFormerPolicyName: until the first policy is
// saved, a client can store an object under the name an older release gave the
// policy file. The next start logs a warning that names both paths, and the
// object stays readable. Without its sidecar the file could be a policy file,
// which stops the start.
func TestLocal_ConfigureObjectUnderFormerPolicyName(t *testing.T) {
	const former, moved = "conf/policies.json", ".tmp-lifecycle/conf/policies.json"
	dir := t.TempDir()
	first := new(Local)
	if err := first.Configure(policySettings(dir, former), noCreds); err != nil {
		t.Fatal(err)
	}
	if err := first.Put(former, strings.NewReader("an object")); err != nil {
		t.Fatal(err)
	}
	first.Close()

	logged := newPassRecorder()
	next := new(Local)
	next.SetLogger(logged)
	if err := next.Configure(policySettings(dir, former), noCreds); err != nil {
		t.Fatalf("Configure() with an object under the former name = %v", err)
	}
	wantContent(t, next, former, "an object")
	if policies, err := next.GetPolicies(); err != nil || len(policies) != 0 {
		t.Errorf("GetPolicies() = %+v, %v; want none", policies, err)
	}
	next.Close()
	if len(logged.warnings) != 1 || len(logged.errors) != 0 {
		t.Fatalf("logged warnings %v and errors %v, want one warning", logged.warnings, logged.errors)
	}
	for _, name := range []string{former, moved} {
		if text := fmt.Sprint(logged.warnings[0]["error"]); !strings.Contains(text, strconv.Quote(name)) {
			t.Errorf("the warning says %q, want it to name %q", text, name)
		}
	}

	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(former)) + metadataSuffix); err != nil {
		t.Fatal(err)
	}
	refused := new(Local)
	err := refused.Configure(policySettings(dir, former), noCreds)
	refused.Close()
	if !errors.Is(err, common.ErrInvalidArgument) {
		t.Errorf("Configure() without the sidecar = %v, want ErrInvalidArgument", err)
	}
}
