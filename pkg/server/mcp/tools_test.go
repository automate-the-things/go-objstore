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

package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server/internal/metaerr"
)

// MockStorage implements common.Storage for testing
type MockStorage struct {
	objects  map[string][]byte
	metadata map[string]*common.Metadata
}

func NewMockStorage() *MockStorage {
	return &MockStorage{
		objects:  make(map[string][]byte),
		metadata: make(map[string]*common.Metadata),
	}
}

func (m *MockStorage) Configure(settings map[string]string, _ common.Credentials) error {
	return nil
}

func (m *MockStorage) Put(key string, data io.Reader) error {
	return m.PutWithContext(context.Background(), key, data)
}

func (m *MockStorage) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	content, err := readAll(data)
	if err != nil {
		return err
	}
	m.objects[key] = content
	m.metadata[key] = &common.Metadata{
		Size:         int64(len(content)),
		LastModified: time.Now(),
	}
	return nil
}

func (m *MockStorage) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	content, err := readAll(data)
	if err != nil {
		return err
	}
	m.objects[key] = content
	metadata.Size = int64(len(content))
	metadata.LastModified = time.Now()
	m.metadata[key] = metadata
	return nil
}

func (m *MockStorage) Get(key string) (io.ReadCloser, error) {
	return m.GetWithContext(context.Background(), key)
}

func (m *MockStorage) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	content, ok := m.objects[key]
	if !ok {
		return nil, fmt.Errorf("object not found")
	}
	return &mockReadCloser{strings.NewReader(string(content))}, nil
}

func (m *MockStorage) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	metadata, ok := m.metadata[key]
	if !ok {
		return nil, fmt.Errorf("object not found")
	}
	return metadata, nil
}

func (m *MockStorage) UpdateMetadata(ctx context.Context, key string, metadata *common.Metadata) error {
	if _, ok := m.objects[key]; !ok {
		return fmt.Errorf("object not found")
	}
	m.metadata[key] = metadata
	return nil
}

func (m *MockStorage) Delete(key string) error {
	return m.DeleteWithContext(context.Background(), key)
}

func (m *MockStorage) DeleteWithContext(ctx context.Context, key string) error {
	delete(m.objects, key)
	delete(m.metadata, key)
	return nil
}

func (m *MockStorage) Exists(ctx context.Context, key string) (bool, error) {
	_, ok := m.objects[key]
	return ok, nil
}

func (m *MockStorage) List(prefix string) ([]string, error) {
	return m.ListWithContext(context.Background(), prefix)
}

func (m *MockStorage) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	var keys []string
	for key := range m.objects {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

func (m *MockStorage) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	var objects []*common.ObjectInfo
	for key, content := range m.objects {
		if strings.HasPrefix(key, opts.Prefix) {
			meta := m.metadata[key]
			if meta == nil {
				meta = &common.Metadata{
					Size:         int64(len(content)),
					LastModified: time.Now(),
				}
			}
			objects = append(objects, &common.ObjectInfo{
				Key:      key,
				Metadata: meta,
			})
		}
	}

	return &common.ListResult{
		Objects:   objects,
		Truncated: false,
	}, nil
}

func (m *MockStorage) Archive(key string, destination common.Archiver) error {
	return nil
}

func (m *MockStorage) SetLifecyclePolicy(policy *common.LifecyclePolicy) error {
	return nil
}

func (m *MockStorage) GetLifecyclePolicy() *common.LifecyclePolicy {
	return nil
}

func (m *MockStorage) RunLifecycle(ctx context.Context) error {
	return nil
}

func (m *MockStorage) AddPolicy(policy common.LifecyclePolicy) error {
	return nil
}

func (m *MockStorage) RemovePolicy(id string) error {
	return nil
}

func (m *MockStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{}, nil
}

func readAll(data io.Reader) ([]byte, error) {
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := data.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}
	}
	return buf, nil
}

// ErrorMockStorage implements common.Storage but returns errors for testing
type ErrorMockStorage struct {
	putError      bool
	getError      bool
	deleteError   bool
	existsError   bool
	metadataError bool
	listError     bool
	readError     bool
}

