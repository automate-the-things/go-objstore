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

package s3api

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/local"
)

// eachManager runs fn on every backend that needs no service.
func eachManager(t *testing.T, fn func(t *testing.T, m common.BucketManager)) {
	t.Run("memory", func(t *testing.T) { fn(t, memoryManager(t)) })
	t.Run("local", func(t *testing.T) { fn(t, localManager(t)) })
}

func localManager(t testing.TB) *local.Buckets {
	t.Helper()
	m, err := local.NewBuckets(map[string]string{"bucketRoot": t.TempDir()})
	if err != nil {
		t.Fatalf("NewBuckets: %v", err)
	}
	return m
}

func bucketNames(t testing.TB, r response) string {
	t.Helper()
	r.wantStatus(t, 200)
	var got listBucketsBody
	if err := xml.Unmarshal([]byte(r.body), &got); err != nil {
		t.Fatalf("body %q: %v", r.body, err)
	}
	var names []string
	for _, b := range got.Buckets {
		names = append(names, b.Name)
	}
	return strings.Join(names, " ")
}

func requestFor(t testing.TB, uri string) *http.Request {
	t.Helper()
	return httptest.NewRequestWithContext(t.Context(), http.MethodGet, uri, nil)
}

func locationXML(region string) string {
	return `<CreateBucketConfiguration xmlns="` + s3Namespace + `"><LocationConstraint>` + region +
		`</LocationConstraint></CreateBucketConfiguration>`
}

func TestBuckets(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		srv := newServer(t, m, nil)
		if got := bucketNames(t, srv.do(t, "GET", "/", "")); got != "" {
			t.Errorf("buckets of a new store = %q", got)
		}
		created := srv.do(t, "PUT", "/bucket-b", "")
		created.wantStatus(t, 200)
		if got := created.header.Get("Location"); got != "/bucket-b" {
			t.Errorf("Location = %q", got)
		}
		srv.do(t, "PUT", "/bucket-a/", locationXML(testRegion)).wantStatus(t, 200)
		srv.do(t, "PUT", "/bucket-a", "").wantError(t, 409, "BucketAlreadyOwnedByYou")
		srv.do(t, "PUT", "/bucket-c", locationXML("eu-west-1")).wantError(t, 400, "InvalidLocationConstraint")
		srv.do(t, "PUT", "/bucket-c", "<Create").wantError(t, 400, "MalformedXML")
		srv.do(t, "PUT", "/bucket-c", strings.Repeat(" ", maxBucketConfig+1)).wantError(t, 400, "MalformedXML")
		srv.do(t, "PUT", "/bucket-c", "<CreateBucketConfiguration><Tags/></CreateBucketConfiguration>").
			wantError(t, 501, "NotImplemented")
		srv.do(t, "PUT", "/bucket-c", "", "X-Amz-Bucket-Object-Lock-Enabled", "true").
			wantError(t, 501, "NotImplemented")
		srv.do(t, "PUT", "/Not_A_Bucket", "").wantError(t, 400, "InvalidBucketName")

		if got := bucketNames(t, srv.do(t, "GET", "/", "")); got != "bucket-a bucket-b" {
			t.Errorf("buckets = %q", got)
		}

		head := srv.do(t, "HEAD", "/bucket-a", "")
		head.wantStatus(t, 200)
		if got := head.header.Get("X-Amz-Bucket-Region"); got != testRegion {
			t.Errorf("X-Amz-Bucket-Region = %q", got)
		}
		if got := srv.do(t, "HEAD", "/bucket-c", ""); got.status != 404 || got.body != "" {
			t.Errorf("HEAD of a missing bucket = %d %q", got.status, got.body)
		}

		store, err := m.Bucket(t.Context(), "bucket-a")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Put("key", strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
		srv.do(t, "DELETE", "/bucket-a", "").wantError(t, 409, "BucketNotEmpty")
		if err := store.Delete("key"); err != nil {
			t.Fatal(err)
		}
		srv.do(t, "DELETE", "/bucket-a", "").wantStatus(t, 204)
		srv.do(t, "DELETE", "/bucket-a", "").wantError(t, 404, "NoSuchBucket")
		srv.do(t, "HEAD", "/bucket-a", "").wantStatus(t, 404)
	})
}

