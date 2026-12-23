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

//go:build gcpstorage

package gcs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sort"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"cloud.google.com/go/storage"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
)

// Test error variables
var (
	errReadError            = errors.New("read error")
	errDelErr               = errors.New("del err")
	errAttrsError           = errors.New("attrs error")
	errObjectNotExist       = storage.ErrObjectNotExist
	errCloseError           = errors.New("close error")
	errWriteError           = errors.New("write error")
	errClientCreationFailed = errors.New("client creation failed")
	errPutFailed            = errors.New("put failed")
)

func TestGCS_AddPolicy_Success(t *testing.T) {
	mockBucket := &mockGCSBucket{
		objects: make(map[string][]byte),
	}
	g := &GCS{
		client: &mockGCSClient{bucket: mockBucket},
		bucket: "test-bucket",
	}

	policy := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * 7 * time.Hour,
		Action:    "delete",
	}
	err := g.AddPolicy(policy)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Verify the bucket lifecycle was configured correctly
	attrs, err := mockBucket.Attrs(context.Background())
	if err != nil {
		t.Fatalf("expected no error getting bucket attrs, got %v", err)
	}
	if len(attrs.Lifecycle.Rules) != 1 {
		t.Fatalf("expected 1 lifecycle rule, got %d", len(attrs.Lifecycle.Rules))
	}

	rule := attrs.Lifecycle.Rules[0]

	// Verify condition prefix
	if rule.Condition.MatchesPrefix == nil || len(rule.Condition.MatchesPrefix) != 1 {
		t.Fatal("expected 1 prefix in condition")
	}
	if rule.Condition.MatchesPrefix[0] != "logs/" {
		t.Fatalf("expected prefix 'logs/', got %s", rule.Condition.MatchesPrefix[0])
	}

	// Verify age is set correctly (7 days)
	if rule.Condition.AgeInDays != 7 {
		t.Fatalf("expected age 7 days, got %d", rule.Condition.AgeInDays)
	}

	// Verify delete action
	if rule.Action.Type != "Delete" {
		t.Fatalf("expected action type 'Delete', got %s", rule.Action.Type)
	}

	// Verify no storage class change for delete action
	if rule.Action.StorageClass != "" {
		t.Fatalf("expected no storage class for delete action, got %s", rule.Action.StorageClass)
	}

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("expected 1 policy, got %d", len(policies))
	}
	// Note: GCS generates IDs as "rule-0", "rule-1", etc.
	if policies[0].Prefix != "logs/" {
		t.Fatalf("expected logs/ prefix, got %s", policies[0].Prefix)
	}
}

func TestGCS_AddPolicy_Archive(t *testing.T) {
	mockBucket := &mockGCSBucket{
		objects: make(map[string][]byte),
	}
	g := &GCS{
		client: &mockGCSClient{bucket: mockBucket},
		bucket: "test-bucket",
	}

	policy := common.LifecyclePolicy{
		ID:        "archive-policy",
		Prefix:    "old-data/",
		Retention: 30 * 24 * time.Hour,
		Action:    "archive",
	}
	err := g.AddPolicy(policy)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Verify the bucket lifecycle was configured correctly
	attrs, err := mockBucket.Attrs(context.Background())
	if err != nil {
		t.Fatalf("expected no error getting bucket attrs, got %v", err)
	}
	if len(attrs.Lifecycle.Rules) != 1 {
		t.Fatalf("expected 1 lifecycle rule, got %d", len(attrs.Lifecycle.Rules))
	}

	rule := attrs.Lifecycle.Rules[0]

	// Verify condition prefix
	if rule.Condition.MatchesPrefix == nil || len(rule.Condition.MatchesPrefix) != 1 {
		t.Fatal("expected 1 prefix in condition")
	}
	if rule.Condition.MatchesPrefix[0] != "old-data/" {
		t.Fatalf("expected prefix 'old-data/', got %s", rule.Condition.MatchesPrefix[0])
	}

	// Verify age is set correctly (30 days)
	if rule.Condition.AgeInDays != 30 {
		t.Fatalf("expected age 30 days, got %d", rule.Condition.AgeInDays)
	}

	// Verify SetStorageClass action
	if rule.Action.Type != "SetStorageClass" {
		t.Fatalf("expected action type 'SetStorageClass', got %s", rule.Action.Type)
	}

	// Verify storage class is ARCHIVE
	if rule.Action.StorageClass != "ARCHIVE" {
		t.Fatalf("expected storage class 'ARCHIVE', got %s", rule.Action.StorageClass)
	}

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("expected 1 policy, got %d", len(policies))
	}
	if policies[0].Prefix != "old-data/" {
		t.Fatalf("expected old-data/ prefix, got %s", policies[0].Prefix)
	}
	if policies[0].Action != "archive" {
		t.Fatalf("expected action 'archive', got %s", policies[0].Action)
	}
}

