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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	objstorepb "github.com/jeremyhahn/go-objstore/api/proto"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

func TestMapError_Various(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode codes.Code
	}{
		{
			name:     "key not found sentinel",
			err:      common.ErrKeyNotFound,
			wantCode: codes.NotFound,
		},
		{
			name:     "already exists sentinel",
			err:      common.ErrAlreadyExists,
			wantCode: codes.AlreadyExists,
		},
		{
			name:     "permission denied sentinel",
			err:      common.ErrPermissionDenied,
			wantCode: codes.PermissionDenied,
		},
		{
			name:     "invalid argument sentinel",
			err:      common.ErrInvalidArgument,
			wantCode: codes.InvalidArgument,
		},
		{
			name:     "context deadline exceeded",
			err:      context.DeadlineExceeded,
			wantCode: codes.DeadlineExceeded,
		},
		{
			name:     "context canceled",
			err:      context.Canceled,
			wantCode: codes.Canceled,
		},
		// Bare strings no longer classify: producers must wrap sentinels.
		{
			name:     "string only not found",
			err:      errors.New("not found"),
			wantCode: codes.Internal,
		},
		{
			name:     "unknown error",
			err:      errors.New("some random error"),
			wantCode: codes.Internal,
		},
		// Wrapped sentinel cases — the production scenario that was previously broken.
		// Backends use fmt.Errorf("%w: %s", common.ErrKeyNotFound, key), producing a
		// message like "key not found: mykey" that never matched the old exact-string
		// switch, causing these to fall through to codes.Internal.
		{
			name:     "wrapped ErrKeyNotFound",
			err:      fmt.Errorf("%w: %s", common.ErrKeyNotFound, "mykey"),
			wantCode: codes.NotFound,
		},
		{
			name:     "wrapped ErrMetadataNotFound",
			err:      fmt.Errorf("%w: %s", common.ErrMetadataNotFound, "mykey"),
			wantCode: codes.NotFound,
		},
		{
			name:     "wrapped ErrPolicyNotFound",
			err:      fmt.Errorf("%w: %s", common.ErrPolicyNotFound, "pol-1"),
			wantCode: codes.NotFound,
		},
		{
			name:     "context.Canceled sentinel",
			err:      context.Canceled,
			wantCode: codes.Canceled,
		},
		{
			name:     "context.DeadlineExceeded sentinel",
			err:      context.DeadlineExceeded,
			wantCode: codes.DeadlineExceeded,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grpcErr := mapError(tt.err)
			st, ok := status.FromError(grpcErr)
			if !ok {
				t.Fatal("Expected gRPC status error")
			}

			if st.Code() != tt.wantCode {
				t.Errorf("Expected code %v, got %v", tt.wantCode, st.Code())
			}
		})
	}
}

func TestMapError_Nil(t *testing.T) {
	err := mapError(nil)
	if err != nil {
		t.Errorf("Expected nil for nil input, got %v", err)
	}
}

func TestGet_Streaming(t *testing.T) {
	_, client, cleanup := setupTestServer(t, WithChunkSize(4)) // Small chunk size for testing
	defer cleanup()

	ctx := context.Background()

	// Put a larger object
	data := []byte("this is a longer test data string for streaming")
	putReq := &objstorepb.PutRequest{
		Key:  "large-object",
		Data: data,
	}

	_, err := client.Put(ctx, putReq)
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	// Get the object with streaming
	getReq := &objstorepb.GetRequest{
		Key: "large-object",
	}

	stream, err := client.Get(ctx, getReq)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}

	var receivedData []byte
	var hasMetadata bool

	for {
		resp, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Stream receive failed: %v", err)
		}

		if resp.Metadata != nil {
			hasMetadata = true
		}

		receivedData = append(receivedData, resp.Data...)
	}

	if !hasMetadata {
		t.Error("Expected metadata in first response")
	}

	if string(receivedData) != string(data) {
		t.Errorf("Data mismatch: expected %s, got %s", string(data), string(receivedData))
	}
}