func (m *ErrorMockStorage) Configure(settings map[string]string, _ common.Credentials) error {
	return nil
}

func (m *ErrorMockStorage) Put(key string, data io.Reader) error {
	if m.putError {
		return fmt.Errorf("storage error")
	}
	return nil
}

func (m *ErrorMockStorage) PutWithContext(ctx context.Context, key string, data io.Reader) error {
	if m.putError {
		return fmt.Errorf("storage error")
	}
	return nil
}

func (m *ErrorMockStorage) PutWithMetadata(ctx context.Context, key string, data io.Reader, metadata *common.Metadata) error {
	if m.putError {
		return fmt.Errorf("storage error")
	}
	return nil
}

func (m *ErrorMockStorage) Get(key string) (io.ReadCloser, error) {
	if m.getError {
		return nil, fmt.Errorf("storage error")
	}
	return nil, nil
}

func (m *ErrorMockStorage) GetWithContext(ctx context.Context, key string) (io.ReadCloser, error) {
	if m.getError {
		return nil, fmt.Errorf("storage error")
	}
	if m.readError {
		return &badReadCloser{}, nil
	}
	return nil, nil
}

func (m *ErrorMockStorage) GetMetadata(ctx context.Context, key string) (*common.Metadata, error) {
	if m.metadataError {
		return nil, fmt.Errorf("storage error")
	}
	return nil, nil
}

func (m *ErrorMockStorage) UpdateMetadata(ctx context.Context, key string, metadata *common.Metadata) error {
	return nil
}

func (m *ErrorMockStorage) Delete(key string) error {
	if m.deleteError {
		return fmt.Errorf("storage error")
	}
	return nil
}

func (m *ErrorMockStorage) DeleteWithContext(ctx context.Context, key string) error {
	if m.deleteError {
		return fmt.Errorf("storage error")
	}
	return nil
}

func (m *ErrorMockStorage) Exists(ctx context.Context, key string) (bool, error) {
	if m.existsError {
		return false, fmt.Errorf("storage error")
	}
	return false, nil
}

func (m *ErrorMockStorage) List(prefix string) ([]string, error) {
	return nil, nil
}

func (m *ErrorMockStorage) ListWithContext(ctx context.Context, prefix string) ([]string, error) {
	return nil, nil
}

func (m *ErrorMockStorage) ListWithOptions(ctx context.Context, opts *common.ListOptions) (*common.ListResult, error) {
	if m.listError {
		return nil, fmt.Errorf("storage error")
	}
	return &common.ListResult{}, nil
}

func (m *ErrorMockStorage) Archive(key string, destination common.Archiver) error {
	return nil
}

func (m *ErrorMockStorage) SetLifecyclePolicy(policy *common.LifecyclePolicy) error {
	return nil
}

func (m *ErrorMockStorage) GetLifecyclePolicy() *common.LifecyclePolicy {
	return nil
}

func (m *ErrorMockStorage) RunLifecycle(ctx context.Context) error {
	return nil
}

func (m *ErrorMockStorage) AddPolicy(policy common.LifecyclePolicy) error {
	return nil
}

func (m *ErrorMockStorage) RemovePolicy(id string) error {
	return nil
}

func (m *ErrorMockStorage) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{}, nil
}

func TestToolRegistry(t *testing.T) {
	registry := NewToolRegistry()
	registry.RegisterDefaultTools()

	tools := registry.ListTools()
	if len(tools) != 19 {
		t.Errorf("expected 19 tools, got %d", len(tools))
	}

	expectedTools := []string{
		"objstore_put",
		"objstore_get",
		"objstore_delete",
		"objstore_list",
		"objstore_exists",
		"objstore_get_metadata",
		"objstore_update_metadata",
		"objstore_health",
		"objstore_archive",
		"objstore_add_policy",
		"objstore_remove_policy",
		"objstore_get_policies",
		"objstore_apply_policies",
		"objstore_add_replication_policy",
		"objstore_remove_replication_policy",
		"objstore_list_replication_policies",
		"objstore_get_replication_policy",
		"objstore_trigger_replication",
	}

	for _, expectedTool := range expectedTools {
		tool, ok := registry.GetTool(expectedTool)
		if !ok {
			t.Errorf("tool %s not found", expectedTool)
		}
		if tool.Name != expectedTool {
			t.Errorf("expected tool name %s, got %s", expectedTool, tool.Name)
		}
		if tool.Description == "" {
			t.Errorf("tool %s has no description", expectedTool)
		}
		if tool.InputSchema == nil {
			t.Errorf("tool %s has no input schema", expectedTool)
		}
	}
}