func TestGCS_AddPolicy_InvalidID(t *testing.T) {
	g := newMockGCS()

	policy := common.LifecyclePolicy{
		ID:        "",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	err := g.AddPolicy(policy)
	if !errors.Is(err, common.ErrInvalidPolicy) {
		t.Fatalf("expected ErrInvalidPolicy, got %v", err)
	}
}

func TestGCS_AddPolicy_InvalidAction(t *testing.T) {
	g := newMockGCS()

	policy := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "invalid",
	}
	err := g.AddPolicy(policy)
	if !errors.Is(err, common.ErrInvalidPolicy) {
		t.Fatalf("expected ErrInvalidPolicy, got %v", err)
	}
}

func TestGCS_RemovePolicy(t *testing.T) {
	g := newMockGCS()

	policy := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	err := g.AddPolicy(policy)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// GCS lifecycle rules carry no IDs; GetPolicies synthesizes "rule-<index>" IDs.
	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("expected 1 policy, got %d", len(policies))
	}

	err = g.RemovePolicy(policies[0].ID)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	policies, err = g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 0 {
		t.Fatalf("expected 0 policies after removal, got %d", len(policies))
	}
}

func TestGCS_RemovePolicy_RemovesOnlyMatchingRule(t *testing.T) {
	g := newMockGCS()

	policy1 := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	policy2 := common.LifecyclePolicy{
		ID:        "policy2",
		Prefix:    "archive/",
		Retention: 30 * 24 * time.Hour,
		Action:    "archive",
	}
	if err := g.AddPolicy(policy1); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if err := g.AddPolicy(policy2); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	// Remove the first rule ("rule-0" == logs/ delete rule).
	if err := g.RemovePolicy("rule-0"); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 1 {
		t.Fatalf("expected 1 policy remaining, got %d", len(policies))
	}
	if policies[0].Prefix != "archive/" {
		t.Fatalf("expected the archive/ rule to remain, got prefix %q", policies[0].Prefix)
	}
	if policies[0].Action != "archive" {
		t.Fatalf("expected the archive rule to remain, got action %q", policies[0].Action)
	}
}

func TestGCS_RemovePolicy_NonExistent(t *testing.T) {
	g := newMockGCS()

	err := g.RemovePolicy("nonexistent")
	if !errors.Is(err, common.ErrPolicyNotFound) {
		t.Fatalf("expected ErrPolicyNotFound, got %v", err)
	}
}

func TestGCS_RemovePolicy_IndexOutOfRange(t *testing.T) {
	g := newMockGCS()

	policy := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	if err := g.AddPolicy(policy); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}

	err := g.RemovePolicy("rule-5")
	if !errors.Is(err, common.ErrPolicyNotFound) {
		t.Fatalf("expected ErrPolicyNotFound, got %v", err)
	}
}

func TestGCS_GetPolicies_Empty(t *testing.T) {
	g := newMockGCS()

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 0 {
		t.Fatalf("expected 0 policies, got %d", len(policies))
	}
}

func TestGCS_GetPolicies_Multiple(t *testing.T) {
	g := newMockGCS()
	policy1 := common.LifecyclePolicy{
		ID:        "policy1",
		Prefix:    "logs/",
		Retention: 24 * time.Hour,
		Action:    "delete",
	}
	policy2 := common.LifecyclePolicy{
		ID:        "policy2",
		Prefix:    "archive/",
		Retention: 48 * time.Hour,
		Action:    "archive",
	}

	_ = g.AddPolicy(policy1)
	_ = g.AddPolicy(policy2)

	policies, err := g.GetPolicies()
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if len(policies) != 2 {
		t.Fatalf("expected 2 policies, got %d", len(policies))
	}
}

