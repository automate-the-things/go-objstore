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
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLocal_CloseWaitsForThePass: two calls of Close both return only when the
// scheduled pass under way has ended, and the pass does not open the store's
// directory again after them.
func TestLocal_CloseWaitsForThePass(t *testing.T) {
	requireFileLock(t)
	const key = "logs/old.txt"
	dir := t.TempDir()
	judged := make(chan struct{}, 1)
	release := make(chan struct{})
	l := new(Local)
	l.afterJudge = func(string) {
		select {
		case judged <- struct{}{}:
		default:
		}
		<-release
	}
	if err := l.Configure(map[string]string{"path": dir, "runLifecycle": "true", "lifecycleInterval": "20ms"}, noCreds); err != nil {
		t.Fatal(err)
	}
	if err := l.Put(key, strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	ageObject(t, l, dir, key, time.Now().Add(-48*time.Hour))
	if err := l.AddPolicy(common.LifecyclePolicy{ID: "p", Prefix: "logs/", Retention: time.Hour, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-judged:
	case <-time.After(10 * time.Second):
		t.Fatal("no pass judged the object")
	}

	const calls = 2
	closed := make(chan struct{}, calls)
	for range calls {
		go func() {
			l.Close()
			closed <- struct{}{}
		}()
	}
	early := 0
	select {
	case <-closed:
		early++
		t.Error("Close returned while the pass was under way")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	for range calls - early {
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			t.Fatal("Close did not return after the pass")
		}
	}
	select {
	case <-l.lifecycleDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the pass did not end")
	}
	l.rootMu.Lock()
	reopened := l.root != nil
	l.rootMu.Unlock()
	if reopened {
		t.Error("the pass opened the store's directory again after Close")
	}
	l.Close() // a call after the others returns too
}
