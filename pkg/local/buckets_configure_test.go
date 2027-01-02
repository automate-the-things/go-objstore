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
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// scheduledStoreSettings returns settings for a store and its buckets, with
// persistent policies and a pass every few milliseconds. The bucket "bkt" below
// the bucket root has a policy that expires "logs/" after an hour.
func scheduledStoreSettings(t *testing.T) map[string]string {
	t.Helper()
	requireFileLock(t)
	base := t.TempDir()
	root := filepath.Join(base, "buckets")
	b, err := NewBuckets(map[string]string{settingBucketRoot: root, "lifecycleManagerType": "persistent"})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	addExpiry(t, mustCreateBucket(t, b, "bkt"), "logs/", time.Hour)
	return map[string]string{
		"path":                 filepath.Join(base, "store"),
		settingBucketRoot:      root,
		"lifecycleManagerType": "persistent",
		"runLifecycle":         "true",
		"lifecycleInterval":    "20ms",
	}
}

// requireNoPass checks that the scheduled pass of b has ended, and that an
// expired object put into the bucket "bkt" below root now stays.
func requireNoPass(t *testing.T, b *Buckets, root string) {
	t.Helper()
	select {
	case <-b.lifecycleDone:
	default:
		t.Error("the scheduled pass over the buckets goes on")
	}
	other, err := NewBuckets(map[string]string{settingBucketRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	l := mustBucket(t, other, "bkt")
	putAged(t, l, l.path, "logs/a")
	time.Sleep(200 * time.Millisecond)
	requireObjects(t, root, map[string]bool{"bkt/logs/a": true})
}

// TestLocal_CloseStopsPassOfBuckets: no pass runs in the buckets of a store
// after Close, and a second Close does nothing.
func TestLocal_CloseStopsPassOfBuckets(t *testing.T) {
	settings := scheduledStoreSettings(t)
	l := new(Local)
	if err := l.Configure(settings, noCreds); err != nil {
		t.Fatal(err)
	}
	b := l.buckets
	t.Cleanup(b.Close)
	awaitFullPass(t, b)

	l.Close()
	l.Close()
	requireNoPass(t, b, settings[settingBucketRoot])
}

// TestLocal_ConfigureStopsPassOfFormerBuckets: a second Configure ends the pass
// over the buckets of the first one, and the pass over the new ones runs.
func TestLocal_ConfigureStopsPassOfFormerBuckets(t *testing.T) {
	first, second := scheduledStoreSettings(t), scheduledStoreSettings(t)
	l := new(Local)
	t.Cleanup(l.Close)
	if err := l.Configure(first, noCreds); err != nil {
		t.Fatal(err)
	}
	former := l.buckets
	t.Cleanup(former.Close)
	awaitFullPass(t, former)

	if err := l.Configure(second, noCreds); err != nil {
		t.Fatal(err)
	}
	requireNoPass(t, former, first[settingBucketRoot])
	bkt := mustBucket(t, l.buckets, "bkt")
	putAged(t, bkt, bkt.path, "logs/a")
	awaitFullPass(t, l.buckets)
	requireObjects(t, second[settingBucketRoot], map[string]bool{"bkt/logs/a": false})
}

// TestLocal_RefusedConfigureStopsPassOfNewBuckets: the bucket root becomes a
// link to the store while Configure runs. The call is refused, and no pass runs
// in the buckets it had opened, also not when the link leads back to them.
func TestLocal_RefusedConfigureStopsPassOfNewBuckets(t *testing.T) {
	settings := scheduledStoreSettings(t)
	root, link := settings[settingBucketRoot], filepath.Join(t.TempDir(), "link")
	relink(t, root, link)
	settings[settingBucketRoot] = link
	if err := os.MkdirAll(settings["path"], 0750); err != nil {
		t.Fatal(err)
	}
	var opened *Buckets
	l := new(Local)
	t.Cleanup(l.Close)
	l.bucketsOpened = func(b *Buckets) {
		opened = b
		relink(t, settings["path"], link)
	}
	if err := l.Configure(settings, noCreds); !errors.Is(err, common.ErrInvalidArgument) {
		t.Fatalf("Configure = %v, want ErrInvalidArgument", err)
	}
	t.Cleanup(opened.Close)
	relink(t, root, link)
	requireNoPass(t, opened, root)
}
