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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/logcapture"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// passWait bounds the wait for a scheduled pass.
const passWait = 10 * time.Second

// newScheduledBuckets returns buckets with persistent policies and a pass every
// few milliseconds.
func newScheduledBuckets(t *testing.T) (*Buckets, string) {
	t.Helper()
	requireFileLock(t)
	b, root := newBuckets(t, map[string]string{
		"lifecycleManagerType": "persistent",
		"runLifecycle":         "true",
		"lifecycleInterval":    "20ms",
	})
	t.Cleanup(b.Close)
	return b, root
}

// awaitFullPass returns when a scheduled pass that began after the call has
// ended: the first pass it sees end may have begun before.
func awaitFullPass(t *testing.T, b *Buckets) {
	t.Helper()
	ended := make(chan struct{}, 2)
	hook := func() {
		select {
		case ended <- struct{}{}:
		default:
		}
	}
	b.lifecyclePassHook.Store(&hook)
	defer b.lifecyclePassHook.Store(nil)
	for range 2 {
		select {
		case <-ended:
		case <-time.After(passWait):
			t.Fatal("no scheduled pass over the buckets ended")
		}
	}
}

// requireObjects checks for each name, a bucket and a key, whether its file is
// below root.
func requireObjects(t *testing.T, root string, want map[string]bool) {
	t.Helper()
	for name, there := range want {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
		if got := err == nil; got != there {
			t.Errorf("%s is there = %v (%v), want %v", name, got, err, there)
		}
	}
}

func TestBuckets_ScheduledPassExpiresEachBucket(t *testing.T) {
	b, root := newScheduledBuckets(t)
	for _, name := range []string{"first", "second", "third"} {
		l := mustCreateBucket(t, b, name)
		putAged(t, l, l.path, "logs/two-hours", "tmp/two-hours")
		if err := l.Put("tmp/two-days", strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		ageObject(t, l, l.path, "tmp/two-days", time.Now().Add(-48*time.Hour))
	}
	addExpiry(t, mustBucket(t, b, "first"), "logs/", time.Hour)
	addExpiry(t, mustBucket(t, b, "second"), "tmp/", 24*time.Hour)

	awaitFullPass(t, b)
	requireObjects(t, root, map[string]bool{
		"first/logs/two-hours":  false,
		"first/tmp/two-hours":   true,
		"first/tmp/two-days":    true,
		"second/logs/two-hours": true,
		"second/tmp/two-hours":  true,
		"second/tmp/two-days":   false,
		"third/logs/two-hours":  true,
		"third/tmp/two-hours":   true,
		"third/tmp/two-days":    true,
	})
}

func TestBuckets_PassFindsBucketCreatedLater(t *testing.T) {
	b, root := newScheduledBuckets(t)
	awaitFullPass(t, b)

	l := mustCreateBucket(t, b, "later")
	putAged(t, l, l.path, "logs/a")
	addExpiry(t, l, "logs/", time.Hour)
	awaitFullPass(t, b)
	requireObjects(t, root, map[string]bool{"later/logs/a": false})
}

// TestBuckets_PassSkipsBucketWithDamagedPolicyFile: a bucket that does not open
// is logged, keeps its objects, and holds up neither the bucket before it nor
// the one after it.
func TestBuckets_PassSkipsBucketWithDamagedPolicyFile(t *testing.T) {
	requireFileLock(t)
	logs := logcapture.Default(t)
	settings := map[string]string{settingBucketRoot: t.TempDir(), "lifecycleManagerType": "persistent"}
	root := settings[settingBucketRoot]
	names := []string{"a-good", "b-damaged", "c-good"}

	first, err := NewBuckets(settings)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		l := mustCreateBucket(t, first, name)
		putAged(t, l, l.path, "logs/a")
		addExpiry(t, l, "logs/", time.Hour)
	}
	first.Close()
	policyFile := filepath.Join(root, "b-damaged", common.LifecyclePolicyFile)
	if err := os.WriteFile(policyFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	settings["runLifecycle"], settings["lifecycleInterval"] = "true", "20ms"
	b, err := NewBuckets(settings)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	awaitFullPass(t, b)
	requireObjects(t, root, map[string]bool{
		"a-good/logs/a":    false,
		"b-damaged/logs/a": true,
		"c-good/logs/a":    false,
	})
	for _, name := range names {
		if got, want := logs.HasError("bucket="+name), name == "b-damaged"; got != want {
			t.Errorf("error logged for %s = %v, want %v", name, got, want)
		}
	}
}

// TestBuckets_ExpiryLeavesObjectReplacedThroughBucket: a pass has judged an
// object expired when a caller of Bucket replaces it. The new object stays.
func TestBuckets_ExpiryLeavesObjectReplacedThroughBucket(t *testing.T) {
	requireFileLock(t)
	b, root := newBuckets(t, nil)
	defer b.Close()
	l := mustCreateBucket(t, b, "bkt")
	putAged(t, l, l.path, "logs/gone", "logs/replaced")
	addExpiry(t, l, "logs/", time.Hour)
	replaced := false
	l.afterJudge = func(key string) {
		if key != "logs/replaced" {
			return
		}
		replaced = true
		if err := mustBucket(t, b, "bkt").Put(key, strings.NewReader("new")); err != nil {
			t.Error(err)
		}
	}

	b.processLifecycle(t.Context())
	if !replaced {
		t.Fatal("the pass did not run in the store that Bucket returns")
	}
	wantContent(t, mustBucket(t, b, "bkt"), "logs/replaced", "new")
	requireObjects(t, root, map[string]bool{"bkt/logs/gone": false})
}

func TestBuckets_RunLifecycleOff(t *testing.T) {
	requireFileLock(t)
	for name, setting := range map[string]string{"absent": "", "false": "false"} {
		t.Run(name, func(t *testing.T) {
			b, root := newBuckets(t, map[string]string{"runLifecycle": setting, "lifecycleInterval": "1ms"})
			defer b.Close()
			l := mustCreateBucket(t, b, "bkt")
			putAged(t, l, l.path, "logs/a")
			addExpiry(t, l, "logs/", time.Hour)
			time.Sleep(50 * time.Millisecond)
			if b.lifecycleCancel != nil {
				t.Error("a scheduled pass was started")
			}
			requireObjects(t, root, map[string]bool{"bkt/logs/a": true})
		})
	}
}

// TestBuckets_CloseStopsPass: Close waits for the pass under way, and no pass
// runs afterwards, also not in a store that is opened later.
func TestBuckets_CloseStopsPass(t *testing.T) {
	b, root := newScheduledBuckets(t)
	l := mustCreateBucket(t, b, "bkt")
	putAged(t, l, l.path, "logs/a")
	judged, goOn := make(chan struct{}), make(chan struct{})
	l.afterJudge = func(string) {
		close(judged)
		<-goOn
	}
	addExpiry(t, l, "logs/", time.Hour)
	select {
	case <-judged:
	case <-time.After(passWait):
		t.Fatal("no scheduled pass came to the object")
	}

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		b.Close()
	}()
	select {
	case <-closed:
		t.Error("Close returned while the pass was under way")
	case <-time.After(50 * time.Millisecond):
	}
	close(goOn)
	select {
	case <-closed:
	case <-time.After(passWait):
		t.Fatal("Close did not return after the pass")
	}

	l = mustBucket(t, b, "bkt")
	putAged(t, l, l.path, "logs/b")
	time.Sleep(100 * time.Millisecond)
	requireObjects(t, root, map[string]bool{"bkt/logs/b": true})
}
