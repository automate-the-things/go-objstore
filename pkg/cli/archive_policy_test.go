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

package cli

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

// archivedKeys records the keys that a policy archives.
type archivedKeys struct{ keys []string }

func (a *archivedKeys) Put(key string, data io.Reader) error {
	a.keys = append(a.keys, key)
	_, err := io.Copy(io.Discard, data)
	return err
}

// registerGlacier makes archive the Glacier destination until the test ends. The factory
// cannot take a creator back, so a destination that needs a vault and keeps nothing stays
// for later tests.
func registerGlacier(t *testing.T, archive common.Archiver) {
	t.Helper()
	register := func(destination common.Archiver) {
		factory.RegisterArchiver("glacier", func(settings map[string]string, _ common.Credentials) (common.Archiver, error) {
			if settings["vaultName"] == "" {
				return nil, ErrArchiveVaultRequired
			}
			return destination, nil
		})
	}
	register(archive)
	t.Cleanup(func() { register(noArchive{}) })
}

// The policy file does not hold the destination of an archive policy. A later command
// takes it from the configuration, and fails when the configuration has none.
func TestArchivePolicyInSeparateInvocations(t *testing.T) {
	archive := &archivedKeys{}
	registerGlacier(t, archive)
	dir := t.TempDir()
	invoke := func(vault string, command func(*CommandContext) error) error {
		ctx, err := NewCommandContext(&Config{Backend: BackendLocal, BackendPath: dir,
			ArchiveVaultName: vault, OutputFormat: string(FormatText)})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ctx.Close() }()
		return command(ctx)
	}
	if err := invoke("vault", func(ctx *CommandContext) error {
		return errors.Join(ctx.Storage.Put("logs/a", strings.NewReader("a")),
			ctx.AddPolicyCommand("logs", "logs/", "0", "archive"))
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond) // the object is older than a retention of zero

	if err := invoke("", (*CommandContext).ApplyPoliciesCommand); !errors.Is(err, errPolicyActionsFailed) {
		t.Errorf("apply without a destination = %v, want a failed action", err)
	}
	if len(archive.keys) != 0 {
		t.Errorf("archived %q without a destination", archive.keys)
	}
	if err := invoke("vault", (*CommandContext).ApplyPoliciesCommand); err != nil {
		t.Errorf("apply: %v", err)
	}
	if len(archive.keys) != 1 || archive.keys[0] != "logs/a" {
		t.Errorf("archived %q, want logs/a", archive.keys)
	}
}
