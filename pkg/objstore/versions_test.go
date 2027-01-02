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

package objstore

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// recordingVersions is a backend with the versioning capability that records
// the last call and answers it with fixed values.
type recordingVersions struct {
	*mockStorage
	call string
	err  error
}

func (r *recordingVersions) Versioning(context.Context) (common.VersioningState, error) {
	r.call = "Versioning"
	return common.VersioningEnabled, r.err
}

func (r *recordingVersions) SetVersioning(_ context.Context, state common.VersioningState) error {
	r.call = "SetVersioning " + string(state)
	return r.err
}

func (r *recordingVersions) ListVersions(_ context.Context, opts *common.ListVersionsOptions) (*common.ListVersionsResult, error) {
	r.call = "ListVersions"
	if opts != nil {
		r.call += " " + opts.Prefix
	}
	return &common.ListVersionsResult{NextToken: "next"}, r.err
}

func (r *recordingVersions) GetVersion(_ context.Context, key, versionID string) (io.ReadCloser, error) {
	r.call = "GetVersion " + key + " " + versionID
	return io.NopCloser(strings.NewReader("content")), r.err
}

func (r *recordingVersions) GetVersionMetadata(_ context.Context, key, versionID string) (*common.Metadata, error) {
	r.call = "GetVersionMetadata " + key + " " + versionID
	return &common.Metadata{VersionID: versionID}, r.err
}

func (r *recordingVersions) RestoreVersion(_ context.Context, key, versionID string) (string, error) {
	r.call = "RestoreVersion " + key + " " + versionID
	return "v9", r.err
}

func (r *recordingVersions) RemoveVersion(_ context.Context, key, versionID string) error {
	r.call = "RemoveVersion " + key + " " + versionID
	return r.err
}

// initVersionFacade initializes the facade with a backend "ver" that has the
// versioning capability and the default backend "plain" that has not.
func initVersionFacade(t *testing.T) *recordingVersions {
	t.Helper()
	Reset()
	t.Cleanup(Reset)
	ver := &recordingVersions{mockStorage: newMockStorage("ver")}
	err := Initialize(&FacadeConfig{
		Backends:       map[string]common.Storage{"ver": ver, "plain": newMockStorage("plain")},
		DefaultBackend: "plain",
	})
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return ver
}

// versionCall is one of the seven calls, bound to a backend name, a key
// reference and a version ID.
type versionCall struct {
	name string
	call func() error
}

// storeCalls returns the calls that take a backend name.
func storeCalls(ctx context.Context, backend string) []versionCall {
	return []versionCall{
		{"Versioning", func() error { _, err := Versioning(ctx, backend); return err }},
		{"SetVersioning", func() error { return SetVersioning(ctx, backend, common.VersioningEnabled) }},
		{"ListVersions", func() error { _, err := ListVersions(ctx, backend, nil); return err }},
	}
}

// keyCalls returns the calls that take a key reference and a version ID.
func keyCalls(ctx context.Context, keyRef, versionID string) []versionCall {
	return []versionCall{
		{"GetVersion", func() error { _, err := GetVersion(ctx, keyRef, versionID); return err }},
		{"GetVersionMetadata", func() error { _, err := GetVersionMetadata(ctx, keyRef, versionID); return err }},
		{"RestoreVersion", func() error { _, err := RestoreVersion(ctx, keyRef, versionID); return err }},
		{"RemoveVersion", func() error { return RemoveVersion(ctx, keyRef, versionID) }},
	}
}

func expectAll(t *testing.T, calls []versionCall, want error) {
	t.Helper()
	for _, c := range calls {
		if err := c.call(); !errors.Is(err, want) {
			t.Errorf("%s = %v, want %v", c.name, err, want)
		}
	}
}

func TestFacadeVersioningNotSupported(t *testing.T) {
	initVersionFacade(t)
	ctx := context.Background()

	t.Run("named backend", func(t *testing.T) {
		expectAll(t, storeCalls(ctx, "plain"), common.ErrVersioningNotSupported)
		expectAll(t, keyCalls(ctx, "plain:dir/k", "v1"), common.ErrVersioningNotSupported)
	})
	t.Run("default backend", func(t *testing.T) {
		expectAll(t, storeCalls(ctx, ""), common.ErrVersioningNotSupported)
		expectAll(t, keyCalls(ctx, "dir/k", "v1"), common.ErrVersioningNotSupported)
	})
}

