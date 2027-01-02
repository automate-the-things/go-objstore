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
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// TestLocal_AddPolicyRefusesBadKeepNewest checks both types of manager.
func TestLocal_AddPolicyRefusesBadKeepNewest(t *testing.T) {
	good := common.LifecyclePolicy{ID: "held", Prefix: "backups/db/", Retention: time.Hour, Action: actionDelete, KeepNewest: 1}
	for _, manager := range []string{"", "persistent"} {
		for name, spoil := range map[string]func(p *common.LifecyclePolicy){
			"negative count":     func(p *common.LifecyclePolicy) { p.KeepNewest = -1 },
			"archive action":     func(p *common.LifecyclePolicy) { p.Action = actionArchive },
			"zero retention":     func(p *common.LifecyclePolicy) { p.Retention = 0 },
			"negative retention": func(p *common.LifecyclePolicy) { p.Retention = -time.Hour },
			"no closing slash":   func(p *common.LifecyclePolicy) { p.Prefix = "other" },
			"contains a held":    func(p *common.LifecyclePolicy) { p.Prefix = "backups/" },
			"equals a held":      func(p *common.LifecyclePolicy) { p.Prefix = "backups/db/" },
			"inside a held":      func(p *common.LifecyclePolicy) { p.Prefix = "backups/db/daily/" },
		} {
			t.Run(manager+"/"+name, func(t *testing.T) {
				settings := map[string]string{"path": t.TempDir()}
				if manager != "" {
					settings["lifecycleManagerType"] = manager
				}
				l := new(Local)
				if err := l.Configure(settings, noCreds); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(l.Close)
				if err := l.AddPolicy(good); err != nil {
					t.Fatal(err)
				}
				policy := good
				policy.ID, policy.Prefix = "new", "other/"
				spoil(&policy)
				if err := l.AddPolicy(policy); !errors.Is(err, common.ErrInvalidPolicy) || !errors.Is(err, common.ErrInvalidArgument) {
					t.Errorf("AddPolicy() = %v, want ErrInvalidPolicy and ErrInvalidArgument", err)
				}
				held, err := l.GetPolicies()
				if err != nil || len(held) != 1 || held[0] != good {
					t.Errorf("GetPolicies() = %+v, %v, want only %+v", held, err, good)
				}
			})
		}
	}
}
