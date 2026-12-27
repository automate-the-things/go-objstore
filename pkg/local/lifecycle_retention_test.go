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
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

func TestLocal_AddPolicy_RefusesBadRetention(t *testing.T) {
	for _, manager := range []string{"memory", "persistent"} {
		t.Run(manager, func(t *testing.T) {
			l := new(Local)
			if err := l.Configure(map[string]string{"path": t.TempDir(), "lifecycleManagerType": manager}, noCreds); err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: time.Hour, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			for _, action := range []string{"delete", "archive"} {
				for _, retention := range []time.Duration{0, -time.Hour} {
					err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Retention: retention, Action: action})
					if !errors.Is(err, common.ErrInvalidRetention) {
						t.Errorf("AddPolicy(%s, %v) error = %v, want ErrInvalidRetention", action, retention, err)
					}
				}
			}
			got, err := l.GetPolicies()
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Retention != time.Hour {
				t.Errorf("policies = %+v, want the first policy unchanged", got)
			}
		})
	}
}

// TestLocal_ScheduledPassSkipsStoredBadRetention opens a store whose policy
// file holds a zero and a negative retention, written before AddPolicy
// refused them. The scheduled pass deletes nothing for them, logs each one,
// and still runs the valid policy beside them.
func TestLocal_ScheduledPassSkipsStoredBadRetention(t *testing.T) {
	requireFileLock(t)
	logs := logcapture.Default(t)
	dir := t.TempDir()

	first := newConfigured(t, dir)
	old := time.Now().Add(-48 * time.Hour)
	for _, key := range []string{"zero/a", "neg/a", "good/a"} {
		if err := first.Put(key, bytes.NewBufferString("x")); err != nil {
			t.Fatal(err)
		}
		ageObject(t, first, dir, key, old)
	}
	first.Close()

	if err := os.WriteFile(filepath.Join(dir, ".lifecycle-policies.json"), []byte(`{"policies":[
		{"ID":"p-zero","Prefix":"zero/","Retention":0,"Action":"delete"},
		{"ID":"p-neg","Prefix":"neg/","Retention":-3600000000000,"Action":"delete"},
		{"ID":"p-good","Prefix":"good/","Retention":3600000000000,"Action":"delete"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	l := new(Local)
	if err := l.Configure(map[string]string{
		"path":                 dir,
		"lifecycleManagerType": "persistent",
		"runLifecycle":         "true",
		"lifecycleInterval":    "20ms",
	}, noCreds); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	processed := make(chan struct{}, 1)
	hook := func() {
		select {
		case processed <- struct{}{}:
		default:
		}
	}
	l.lifecyclePassHook.Store(&hook)
	select {
	case <-processed:
	case <-time.After(10 * time.Second):
		t.Fatal("no scheduled lifecycle pass completed")
	}
	l.Close()

	for key, want := range map[string]bool{"zero/a": true, "neg/a": true, "good/a": false} {
		_, err := os.Stat(filepath.Join(dir, key))
		if got := err == nil; got != want {
			t.Errorf("%s exists = %v (%v), want %v", key, got, err, want)
		}
	}
	for id, want := range map[string]bool{"p-zero": true, "p-neg": true, "p-good": false} {
		if got := logs.HasError("policy_id=" + id); got != want {
			t.Errorf("error logged for %s = %v, want %v", id, got, want)
		}
	}
}
