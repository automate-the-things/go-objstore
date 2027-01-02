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

//go:build awss3

package s3

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/common"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// refusingServer is an endpoint that refuses each request and counts them.
func refusingServer(t *testing.T) (endpoint string, requests *atomic.Int64) {
	t.Helper()
	requests = new(atomic.Int64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, requests
}

// configureFor points s at endpoint and bucket.
func configureFor(t *testing.T, s *S3, endpoint, bucket string) {
	t.Helper()
	creds := common.Credentials{Key: credHandle(t, "AKIAEXAMPLE"), Secret: credHandle(t, "example-secret-access-key")}
	err := s.Configure(map[string]string{
		"bucket": bucket, "region": "us-east-1", "endpoint": endpoint, "forcePathStyle": "true",
	}, creds)
	if err != nil {
		t.Errorf("Configure: %v", err)
	}
}

// A multipart put stays with the client it started with when Configure replaces
// it between two parts: the parts, the completion and the cleanup.
func TestS3_Put_AutoMultipart_ConfigureInBetween(t *testing.T) {
	boom := errors.New("boom")
	data := patterned(2*common.MinPartSize + 1)
	for _, body := range []struct {
		name string
		open func() io.Reader
	}{
		{"seekable", func() io.Reader { return bytes.NewReader(data) }},
		{"stream", func() io.Reader { return onlyReader{bytes.NewReader(data)} }},
	} {
		for _, partErr := range []error{nil, boom} {
			name := body.name + " completes"
			if partErr != nil {
				name = body.name + " aborts"
			}
			t.Run(name, func(t *testing.T) {
				endpoint, requests := refusingServer(t)
				r := newClassRecorder()
				s := &S3{svc: r, bucket: "bucket-one", multipartThreshold: 1, partSize: common.MinPartSize}
				var once sync.Once
				r.onUploadPart = func(context.Context) {
					once.Do(func() { configureFor(t, s, endpoint, "bucket-two") })
				}
				if partErr != nil {
					r.errs["UploadPart"] = partErr
				}

				err := s.PutWithMetadata(context.Background(), "big", body.open(), nil)
				if !errors.Is(err, partErr) {
					t.Errorf("err = %v, want %v", err, partErr)
				}
				if n := requests.Load(); n != 0 {
					t.Errorf("the new endpoint got %d requests of the old upload", n)
				}
				if partErr != nil {
					if r.aborts != 1 {
						t.Errorf("aborts on the old endpoint = %d, want 1", r.aborts)
					}
					return
				}
				if !bytes.Equal(r.object("big"), data) {
					t.Error("the old endpoint does not hold the object")
				}
			})
		}
	}
}

// reconfiguredCopyFake runs onPart before it answers each part copy, with
// partErr when that is set.
type reconfiguredCopyFake struct {
	*selfCopyFake
	onPart  func()
	partErr error
}

func (f *reconfiguredCopyFake) UploadPartCopy(ctx context.Context, in *s3.UploadPartCopyInput, o ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error) {
	f.onPart()
	if f.partErr != nil {
		return nil, f.partErr
	}
	return f.selfCopyFake.UploadPartCopy(ctx, in, o...)
}

// A multipart copy stays with its client as well.
func TestS3_CopyMultipart_ConfigureInBetween(t *testing.T) {
	boom := errors.New("boom")
	for name, partErr := range map[string]error{"completes": nil, "aborts": boom} {
		t.Run(name, func(t *testing.T) {
			endpoint, requests := refusingServer(t)
			f := &reconfiguredCopyFake{selfCopyFake: &selfCopyFake{etag: aws.String(`"read"`)}, partErr: partErr}
			s := &S3{svc: f, bucket: "bucket-one"}
			var once sync.Once
			f.onPart = func() { once.Do(func() { configureFor(t, s, endpoint, "bucket-two") }) }

			err := s.UpdateMetadata(context.Background(), "big", &common.Metadata{ContentType: "text/plain"})
			if !errors.Is(err, partErr) {
				t.Errorf("err = %v, want %v", err, partErr)
			}
			if n := requests.Load(); n != 0 {
				t.Errorf("the new endpoint got %d requests of the old copy", n)
			}
			if completed := f.complete != nil; completed != (partErr == nil) {
				t.Errorf("completed on the old endpoint = %v", completed)
			}
			if aborted := len(f.aborted) == 1; aborted != (partErr != nil) {
				t.Errorf("aborted on the old endpoint = %v", f.aborted)
			}
		})
	}
}

// A snapshot has every field of the configuration, so that a new field cannot be
// left out of the operations.
func TestS3_SnapshotIsComplete(t *testing.T) {
	s := &S3{
		svc: newFakeS3(), bucket: "b", region: "r", multipartExpiry: 1, storageClass: "c",
		transitionClass: "t", multipartThreshold: 1, partSize: 1, abortTimeout: 1,
	}
	got := reflect.ValueOf(s.snapshot()).Elem()
	for i := range got.NumField() {
		switch name := got.Type().Field(i).Name; name {
		case "mu", "policiesMutex", "replicationManager":
		default:
			if got.Field(i).IsZero() {
				t.Errorf("the snapshot has no %s", name)
			}
		}
	}
}

// Configure runs next to every operation without a data race, and no request
// carries the bucket of one configuration to the endpoint of the other.
func TestS3_ConfigureNextToOperations(t *testing.T) {
	bucketServer := func(bucket string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			// The bucket calls name their own bucket, and "/" lists them all.
			got, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
			if got != bucket && got != "bucket-any" && got != "" {
				t.Errorf("the endpoint of %s got %s %s", bucket, r.Method, r.URL.Path)
			}
			// A refusal, which the client does not send again.
			w.WriteHeader(http.StatusForbidden)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	one, two := bucketServer("bucket-one"), bucketServer("bucket-two")
	s := &S3{}
	configureFor(t, s, one, "bucket-one")

	ctx := context.Background()
	parts := []common.CompletedPart{{PartNumber: 1, ETag: "e"}}
	operations := map[string]func(){
		"Put":                func() { _ = s.Put("k", strings.NewReader("v")) },
		"PutWithContext":     func() { _ = s.PutWithContext(ctx, "k", onlyReader{strings.NewReader("v")}) },
		"Get":                func() { _, _ = s.Get("k") },
		"GetWithContext":     func() { _, _ = s.GetWithContext(ctx, "k") },
		"GetMetadata":        func() { _, _ = s.GetMetadata(ctx, "k") },
		"UpdateMetadata":     func() { _ = s.UpdateMetadata(ctx, "k", nil) },
		"EncryptedUpdate":    func() { _ = common.NewEncryptedStorage(s, keyFactory("key")).UpdateMetadata(ctx, "k", nil) },
		"Exists":             func() { _, _ = s.Exists(ctx, "k") },
		"Delete":             func() { _ = s.Delete("k") },
		"DeleteWithContext":  func() { _ = s.DeleteWithContext(ctx, "k") },
		"List":               func() { _, _ = s.List("") },
		"ListWithContext":    func() { _, _ = s.ListWithContext(ctx, "") },
		"ListWithOptions":    func() { _, _ = s.ListWithOptions(ctx, nil) },
		"AddPolicy":          func() { _ = s.AddPolicy(common.LifecyclePolicy{ID: "p", Action: actionArchive}) },
		"RemovePolicy":       func() { _ = s.RemovePolicy("p") },
		"GetPolicies":        func() { _, _ = s.GetPolicies() },
		"Initiate":           func() { _, _ = s.InitiateMultipartUpload(ctx, "k", nil) },
		"UploadPart":         func() { _, _ = s.UploadPart(ctx, "k", "id", 1, strings.NewReader("v"), 1) },
		"Complete":           func() { _ = s.CompleteMultipartUpload(ctx, "k", "id", parts) },
		"Abort":              func() { _ = s.AbortMultipartUpload(ctx, "k", "id") },
		"ListUploads":        func() { _, _ = s.ListMultipartUploads(ctx, "") },
		"CreateBucket":       func() { _ = s.CreateBucket(ctx, "bucket-any") },
		"DeleteBucket":       func() { _ = s.DeleteBucket(ctx, "bucket-any") },
		"ListBuckets":        func() { _, _ = s.ListBuckets(ctx) },
		"Bucket":             func() { _, _ = s.Bucket(ctx, "bucket-any") },
		"replicationManager": func() { s.SetReplicationManager(nil); _, _ = s.GetReplicationManager() },
	}
	var wg sync.WaitGroup
	for _, op := range operations {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				op()
			}
		}()
	}
	for range 10 {
		configureFor(t, s, two, "bucket-two")
		configureFor(t, s, one, "bucket-one")
	}
	wg.Wait()
}