func TestToolRegistry_GetTool(t *testing.T) {
	registry := NewToolRegistry()
	registry.RegisterDefaultTools()

	// Test getting existing tool
	tool, ok := registry.GetTool("objstore_put")
	if !ok {
		t.Error("expected to find objstore_put")
	}
	if tool.Name != "objstore_put" {
		t.Errorf("expected tool name objstore_put, got %s", tool.Name)
	}

	// Test getting non-existent tool
	_, ok = registry.GetTool("nonexistent")
	if ok {
		t.Error("expected not to find nonexistent tool")
	}
}

func TestToolExecutor_ExecutePut(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	tests := []struct {
		name      string
		args      map[string]any
		wantError bool
	}{
		{
			name: "valid put",
			args: map[string]any{
				"key":  "test/file.txt",
				"data": "aGVsbG8gd29ybGQ=", // base64("hello world")
			},
			wantError: false,
		},
		{
			name: "put with metadata",
			args: map[string]any{
				"key":  "test/file2.txt",
				"data": "aGVsbG8gd29ybGQ=", // base64("hello world")
				"metadata": map[string]any{
					"content_type": "text/plain",
					"custom": map[string]any{
						"author": "test",
					},
				},
			},
			wantError: false,
		},
		{
			name: "missing key",
			args: map[string]any{
				"data": "aGVsbG8gd29ybGQ=", // base64("hello world")
			},
			wantError: true,
		},
		{
			name: "missing data",
			args: map[string]any{
				"key": "test/file.txt",
			},
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := executor.Execute(context.Background(), "objstore_put", tt.args)
			if tt.wantError {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			var resultMap map[string]any
			if err := json.Unmarshal([]byte(result), &resultMap); err != nil {
				t.Errorf("failed to parse result: %v", err)
			}
			if !resultMap["success"].(bool) {
				t.Error("expected success to be true")
			}
		})
	}
}

