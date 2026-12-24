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

package factory_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/internal/wireprobe"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
)

func TestErrClientLocalArchiverIsInvalidArgument(t *testing.T) {
	if !errors.Is(factory.ErrClientLocalArchiver, common.ErrInvalidArgument) {
		t.Fatal("ErrClientLocalArchiver must wrap common.ErrInvalidArgument")
	}
	if common.Classify(factory.ErrClientLocalArchiver) != common.CodeInvalidArgument {
		t.Fatal("ErrClientLocalArchiver must classify as invalid argument")
	}
}

func TestNewArchiverFromWireRefusesLocalByDefault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "outside")
	wire := map[string]string{"path": dir}
	a, err := factory.NewArchiverFromWire("local", wire)
	if !errors.Is(err, factory.ErrClientLocalArchiver) {
		t.Fatalf("err = %v, want ErrClientLocalArchiver", err)
	}
	if a != nil {
		t.Fatal("a refused call must return no archiver")
	}
	if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
		t.Fatalf("a refused call must not create the destination directory (stat: %v)", statErr)
	}

	_, err = factory.NewArchiverFromWireOpts("local", map[string]string{"path": dir}, factory.WireOptions{})
	if !errors.Is(err, factory.ErrClientLocalArchiver) {
		t.Fatalf("zero WireOptions: err = %v, want ErrClientLocalArchiver", err)
	}
}

func TestNewArchiverFromWireOptsAllowsLocalWhenSet(t *testing.T) {
	dir := t.TempDir()
	a, err := factory.NewArchiverFromWireOpts("local", map[string]string{"path": dir},
		factory.WireOptions{AllowLocalDestinations: true})
	if err != nil {
		t.Fatalf("NewArchiverFromWireOpts: %v", err)
	}
	if a == nil {
		t.Fatal("want an archiver")
	}
}

func TestNewArchiverFromWireOptsRefusesLocalStoreSettings(t *testing.T) {
	// The values are valid for the store, so only the check on the names can
	// refuse them.
	outside := filepath.Join(t.TempDir(), "bucket-root")
	tests := map[string]string{
		"runLifecycle":         "true",
		"lifecycleManagerType": "persistent",
		"lifecyclePolicyFile":  "client-policies.json",
		"lifecycleInterval":    "17m",
		"bucketRoot":           outside,
		"multipartExpiry":      "19h",
		"secretKey":            "SK-client",
		"Path":                 outside,
		"someLaterSetting":     "client-value",
	}
	for name, value := range tests {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "dest")
			a, err := factory.NewArchiverFromWireOpts("local", map[string]string{"path": dir, name: value},
				factory.WireOptions{AllowLocalDestinations: true})
			if !errors.Is(err, common.ErrInvalidArgument) {
				t.Fatalf("err = %v, want common.ErrInvalidArgument", err)
			}
			if errors.Is(err, factory.ErrClientLocalArchiver) {
				t.Fatalf("err = %v, but local destinations are allowed", err)
			}
			if a != nil {
				t.Fatal("a refused call must return no archiver")
			}
			if !strings.Contains(err.Error(), `"`+name+`"`) {
				t.Errorf("err = %v, want it to name %q", err, name)
			}
			if strings.Contains(err.Error(), value) {
				t.Errorf("err = %v, must not carry the value of %q", err, name)
			}
			for _, p := range []string{dir, outside} {
				if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
					t.Errorf("a refused call must not create %s (stat: %v)", p, statErr)
				}
			}
		})
	}
}

func TestNewArchiverFromWireOptsRefusedRequestLeavesDirectoryEmpty(t *testing.T) {
	dir := t.TempDir()
	_, err := factory.NewArchiverFromWireOpts("local", map[string]string{
		"path":                 dir,
		"runLifecycle":         "true",
		"lifecycleManagerType": "persistent",
		"lifecyclePolicyFile":  "client-policies.json",
	}, factory.WireOptions{AllowLocalDestinations: true})
	if !errors.Is(err, common.ErrInvalidArgument) {
		t.Fatalf("err = %v, want common.ErrInvalidArgument", err)
	}
	if !strings.Contains(err.Error(), `"lifecycleManagerType"`) {
		t.Errorf("err = %v, want the first refused name in sorted order", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a refused call left %v in the destination directory", entries)
	}
}

// NewArchiver takes settings from the server's or the CLI's own configuration,
// so the client allow list does not apply to it.
func TestNewArchiverTakesAllLocalSettings(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "buckets")
	a, err := factory.NewArchiver("local", map[string]string{
		"path":                 filepath.Join(base, "dest"),
		"runLifecycle":         "true",
		"lifecycleManagerType": "persistent",
		"lifecyclePolicyFile":  "server-policies.json",
		"lifecycleInterval":    "24h",
		"bucketRoot":           root,
	}, common.Credentials{})
	if err != nil {
		t.Fatalf("NewArchiver: %v", err)
	}
	c, ok := a.(interface{ Close() })
	if !ok {
		t.Fatalf("%T has no Close to stop its lifecycle worker", a)
	}
	defer c.Close()
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("the bucketRoot setting was not applied: %v", err)
	}
}

func TestNewArchiverFromWireNonPathTypeUnaffected(t *testing.T) {
	wireprobe.Register(t)
	if _, err := factory.NewArchiverFromWire(wireprobe.Backend, map[string]string{"region": "eu-1"}); err != nil {
		t.Fatalf("NewArchiverFromWire: %v", err)
	}
	if factory.IsPathArchiverType(wireprobe.Backend) {
		t.Fatal("the probe backend takes no path")
	}
	if !factory.IsPathArchiverType("local") {
		t.Fatal("local takes a path")
	}
	if err := factory.CheckClientArchiverType("glacier", factory.WireOptions{}); err != nil {
		t.Fatalf("glacier: %v", err)
	}
}
