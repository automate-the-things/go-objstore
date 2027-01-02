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

package serverconfig

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestLifecycleConfig_Defaults(t *testing.T) {
	got := Defaults().Lifecycle
	want := LifecycleConfig{Run: true, Manager: LifecycleManagerPersistent, Interval: time.Hour}
	if got != want {
		t.Fatalf("Defaults().Lifecycle = %+v, want %+v", got, want)
	}
}

func TestLifecycleConfig_Layers(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		env  map[string]string
		args []string
		want LifecycleConfig
	}{
		{name: "default", want: LifecycleConfig{Run: true, Manager: "persistent", Interval: time.Hour}},
		{
			name: "file",
			yaml: "lifecycle:\n  run: false\n  manager: memory\n  policy_file: policies/life.json\n  interval: 5m\n",
			want: LifecycleConfig{Run: false, Manager: "memory", PolicyFile: "policies/life.json", Interval: 5 * time.Minute},
		},
		{
			name: "file that only stops the schedule",
			yaml: "lifecycle:\n  run: false\n",
			want: LifecycleConfig{Run: false, Manager: "persistent", Interval: time.Hour},
		},
		{
			name: "env",
			env:  map[string]string{"OBJSTORE_LIFECYCLE_RUN": "false", "OBJSTORE_LIFECYCLE_INTERVAL": "30s"},
			want: LifecycleConfig{Run: false, Manager: "persistent", Interval: 30 * time.Second},
		},
		{
			name: "flags",
			args: []string{"-lifecycle-run=false", "-lifecycle-manager", "memory",
				"-lifecycle-policy-file", "p.json", "-lifecycle-interval", "2m"},
			want: LifecycleConfig{Run: false, Manager: "memory", PolicyFile: "p.json", Interval: 2 * time.Minute},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			args := c.args
			if c.yaml != "" {
				args = append([]string{"-config", writeConfig(t, c.yaml)}, args...)
			}
			cfg := mustLoad(t, args, Defaults(), BindServerFlags)
			if cfg.Lifecycle != c.want {
				t.Fatalf("Lifecycle = %+v, want %+v", cfg.Lifecycle, c.want)
			}
		})
	}
}

func TestLifecycleConfig_Validate(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(c *Config)
		wantKey string
	}{
		{name: "bad manager", mutate: func(c *Config) { c.Lifecycle.Manager = "disk" }, wantKey: "lifecycle.manager"},
		{name: "zero interval", mutate: func(c *Config) { c.Lifecycle.Interval = 0 }, wantKey: "lifecycle.interval"},
		{name: "negative interval", mutate: func(c *Config) { c.Lifecycle.Interval = -time.Second }, wantKey: "lifecycle.interval"},
		{name: "zero interval, not run", mutate: func(c *Config) { c.Lifecycle.Run = false; c.Lifecycle.Interval = 0 }, wantKey: "lifecycle.interval"},
		{name: "negative interval, not run", mutate: func(c *Config) { c.Lifecycle.Run = false; c.Lifecycle.Interval = -time.Second }, wantKey: "lifecycle.interval"},
		{name: "default interval, not run", mutate: func(c *Config) { c.Lifecycle.Run = false }},
		{name: "zero interval, other backend", mutate: func(c *Config) { c.Backend = "s3"; c.Lifecycle.Interval = 0 }},
		{name: "policy file with a parent segment", mutate: func(c *Config) { c.Lifecycle.PolicyFile = "sub/../policies.json" }, wantKey: "lifecycle.policy_file"},
		{name: "bad manager, other backend", mutate: func(c *Config) { c.Backend = "s3"; c.Lifecycle.Manager = "disk" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := Defaults()
			cfg.Path = testPath
			c.mutate(&cfg)
			err := cfg.Validate()
			if c.wantKey == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			var ise *InvalidSettingError
			if !errors.As(err, &ise) || ise.Key != c.wantKey {
				t.Fatalf("Validate() = %v, want an InvalidSettingError for %s", err, c.wantKey)
			}
		})
	}
}