func TestGetBucketLocation(t *testing.T) {
	const element = `<LocationConstraint xmlns="` + s3Namespace + `">`
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		openBucket(t, m)
		srv := newServer(t, m, nil)
		got := srv.do(t, "GET", "/bucket?location", "")
		got.wantStatus(t, 200)
		if !strings.HasSuffix(got.body, element+testRegion+"</LocationConstraint>") {
			t.Errorf("location = %q", got.body)
		}
		srv.do(t, "GET", "/no-bucket?location", "").wantError(t, 404, "NoSuchBucket")
		srv.do(t, "GET", "/Not_A_Bucket?location", "").wantError(t, 400, "InvalidBucketName")

		// The test client signs for testRegion only, so this one is not sent.
		srv = newServer(t, m, func(c *Config) { c.Region = "us-east-1" })
		w := httptest.NewRecorder()
		req := &request{w: w, r: requestFor(t, "/bucket?location"), principal: &adapters.Principal{},
			target: target{bucket: "bucket"}}
		if err := srv.handler.bucketLocation(req); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(w.Body.String(), element+"</LocationConstraint>") {
			t.Errorf("location in us-east-1 = %q", w.Body.String())
		}

		denied := newServer(t, m, func(c *Config) { c.Authorizer = adapters.NewRBACAuthorizer(map[string][]string{}) })
		denied.do(t, "GET", "/bucket?location", "").wantError(t, 403, "AccessDenied")
	})
}

func TestTenantManagersAreIsolated(t *testing.T) {
	managers := map[string]common.BucketManager{"a": localManager(t), "b": localManager(t)}
	srv := newServer(t, nil, func(c *Config) {
		c.Buckets = func(_ context.Context, p *adapters.Principal) (common.BucketManager, error) {
			return managers[p.TenantID], nil
		}
	})
	srv.doAs(t, aliceKey, "PUT", "/shared-name", "").wantStatus(t, 200)
	srv.doAs(t, aliceKey, "HEAD", "/shared-name", "").wantStatus(t, 200)
	srv.doAs(t, bobKey, "HEAD", "/shared-name", "").wantStatus(t, 404)
	if got := bucketNames(t, srv.doAs(t, bobKey, "GET", "/", "")); got != "" {
		t.Errorf("bob sees %q", got)
	}

	// The same name is free for bob, and is another bucket.
	srv.doAs(t, bobKey, "PUT", "/shared-name", "").wantStatus(t, 200)
	srv.doAs(t, bobKey, "HEAD", "/shared-name", "").wantStatus(t, 200)
	srv.doAs(t, bobKey, "DELETE", "/shared-name", "").wantStatus(t, 204)
	srv.doAs(t, aliceKey, "HEAD", "/shared-name", "").wantStatus(t, 200)
	if n := len(srv.handler.stores.entries); n != 1 {
		t.Errorf("%d stores are cached, want alice's only", n)
	}
}

// countingManager counts what is opened and closed.
type countingManager struct {
	common.BucketManager
	mu             sync.Mutex
	opened, closed int
}

type countingStore struct {
	common.Storage
	m *countingManager
}

func (m *countingManager) Bucket(ctx context.Context, name string) (common.Storage, error) {
	s, err := m.BucketManager.Bucket(ctx, name)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.opened++
	return &countingStore{s, m}, nil
}

func (s *countingStore) Close() error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	s.m.closed++
	return errors.New("close failed")
}

func (m *countingManager) want(t testing.TB, opened, closed int) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.opened != opened || m.closed != closed {
		t.Fatalf("opened %d and closed %d stores, want %d and %d", m.opened, m.closed, opened, closed)
	}
}

func TestBucketStoreIsReused(t *testing.T) {
	m := &countingManager{BucketManager: localManager(t)}
	srv := newServer(t, m, nil)
	srv.do(t, "HEAD", "/bucket-a", "").wantStatus(t, 404)
	if n := len(srv.handler.stores.entries); n != 0 {
		t.Errorf("%d entries are kept for a missing bucket", n)
	}
	srv.do(t, "PUT", "/bucket-a", "").wantStatus(t, 200)
	srv.do(t, "PUT", "/bucket-b", "").wantStatus(t, 200)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := srv.do(t, "HEAD", "/bucket-a", ""); got.status != 200 {
				t.Errorf("HEAD = %d", got.status)
			}
		})
	}
	wg.Wait()
	m.want(t, 1, 0)

	// A deleted bucket takes its store with it, and the next one of that name
	// gets a store of its own.
	srv.do(t, "DELETE", "/bucket-a", "").wantStatus(t, 204)
	m.want(t, 1, 1)
	srv.do(t, "PUT", "/bucket-a", "").wantStatus(t, 200)
	srv.do(t, "HEAD", "/bucket-a", "").wantStatus(t, 200)
	srv.do(t, "HEAD", "/bucket-b", "").wantStatus(t, 200)
	m.want(t, 3, 1)

	// So does a bucket that a store reports as gone.
	req := &request{r: requestFor(t, "/bucket-b"), principal: &adapters.Principal{}, target: target{bucket: "bucket-b"}}
	gone := fmt.Errorf("gone: %w", common.ErrBucketNotFound)
	if err := srv.handler.withStore(req, func(common.Storage) error { return gone }); !errors.Is(err, gone) {
		t.Fatalf("withStore = %v", err)
	}
	m.want(t, 3, 2)

	srv.handler.Close()
	m.want(t, 3, 3)
	srv.do(t, "HEAD", "/bucket-a", "").wantStatus(t, 500)
	m.want(t, 3, 3)
}

