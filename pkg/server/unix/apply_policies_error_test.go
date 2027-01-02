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

package unix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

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

// An object whose action returned an error is reported in the log, and one that is
// gone already is not.
func TestApplyPoliciesReportsFailedObject(t *testing.T) {
	for _, action := range []string{"delete", "archive"} {
		t.Run(action, func(t *testing.T) {
			storage := &expiredStorage{action: action, gone: map[string]bool{}}
			initTestFacade(t, storage)
			logger := &errorLog{Logger: adapters.NewNoOpLogger()}
			handler := NewHandler("", logger, nil, nil)
			resp := handler.Handle(t.Context(), &Request{JSONRPC: jsonRPCVersion, Method: MethodApplyPolicies, ID: 1})
			if resp.Error != nil {
				t.Fatalf("ApplyPolicies: %+v", resp.Error)
			}
			result, ok := resp.Result.(*applyPoliciesAnswer)
			if !ok || result.ObjectsProcessed != 1 {
				t.Errorf("result = %+v, want 1 processed object", resp.Result)
			}
			if len(logger.lines) != 1 || !strings.Contains(logger.lines[0], expiredLateKey) ||
				!strings.Contains(logger.lines[0], errNotRecorded.Error()) {
				t.Errorf("logged %q, want one line for %s", logger.lines, expiredLateKey)
			}
		})
	}
}

// A handler that was made without a logger still answers.
func TestApplyPoliciesWithoutLogger(t *testing.T) {
	initTestFacade(t, &expiredStorage{action: "delete", gone: map[string]bool{}})
	handler := NewHandler("", nil, nil, nil)
	resp := handler.Handle(t.Context(), &Request{JSONRPC: jsonRPCVersion, Method: MethodApplyPolicies, ID: 1})
	if resp.Error != nil {
		t.Fatalf("ApplyPolicies: %+v", resp.Error)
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
			initTestFacade(t, storage)
			logger := &errorLog{Logger: adapters.NewNoOpLogger()}
			handler := NewHandler("", logger, nil, nil)
			resp := handler.Handle(t.Context(), &Request{JSONRPC: jsonRPCVersion, Method: MethodApplyPolicies, ID: 1})
			if resp.Error != nil {
				t.Fatalf("ApplyPolicies: %+v", resp.Error)
			}
			// Two policies take each of the two objects.
			if len(logger.lines) != 4 {
				t.Errorf("logged %q, want 4 errors", logger.lines)
			}
		})
	}
}

// noPolicyStorage holds no lifecycle policy.
type noPolicyStorage struct{ expiredStorage }

func (*noPolicyStorage) GetPolicies() ([]common.LifecyclePolicy, error) { return nil, nil }

// The answer has the outcome in fields of their own next to the fields it always had.
func TestApplyPoliciesAnswerFields(t *testing.T) {
	for name, tc := range map[string]struct {
		storage common.Storage
		want    string
	}{
		"failed action": {
			&expiredStorage{action: "delete", gone: map[string]bool{}},
			`"failed_actions":1,"objects_processed":1,"policies_count":2,"success":false`,
		},
		"objects gone": {
			&expiredStorage{action: "delete", gone: map[string]bool{expiredKey: true, expiredLateKey: true}},
			`"failed_actions":0,"objects_processed":0,"policies_count":2,"success":true`,
		},
		"no policies": {
			&noPolicyStorage{},
			`"failed_actions":0,"objects_processed":0,"policies_count":0,"success":true`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			initTestFacade(t, tc.storage)
			handler := NewHandler("", adapters.NewNoOpLogger(), nil, nil)
			resp := handler.Handle(t.Context(), &Request{JSONRPC: jsonRPCVersion, Method: MethodApplyPolicies, ID: 1})
			body, err := json.Marshal(resp.Result)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			var fields map[string]any
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			got, err := json.Marshal(fields)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if want := "{" + tc.want + "}"; string(got) != want {
				t.Errorf("answer = %s, want %s", got, want)
			}
		})
	}
}