// In-memory fakes for unit-testing GCS Put/Get/Delete/Archive.
type fakeObj struct {
	data      []byte
	err       bool
	writeErr  bool
	closeErr  bool
	deleteErr bool
	attrsErr  bool
	updateErr bool
	updated   *storage.ObjectAttrsToUpdate
	// written holds the attributes NewAttrsWriter created the object with,
	// set when its writer closes without error.
	written *storage.ObjectAttrs
	meta    map[string]string // the object's custom metadata
	gen     int64             // the object's current generation
	// onRead, when set, runs once right after NewReader opens a reader: a
	// test replaces the object there, between the read and its metadata.
	onRead func(f *fakeObj)
	// encoding is the object's content encoding; plain, when set, is what a
	// decompressing read returns instead of data.
	encoding string
	plain    []byte
	metagen  int64 // the object's current metageneration
}

// NewRawReader reads the stored bytes, without decompression.
func (f *fakeObj) NewRawReader(ctx context.Context) (io.ReadCloser, error) {
	if f.err {
		return nil, errReadError
	}
	return io.NopCloser(bytes.NewReader(f.data)), nil
}

func (f *fakeObj) NewWriter(ctx context.Context) io.WriteCloser {
	if f.writeErr {
		return &errorWriter{closeErr: f.closeErr}
	}
	return &nopWriteCloser{buf: &f.data, closeErr: f.closeErr}
}

func (f *fakeObj) NewAttrsWriter(ctx context.Context, attrs storage.ObjectAttrs) io.WriteCloser {
	if f.writeErr {
		return &errorWriter{closeErr: f.closeErr}
	}
	return &nopWriteCloser{buf: &f.data, closeErr: f.closeErr, onClose: func() {
		f.written = &attrs
		f.meta = attrs.Metadata
	}}
}

func (f *fakeObj) NewReader(ctx context.Context) (io.ReadCloser, error) {
	if f.err {
		return nil, errReadError
	}
	read := f.data
	if f.plain != nil {
		read = f.plain
	}
	r := &fakeReader{ReadCloser: io.NopCloser(bytes.NewReader(read)), gen: f.gen, metagen: f.metagen}
	if hook := f.onRead; hook != nil {
		f.onRead = nil
		hook(f)
	}
	return r, nil
}

func (f *fakeObj) Generation(gen int64) gcsObject {
	return &fakeGeneration{fakeObj: f, pinned: gen}
}

// fakeReader is a reader of one generation of a fakeObj.
type fakeReader struct {
	io.ReadCloser
	gen, metagen int64
}

func (r *fakeReader) Metageneration() int64 { return r.metagen }

func (r *fakeReader) Generation() int64 { return r.gen }

// fakeGeneration is a fakeObj pinned to one generation: its attributes are
// not found once the object has moved to another generation.
type fakeGeneration struct {
	*fakeObj
	pinned int64
}

func (g *fakeGeneration) Attrs(ctx context.Context) (*storage.ObjectAttrs, error) {
	if g.fakeObj.gen != g.pinned {
		return nil, storage.ErrObjectNotExist
	}
	return g.fakeObj.Attrs(ctx)
}

func (f *fakeObj) Delete(ctx context.Context) error {
	if f.deleteErr {
		return errDelErr
	}
	f.data = nil
	return nil
}

func (f *fakeObj) Attrs(ctx context.Context) (*storage.ObjectAttrs, error) {
	if f.attrsErr {
		return nil, errAttrsError
	}
	if f.data == nil {
		return nil, errObjectNotExist
	}
	return &storage.ObjectAttrs{Name: "test", Size: int64(len(f.data)), Generation: f.gen, Metageneration: f.metagen,
		ContentEncoding: f.encoding, Metadata: f.meta}, nil
}

func (f *fakeObj) Update(ctx context.Context, uattrs storage.ObjectAttrsToUpdate) (*storage.ObjectAttrs, error) {
	if f.updateErr {
		return nil, errAttrsError
	}
	if f.data == nil {
		return nil, errObjectNotExist
	}
	f.updated = &uattrs
	return &storage.ObjectAttrs{Name: "test", Size: int64(len(f.data))}, nil
}