func TestGet_ContextCancellation(t *testing.T) {
	storage := newMockStorage()
	server, err := newTestServer(t, storage, WithAddress("127.0.0.1:0"))
	if err != nil {
		t.Fatalf("Failed to create server: %v", err)
	}

	go server.Start()
	time.Sleep(100 * time.Millisecond)
	defer server.Stop()

	conn, err := grpc.Dial(
		server.GetAddress(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("Failed to dial: %v", err)
	}
	defer conn.Close()

	client := objstorepb.NewObjectStoreClient(conn)

	// Put an object
	ctx := context.Background()
	putReq := &objstorepb.PutRequest{
		Key:  "test-key",
		Data: []byte("test-data"),
	}
	_, err = client.Put(ctx, putReq)
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	// Get with cancelled context
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	getReq := &objstorepb.GetRequest{
		Key: "test-key",
	}

	stream, err := client.Get(cancelCtx, getReq)
	if err == nil {
		_, err = stream.Recv()
	}

	if err == nil {
		t.Error("Expected error for cancelled context")
	}
}

func TestDelete_NotFound(t *testing.T) {
	_, client, cleanup := setupTestServer(t)
	defer cleanup()

	ctx := context.Background()

	delReq := &objstorepb.DeleteRequest{
		Key: "non-existent-key",
	}

	_, err := client.Delete(ctx, delReq)
	if err == nil {
		t.Error("Expected error for deleting non-existent key")
	}

	st, ok := status.FromError(err)
	if ok && st.Code() != codes.NotFound {
		t.Errorf("Expected NotFound error, got %v", st.Code())
	}
}

func TestList_Empty(t *testing.T) {
	_, client, cleanup := setupTestServer(t)
	defer cleanup()

	ctx := context.Background()

	listReq := &objstorepb.ListRequest{
		Prefix: "non-existent/",
	}

	listResp, err := client.List(ctx, listReq)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}

	if len(listResp.Objects) != 0 {
		t.Errorf("Expected 0 objects, got %d", len(listResp.Objects))
	}
}

func TestList_WithOptions(t *testing.T) {
	_, client, cleanup := setupTestServer(t)
	defer cleanup()

	ctx := context.Background()

	// Put some objects
	for i := 0; i < 5; i++ {
		putReq := &objstorepb.PutRequest{
			Key:  "obj" + string(rune('0'+i)),
			Data: []byte("data"),
		}
		_, err := client.Put(ctx, putReq)
		if err != nil {
			t.Fatalf("Put failed: %v", err)
		}
	}

	// List with max results
	listReq := &objstorepb.ListRequest{
		MaxResults: 3,
	}

	listResp, err := client.List(ctx, listReq)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}

	if len(listResp.Objects) == 0 {
		t.Error("Expected some objects")
	}
}

func TestUpdateMetadata_NotFound(t *testing.T) {
	_, client, cleanup := setupTestServer(t)
	defer cleanup()

	ctx := context.Background()

	updateReq := &objstorepb.UpdateMetadataRequest{
		Key: "non-existent-key",
		Metadata: &objstorepb.Metadata{
			ContentType: "text/plain",
		},
	}

	_, err := client.UpdateMetadata(ctx, updateReq)
	if err == nil {
		t.Error("Expected error for updating non-existent key")
	}
}

func TestGetMetadata_NotFound(t *testing.T) {
	_, client, cleanup := setupTestServer(t)
	defer cleanup()

	ctx := context.Background()

	metaReq := &objstorepb.GetMetadataRequest{
		Key: "non-existent-key",
	}

	_, err := client.GetMetadata(ctx, metaReq)
	if err == nil {
		t.Error("Expected error for non-existent key")
	}
}

