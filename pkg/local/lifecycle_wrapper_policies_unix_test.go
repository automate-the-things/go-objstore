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
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/internal/lifecycle"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// filteringStore is a store that gives only some of the policies it holds. It
// writes to the store when it is asked, which needs the locks of the store.
type filteringStore struct {
	*Local
	t          *testing.T
	beforeCall func() // right before the pass deletes or archives
	withdrawn  bool
	err        error
}

func (f *filteringStore) GetPolicies() ([]common.LifecyclePolicy, error) {
	if err := f.Put("audit", strings.NewReader("asked")); err != nil {
		f.t.Errorf("writing while the policies are read: %v", err)
	}
	if f.withdrawn || f.err != nil {
		return nil, f.err
	}
	return f.Local.GetPolicies()
}

func (f *filteringStore) DeleteIfUnmodified(ctx context.Context, key string, lastModified time.Time) error {
	f.beforeCall()
	return f.Local.DeleteIfUnmodified(ctx, key, lastModified)
}

// TestLifecycle_WrapperWithdrawsItsPolicy: a wrapper stops giving a policy that
// the store in it still holds, after the pass read it. For an archive that is
// while the copy is read back. The object stays.
func TestLifecycle_WrapperWithdrawsItsPolicy(t *testing.T) {
	const key = "logs/a"
	for name, tc := range map[string]struct {
		change func(f *filteringStore)
		stays  bool
	}{
		"kept":      {change: func(*filteringStore) {}},
		"withdrawn": {change: func(f *filteringStore) { f.withdrawn = true }, stays: true},
		"refused":   {change: func(f *filteringStore) { f.err = errors.New("no permission") }, stays: true},
	} {
		for _, action := range []string{"delete", actionArchive} {
			t.Run(name+", "+action, func(t *testing.T) {
				l := persistentStore(t, t.TempDir())
				putOldObject(t, l, key)
				f := &filteringStore{Local: l, t: t}
				change := func() { tc.change(f) }
				f.beforeCall = change
				policy := expireLogs()
				if action == actionArchive {
					policy = archivePolicy(&archiveStore{onGet: func(_, stored string) (io.Reader, error) {
						change()
						return strings.NewReader(stored), nil
					}})
				}
				mustAddPolicy(t, l, policy)
				rules, err := lifecycle.ReadRules(f)
				if err != nil {
					t.Fatal(err)
				}
				_, err = lifecycle.Apply(t.Context(), f, rules, lifecycle.Options{Backend: "local", PageSize: 100})
				if !tc.stays && err != nil {
					t.Errorf("Apply = %v", err)
				}
				requireSource(t, l, key, tc.stays)
			})
		}
	}
}