type nopWriteCloser struct {
	buf      *[]byte
	closeErr bool
	onClose  func() // runs when Close succeeds
}

func (n *nopWriteCloser) Write(p []byte) (int, error) {
	*n.buf = append(*n.buf, p...)
	return len(p), nil
}

func (n *nopWriteCloser) Close() error {
	if n.closeErr {
		return errCloseError
	}
	if n.onClose != nil {
		n.onClose()
	}
	return nil
}

type errorWriter struct {
	closeErr bool
}

func (e *errorWriter) Write(p []byte) (int, error) {
	return 0, errWriteError
}

func (e *errorWriter) Close() error {
	if e.closeErr {
		return errCloseError
	}
	return nil
}

type fakeIterator struct {
	objects []*storage.ObjectAttrs
	index   int
	err     error
}

func (f *fakeIterator) Next() (*storage.ObjectAttrs, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.index >= len(f.objects) {
		return nil, iterator.Done
	}
	obj := f.objects[f.index]
	f.index++
	return obj, nil
}

type fakeBucket struct {
	objs     map[string]*fakeObj
	iterator gcsIterator
}

func (b fakeBucket) Object(name string) gcsObject {
	if b.objs[name] == nil {
		b.objs[name] = &fakeObj{}
	}
	return b.objs[name]
}

func (b fakeBucket) Objects(ctx context.Context, query *storage.Query) gcsIterator {
	return b.iterator
}

func (b fakeBucket) Attrs(ctx context.Context) (*storage.BucketAttrs, error) {
	return &storage.BucketAttrs{
		Lifecycle: storage.Lifecycle{
			Rules: []storage.LifecycleRule{},
		},
	}, nil
}

func (b fakeBucket) Update(ctx context.Context, uattrs storage.BucketAttrsToUpdate) (*storage.BucketAttrs, error) {
	return &storage.BucketAttrs{}, nil
}

type fakeClient struct {
	b fakeBucket
}

func (c fakeClient) Bucket(name string) gcsBucket {
	return c.b
}

type mockArch struct {
	gotKey string
	got    []byte
	putErr error
}

func (m *mockArch) Put(k string, r io.Reader) error {
	if m.putErr != nil {
		return m.putErr
	}
	m.gotKey = k
	m.got, _ = io.ReadAll(r)
	return nil
}

func TestNew(t *testing.T) {
	s := New()
	if s == nil {
		t.Fatal("New() returned nil")
	}
	gcs, ok := s.(*GCS)
	if !ok {
		t.Fatal("New() did not return *GCS")
	}
	if gcs.client != nil {
		t.Fatal("New() should not initialize client")
	}
	if gcs.bucket != "" {
		t.Fatal("New() should not set bucket")
	}
}

func TestGCS_Configure_MissingBucket(t *testing.T) {
	g := &GCS{}
	err := g.Configure(map[string]string{}, noCreds)
	if err == nil {
		t.Fatal("expected error for missing bucket")
	}
	if err.Error() != "bucket not set" {
		t.Fatalf("expected 'bucket not set', got %v", err)
	}
}

func TestGCS_Configure_EmptyBucket(t *testing.T) {
	g := &GCS{}
	err := g.Configure(map[string]string{"bucket": ""}, noCreds)
	if err == nil {
		t.Fatal("expected error for empty bucket")
	}
	if err.Error() != "bucket not set" {
		t.Fatalf("expected 'bucket not set', got %v", err)
	}
}

func TestGCS_Configure_ClientAlreadySet(t *testing.T) {
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	g := &GCS{client: fc}

	// Configure should skip client creation if already set
	err := g.Configure(map[string]string{"bucket": "test-bucket"}, noCreds)
	if err != nil {
		t.Fatalf("config err: %v", err)
	}

	if g.bucket != "test-bucket" {
		t.Fatalf("bucket not set correctly: got %s", g.bucket)
	}
}

func TestGCS_Configure_ClientCreationError(t *testing.T) {
	// Save original function
	originalNewClient := gcsNewClient
	defer func() { gcsNewClient = originalNewClient }()

	// Mock gcsNewClient to return error
	gcsNewClient = func(ctx context.Context) (*storage.Client, error) {
		return nil, errClientCreationFailed
	}

	g := &GCS{}
	err := g.Configure(map[string]string{"bucket": "test-bucket"}, noCreds)
	if err == nil {
		t.Fatal("expected error from client creation")
	}
	if err.Error() != "client creation failed" {
		t.Fatalf("expected 'client creation failed', got %v", err)
	}
}

