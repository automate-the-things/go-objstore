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

package lifecycle

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

// cancelStore lists two due objects on one page. Its action on the second one
// ends the context of the pass and answers answer.
type cancelStore struct {
	common.Storage
	cancel context.CancelFunc
	answer error
}

func (s *cancelStore) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	due := &common.Metadata{LastModified: time.Now().Add(-48 * time.Hour)}
	return &common.ListResult{Objects: []*common.ObjectInfo{{Key: "a", Metadata: due}, {Key: "b", Metadata: due}}}, nil
}

func (s *cancelStore) DeleteIfUnmodified(_ context.Context, key string, _ time.Time) error {
	if key == "a" {
		return nil
	}
	s.cancel()
	return s.answer
}

func (s *cancelStore) ArchiveIfUnmodified(ctx context.Context, key string, seen time.Time, _ common.Archiver) error {
	return s.DeleteIfUnmodified(ctx, key, seen)
}

type cancelArchiver struct{}

func (cancelArchiver) Put(string, io.Reader) error { return nil }

// TestApply_CanceledDuringLastAction: a pass whose context ends during its last
// action returns the error of the context beside the counts so far, whatever the
// action answers. An action that succeeded all the same is counted.
func TestApply_CanceledDuringLastAction(t *testing.T) {
	for _, action := range []string{"delete", "archive"} {
		for name, last := range map[string]struct {
			answer    error
			processed int
		}{
			"context error":  {context.Canceled, 1},
			"other error":    {errors.New("read back: connection closed"), 1},
			"success":        {nil, 2},
			"object changed": {common.ErrObjectChanged, 1},
			"object gone":    {common.ErrKeyNotFound, 1},
			"policy changed": {ErrPolicyChanged, 1},
			"not supported":  {common.ErrNotSupported, 1},
		} {
			for _, withOnError := range []bool{true, false} {
				t.Run(action+"/"+name, func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					opts := Options{Backend: "test"}
					if withOnError {
						opts.OnError = func(key, _ string, err error) {
							t.Errorf("OnError(%s, %v), want the pass to stop", key, err)
						}
					}
					result, err := Apply(ctx, &cancelStore{cancel: cancel, answer: last.answer}, Rules{Policies: []common.LifecyclePolicy{
						{ID: "p", Retention: time.Hour, Action: action, Destination: cancelArchiver{}},
					}}, opts)
					if !errors.Is(err, context.Canceled) {
						t.Errorf("error = %v, want context.Canceled", err)
					}
					if result.ObjectsProcessed != last.processed {
						t.Errorf("ObjectsProcessed = %d, want %d", result.ObjectsProcessed, last.processed)
					}
				})
			}
		}
	}
}
