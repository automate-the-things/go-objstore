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

package local

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLifecycle_ScheduledPassWithoutLockKeepsObjects: without the lock a
// scheduled pass deletes and archives nothing, and logs ErrNotSupported.
func TestLifecycle_ScheduledPassWithoutLockKeepsObjects(t *testing.T) {
	for _, action := range []string{"delete", "archive"} {
		t.Run(action, func(t *testing.T) {
			withoutFileLock(t)
			logs := logcapture.Default(t)
			dir := t.TempDir()
			l := newConfigured(t, dir)
			defer l.Close()
			destination := newConfigured(t, t.TempDir())
			defer destination.Close()
			if err := l.Put("logs/a", bytes.NewBufferString("data")); err != nil {
				t.Fatal(err)
			}
			ageObject(t, l, dir, "logs/a", time.Now().Add(-48*time.Hour))
			policy := common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: action}
			if action == "archive" {
				policy.Destination = destination
			}
			if err := l.AddPolicy(policy); err != nil {
				t.Fatal(err)
			}

			l.processLifecycle(t.Context())

			wantContent(t, l, "logs/a", "data")
			copies, err := destination.List("")
			if err != nil || len(copies) != 0 {
				t.Errorf("destination holds %v (%v), want no copy", copies, err)
			}
			if !logs.HasError(common.ErrNotSupported.Error()) {
				t.Error("the pass did not log ErrNotSupported")
			}
		})
	}
}

// TestLifecycle_UnreadableDirectoryDoesNotEndThePass: a directory that cannot be
// read keeps its objects, and every other expired object of every policy goes.
func TestLifecycle_UnreadableDirectoryDoesNotEndThePass(t *testing.T) {
	requireFileLock(t)
	for name, locked := range map[string]string{
		"below the prefix":   "logs/b",
		"outside the prefix": "archive",
		"further down":       "logs/a/deep/er",
	} {
		for _, action := range []string{actionDelete, actionArchive} {
			t.Run(name+", "+action, func(t *testing.T) {
				logcapture.Default(t) // puts the default logger back at the end
				var logs bytes.Buffer
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
				dir := t.TempDir()
				l, destination := newConfigured(t, dir), newConfigured(t, t.TempDir())
				defer l.Close()
				defer destination.Close()
				kept := locked + "/old"
				expired := []string{"logs/a/old", "logs/c/old", "logs/old", "tmp/old"}
				for _, key := range append([]string{kept}, expired...) {
					if err := l.Put(key, bytes.NewBufferString("data")); err != nil {
						t.Fatal(err)
					}
					ageObject(t, l, dir, key, time.Now().Add(-48*time.Hour))
				}
				for _, prefix := range []string{"logs/", "tmp/"} {
					policy := common.LifecyclePolicy{ID: prefix, Prefix: prefix, Retention: time.Hour, Action: action}
					if action == actionArchive {
						policy.Destination = destination
					}
					if err := l.AddPolicy(policy); err != nil {
						t.Fatal(err)
					}
				}
				path := filepath.Join(dir, filepath.FromSlash(locked))
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
				unlock := func() error { return os.Chmod(path, 0o700) }
				t.Cleanup(func() { _ = unlock() })
				if _, err := os.ReadDir(path); err == nil {
					t.Skip("this user can read every directory")
				}

				l.processLifecycle(t.Context())

				if err := unlock(); err != nil {
					t.Fatal(err)
				}
				wantContent(t, l, kept, "data")
				for _, key := range expired {
					if there, err := l.Exists(t.Context(), key); err != nil || there {
						t.Errorf("%s is in the store: %t, %v; want it gone", key, there, err)
					}
				}
				for _, text := range []string{"directory=" + locked + " ", "the pass is not complete"} {
					if got := strings.Count(logs.String(), text); got != 1 {
						t.Errorf("the pass logged %q %d times, want once", text, got)
					}
				}
			})
		}
	}
}

