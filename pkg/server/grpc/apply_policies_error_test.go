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

package grpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
)

const (
	expiredKey     = "logs/a"
	expiredLateKey = "logs/b" // its delete is made and returns an error
)

var errNotRecorded = errors.New("the change was not recorded")

// expiredStorage lists two expired objects under two policies that both take
// them, so the second policy finds no object any more.
type expiredStorage struct {
	common.Storage
	action string
	broken bool // every action fails and leaves the object
	gone   map[string]bool
	// refused makes the destination refuse each copy with ErrKeyNotFound.
	refused bool
}

func (s *expiredStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	policy := common.LifecyclePolicy{ID: "first", Prefix: "logs/", Action: s.action, Destination: discardArchive{s.refused}}
	second := policy
	second.ID = "second"
	return []common.LifecyclePolicy{policy, second}, nil
}

func (s *expiredStorage) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	metadata := &common.Metadata{LastModified: time.Now().Add(-time.Hour)}
	return &common.ListResult{Objects: []*common.ObjectInfo{
		{Key: expiredLateKey, Metadata: metadata},
		{Key: expiredKey, Metadata: metadata},
	}}, nil
}

func (s *expiredStorage) DeleteWithContext(_ context.Context, key string) error {
	if s.broken {
		return errNotRecorded
	}
	if s.gone[key] {
		return fmt.Errorf("%w: %s", common.ErrKeyNotFound, key)
	}
	s.gone[key] = true
	if key == expiredLateKey {
		return errNotRecorded
	}
	return nil
}

func (s *expiredStorage) Exists(_ context.Context, key string) (bool, error) {
	return !s.gone[key], nil
}

func (s *expiredStorage) Archive(key string, destination common.Archiver) error {
	if s.refused {
		return destination.Put(key, strings.NewReader("data"))
	}
	return s.DeleteWithContext(context.Background(), key)
}

// discardArchive is the destination of the archive policies.
type discardArchive struct{ refuses bool }

func (a discardArchive) Put(string, io.Reader) error {
	if a.refuses {
		return fmt.Errorf("destination: %w", common.ErrKeyNotFound)
	}
	return nil
}

// errorLog keeps what is logged at error level.
type errorLog struct {
	adapters.Logger
	lines []string
}

func (l *errorLog) Error(_ context.Context, msg string, fields ...adapters.Field) {
	l.lines = append(l.lines, fmt.Sprint(msg, fields))
}

// An object whose action returned an error is reported in the answer and in the log, and one that is
// gone already is not.
func TestApplyPoliciesReportsFailedObject(t *testing.T) {
	for _, action := range []string{"delete", "archive"} {
		t.Run(action, func(t *testing.T) {
			storage := &expiredStorage{action: action, gone: map[string]bool{}}
			logger := &errorLog{Logger: adapters.NewNoOpLogger()}
			server, err := newTestServer(t, storage, WithLogger(logger))
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			answer, err := server.ApplyPolicies(t.Context(), &objstorepb.ApplyPoliciesRequest{})
			if err != nil {
				t.Fatalf("ApplyPolicies: %v", err)
			}
			if want := "lifecycle policies applied with errors, failed actions: 1"; answer.Message != want {
				t.Errorf("message = %q, want %q", answer.Message, want)
			}
			if answer.Success {
				t.Error("success = true although an action failed")
			}
			if answer.ObjectsProcessed != 1 {
				t.Errorf("objects processed = %d, want 1", answer.ObjectsProcessed)
			}
			if len(logger.lines) != 1 || !strings.Contains(logger.lines[0], expiredLateKey) ||
				!strings.Contains(logger.lines[0], errNotRecorded.Error()) {
				t.Errorf("logged %q, want one line for %s", logger.lines, expiredLateKey)
			}
		})
	}
}

// A run in which every action fails is no success either.
func TestApplyPoliciesReportsTotalFailure(t *testing.T) {
	for _, action := range []string{"delete", "archive"} {
		t.Run(action, func(t *testing.T) {
			server, err := newTestServer(t, &expiredStorage{action: action, broken: true}, WithLogger(adapters.NewNoOpLogger()))
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			answer, err := server.ApplyPolicies(t.Context(), &objstorepb.ApplyPoliciesRequest{})
			if err != nil {
				t.Fatalf("ApplyPolicies: %v", err)
			}
			// Two policies take each of the two objects.
			want := "lifecycle policies applied with errors, failed actions: 4"
			if answer.Success || answer.ObjectsProcessed != 0 || answer.Message != want {
				t.Errorf("answer = %v, want no success, no processed object and the message %q", answer, want)
			}
		})
	}
}

// An archive that the destination refused is a failure, also when its error wraps
// ErrKeyNotFound, and also when the object is gone after it.
func TestApplyPoliciesReportsRefusedArchive(t *testing.T) {
	for name, storage := range map[string]*expiredStorage{
		"source exists": {action: "archive", refused: true},
		// Another caller removes the source after the archive read it.
		"source removed later": {action: "archive", refused: true, gone: map[string]bool{expiredKey: true, expiredLateKey: true}},
	} {
		t.Run(name, func(t *testing.T) {
			logger := &errorLog{Logger: adapters.NewNoOpLogger()}
			server, err := newTestServer(t, storage, WithLogger(logger))
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}
			answer, err := server.ApplyPolicies(t.Context(), &objstorepb.ApplyPoliciesRequest{})
			if err != nil {
				t.Fatalf("ApplyPolicies: %v", err)
			}
			// Two policies take each of the two objects.
			if answer.Success || !strings.Contains(answer.Message, "failed actions: 4") {
				t.Errorf("answer = %v, want no success and 4 failed actions", answer)
			}
			if len(logger.lines) != 4 {
				t.Errorf("logged %q, want 4 errors", logger.lines)
			}
		})
	}
}
