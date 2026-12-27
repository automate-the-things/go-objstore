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

package surface

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestGoAPICompare(t *testing.T) {
	const (
		open     = "m/p.Open func(string) (m/p.Store, error)"
		openCtx  = "m/p.Open func(context.Context, string) (m/p.Store, error)"
		store    = "m/p.Store interface"
		storeGet = "m/p.Store.Get interface-method func(string) error"
		storePut = "m/p.Store.Put interface-method func(string) error"
		conf     = "m/p.Conf struct"
		confName = "m/p.Conf.Name field string"
		confLoad = "m/p.Conf.Load method func() error"
		closeAll = "m/p.CloseAll func()"
		other    = "m/p.Other interface"
		otherGet = "m/p.Other.Get interface-method func()"
	)
	base := []string{open, store, storeGet, conf}
	without := func(line string) []string {
		return slices.DeleteFunc(slices.Clone(base), func(l string) bool { return l == line })
	}
	with := func(lines ...string) []string { return append(slices.Clone(base), lines...) }

	for _, tc := range []struct {
		name         string
		current      []string
		want         APIDiff
		incompatible bool
	}{
		{"same", base, APIDiff{}, false},
		{"same in another order", []string{conf, storeGet, store, open}, APIDiff{}, false},
		{"removed symbol", without(open), APIDiff{Removed: []string{open}}, true},
		{
			"changed signature", append(without(open), openCtx),
			APIDiff{Removed: []string{open}, Changed: []string{openCtx}}, true,
		},
		{"removed interface method", without(storeGet), APIDiff{Removed: []string{storeGet}}, true},
		{"method added to an interface", with(storePut), APIDiff{InterfaceMethods: []string{storePut}}, true},
		{"added function", with(closeAll), APIDiff{Added: []string{closeAll}}, false},
		{"added field and method", with(confName, confLoad), APIDiff{Added: []string{confLoad, confName}}, false},
		{"added interface with its method", with(other, otherGet), APIDiff{Added: []string{other, otherGet}}, false},
		{
			"added function beside a removed one", append(without(open), closeAll),
			APIDiff{Removed: []string{open}, Added: []string{closeAll}}, true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := CompareGoAPI(base, tc.current)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got:\n%swant:\n%s", got, tc.want)
			}
			if got.Incompatible() != tc.incompatible {
				t.Errorf("Incompatible() = %v, want %v", got.Incompatible(), tc.incompatible)
			}
			if wantEmpty := reflect.DeepEqual(tc.want, APIDiff{}); got.Empty() != wantEmpty {
				t.Errorf("Empty() = %v, want %v", got.Empty(), wantEmpty)
			}
			for _, line := range slices.Concat(tc.want.Removed, tc.want.Changed, tc.want.InterfaceMethods, tc.want.Added) {
				if !strings.Contains(got.String(), line) {
					t.Errorf("the text of the difference does not name %q", line)
				}
			}
		})
	}
}