// TestToolExecutor_BinaryRoundTrip pins the MCP data encoding contract:
// object data is base64-encoded in both directions, so arbitrary binary
// payloads survive a put/get round trip byte-for-byte.
func TestToolExecutor_BinaryRoundTrip(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)
	ctx := context.Background()

	payload := []byte{0x00, 0x01, 0xff, 0xfe, 0x80, 'h', 'i', 0x00}

	putResult, err := executor.Execute(ctx, "objstore_put", map[string]any{
		"key":  "bin/blob",
		"data": base64.StdEncoding.EncodeToString(payload),
	})
	if err != nil {
		t.Fatalf("put: %v", err)
	}

	var putMap map[string]any
	if err := json.Unmarshal([]byte(putResult), &putMap); err != nil {
		t.Fatalf("parse put result: %v", err)
	}
	if got := putMap["size"].(float64); int(got) != len(payload) {
		t.Errorf("put size = %v, want %d (decoded byte count)", got, len(payload))
	}

	getResult, err := executor.Execute(ctx, "objstore_get", map[string]any{"key": "bin/blob"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	var getMap map[string]any
	if err := json.Unmarshal([]byte(getResult), &getMap); err != nil {
		t.Fatalf("parse get result: %v", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(getMap["data"].(string))
	if err != nil {
		t.Fatalf("get data is not valid base64: %v", err)
	}
	if string(decoded) != string(payload) {
		t.Errorf("round trip mismatch: got %x, want %x", decoded, payload)
	}
}

// TestToolExecutor_PutRejectsInvalidBase64 verifies non-base64 data is
// rejected instead of being stored corrupted.
func TestToolExecutor_PutRejectsInvalidBase64(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "objstore_put", map[string]any{
		"key":  "k",
		"data": "this is not base64!!!",
	})
	if err == nil {
		t.Fatal("expected error for invalid base64 data")
	}
	if !strings.Contains(err.Error(), "base64") {
		t.Errorf("error should mention base64, got: %v", err)
	}
}

func TestToolExecutor_ExecuteGet(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	// Put some test data
	storage.PutWithContext(context.Background(), "test/file.txt", strings.NewReader("hello world"))

	tests := []struct {
		name      string
		args      map[string]any
		wantError bool
	}{
		{
			name: "valid get",
			args: map[string]any{
				"key": "test/file.txt",
			},
			wantError: false,
		},
		{
			name: "missing key",
			args: map[string]any{
				"key": "nonexistent.txt",
			},
			wantError: true,
		},
		{
			name:      "no key parameter",
			args:      map[string]any{},
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := executor.Execute(context.Background(), "objstore_get", tt.args)
			if tt.wantError {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			var resultMap map[string]any
			if err := json.Unmarshal([]byte(result), &resultMap); err != nil {
				t.Errorf("failed to parse result: %v", err)
			}
			if !resultMap["success"].(bool) {
				t.Error("expected success to be true")
			}
			decoded, decErr := base64.StdEncoding.DecodeString(resultMap["data"].(string))
			if decErr != nil {
				t.Errorf("data is not valid base64: %v", decErr)
			} else if string(decoded) != "hello world" {
				t.Errorf("expected data 'hello world', got '%s'", decoded)
			}
		})
	}
}

func TestToolExecutor_ExecuteDelete(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	// Put some test data
	storage.PutWithContext(context.Background(), "test/file.txt", strings.NewReader("hello world"))

	tests := []struct {
		name      string
		args      map[string]any
		wantError bool
	}{
		{
			name: "valid delete",
			args: map[string]any{
				"key": "test/file.txt",
			},
			wantError: false,
		},
		{
			name:      "no key parameter",
			args:      map[string]any{},
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := executor.Execute(context.Background(), "objstore_delete", tt.args)
			if tt.wantError {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			var resultMap map[string]any
			if err := json.Unmarshal([]byte(result), &resultMap); err != nil {
				t.Errorf("failed to parse result: %v", err)
			}
			if !resultMap["success"].(bool) {
				t.Error("expected success to be true")
			}

			// Verify object is deleted
			exists, _ := storage.Exists(context.Background(), tt.args["key"].(string))
			if exists {
				t.Error("expected object to be deleted")
			}
		})
	}
}

func TestToolExecutor_ExecuteList(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	// Put some test data
	storage.PutWithContext(context.Background(), "test/file1.txt", strings.NewReader("data1"))
	storage.PutWithContext(context.Background(), "test/file2.txt", strings.NewReader("data2"))
	storage.PutWithContext(context.Background(), "other/file3.txt", strings.NewReader("data3"))

	tests := []struct {
		name          string
		args          map[string]any
		expectedCount int
		wantError     bool
	}{
		{
			name: "list with prefix",
			args: map[string]any{
				"prefix": "test/",
			},
			expectedCount: 2,
			wantError:     false,
		},
		{
			name:          "list all",
			args:          map[string]any{},
			expectedCount: 3,
			wantError:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := executor.Execute(context.Background(), "objstore_list", tt.args)
			if tt.wantError {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			var resultMap map[string]any
			if err := json.Unmarshal([]byte(result), &resultMap); err != nil {
				t.Errorf("failed to parse result: %v", err)
			}
			if !resultMap["success"].(bool) {
				t.Error("expected success to be true")
			}

			count := int(resultMap["count"].(float64))
			if count != tt.expectedCount {
				t.Errorf("expected %d objects, got %d", tt.expectedCount, count)
			}
		})
	}
}

func TestToolExecutor_ExecuteExists(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	// Put some test data
	storage.PutWithContext(context.Background(), "test/file.txt", strings.NewReader("hello world"))

	tests := []struct {
		name           string
		args           map[string]any
		expectedExists bool
		wantError      bool
	}{
		{
			name: "existing object",
			args: map[string]any{
				"key": "test/file.txt",
			},
			expectedExists: true,
			wantError:      false,
		},
		{
			name: "non-existing object",
			args: map[string]any{
				"key": "nonexistent.txt",
			},
			expectedExists: false,
			wantError:      false,
		},
		{
			name:      "no key parameter",
			args:      map[string]any{},
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := executor.Execute(context.Background(), "objstore_exists", tt.args)
			if tt.wantError {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			var resultMap map[string]any
			if err := json.Unmarshal([]byte(result), &resultMap); err != nil {
				t.Errorf("failed to parse result: %v", err)
			}
			if !resultMap["success"].(bool) {
				t.Error("expected success to be true")
			}
			if resultMap["exists"].(bool) != tt.expectedExists {
				t.Errorf("expected exists=%v, got %v", tt.expectedExists, resultMap["exists"])
			}
		})
	}
}

func TestToolExecutor_ExecuteGetMetadata(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	// Put some test data with metadata
	metadata := &common.Metadata{
		ContentType: "text/plain",
		Custom: map[string]string{
			"author": "test",
		},
	}
	storage.PutWithMetadata(context.Background(), "test/file.txt", strings.NewReader("hello world"), metadata)

	tests := []struct {
		name      string
		args      map[string]any
		wantError bool
	}{
		{
			name: "valid get metadata",
			args: map[string]any{
				"key": "test/file.txt",
			},
			wantError: false,
		},
		{
			name: "non-existing object",
			args: map[string]any{
				"key": "nonexistent.txt",
			},
			wantError: true,
		},
		{
			name:      "no key parameter",
			args:      map[string]any{},
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := executor.Execute(context.Background(), "objstore_get_metadata", tt.args)
			if tt.wantError {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			var resultMap map[string]any
			if err := json.Unmarshal([]byte(result), &resultMap); err != nil {
				t.Errorf("failed to parse result: %v", err)
			}
			if !resultMap["success"].(bool) {
				t.Error("expected success to be true")
			}
			if resultMap["content_type"].(string) != "text/plain" {
				t.Errorf("expected content_type 'text/plain', got '%s'", resultMap["content_type"])
			}
		})
	}
}

func TestToolExecutor_UnknownTool(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "unknown_tool", map[string]any{})
	if err == nil {
		t.Error("expected error for unknown tool")
	}
	if !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("expected 'unknown tool' error, got: %v", err)
	}
}