func TestFacadeVersioningRefusesBadArguments(t *testing.T) {
	ver := initVersionFacade(t)
	ctx := context.Background()

	t.Run("backend name", func(t *testing.T) {
		expectAll(t, storeCalls(ctx, "BAD NAME"), common.ErrInvalidArgument)
		expectAll(t, storeCalls(ctx, "nope"), ErrBackendNotFound)
		expectAll(t, keyCalls(ctx, "nope:k", "v1"), ErrBackendNotFound)
	})
	t.Run("key", func(t *testing.T) {
		for _, key := range []string{"", "ver:", "ver:../k", "ver:/k"} {
			expectAll(t, keyCalls(ctx, key, "v1"), common.ErrInvalidArgument)
		}
	})
	t.Run("empty version ID", func(t *testing.T) {
		expectAll(t, keyCalls(ctx, "ver:k", ""), common.ErrInvalidArgument)
	})
	t.Run("prefix", func(t *testing.T) {
		_, err := ListVersions(ctx, "ver", &common.ListVersionsOptions{Prefix: "../x"})
		if !errors.Is(err, common.ErrInvalidArgument) {
			t.Errorf("ListVersions = %v, want ErrInvalidArgument", err)
		}
	})
	t.Run("state", func(t *testing.T) {
		for _, state := range []common.VersioningState{common.VersioningOff, "", "other"} {
			if err := SetVersioning(ctx, "ver", state); !errors.Is(err, common.ErrInvalidArgument) {
				t.Errorf("SetVersioning(%q) = %v, want ErrInvalidArgument", state, err)
			}
		}
	})
	if ver.call != "" {
		t.Errorf("a refused call reached the backend: %s", ver.call)
	}

	t.Run("not initialized", func(t *testing.T) {
		Reset()
		expectAll(t, storeCalls(ctx, ""), ErrNotInitialized)
		expectAll(t, keyCalls(ctx, "k", "v1"), ErrNotInitialized)
	})
}

// Each call reaches the backend it names, with the key inside that backend,
// and hands back what the backend answers.
func TestFacadeVersioningReachesBackend(t *testing.T) {
	ver := initVersionFacade(t)
	ctx := context.Background()

	if state, err := Versioning(ctx, "ver"); err != nil || state != common.VersioningEnabled {
		t.Errorf("Versioning = %q, %v", state, err)
	}
	expectCall(t, ver, "Versioning")

	if err := SetVersioning(ctx, "ver", common.VersioningSuspended); err != nil {
		t.Errorf("SetVersioning = %v", err)
	}
	expectCall(t, ver, "SetVersioning suspended")

	if res, err := ListVersions(ctx, "ver", &common.ListVersionsOptions{Prefix: "dir/"}); err != nil || res.NextToken != "next" {
		t.Errorf("ListVersions = %+v, %v", res, err)
	}
	expectCall(t, ver, "ListVersions dir/")

	r, err := GetVersion(ctx, "ver:dir/k", "v1")
	if err != nil {
		t.Fatalf("GetVersion: %v", err)
	}
	if b, err := io.ReadAll(r); err != nil || string(b) != "content" {
		t.Errorf("content = %q, %v", b, err)
	}
	expectCall(t, ver, "GetVersion dir/k v1")

	if md, err := GetVersionMetadata(ctx, "ver:dir/k", "v1"); err != nil || md.VersionID != "v1" {
		t.Errorf("GetVersionMetadata = %+v, %v", md, err)
	}
	expectCall(t, ver, "GetVersionMetadata dir/k v1")

	if id, err := RestoreVersion(ctx, "ver:dir/k", "v1"); err != nil || id != "v9" {
		t.Errorf("RestoreVersion = %q, %v", id, err)
	}
	expectCall(t, ver, "RestoreVersion dir/k v1")

	if err := RemoveVersion(ctx, "ver:dir/k", common.NullVersionID); err != nil {
		t.Errorf("RemoveVersion = %v", err)
	}
	expectCall(t, ver, "RemoveVersion dir/k null")

	ver.err = common.ErrRetentionFloor
	expectAll(t, storeCalls(ctx, "ver"), common.ErrRetentionFloor)
	expectAll(t, keyCalls(ctx, "ver:k", "v1"), common.ErrRetentionFloor)
}

func expectCall(t *testing.T, ver *recordingVersions, want string) {
	t.Helper()
	if ver.call != want {
		t.Errorf("backend call = %q, want %q", ver.call, want)
	}
}

// The facade does not open a backend with a retention floor it cannot hold.
func TestInitializeRefusesRetentionFloor(t *testing.T) {
	Reset()
	t.Cleanup(Reset)
	err := Initialize(&FacadeConfig{
		BackendConfigs: map[string]BackendConfig{"local": {
			Type:     "local",
			Settings: map[string]string{"path": t.TempDir(), common.SettingRetentionFloorDays: "30"},
		}},
		DefaultBackend: "local",
	})
	if !errors.Is(err, common.ErrRetentionFloorNotSupported) {
		t.Errorf("Initialize = %v, want ErrRetentionFloorNotSupported", err)
	}
}
