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

package local_test

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
)

// plainEncrypter stores data as it is: these tests are about the wrapper.
type plainEncrypter struct{}

func (plainEncrypter) Encrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(r), nil
}

func (plainEncrypter) Decrypt(_ context.Context, r io.Reader) (io.ReadCloser, error) {
	return io.NopCloser(r), nil
}

func (plainEncrypter) Algorithm() string { return "TEST" }
func (plainEncrypter) KeyID() string     { return "plain" }

type plainFactory struct{}

func (plainFactory) GetEncrypter(string) (common.Encrypter, error) { return plainEncrypter{}, nil }
func (plainFactory) DefaultKeyID() string                          { return "plain" }
func (plainFactory) Close() error                                  { return nil }

// afterListing is a Local that calls listed after each page of a listing.
type afterListing struct {
	*local.Local
	listed func()
}

func (a *afterListing) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	page, err := a.Local.ListWithOptions(ctx, opts)
	a.listed()
	return page, err
}

func openPersistent(t *testing.T, dir string) *local.Local {
	t.Helper()
	l := new(local.Local)
	if err := l.Configure(map[string]string{"path": dir, "lifecycleManagerType": "persistent"}, common.Credentials{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	return l
}

// TestApplyPolicies_EncryptedStorePolicyRemovedAfterListing: a manual pass on
// an encrypted store reads the policy again before it deletes, as it does on
// the store below, so a policy removed in between deletes nothing.
func TestApplyPolicies_EncryptedStorePolicyRemovedAfterListing(t *testing.T) {
	const key, policyID = "logs/a", "expire-logs"
	for name, removed := range map[string]bool{"removed": true, "still there": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			l, other := openPersistent(t, dir), openPersistent(t, dir)
			if err := l.Put(key, strings.NewReader("x")); err != nil {
				t.Fatal(err)
			}
			if err := l.AddPolicy(common.LifecyclePolicy{ID: policyID, Prefix: "logs/", Retention: time.Millisecond, Action: "delete"}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond) // the object is older than the retention

			store := common.NewEncryptedStorage(&afterListing{Local: l, listed: func() {
				if !removed {
					return
				}
				if err := other.RemovePolicy(policyID); err != nil {
					t.Error(err)
				}
			}}, plainFactory{})
			objstore.Reset()
			t.Cleanup(objstore.Reset)
			if err := objstore.Initialize(&objstore.FacadeConfig{
				Backends:       map[string]common.Storage{"encrypted": store},
				DefaultBackend: "encrypted",
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := objstore.ApplyPolicies(t.Context(), "", nil); err != nil {
				t.Errorf("ApplyPolicies() = %v", err)
			}
			there, err := l.Exists(t.Context(), key)
			if err != nil || there != removed {
				t.Errorf("object there = %v, %v; want %v", there, err, removed)
			}
		})
	}
}