func TestToolExecutor_StorageErrorOnPut(t *testing.T) {
	storage := &ErrorMockStorage{
		putError: true,
	}
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "objstore_put", map[string]any{
		"key":  "test.txt",
		"data": "aGVsbG8=", // base64("hello")
	})
	if err == nil {
		t.Error("expected error when storage put fails")
	}
	// Error is propagated from storage - just verify we got an error
	if err.Error() != "storage error" {
		t.Errorf("expected storage error to be propagated, got: %v", err)
	}
}

func TestToolExecutor_StorageErrorOnGet(t *testing.T) {
	storage := &ErrorMockStorage{
		getError: true,
	}
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "objstore_get", map[string]any{
		"key": "test.txt",
	})
	if err == nil {
		t.Error("expected error when storage get fails")
	}
	// Error is propagated from storage - just verify we got an error
	if err.Error() != "storage error" {
		t.Errorf("expected storage error to be propagated, got: %v", err)
	}
}

func TestToolExecutor_GetWithReadError(t *testing.T) {
	storage := &ErrorMockStorage{
		readError: true,
	}
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "objstore_get", map[string]any{
		"key": "test.txt",
	})
	if err == nil {
		t.Error("expected error when read fails")
	}
	// Error is propagated from storage - just verify we got an error
	if err.Error() != "read error" {
		t.Errorf("expected read error to be propagated, got: %v", err)
	}
}