func TestGCS_PutGetDelete_Archive(t *testing.T) {
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	g := &GCS{client: fc}
	if err := g.Configure(map[string]string{"bucket": "b"}, noCreds); err != nil {
		t.Fatalf("config err: %v", err)
	}

	key := "k.txt"
	if err := g.Put(key, bytes.NewBufferString("data")); err != nil {
		t.Fatalf("put err: %v", err)
	}
	rc, err := g.Get(key)
	if err != nil {
		t.Fatalf("get err: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "data" {
		t.Fatalf("got %s", got)
	}

	ma := &mockArch{}
	if err := g.Archive(key, ma); err != nil {
		t.Fatalf("archive err: %v", err)
	}
	if ma.gotKey != key || string(ma.got) != "data" {
		t.Fatalf("archive mismatch")
	}

	if err := g.Delete(key); err != nil {
		t.Fatalf("delete err: %v", err)
	}
}

func TestGCS_Put_WriterError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {writeErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	err := g.Put("test-key", bytes.NewBufferString("data"))
	if err == nil {
		t.Fatal("expected error from writer")
	}
	if err.Error() != "write error" {
		t.Fatalf("expected 'write error', got %v", err)
	}
}

func TestGCS_Put_CloseError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {closeErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	err := g.Put("test-key", bytes.NewBufferString("data"))
	if err == nil {
		t.Fatal("expected error from close")
	}
	if err.Error() != "close error" {
		t.Fatalf("expected 'close error', got %v", err)
	}
}

func TestGCS_Get_Error(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {err: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	_, err := g.Get("test-key")
	if err == nil {
		t.Fatal("expected error from reader")
	}
	if err.Error() != "read error" {
		t.Fatalf("expected 'read error', got %v", err)
	}
}

func TestGCS_Delete_Error(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {deleteErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	err := g.Delete("test-key")
	if err == nil {
		t.Fatal("expected error from delete")
	}
	if err.Error() != "del err" {
		t.Fatalf("expected 'del err', got %v", err)
	}
}

func TestGCS_Archive_GetError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {err: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	ma := &mockArch{}
	err := g.Archive("test-key", ma)
	if err == nil {
		t.Fatal("expected error from Get in Archive")
	}
	if err.Error() != "read error" {
		t.Fatalf("expected 'read error', got %v", err)
	}
}

// TestGCS_Archive_MetadataError: Archive reads the object's metadata (to
// keep client-side encryption metadata on the copy, #243) and fails when it
// cannot, without writing to the destination.
func TestGCS_Archive_MetadataError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {data: []byte("x"), attrsErr: true},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	if err := g.Archive("test-key", &mockArch{}); err == nil {
		t.Fatal("expected error from GetMetadata in Archive")
	}
}

func TestGCS_Archive_PutError(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {data: []byte("data")},
	}
	fc := fakeClient{b: fakeBucket{objs: objs}}
	g := &GCS{client: fc, bucket: "test-bucket"}

	ma := &mockArch{putErr: errPutFailed}
	err := g.Archive("test-key", ma)
	if err == nil {
		t.Fatal("expected error from Put in Archive")
	}
	if err.Error() != "put failed" {
		t.Fatalf("expected 'put failed', got %v", err)
	}
}

// recordingArchiver is an archive destination that stores metadata.
type recordingArchiver struct {
	data []byte
	md   *common.Metadata
}

func (r *recordingArchiver) Put(_ string, data io.Reader) error {
	var err error
	r.data, err = io.ReadAll(data)
	return err
}

func (r *recordingArchiver) PutWithMetadata(_ context.Context, _ string, data io.Reader, md *common.Metadata) error {
	r.md = md
	return r.Put("", data)
}

// TestGCS_Archive_PairsDataWithItsGeneration: the object is replaced right
// after Archive opens its data. The metadata read pinned to the opened
// generation is not found, so Archive starts over and archives the new
// data with the new key ID, never the old data with the new key ID (#243).
func TestGCS_Archive_PairsDataWithItsGeneration(t *testing.T) {
	obj := &fakeObj{data: []byte("old"), gen: 1, meta: map[string]string{"encryption_key_id": "k1"}}
	obj.onRead = func(f *fakeObj) {
		f.data, f.gen, f.meta = []byte("new"), 2, map[string]string{"encryption_key_id": "k2"}
	}
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{"k": obj}}}
	g := &GCS{client: fc, bucket: "b"}
	dest := &recordingArchiver{}
	if err := g.Archive("k", dest); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if dest.md == nil {
		t.Fatal("archived without metadata")
	}
	if got := string(dest.data) + "/" + dest.md.Custom["encryption_key_id"]; got != "new/k2" {
		t.Fatalf("archived data/key ID = %s, want new/k2", got)
	}
}