// updateServer is an endpoint that answers every request of a metadata update:
// of the key "big", which is over the CopyObject limit, and of any other key. A
// request that names another bucket, the upload of another endpoint or the
// encryption key of its object fails the test. It runs onRequest before each answer.
func updateServer(t *testing.T, bucket string, onRequest func(what string)) string {
	t.Helper()
	const keyID = "X-Amz-Meta-Encryption_key_id"
	const inXML = `<?xml version="1.0" encoding="UTF-8"?>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		q, source := r.URL.Query(), r.Header.Get("X-Amz-Copy-Source")
		what, answer := "", ""
		switch {
		case r.Method == http.MethodHead:
			what = "head"
		case q.Has("retention"):
			what, answer = "retention", `<Retention><Mode>GOVERNANCE</Mode><RetainUntilDate>2999-01-01T00:00:00Z</RetainUntilDate></Retention>`
		case q.Has("legal-hold"):
			what, answer = "legal hold", `<LegalHold><Status>ON</Status></LegalHold>`
		case q.Has("acl"):
			what, answer = "acl", `<AccessControlPolicy><Owner><ID>owner</ID></Owner><AccessControlList><Grant>`+
				`<Grantee xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xsi:type="CanonicalUser"><ID>owner</ID></Grantee>`+
				`<Permission>FULL_CONTROL</Permission></Grant></AccessControlList></AccessControlPolicy>`
		case q.Has("tagging"):
			what, answer = "tags", `<Tagging><TagSet/></Tagging>`
		case r.Method == http.MethodGet && (q.Has("annotation") || q.Has("annotations")):
			what, answer = "annotations", `<ListObjectAnnotationsOutput><Annotations/></ListObjectAnnotationsOutput>`
		case q.Has("uploads"):
			what, answer = "create", `<InitiateMultipartUploadResult><UploadId>`+bucket+`</UploadId></InitiateMultipartUploadResult>`
		case q.Has("partNumber"):
			what, answer = "part", `<CopyPartResult><ETag>"part"</ETag></CopyPartResult>`
		case r.Method == http.MethodPost && q.Has("uploadId"):
			what, answer = "complete", `<CompleteMultipartUploadResult><ETag>"new"</ETag></CompleteMultipartUploadResult>`
		case r.Method == http.MethodPut && source != "":
			what, answer = "copy", `<CopyObjectResult><ETag>"new"</ETag></CopyObjectResult>`
		default:
			t.Errorf("the endpoint of %s got an unknown request: %s %s", bucket, r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/"+bucket+"/") ||
			source != "" && !strings.HasPrefix(source, bucket+"/") ||
			q.Has("uploadId") && q.Get("uploadId") != bucket {
			t.Errorf("the endpoint of %s got %s %s, copy source %q", bucket, r.Method, r.URL, source)
		}
		if id := r.Header.Get(keyID); id != "" && id != bucket {
			t.Errorf("the endpoint of %s got the key ID of %s: %s %s", bucket, id, r.Method, r.URL)
		}
		onRequest(what)
		if what != "head" {
			_, _ = io.WriteString(w, inXML+answer)
			return
		}
		size := int64(1)
		if strings.HasSuffix(r.URL.Path, "/big") {
			size = maxCopyObjectSize + 1
		}
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.Header().Set("ETag", `"read"`)
		w.Header().Set("X-Amz-Version-Id", "v1")
		w.Header().Set(keyID, bucket)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// metadataUpdates are the operations that change the metadata of a key.
var metadataUpdates = map[string]func(s *S3, key string) error{
	"UpdateMetadata": func(s *S3, key string) error {
		return s.UpdateMetadata(context.Background(), key, &common.Metadata{ContentType: "text/plain"})
	},
	"encrypted UpdateMetadata": func(s *S3, key string) error {
		return common.NewEncryptedStorage(s, keyFactory("key")).UpdateMetadata(context.Background(), key, &common.Metadata{ContentType: "text/plain"})
	},
}

// Configure takes effect while the first read of an update is answered. The
// queries of the lock and the grants and the copy that follow stay with the
// client and the bucket of that read.
func TestS3_MetadataUpdate_ConfigureInBetween(t *testing.T) {
	for name, update := range metadataUpdates {
		for key, want := range map[string][]string{
			"small": {"head", "retention", "legal hold", "acl", "copy"},
			"big":   {"head", "retention", "legal hold", "acl", "tags", "annotations", "create", "part", "complete"},
		} {
			t.Run(name+" "+key, func(t *testing.T) {
				other, requests := refusingServer(t)
				s := &S3{}
				var once sync.Once
				var seen sync.Map
				configureFor(t, s, updateServer(t, "bucket-one", func(what string) {
					seen.Store(what, true)
					once.Do(func() { configureFor(t, s, other, "bucket-two") })
				}), "bucket-one")

				if err := update(s, key); err != nil {
					t.Errorf("err = %v", err)
				}
				if n := requests.Load(); n != 0 {
					t.Errorf("the new endpoint got %d requests of the old update", n)
				}
				for _, what := range want {
					if _, ok := seen.Load(what); !ok {
						t.Errorf("the old endpoint got no request: %s", what)
					}
				}
			})
		}
	}
}

// Updates run next to Configure, which switches between two endpoints that both
// hold the object. Each update succeeds, so all its requests went to one of them
// and named the bucket there.
func TestS3_MetadataUpdate_NextToConfigure(t *testing.T) {
	nothing := func(string) {}
	one, two := updateServer(t, "bucket-one", nothing), updateServer(t, "bucket-two", nothing)
	s := &S3{}
	configureFor(t, s, one, "bucket-one")

	var wg sync.WaitGroup
	for name, update := range metadataUpdates {
		for _, key := range []string{"small", "big"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 5 {
					if err := update(s, key); err != nil {
						t.Errorf("%s %s: %v", name, key, err)
					}
				}
			}()
		}
	}
	for range 20 {
		configureFor(t, s, two, "bucket-two")
		configureFor(t, s, one, "bucket-one")
	}
	wg.Wait()
}
