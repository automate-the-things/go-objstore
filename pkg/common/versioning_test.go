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

package common

import (
	"errors"
	"testing"
)

// The states, the null version ID and the setting name are stored and sent
// over the wire, so their values must not change.
func TestVersioningValues(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"off", string(VersioningOff), "off"},
		{"enabled", string(VersioningEnabled), "enabled"},
		{"suspended", string(VersioningSuspended), "suspended"},
		{"null version ID", NullVersionID, "null"},
		{"retention floor setting", SettingRetentionFloorDays, "retentionFloorDays"},
		{"versions directory", VersionsDirName, ".tmp-versions"},
		{"versioning state file", VersioningStateName, ".tmp-objstore-versioning"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

// A caller that checks for a missing capability with ErrNotSupported also
// sees the versioning errors, and the two stay distinct.
func TestVersioningErrorsAreNotSupported(t *testing.T) {
	for _, err := range []error{ErrVersioningNotSupported, ErrRetentionFloorNotSupported} {
		if !errors.Is(err, ErrNotSupported) {
			t.Errorf("%v does not wrap ErrNotSupported", err)
		}
	}
	if errors.Is(ErrVersioningNotSupported, ErrRetentionFloorNotSupported) {
		t.Error("ErrVersioningNotSupported matches ErrRetentionFloorNotSupported")
	}
}

func TestRejectRetentionFloor(t *testing.T) {
	for name, settings := range map[string]map[string]string{
		"no settings": nil,
		"absent":      {"path": "/data"},
		"zero":        {SettingRetentionFloorDays: "0"},
	} {
		if err := RejectRetentionFloor(settings); err != nil {
			t.Errorf("%s: %v, want no error", name, err)
		}
	}
	for value, want := range map[string]error{
		"1":     ErrRetentionFloorNotSupported,
		"30":    ErrRetentionFloorNotSupported,
		"-1":    ErrInvalidArgument,
		"1.5":   ErrInvalidArgument,
		"30d":   ErrInvalidArgument,
		" 30":   ErrInvalidArgument,
		"month": ErrInvalidArgument,
		"":      ErrInvalidArgument,
	} {
		err := RejectRetentionFloor(map[string]string{SettingRetentionFloorDays: value})
		if !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", value, err, want)
		}
	}
}