func TestLifecycle_Run_DeletesOldFiles(t *testing.T) {
	requireFileLock(t)
	dir := t.TempDir()
	s := New()
	// Use in-memory lifecycle manager (default)
	if err := s.Configure(map[string]string{"path": dir}, noCreds); err != nil {
		t.Fatal(err)
	}
	ll := s.(*Local)

	// Ensure we're using the in-memory lifecycle manager for this test
	memManager, ok := ll.lifecycleManager.(*LifecycleManager)
	if !ok {
		t.Fatal("expected in-memory lifecycle manager")
	}

	// create old file
	key := "logs/old.txt"
	if err := s.Put(key, bytes.NewBufferString("data")); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, key)
	ageObject(t, ll, dir, key, time.Now().Add(-48*time.Hour))

	// policy to delete under logs older than 1h
	if err := s.AddPolicy(common.LifecyclePolicy{ID: "run", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}

	// speed up interval and run
	memManager.interval = 10 * time.Millisecond
	processed := make(chan struct{}, 1)
	memManager.onProcessed = func() {
		select {
		case processed <- struct{}{}:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { memManager.Run(ctx, ll); close(done) }()

	// wait for the first completed Process pass, then stop the loop
	<-processed
	cancel()
	<-done
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("expected file deleted, got err=%v", err)
	}
}

// Two stores on one directory do not share a key lock. When the second has
// published new data and not yet its metadata while the first runs its pass,
// the first's re-check sees data newer than the sidecar and keeps it (#224).
func TestLifecycle_SecondInstanceDataBeforeMetadataSurvives(t *testing.T) {
	dir := t.TempDir()
	first, second := new(Local), new(Local)
	for _, l := range []*Local{first, second} {
		if err := l.Configure(map[string]string{"path": dir}, noCreds); err != nil {
			t.Fatal(err)
		}
		defer l.Close()
	}
	key := "logs/old.txt"
	if err := first.Put(key, bytes.NewBufferString("old")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	ageObject(t, first, dir, key, old)
	if err := first.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}

	judged := false
	first.afterJudge = func(string) {
		judged = true
		staleSidecar(t, second, dir, key, old)
	}
	first.processLifecycle(t.Context())

	if !judged {
		t.Fatal("lifecycle never decided to expire the old object")
	}
	wantContent(t, first, key, "new")
}

// TestLocal_RunLifecycle_PersistentPolicySurvivesRestart adds a persistent
// policy, closes the store, reopens it on the same root with runLifecycle,
// and checks that one scheduled pass deletes an expired object (#224).
func TestLocal_RunLifecycle_PersistentPolicySurvivesRestart(t *testing.T) {
	requireFileLock(t)
	dir := t.TempDir()

	first := new(Local)
	if err := first.Configure(map[string]string{
		"path":                 dir,
		"lifecycleManagerType": "persistent",
	}, noCreds); err != nil {
		t.Fatal(err)
	}
	if err := first.AddPolicy(common.LifecyclePolicy{ID: "expire-logs", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	key := "logs/old.txt"
	if err := first.Put(key, bytes.NewBufferString("data")); err != nil {
		t.Fatal(err)
	}
	keep := "data/old.txt"
	if err := first.Put(keep, bytes.NewBufferString("data")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, k := range []string{key, keep} {
		ageObject(t, first, dir, k, old)
	}
	first.Close()

	second := new(Local)
	if err := second.Configure(map[string]string{
		"path":                 dir,
		"lifecycleManagerType": "persistent",
		"runLifecycle":         "true",
		"lifecycleInterval":    "20ms",
	}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer second.Close()

	processed := make(chan struct{}, 1)
	hook := func() {
		select {
		case processed <- struct{}{}:
		default:
		}
	}
	second.lifecyclePassHook.Store(&hook)

	select {
	case <-processed:
	case <-time.After(10 * time.Second):
		t.Fatal("no scheduled lifecycle pass completed")
	}
	second.Close()

	if _, err := os.Stat(filepath.Join(dir, key)); !os.IsNotExist(err) {
		t.Fatalf("expected %s deleted by the scheduled pass, got err=%v", key, err)
	}
	if _, err := os.Stat(filepath.Join(dir, keep)); err != nil {
		t.Fatalf("expected %s kept (outside the policy prefix), got err=%v", keep, err)
	}
}

// TestLifecycle_ReconfiguredWhileAWriterHasTheKey: a pass that waits for the key
// of an object ends when the store gets a new configuration, also while a writer
// still has the key. The object stays.
func TestLifecycle_ReconfiguredWhileAWriterHasTheKey(t *testing.T) {
	const key = "logs/old.txt"
	dir := t.TempDir()
	judged := make(chan struct{}, 1)
	l := new(Local)
	l.afterJudge = func(string) {
		select {
		case judged <- struct{}{}:
		default:
		}
	}
	if err := l.Configure(map[string]string{"path": dir, "runLifecycle": "true", "lifecycleInterval": "20ms"}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := l.Put(key, bytes.NewBufferString("old")); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, dir, key, time.Now().Add(-48*time.Hour))
	release := sync.OnceFunc(l.keyMu.lock(key))
	defer release()
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-judged:
	case <-time.After(10 * time.Second):
		t.Fatal("no pass judged the object")
	}

	other := t.TempDir()
	configured := make(chan error, 1)
	go func() { configured <- l.Configure(map[string]string{"path": other}, noCreds) }()
	var err error
	select {
	case err = <-configured:
	case <-time.After(5 * time.Second):
		t.Error("Configure waits for the writer that has the key")
		release()
		err = <-configured
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, key)); err != nil {
		t.Errorf("the object is gone after a pass that was stopped: %v", err)
	}
}

// TestLocal_LifecycleInterval_Setting checks the default and the refusals
// of the lifecycleInterval setting.
func TestLocal_LifecycleInterval_Setting(t *testing.T) {
	cases := []struct {
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{raw: "", want: time.Hour},
		{raw: "5m", want: 5 * time.Minute},
		{raw: "0", wantErr: true},
		{raw: "-1s", wantErr: true},
		{raw: "soon", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			s := new(Local)
			settings := map[string]string{"path": t.TempDir()}
			if tc.raw != "" {
				settings["lifecycleInterval"] = tc.raw
			}
			err := s.Configure(settings, noCreds)
			defer s.Close()
			if tc.wantErr {
				if !errors.Is(err, common.ErrInvalidArgument) {
					t.Fatalf("Configure(lifecycleInterval=%q) err = %v, want ErrInvalidArgument", tc.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if s.lifecycleInterval != tc.want {
				t.Fatalf("lifecycleInterval = %v, want %v", s.lifecycleInterval, tc.want)
			}
		})
	}
}

// TestLocal_RunLifecycle_Off checks that no scheduled pass starts without
// runLifecycle.
func TestLocal_RunLifecycle_Off(t *testing.T) {
	s := new(Local)
	if err := s.Configure(map[string]string{
		"path":                 t.TempDir(),
		"lifecycleManagerType": "persistent",
		"runLifecycle":         "false",
	}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.lifecycleCancel != nil {
		t.Fatal("expected no scheduled lifecycle pass with runLifecycle=false")
	}
}
