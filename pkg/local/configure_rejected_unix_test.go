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
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// waitForPass waits until a scheduled pass that started after the call has
// ended.
func waitForPass(t *testing.T, l *Local) {
	t.Helper()
	passes := make(chan struct{})
	stop := make(chan struct{})
	hook := func() {
		select {
		case passes <- struct{}{}:
		case <-stop:
		}
	}
	l.lifecyclePassHook.Store(&hook)
	defer close(stop)
	defer l.lifecyclePassHook.Store(nil)
	for range 2 {
		select {
		case <-passes:
		case <-time.After(10 * time.Second):
			t.Fatal("no scheduled pass ended")
		}
	}
}

// TestConfigure_RejectedCallKeepsTheStore: a Configure call that returns an
// error changes nothing. The worker goes on in the directory it had, with the
// policies it had, and never acts in the directory of the rejected call.
func TestConfigure_RejectedCallKeepsTheStore(t *testing.T) {
	const key = "logs/a"
	for name, rejected := range map[string]map[string]string{
		"interval":            {"lifecycleInterval": "soon"},
		"manager type":        {"lifecycleManagerType": "other"},
		"policy file name":    {"lifecycleManagerType": "persistent", "lifecyclePolicyFile": "../policies.json"},
		"policy file content": {"lifecycleManagerType": "persistent", "lifecyclePolicyFile": "broken.json"},
		"bucket root":         {settingBucketRoot: "\x00"},
	} {
		t.Run(name, func(t *testing.T) {
			oldDir, newDir := t.TempDir(), t.TempDir()
			putOldObject(t, openStores(t, newDir, 1)[0], key)
			if err := os.WriteFile(filepath.Join(newDir, "broken.json"), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}

			l := new(Local)
			if err := l.Configure(map[string]string{"path": oldDir, "runLifecycle": "true", "lifecycleInterval": "20ms"}, noCreds); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(l.Close)
			mustAddPolicy(t, l, expirePolicy)

			settings := map[string]string{"path": newDir, "runLifecycle": "true"}
			for setting, value := range rejected {
				settings[setting] = value
			}
			if err := l.Configure(settings, noCreds); err == nil {
				t.Fatal("Configure() = nil, want an error")
			}

			if l.path != oldDir {
				t.Errorf("path = %q, want %q", l.path, oldDir)
			}
			if policies, err := l.GetPolicies(); err != nil || len(policies) != 1 || policies[0].ID != expirePolicy.ID {
				t.Errorf("GetPolicies() = %v, %v; want the policy added before the call", policies, err)
			}
			putOldObject(t, openStores(t, oldDir, 1)[0], key)
			waitForPass(t, l)
			for dir, want := range map[string]bool{oldDir: false, newDir: true} {
				_, err := os.Stat(filepath.Join(dir, key))
				if there := err == nil; there != want {
					t.Errorf("object there after a pass = %v, want %v (old directory: %v)", there, want, dir == oldDir)
				}
			}
		})
	}
}

// TestConfigure_WaitsForTheOldWorker: a new configuration is in place only
// after the pass under way has ended, so no pass sees half of each.
func TestConfigure_WaitsForTheOldWorker(t *testing.T) {
	const key = "logs/a"
	oldDir, newDir := t.TempDir(), t.TempDir()
	putOldObject(t, openStores(t, oldDir, 1)[0], key)
	putOldObject(t, openStores(t, newDir, 1)[0], key)

	copying, goOn := make(chan struct{}), make(chan struct{})
	destination := &archiveStore{onPut: func(_ string, r io.Reader) (string, error) {
		close(copying)
		<-goOn
		body, err := io.ReadAll(r)
		return string(body), err
	}}
	l := new(Local)
	if err := l.Configure(map[string]string{"path": oldDir, "runLifecycle": "true", "lifecycleInterval": "20ms"}, noCreds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	mustAddPolicy(t, l, archivePolicy(destination))
	select {
	case <-copying:
	case <-time.After(10 * time.Second):
		t.Fatal("no pass started a copy")
	}

	configured := make(chan error, 1)
	go func() { configured <- l.Configure(map[string]string{"path": newDir}, noCreds) }()
	select {
	case err := <-configured:
		t.Errorf("Configure() = %v while a pass was under way", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(goOn)
	if !t.Failed() {
		if err := <-configured; err != nil {
			t.Fatal(err)
		}
	}
	wantContent(t, l, key, oldBody)
	if l.path != newDir {
		t.Errorf("path = %q, want the new directory", l.path)
	}
}
