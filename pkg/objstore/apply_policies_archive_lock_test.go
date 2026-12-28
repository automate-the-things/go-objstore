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

package objstore

import (
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// stoppedArchiver is a destination whose Put says that it was reached and
// returns once open is closed.
type stoppedArchiver struct {
	reached chan struct{}
	open    chan struct{}
}

func (s *stoppedArchiver) Put(_ string, data io.Reader) error {
	close(s.reached)
	<-s.open
	_, err := io.Copy(io.Discard, data)
	return err
}

// TestApplyPolicies_ArchiveLockBusyStopsPass: a manual pass waits once for the
// archive another store on the directory has under way, then stops and copies
// nothing (#224). The wait is the real one of ten seconds.
func TestApplyPolicies_ArchiveLockBusyStopsPass(t *testing.T) {
	const held, wait = "held", 10 * time.Second
	dir := t.TempDir()
	store, other := openLocal(t, dir), openLocal(t, dir)
	archiver := newRecordingArchiver(t)
	fill(t, store, []common.LifecyclePolicy{
		{ID: "p", Prefix: "logs/", Retention: 1, Action: "archive", Destination: archiver},
	}, "logs/a", "logs/b", held)

	slow := &stoppedArchiver{reached: make(chan struct{}), open: make(chan struct{})}
	letGo := sync.OnceFunc(func() { close(slow.open) })
	defer letGo()
	done := make(chan error, 1)
	go func() { done <- other.Archive(held, slow) }()
	select {
	case <-slow.reached:
	case err := <-done:
		t.Fatalf("Archive() = %v before its put", err)
	}

	start := time.Now()
	_, err := applyTo(t, store)
	if !errors.Is(err, common.ErrUnavailable) {
		t.Errorf("ApplyPolicies() = %v, want ErrUnavailable", err)
	}
	if took := time.Since(start); took < wait || took >= 2*wait {
		t.Errorf("the pass took %v, want one wait of %v", took, wait)
	}
	if len(archiver.keys) != 0 {
		t.Errorf("the destination got %v, want nothing", archiver.keys)
	}
	wantStored(t, store, map[string]bool{"logs/a": true, "logs/b": true, held: true})

	letGo()
	if err := <-done; err != nil {
		t.Errorf("Archive() = %v", err)
	}
}