// TestGCS_Archive_GivesUpWhenAlwaysReplaced: an object replaced on every
// read is not archived; the error says why.
func TestGCS_Archive_GivesUpWhenAlwaysReplaced(t *testing.T) {
	obj := &fakeObj{data: []byte("d"), meta: map[string]string{"encryption_key_id": "k1"}}
	reads := 0
	var replace func(f *fakeObj)
	replace = func(f *fakeObj) {
		reads++
		f.gen++
		f.onRead = replace
	}
	obj.onRead = replace
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{"k": obj}}}
	g := &GCS{client: fc, bucket: "b"}
	dest := &recordingArchiver{}
	err := g.Archive("k", dest)
	if !errors.Is(err, errGenerationReplaced) {
		t.Fatalf("Archive err = %v, want errGenerationReplaced", err)
	}
	if reads != archiveSnapshotAttempts || dest.data != nil {
		t.Fatalf("reads = %d, archived %q", reads, dest.data)
	}
}

// ctxAttrsObj is a fakeObj whose attrs writer behaves like the SDK's: the
// data is buffered and published on Close, unless the writer's context was
// cancelled first.
type ctxAttrsObj struct{ *fakeObj }

type ctxWriter struct {
	ctx context.Context
	buf []byte
	obj *fakeObj
}

func (w *ctxWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	return len(p), nil
}

func (w *ctxWriter) Close() error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	w.obj.data = w.buf
	return nil
}

func (o ctxAttrsObj) NewAttrsWriter(ctx context.Context, _ storage.ObjectAttrs) io.WriteCloser {
	return &ctxWriter{ctx: ctx, obj: o.fakeObj}
}

type ctxObjBucket struct{ fakeBucket }

func (b ctxObjBucket) Object(name string) gcsObject {
	return ctxAttrsObj{b.fakeBucket.Object(name).(*fakeObj)}
}

type ctxObjClient struct{ b ctxObjBucket }

func (c ctxObjClient) Bucket(string) gcsBucket { return c.b }

// failAfterReader returns its data, then an error.
type failAfterReader struct{ r io.Reader }

func (f *failAfterReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, errReadError
	}
	return n, err
}

// TestGCS_PutWithMetadata_CopyErrorKeepsObject: a source that fails
// mid-stream does not finalize its prefix over the existing object (#243).
func TestGCS_PutWithMetadata_CopyErrorKeepsObject(t *testing.T) {
	objs := map[string]*fakeObj{"k": {data: []byte("valid")}}
	g := &GCS{client: ctxObjClient{b: ctxObjBucket{fakeBucket{objs: objs}}}, bucket: "b"}
	err := g.PutWithMetadata(context.Background(), "k", &failAfterReader{r: bytes.NewReader([]byte("pre"))}, nil)
	if err == nil {
		t.Fatal("put from a failing reader succeeded")
	}
	if got := string(objs["k"].data); got != "valid" {
		t.Fatalf("object = %q after a failed put, want %q", got, "valid")
	}
}

// TestGCS_GetMetadata_Errors: a missing key wraps common.ErrKeyNotFound, and
// a failed lookup stops the encryption wrapper's UpdateMetadata(nil) before
// it writes metadata without the stored key ID (#243).
// noKeyFactory is an EncrypterFactory with no keys; UpdateMetadata needs none.
type noKeyFactory struct{}

func (noKeyFactory) GetEncrypter(string) (common.Encrypter, error) { return nil, errReadError }
func (noKeyFactory) DefaultKeyID() string                          { return "" }
func (noKeyFactory) Close() error                                  { return nil }