func TestToolExecutor_StorageErrorOnDelete(t *testing.T) {
	storage := &ErrorMockStorage{
		deleteError: true,
	}
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "objstore_delete", map[string]any{
		"key": "test.txt",
	})
	if err == nil {
		t.Error("expected error when storage delete fails")
	}
	// Error is propagated from storage - just verify we got an error
	if err.Error() != "storage error" {
		t.Errorf("expected storage error to be propagated, got: %v", err)
	}
}

func TestToolExecutor_StorageErrorOnExists(t *testing.T) {
	storage := &ErrorMockStorage{
		existsError: true,
	}
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "objstore_exists", map[string]any{
		"key": "test.txt",
	})
	if err == nil {
		t.Error("expected error when storage exists fails")
	}
	// Error is propagated from storage - just verify we got an error
	if err.Error() != "storage error" {
		t.Errorf("expected storage error to be propagated, got: %v", err)
	}
}

func TestToolExecutor_StorageErrorOnGetMetadata(t *testing.T) {
	storage := &ErrorMockStorage{
		metadataError: true,
	}
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "objstore_get_metadata", map[string]any{
		"key": "test.txt",
	})
	if err == nil {
		t.Error("expected error when storage metadata fails")
	}
	// Error is propagated from storage - just verify we got an error
	if err.Error() != "storage error" {
		t.Errorf("expected storage error to be propagated, got: %v", err)
	}
}

func TestToolExecutor_StorageErrorOnList(t *testing.T) {
	storage := &ErrorMockStorage{
		listError: true,
	}
	executor := createTestToolExecutor(t, storage)

	_, err := executor.Execute(context.Background(), "objstore_list", map[string]any{
		"prefix": "test/",
	})
	if err == nil {
		t.Error("expected error when storage list fails")
	}
	// Error is propagated from storage - just verify we got an error
	if err.Error() != "storage error" {
		t.Errorf("expected storage error to be propagated, got: %v", err)
	}
}

