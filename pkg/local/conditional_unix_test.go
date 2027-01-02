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

//go:build unix

package local

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestPutIfAbsentTakenByFileType: only a regular file, or a symlink to one,
// gives "already exists". The answer is the same for an entry that is there
// before the upload and for one that appears before the link.
func TestPutIfAbsentTakenByFileType(t *testing.T) {
	needsCreate(t)
	fifo := func(t *testing.T, name string) {
		t.Helper()
		if err := syscall.Mkfifo(name, 0600); err != nil {
			t.Fatal(err)
		}
	}
	symlink := func(t *testing.T, target, name string) {
		t.Helper()
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name  string
		place func(t *testing.T) // makes condKey in the working directory
		want  error
		files []string
	}{
		{"FIFO", func(t *testing.T) { fifo(t, condKey) }, errNoObject, []string{"dir", condKey}},
		{"socket", func(t *testing.T) {
			ln, err := net.Listen("unix", condKey)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ln.Close() })
		}, errNoObject, []string{"dir", condKey}},
		{"link to a regular file", func(t *testing.T) {
			if err := os.WriteFile("dir/target", []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			symlink(t, "target", condKey)
		}, common.ErrAlreadyExists, []string{"dir", condKey, "dir/target"}},
		{"link to a FIFO", func(t *testing.T) {
			fifo(t, "dir/target")
			symlink(t, "target", condKey)
		}, errNoObject, []string{"dir", condKey, "dir/target"}},
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/late=%v", tt.name, late), func(t *testing.T) {
				dir := t.TempDir()
				t.Chdir(dir) // the path of a socket must be short
				l := newConfigured(t, dir)
				if err := os.Mkdir("dir", 0750); err != nil {
					t.Fatal(err)
				}
				if late {
					l.beforePublish = func() { tt.place(t) }
				} else {
					tt.place(t)
				}

				// A create that opened a FIFO would wait for its other end.
				done := make(chan error, 1)
				go func() { done <- l.PutIfAbsent(context.Background(), condKey, strings.NewReader("body"), nil) }()
				select {
				case err := <-done:
					if !errors.Is(err, tt.want) || errors.Is(err, common.ErrAlreadyExists) != (tt.want == common.ErrAlreadyExists) {
						t.Errorf("PutIfAbsent = %v, want %v", err, tt.want)
					}
				case <-time.After(30 * time.Second):
					t.Fatal("PutIfAbsent blocks")
				}
				requireFiles(t, dir, tt.files...)
			})
		}
	}
}