func TestGCS_GetMetadata_Errors(t *testing.T) {
	objs := map[string]*fakeObj{
		"gone":   {},
		"broken": {data: []byte("d"), attrsErr: true, meta: map[string]string{"encryption_key_id": "k1"}},
	}
	g := &GCS{client: fakeClient{b: fakeBucket{objs: objs}}, bucket: "b"}
	ctx := context.Background()
	if _, err := g.GetMetadata(ctx, "gone"); !errors.Is(err, common.ErrKeyNotFound) || !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("missing key err = %v, want ErrKeyNotFound and ErrObjectNotExist", err)
	}
	wrapped := common.NewEncryptedStorage(g, noKeyFactory{})
	if err := wrapped.UpdateMetadata(ctx, "broken", nil); err == nil {
		t.Fatal("UpdateMetadata succeeded after a failed lookup")
	}
	if objs["broken"].updated != nil {
		t.Fatalf("metadata updated after a failed lookup: %+v", objs["broken"].updated)
	}
}

// TestGCS_Archive_GzipKeepsStoredBytes: a client-encrypted, gzip-encoded
// object is archived with its stored bytes, since the copy carries the gzip
// content encoding (#243).
func TestGCS_Archive_GzipKeepsStoredBytes(t *testing.T) {
	obj := &fakeObj{data: []byte("gzipped"), plain: []byte("inflated"), encoding: "gzip",
		meta: map[string]string{"encryption_key_id": "k1"}}
	g := &GCS{client: fakeClient{b: fakeBucket{objs: map[string]*fakeObj{"k": obj}}}, bucket: "b"}
	dest := &recordingArchiver{}
	if err := g.Archive("k", dest); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if string(dest.data) != "gzipped" || dest.md == nil || dest.md.ContentEncoding != "gzip" {
		t.Fatalf("archived %q with %+v, want the stored gzip bytes", dest.data, dest.md)
	}
}

// TestGCS_Archive_RetriesOnMetagenerationChange: a metadata update between
// opening the data and reading its attributes makes Archive start over, so
// the copy never pairs the data with metadata of another metageneration
// (#243).
func TestGCS_Archive_RetriesOnMetagenerationChange(t *testing.T) {
	obj := &fakeObj{data: []byte("d"), gen: 1, metagen: 1, meta: map[string]string{"encryption_key_id": "k1"}}
	rereads := 0
	obj.onRead = func(f *fakeObj) {
		f.metagen, f.meta = 2, map[string]string{"encryption_key_id": "k2"}
		f.onRead = func(*fakeObj) { rereads++ }
	}
	g := &GCS{client: fakeClient{b: fakeBucket{objs: map[string]*fakeObj{"k": obj}}}, bucket: "b"}
	dest := &recordingArchiver{}
	if err := g.Archive("k", dest); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if rereads != 1 {
		t.Fatalf("Archive read %d more times after the metadata update, want 1", rereads)
	}
	if dest.md == nil || dest.md.Custom["encryption_key_id"] != "k2" {
		t.Fatalf("archived metadata %+v, want key k2", dest.md)
	}
}

func TestReaderGeneration(t *testing.T) {
	if gen, err := readerGeneration(&storage.Reader{Attrs: storage.ReaderObjectAttrs{Generation: 7}}); err != nil || gen != 7 {
		t.Fatalf("storage.Reader: gen %d, err %v", gen, err)
	}
	if _, err := readerGeneration(bytes.NewReader(nil)); !errors.Is(err, errNoReaderGeneration) {
		t.Fatalf("plain reader: err %v", err)
	}
}

func TestGCS_Archive_InvalidKey(t *testing.T) {
	g := &GCS{client: fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}, bucket: "b"}
	if err := g.Archive("", &recordingArchiver{}); err == nil {
		t.Fatal("expected an invalid key error")
	}
}