func TestConfig_StorageSettings(t *testing.T) {
	cfg := Defaults()
	cfg.Path = "/data"
	cfg.Lifecycle.PolicyFile = "life.json"
	got := cfg.StorageSettings()
	want := map[string]string{
		"path":                 "/data",
		"lifecycleManagerType": "persistent",
		"lifecyclePolicyFile":  "life.json",
		"lifecycleInterval":    "1h0m0s",
		"runLifecycle":         "true",
		"holdStore":            "true",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("StorageSettings() = %v, want %v", got, want)
	}

	cfg.Lifecycle.Run = false
	if got := cfg.StorageSettings()["runLifecycle"]; got != "false" {
		t.Fatalf("runLifecycle = %q with lifecycle.run false, want \"false\"", got)
	}

	cfg.Backend = "s3"
	if got := cfg.StorageSettings(); !reflect.DeepEqual(got, map[string]string{"path": "/data"}) {
		t.Fatalf("StorageSettings() for s3 = %v, want path only", got)
	}
}

// TestLifecycleFlags_EveryBinary proves each server binary accepts the
// -lifecycle-* flags and that StorageSettings hands them to the backend, so
// a single-transport server runs lifecycle policies as objstore-server does.
func TestLifecycleFlags_EveryBinary(t *testing.T) {
	cases := []struct {
		binary   string
		defaults Config
		bind     BindFunc
	}{
		{"objstore-server", Defaults(), BindServerFlags},
		{"objstore-grpc-server", Defaults(), BindGRPCServerFlags},
		{"objstore-rest-server", RESTServerDefaults(), BindRESTServerFlags},
		{"objstore-quic-server", QUICServerDefaults(), BindQUICServerFlags},
		{"objstore-mcp-server", Defaults(), BindMCPServerFlags},
	}
	args := []string{
		"-backend", "local",
		"-lifecycle-run=false",
		"-lifecycle-manager", "memory",
		"-lifecycle-policy-file", "rules/life.json",
		"-lifecycle-interval", "90s",
	}
	for _, c := range cases {
		t.Run(c.binary, func(t *testing.T) {
			cfg := mustLoad(t, args, c.defaults, c.bind)
			want := LifecycleConfig{Run: false, Manager: "memory", PolicyFile: "rules/life.json", Interval: 90 * time.Second}
			if cfg.Lifecycle != want {
				t.Fatalf("Lifecycle = %+v, want %+v", cfg.Lifecycle, want)
			}
			got := cfg.StorageSettings()
			wantSettings := map[string]string{
				"path":                 cfg.Path,
				"lifecycleManagerType": "memory",
				"lifecyclePolicyFile":  "rules/life.json",
				"lifecycleInterval":    "1m30s",
				"runLifecycle":         "false",
				"holdStore":            "true",
			}
			if !reflect.DeepEqual(got, wantSettings) {
				t.Fatalf("StorageSettings() = %v, want %v", got, wantSettings)
			}
		})
	}
}