// slowManager holds Bucket until released.
type slowManager struct {
	*countingManager
	entered, release chan struct{}
}

func (m *slowManager) Bucket(ctx context.Context, name string) (common.Storage, error) {
	s, err := m.countingManager.Bucket(ctx, name)
	m.entered <- struct{}{}
	<-m.release
	return s, err
}

// A store that was being opened while its bucket was deleted is not kept.
func TestStoreOpenedDuringDeleteIsDropped(t *testing.T) {
	m := &slowManager{&countingManager{BucketManager: localManager(t)}, make(chan struct{}, 1), make(chan struct{})}
	if err := m.CreateBucket(t.Context(), "bucket"); err != nil {
		t.Fatal(err)
	}
	srv := newServer(t, m, nil)
	var wg sync.WaitGroup
	wg.Go(func() { srv.do(t, "HEAD", "/bucket", "") })
	<-m.entered
	wg.Go(func() {
		if got := srv.do(t, "DELETE", "/bucket", ""); got.status != 204 {
			t.Errorf("DELETE = %d", got.status)
		}
	})
	close(m.release)
	wg.Wait()
	m.want(t, 1, 1)
	if n := len(srv.handler.stores.entries); n != 0 {
		t.Errorf("%d stores are cached after the delete", n)
	}
}

// createdManager calls created once a bucket is there, before CreateBucket
// returns.
type createdManager struct {
	*countingManager
	created func(name string)
}

func (m *createdManager) CreateBucket(ctx context.Context, name string) error {
	err := m.countingManager.CreateBucket(ctx, name)
	if err == nil && m.created != nil {
		m.created(name)
	}
	return err
}

// A request that opens a new bucket before its creation is answered keeps the
// store, and with it the uploads it began.
func TestStoreOpenedDuringCreateIsKept(t *testing.T) {
	m := &createdManager{countingManager: &countingManager{BucketManager: localManager(t)}}
	srv := newServer(t, m, nil)
	m.created = func(name string) {
		if _, err := srv.handler.stores.get(t.Context(), storeKey{m, name}); err != nil {
			t.Errorf("open the new bucket: %v", err)
		}
	}
	srv.do(t, "PUT", "/bucket", "").wantStatus(t, 200)
	m.want(t, 1, 0)
	srv.do(t, "HEAD", "/bucket", "").wantStatus(t, 200)
	m.want(t, 1, 0)

	// The store of a bucket that was deleted elsewhere is replaced.
	if err := m.DeleteBucket(t.Context(), "bucket"); err != nil {
		t.Fatal(err)
	}
	m.created = nil
	srv.do(t, "PUT", "/bucket", "").wantStatus(t, 200)
	m.want(t, 1, 1)
	srv.do(t, "HEAD", "/bucket", "").wantStatus(t, 200)
	m.want(t, 2, 1)
}

// valueManager is a manager that cannot be a map key.
type valueManager struct {
	common.BucketManager
	_ []int
}

func TestBadManagers(t *testing.T) {
	for name, m := range map[string]common.BucketManager{"nil": nil, "not comparable": valueManager{}} {
		t.Run(name, func(t *testing.T) {
			srv := newServer(t, m, nil)
			for _, method := range []string{"GET", "PUT", "DELETE"} {
				path := "/bucket"
				if method == "GET" {
					path = "/"
				}
				srv.do(t, method, path, "").wantError(t, 500, "InternalError")
			}
			srv.do(t, "HEAD", "/bucket", "").wantStatus(t, 500)
		})
	}
	srv := newServer(t, nil, func(c *Config) {
		c.Buckets = func(context.Context, *adapters.Principal) (common.BucketManager, error) {
			return nil, errors.New("tenant lookup failed")
		}
	})
	srv.do(t, "GET", "/", "").wantError(t, 500, "InternalError")
}
