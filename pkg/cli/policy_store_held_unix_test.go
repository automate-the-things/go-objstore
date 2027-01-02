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

package cli

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// heldStore is a directory that a store opened as a server does holds, with the
// policy "expire" for logs/ and an object that the policy expires, and the
// command context of the CLI's local mode on it.
func heldStore(t *testing.T) (ctx *CommandContext, server *local.Local, dir string) {
	t.Helper()
	dir = t.TempDir()
	server, ok := local.New().(*local.Local)
	if !ok {
		t.Fatal("local.New() is not a *local.Local")
	}
	if err := server.Configure(map[string]string{
		"path": dir, "lifecycleManagerType": "persistent", "holdStore": "true",
	}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	if err := server.AddPolicy(common.LifecyclePolicy{
		ID: "expire", Prefix: "logs/", Retention: 24 * time.Hour, Action: "delete",
	}); err != nil {
		t.Fatal(err)
	}
	// An object without a sidecar has the age of its file.
	old, object := time.Now().Add(-48*time.Hour), filepath.Join(dir, "logs", "old")
	if err := errors.Join(
		os.MkdirAll(filepath.Dir(object), 0o700),
		os.WriteFile(object, []byte("x"), 0o600),
		os.Chtimes(object, old, old),
	); err != nil {
		t.Fatal(err)
	}
	ctx, err := NewCommandContext(&Config{Backend: BackendLocal, BackendPath: dir, OutputFormat: "text"})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, server, dir
}

// requireRefusedWhileHeld runs change while the store is held: it is refused
// with an answer that names the server and the policy file stays as it is, while
// the policies are listed and a manual pass deletes the expired object. Once the
// server is closed, change succeeds.
func requireRefusedWhileHeld(t *testing.T, ctx *CommandContext, server *local.Local, dir string, change func() error) {
	t.Helper()
	policyFile := filepath.Join(dir, common.LifecyclePolicyFile)
	before, err := os.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	err = change()
	if !errors.Is(err, common.ErrUnavailable) || !strings.Contains(err.Error(), "through the server") {
		t.Errorf("change while a server holds the store = %v, want unavailable and a hint to use the server", err)
	}
	after, err := os.ReadFile(policyFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("policy file = %s, want it unchanged: %s", after, before)
	}

	policies, err := ctx.ListPoliciesCommand()
	if err != nil || len(policies) != 1 || policies[0].ID != "expire" {
		t.Errorf("ListPoliciesCommand() = %v, %v, want the policy expire", policies, err)
	}
	if err := ctx.ApplyPoliciesCommand(); err != nil {
		t.Errorf("ApplyPoliciesCommand() = %v, want a pass without an error", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "logs", "old")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("expired object after the manual pass: %v, want it deleted", err)
	}

	server.Close()
	if err := change(); err != nil {
		t.Errorf("change after the server closed = %v, want it made", err)
	}
}

// TestAddPolicyCommand_LocalRefusedWhileServerHolds: in local mode the CLI adds
// no policy to a store a server holds, and adds it after the server closed.
func TestAddPolicyCommand_LocalRefusedWhileServerHolds(t *testing.T) {
	ctx, server, dir := heldStore(t)
	requireRefusedWhileHeld(t, ctx, server, dir, func() error {
		return ctx.AddPolicyCommand("added", "tmp/", "7", "delete")
	})
	policies, err := ctx.ListPoliciesCommand()
	if err != nil || len(policies) != 2 {
		t.Errorf("ListPoliciesCommand() = %v, %v, want the policies expire and added", policies, err)
	}
}

// TestRemovePolicyCommand_LocalRefusedWhileServerHolds: in local mode the CLI
// removes no policy from a store a server holds, and removes it after the server
// closed.
func TestRemovePolicyCommand_LocalRefusedWhileServerHolds(t *testing.T) {
	ctx, server, dir := heldStore(t)
	requireRefusedWhileHeld(t, ctx, server, dir, func() error {
		return ctx.RemovePolicyCommand("expire")
	})
	policies, err := ctx.ListPoliciesCommand()
	if err != nil || len(policies) != 0 {
		t.Errorf("ListPoliciesCommand() = %v, %v, want no policy", policies, err)
	}
}