// TestLifecycleLayers_EveryBinary pins #248: each single-transport binary
// resolves the lifecycle section through the same defaults → file → env →
// flags layering as objstore-server, so the local backend gets the same
// StorageSettings() lifecycle keys whichever binary serves it.
func TestLifecycleLayers_EveryBinary(t *testing.T) {
	binaries := []struct {
		binary   string
		defaults Config
		bind     BindFunc
	}{
		{"objstore-grpc-server", Defaults(), BindGRPCServerFlags},
		{"objstore-rest-server", RESTServerDefaults(), BindRESTServerFlags},
		{"objstore-quic-server", QUICServerDefaults(), BindQUICServerFlags},
		{"objstore-mcp-server", Defaults(), BindMCPServerFlags},
	}
	layers := []struct {
		name string
		yaml string
		env  map[string]string
		args []string
		want map[string]string
	}{
		{
			name: "default",
			want: map[string]string{"lifecycleManagerType": "persistent", "lifecycleInterval": "1h0m0s", "runLifecycle": "true"},
		},
		{
			name: "file",
			yaml: "backend: local\nlifecycle:\n  run: false\n  manager: memory\n  policy_file: policies/life.json\n  interval: 5m\n",
			want: map[string]string{"lifecycleManagerType": "memory", "lifecyclePolicyFile": "policies/life.json",
				"lifecycleInterval": "5m0s", "runLifecycle": "false"},
		},
		{
			name: "env over file",
			yaml: "lifecycle:\n  manager: memory\n  interval: 5m\n",
			env:  map[string]string{"OBJSTORE_LIFECYCLE_INTERVAL": "30s", "OBJSTORE_LIFECYCLE_POLICY_FILE": "env.json"},
			want: map[string]string{"lifecycleManagerType": "memory", "lifecyclePolicyFile": "env.json",
				"lifecycleInterval": "30s", "runLifecycle": "true"},
		},
		{
			name: "flags over env and file",
			yaml: "lifecycle:\n  run: false\n  interval: 5m\n",
			env:  map[string]string{"OBJSTORE_LIFECYCLE_MANAGER": "memory", "OBJSTORE_LIFECYCLE_INTERVAL": "30s"},
			args: []string{"-lifecycle-run=true", "-lifecycle-interval", "2m"},
			want: map[string]string{"lifecycleManagerType": "memory", "lifecycleInterval": "2m0s", "runLifecycle": "true"},
		},
	}
	lifecycleKeys := func(settings map[string]string) map[string]string {
		out := make(map[string]string)
		for k, v := range settings {
			if k != "path" && k != "holdStore" {
				out[k] = v
			}
		}
		return out
	}
	for _, l := range layers {
		t.Run(l.name, func(t *testing.T) {
			for k, v := range l.env {
				t.Setenv(k, v)
			}
			args := l.args
			if l.yaml != "" {
				args = append([]string{"-config", writeConfig(t, l.yaml)}, args...)
			}
			ref := mustLoad(t, args, Defaults(), BindServerFlags)
			refKeys := lifecycleKeys(ref.StorageSettings())
			if !reflect.DeepEqual(refKeys, l.want) {
				t.Fatalf("objstore-server lifecycle settings = %v, want %v", refKeys, l.want)
			}
			for _, b := range binaries {
				cfg := mustLoad(t, args, b.defaults, b.bind)
				if cfg.Lifecycle != ref.Lifecycle {
					t.Errorf("%s: Lifecycle = %+v, objstore-server has %+v", b.binary, cfg.Lifecycle, ref.Lifecycle)
				}
				got := cfg.StorageSettings()
				if got["path"] != cfg.Path {
					t.Errorf("%s: StorageSettings()[path] = %q, want %q", b.binary, got["path"], cfg.Path)
				}
				if got["holdStore"] != "true" {
					t.Errorf("%s: StorageSettings()[holdStore] = %q, want true", b.binary, got["holdStore"])
				}
				if keys := lifecycleKeys(got); !reflect.DeepEqual(keys, refKeys) {
					t.Errorf("%s: lifecycle settings = %v, objstore-server has %v", b.binary, keys, refKeys)
				}
			}
		})
	}
}

// The policy file setting reaches the store as it was given, because the store
// maps it to a file and would refuse one that is mapped already. A setting the
// store would refuse is refused (#224).
func TestConfig_PolicyFileMappedOnce(t *testing.T) {
	for _, spelling := range []string{"policies/life.json", "./policies/life.json", "/policies/life.json", "policies//life.json", "policies/./life.json"} {
		cfg := Defaults()
		cfg.Path = testPath
		cfg.Lifecycle.PolicyFile = spelling
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() with %q = %v, want nil", spelling, err)
		}
		got := cfg.StorageSettings()["lifecyclePolicyFile"]
		if got != spelling {
			t.Fatalf("lifecyclePolicyFile for %q = %q, want it unchanged", spelling, got)
		}
		name, err := common.PolicyFileName(got)
		if want := ".tmp-lifecycle/policies/life.json"; err != nil || name != want {
			t.Fatalf("PolicyFileName(%q) = %q, %v, want %q", got, name, err, want)
		}
	}

	for _, bad := range []string{
		"..", "../life.json", "a/../../life.json", "a/../policies/life.json", "a/..",
		".", "./", "/", "logs.metadata.json", "a/LOGS.Metadata.JSON",
	} {
		cfg := Defaults()
		cfg.Path = testPath
		cfg.Lifecycle.PolicyFile = bad
		var ise *InvalidSettingError
		if err := cfg.Validate(); !errors.As(err, &ise) || ise.Key != "lifecycle.policy_file" {
			t.Fatalf("Validate() with %q = %v, want an InvalidSettingError for lifecycle.policy_file", bad, err)
		}
	}
}