// TestObjectWrapper_NewAttrsWriter: the SDK writer carries the content type,
// content encoding and custom metadata, so the upload request creates the
// object with them (#243). Nothing is written, so no request is sent.
func TestObjectWrapper_NewAttrsWriter(t *testing.T) {
	c, err := storage.NewClient(context.Background(), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = c.Close() }()
	ow := objectWrapper{c.Bucket("b").Object("k")}
	w := ow.NewAttrsWriter(context.Background(), storage.ObjectAttrs{
		ContentType: "application/octet-stream", ContentEncoding: "gzip",
		Metadata: map[string]string{"encryption_key_id": "k1"},
	})
	sw, ok := w.(*storage.Writer)
	if !ok {
		t.Fatalf("writer is %T", w)
	}
	if sw.Name != "k" || sw.ContentType != "application/octet-stream" || sw.ContentEncoding != "gzip" ||
		sw.Metadata["encryption_key_id"] != "k1" {
		t.Fatalf("writer attrs = %+v", sw.ObjectAttrs)
	}
	if ow.Generation(7) == nil {
		t.Fatal("Generation returned nil")
	}
}

func TestWrappers_Bucket(t *testing.T) {
	// This test verifies the wrapper methods are properly invoked
	// We can't easily test the real storage.Client, but we can verify
	// that our wrapper correctly delegates
	fc := fakeClient{b: fakeBucket{objs: map[string]*fakeObj{}}}
	bucket := fc.Bucket("test-bucket")
	if bucket == nil {
		t.Fatal("Bucket() returned nil")
	}

	obj := bucket.Object("test-key")
	if obj == nil {
		t.Fatal("Object() returned nil")
	}
}

func TestWrappers_Object(t *testing.T) {
	objs := map[string]*fakeObj{
		"test-key": {data: []byte("test-data")},
	}
	fb := fakeBucket{objs: objs}
	obj := fb.Object("test-key")
	if obj == nil {
		t.Fatal("Object() returned nil")
	}

	// Verify we get the same object
	if fakeObj, ok := obj.(*fakeObj); ok {
		if string(fakeObj.data) != "test-data" {
			t.Fatalf("expected 'test-data', got %s", string(fakeObj.data))
		}
	} else {
		t.Fatal("Object() did not return expected type")
	}
}

func TestGCS_List_EmptyPrefix(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "file1.txt"},
			{Name: "file2.txt"},
			{Name: "dir/file3.txt"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}

	keys, err := g.List("")
	if err != nil {
		t.Fatalf("Expected no error on List, got %v", err)
	}

	sort.Strings(keys)
	expected := []string{"dir/file3.txt", "file1.txt", "file2.txt"}
	sort.Strings(expected)

	if len(keys) != len(expected) {
		t.Fatalf("Expected %d keys, got %d", len(expected), len(keys))
	}

	for i, key := range keys {
		if key != expected[i] {
			t.Errorf("Expected key %s, got %s", expected[i], key)
		}
	}
}

func TestGCS_List_WithPrefix(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{
			{Name: "logs/2023/file1.log"},
			{Name: "logs/2023/file2.log"},
			{Name: "logs/2024/file3.log"},
		},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}

	keys, err := g.List("logs/")
	if err != nil {
		t.Fatalf("Expected no error on List, got %v", err)
	}

	sort.Strings(keys)
	expected := []string{"logs/2023/file1.log", "logs/2023/file2.log", "logs/2024/file3.log"}
	sort.Strings(expected)

	if len(keys) != len(expected) {
		t.Fatalf("Expected %d keys, got %d", len(expected), len(keys))
	}

	for i, key := range keys {
		if key != expected[i] {
			t.Errorf("Expected key %s, got %s", expected[i], key)
		}
	}
}

func TestGCS_List_Empty(t *testing.T) {
	iter := &fakeIterator{
		objects: []*storage.ObjectAttrs{},
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}

	keys, err := g.List("nonexistent/")
	if err != nil {
		t.Fatalf("Expected no error on List, got %v", err)
	}

	if len(keys) != 0 {
		t.Errorf("Expected 0 keys, got %d", len(keys))
	}
}

func TestGCS_List_Error(t *testing.T) {
	iter := &fakeIterator{
		err: errListError,
	}

	fc := fakeClient{
		b: fakeBucket{
			objs:     map[string]*fakeObj{},
			iterator: iter,
		},
	}

	g := &GCS{client: fc, bucket: "test-bucket"}

	_, err := g.List("")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if err.Error() != "list error" {
		t.Errorf("expected 'list error', got %v", err)
	}
}