func TestPutWithMetadata(t *testing.T) {
	_, client, cleanup := setupTestServer(t)
	defer cleanup()

	ctx := context.Background()

	putReq := &objstorepb.PutRequest{
		Key:  "test-key",
		Data: []byte("test-data"),
		Metadata: &objstorepb.Metadata{
			ContentType:     "application/json",
			ContentEncoding: "gzip",
			Custom: map[string]string{
				"author": "test",
			},
		},
	}

	putResp, err := client.Put(ctx, putReq)
	if err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	if !putResp.Success {
		t.Error("Put should be successful")
	}

	// Verify metadata was stored
	metaReq := &objstorepb.GetMetadataRequest{
		Key: "test-key",
	}

	metaResp, err := client.GetMetadata(ctx, metaReq)
	if err != nil {
		t.Fatalf("GetMetadata failed: %v", err)
	}

	if metaResp.Metadata.ContentType != "application/json" {
		t.Errorf("ContentType mismatch")
	}

	if metaResp.Metadata.Custom["author"] != "test" {
		t.Errorf("Custom metadata mismatch")
	}
}

func TestServerOptions_DisableAll(t *testing.T) {
	storage := newMockStorage()

	initTestFacade(t, storage)
	server, err := NewServer(
		WithAddress("127.0.0.1:0"),
		WithLogging(false),
		WithMetrics(false),
		WithHealthCheck(false),
		WithReflection(false),
	)
	if err != nil {
		t.Fatalf("Failed to create server: %v", err)
	}

	if server.opts.EnableLogging {
		t.Error("Logging should be disabled")
	}

	if server.opts.EnableMetrics {
		t.Error("Metrics should be disabled")
	}

	if server.opts.EnableHealthCheck {
		t.Error("HealthCheck should be disabled")
	}

	if server.opts.EnableReflection {
		t.Error("Reflection should be disabled")
	}
}

func TestProtoToMetadata_NilLastModified(t *testing.T) {
	protoMeta := &objstorepb.Metadata{
		ContentType:  "text/plain",
		Size:         100,
		LastModified: nil,
	}

	meta := protoToMetadata(protoMeta)

	if meta == nil {
		t.Fatal("Metadata should not be nil")
	}

	if meta.ContentType != "text/plain" {
		t.Error("ContentType mismatch")
	}

	if meta.Size != 100 {
		t.Error("Size mismatch")
	}
}

func TestServer_GetAddress_BeforeStart(t *testing.T) {
	storage := newMockStorage()

	server, err := newTestServer(t, storage, WithAddress(":12345"))
	if err != nil {
		t.Fatalf("Failed to create server: %v", err)
	}

	addr := server.GetAddress()
	if addr != ":12345" {
		t.Errorf("Expected :12345, got %s", addr)
	}
}

func TestServer_ForceStop(t *testing.T) {
	storage := newMockStorage()

	server, err := newTestServer(t, storage, WithAddress("127.0.0.1:0"))
	if err != nil {
		t.Fatalf("Failed to create server: %v", err)
	}

	go server.Start()
	time.Sleep(100 * time.Millisecond)

	// Force stop
	server.ForceStop()

	// Should not panic
}

func TestBytesReader_EmptyData(t *testing.T) {
	reader := &bytesReader{data: []byte{}}

	buf := make([]byte, 10)
	n, err := reader.Read(buf)

	if err != io.EOF {
		t.Errorf("Expected EOF, got %v", err)
	}

	if n != 0 {
		t.Errorf("Expected 0 bytes read, got %d", n)
	}
}

func TestMetadataToProto_AllFields(t *testing.T) {
	now := time.Now()
	meta := &common.Metadata{
		ContentType:     "application/json",
		ContentEncoding: "gzip",
		Size:            12345,
		LastModified:    now,
		ETag:            "test-etag",
		Custom: map[string]string{
			"key1": "value1",
			"key2": "value2",
		},
	}

	protoMeta := metadataToProto(meta)

	if protoMeta.ContentType != meta.ContentType {
		t.Error("ContentType mismatch")
	}

	if protoMeta.ContentEncoding != meta.ContentEncoding {
		t.Error("ContentEncoding mismatch")
	}

	if protoMeta.Size != meta.Size {
		t.Error("Size mismatch")
	}

	if protoMeta.Etag != meta.ETag {
		t.Error("ETag mismatch")
	}

	if len(protoMeta.Custom) != len(meta.Custom) {
		t.Error("Custom metadata length mismatch")
	}

	if protoMeta.Custom["key1"] != "value1" {
		t.Error("Custom metadata value mismatch")
	}
}