func TestToolExecutor_ExecuteUpdateMetadata(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	// First put an object
	_, err := executor.Execute(context.Background(), "objstore_put", map[string]any{
		"key":  "test-key",
		"data": "dGVzdCBkYXRh", // base64("test data")
	})
	if err != nil {
		t.Fatalf("failed to put object: %v", err)
	}

	tests := []struct {
		name      string
		args      map[string]any
		wantError bool
	}{
		{
			name: "successful metadata update",
			args: map[string]any{
				"key": "test-key",
				"metadata": map[string]any{
					"content_type":     "application/json",
					"content_encoding": "gzip",
					"custom": map[string]string{
						"author": "test",
					},
				},
			},
			wantError: false,
		},
		{
			name: "missing key",
			args: map[string]any{
				"metadata": map[string]any{
					"content_type": "text/plain",
				},
			},
			wantError: true,
		},
		{
			name: "invalid key type",
			args: map[string]any{
				"key":      123,
				"metadata": map[string]any{},
			},
			wantError: true,
		},
		{
			name: "missing metadata",
			args: map[string]any{
				"key": "test-key",
			},
			wantError: true,
		},
		{
			name: "custom metadata with mixed types",
			args: map[string]any{
				"key": "test-key",
				"metadata": map[string]any{
					"custom": map[string]any{
						"string_val": "valid",
						"int_val":    123,
						"bool_val":   true,
					},
				},
			},
			wantError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := executor.Execute(context.Background(), "objstore_update_metadata", tt.args)
			if tt.wantError {
				if err == nil {
					t.Error("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			var resultMap map[string]any
			if err := json.Unmarshal([]byte(result), &resultMap); err != nil {
				t.Errorf("failed to parse result: %v", err)
			}
			if !resultMap["success"].(bool) {
				t.Error("expected success to be true")
			}
		})
	}
}

func TestToolExecutor_ExecuteHealth(t *testing.T) {
	storage := NewMockStorage()
	executor := createTestToolExecutor(t, storage)

	result, err := executor.Execute(context.Background(), "objstore_health", map[string]any{})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}

	var resultMap map[string]any
	if err := json.Unmarshal([]byte(result), &resultMap); err != nil {
		t.Errorf("failed to parse result: %v", err)
	}

	if status, ok := resultMap["status"]; !ok || status != "healthy" {
		t.Error("expected status to be 'healthy'")
	}

	if version, ok := resultMap["version"]; !ok || version == "" {
		t.Error("expected version to be present")
	}
}

// TestDirectoryIsNotFound checks that the metadata tool answers a key that
// names only the directory of nested keys as absent.
func TestDirectoryIsNotFound(t *testing.T) {
	storage := storageWithoutMetadata(t)
	if err := storage.Put("photos/a.jpg", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	executor := createTestToolExecutor(t, storage)

	_, err := executor.executeGetMetadata(context.Background(), map[string]any{"key": "photos"})
	if !errors.Is(err, common.ErrMetadataNotFound) {
		t.Errorf("metadata of a directory: error %v, want %v", err, common.ErrMetadataNotFound)
	}
}

// nilMetadata is a storage that answers every metadata read with nil and no
// error.
type nilMetadata struct {
	common.Storage
}

func (nilMetadata) GetMetadata(context.Context, string) (*common.Metadata, error) {
	return nil, nil
}

// TestNilMetadataIsNotAbsent checks that nil metadata of a stored object is an
// internal error, and that an object that is not stored is still absent.
func TestNilMetadataIsNotAbsent(t *testing.T) {
	executor := createTestToolExecutor(t, nilMetadata{storageWithoutMetadata(t)})

	for key, want := range map[string]error{
		"obj.bin": metaerr.ErrObjectMetadataMissing,
		"absent":  common.ErrMetadataNotFound,
	} {
		t.Run(key, func(t *testing.T) {
			_, err := executor.executeGetMetadata(context.Background(), map[string]any{"key": key})
			if !errors.Is(err, want) {
				t.Errorf("error %v, want %v", err, want)
			}
		})
	}
}

// unreadableData is a storage that reads the metadata of an object and fails
// with err when it opens the data.
type unreadableData struct {
	common.Storage
	err error
}

func (s unreadableData) GetWithContext(context.Context, string) (io.ReadCloser, error) {
	return nil, s.err
}

// dataReadCases are data reads that fail. A stored object is reported as absent
// only when it is gone, also when the backend does not find the metadata as it
// opens the data.
var dataReadCases = map[string]struct {
	gone      bool
	existsErr bool
	err       error
	want      error
}{
	"object stored": {err: common.ErrMetadataNotFound, want: metaerr.ErrObjectMetadataMissing},
	"no answer":     {existsErr: true, err: common.ErrMetadataNotFound, want: errExistsQuestion},
	"object gone":   {gone: true, err: common.ErrMetadataNotFound, want: common.ErrMetadataNotFound},
	"key not found": {gone: true, err: common.ErrKeyNotFound, want: common.ErrKeyNotFound},
}

// objectGone is a storage that no longer holds an object whose metadata it
// still reads.
type objectGone struct {
	common.Storage
}

func (objectGone) Exists(context.Context, string) (bool, error) {
	return false, nil
}

// dataReadStorage returns a storage that holds obj.bin and fails to open its
// data as the case says.
func dataReadStorage(t *testing.T, gone, existsErr bool, err error) common.Storage {
	t.Helper()
	var storage common.Storage = NewMockStorage()
	if putErr := storage.PutWithContext(context.Background(), "obj.bin", strings.NewReader("data")); putErr != nil {
		t.Fatalf("put: %v", putErr)
	}
	if gone {
		storage = objectGone{storage}
	}
	if existsErr {
		storage = existsFails{storage}
	}
	return unreadableData{storage, err}
}

// TestExecuteGet_DataReadWithoutMetadata checks the get tool on the cases of
// dataReadCases.
func TestExecuteGet_DataReadWithoutMetadata(t *testing.T) {
	for name, tc := range dataReadCases {
		t.Run(name, func(t *testing.T) {
			executor := createTestToolExecutor(t, dataReadStorage(t, tc.gone, tc.existsErr, tc.err))
			_, err := executor.executeGet(context.Background(), map[string]any{"key": "obj.bin"})
			if !errors.Is(err, tc.want) {
				t.Errorf("error %v, want %v", err, tc.want)
			}
		})
	}
}