// TestDirectoryIsNotFound checks that a key that names only the directory of
// nested keys is answered as absent.
func TestDirectoryIsNotFound(t *testing.T) {
	storage := storageWithoutMetadata(t)
	if err := storage.Put("photos/a.jpg", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	srv, err := newTestServer(t, storage)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx := context.Background()

	getErr := srv.Get(&objstorepb.GetRequest{Key: "photos"}, &mockGetStream{ctx: ctx})
	if got := status.Code(getErr); got != codes.NotFound {
		t.Errorf("Get: code %v (%v), want %v", got, getErr, codes.NotFound)
	}
	_, metadataErr := srv.GetMetadata(ctx, &objstorepb.GetMetadataRequest{Key: "photos"})
	if got := status.Code(metadataErr); got != codes.NotFound {
		t.Errorf("GetMetadata: code %v (%v), want %v", got, metadataErr, codes.NotFound)
	}
}

// readAllEncrypter is an at-rest encrypter, and the factory of itself, that
// reads its whole input and keeps the bytes as they are.
type readAllEncrypter struct{}

func (e readAllEncrypter) GetEncrypter(string) (common.Encrypter, error) { return e, nil }
func (readAllEncrypter) DefaultKeyID() string                            { return "key" }
func (readAllEncrypter) Close() error                                    { return nil }
func (readAllEncrypter) Algorithm() string                               { return "none" }
func (readAllEncrypter) KeyID() string                                   { return "key" }

func (e readAllEncrypter) Encrypt(ctx context.Context, plaintext io.Reader) (io.ReadCloser, error) {
	return e.Decrypt(ctx, plaintext)
}

func (readAllEncrypter) Decrypt(_ context.Context, ciphertext io.Reader) (io.ReadCloser, error) {
	data, err := io.ReadAll(ciphertext)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// TestEncryptedDirectoryIsNotFound checks that a store with at-rest encryption
// answers a key that names only the directory of nested keys as absent.
func TestEncryptedDirectoryIsNotFound(t *testing.T) {
	storage := storageWithoutMetadata(t)
	storage.(*local.Local).SetAtRestEncrypterFactory(readAllEncrypter{})
	if err := storage.Put("photos/a.jpg", strings.NewReader("data")); err != nil {
		t.Fatalf("put: %v", err)
	}
	srv, err := newTestServer(t, storage)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	getErr := srv.Get(&objstorepb.GetRequest{Key: "photos"}, &mockGetStream{ctx: context.Background()})
	if got := status.Code(getErr); got != codes.NotFound {
		t.Errorf("Get: code %v (%v), want %v", got, getErr, codes.NotFound)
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
	srv, err := newTestServer(t, nilMetadata{storageWithoutMetadata(t)})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ctx := context.Background()

	for key, want := range map[string]codes.Code{"obj.bin": codes.Internal, "absent": codes.NotFound} {
		getErr := srv.Get(&objstorepb.GetRequest{Key: key}, &mockGetStream{ctx: ctx})
		if got := status.Code(getErr); got != want {
			t.Errorf("Get %s: code %v (%v), want %v", key, got, getErr, want)
		}
		_, metadataErr := srv.GetMetadata(ctx, &objstorepb.GetMetadataRequest{Key: key})
		if got := status.Code(metadataErr); got != want {
			t.Errorf("GetMetadata %s: code %v (%v), want %v", key, got, metadataErr, want)
		}
	}
}
