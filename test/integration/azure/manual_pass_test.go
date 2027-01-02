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

//go:build integration

package azure

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/factory"
	"github.com/jeremyhahn/go-objstore/pkg/objstore"
	testcommon "github.com/jeremyhahn/go-objstore/test/integration/common"
)

// expiresAtOnce is the backend with one rule that deletes the objects under
// logs/ after a millisecond. The provider keeps rules of whole days only, and no
// object of a test is a day old.
type expiresAtOnce struct {
	common.Storage
	common.ConditionalDeleter
}

func (expiresAtOnce) GetPolicies() ([]common.LifecyclePolicy, error) {
	return []common.LifecyclePolicy{{ID: "logs", Prefix: "logs/", Retention: time.Millisecond, Action: "delete"}}, nil
}

// TestAzureDeleteIfUnmodified: a manual pass of the facade deletes an expired
// blob and leaves one that was replaced after the listing, also when that
// happens between the read of its ETag and the delete. Only the condition
// of the delete, which Azurite honours, saves the second one.
func TestAzureDeleteIfUnmodified(t *testing.T) {
	const container = "objstore-azure-manual-pass"
	testcommon.CreateAzuriteContainer(t, container)
	host := os.Getenv("AZURE_ENDPOINT")
	if host == "" {
		host = "http://azurite:10000"
	}
	emulator, err := url.Parse(host)
	if err != nil {
		t.Fatal(err)
	}
	open := func(host string) common.Storage {
		store, err := factory.NewStorage("azure", map[string]string{
			"accountName":   "devstoreaccount1",
			"containerName": container,
			"endpoint":      host + "/devstoreaccount1",
		}, testcommon.Creds(t, "", "bXlrZXk="))
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	direct := open(host)

	want := map[string]string{"logs/old": "", "logs/replaced": "new", "logs/raced": "new", "keep/old": "old"}
	for key := range want {
		if err := direct.Put(key, strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
	}
	// A replacement has to have another time, and some services keep seconds.
	time.Sleep(1100 * time.Millisecond)

	replace := func(key string) {
		if err := direct.Put(key, strings.NewReader("new")); err != nil {
			t.Errorf("replace %s: %v", key, err)
		}
	}
	var replaced, raced sync.Once
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(emulator) }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "logs/replaced"):
			replaced.Do(func() { replace("logs/replaced") }) // before the time is read
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "logs/raced"):
			raced.Do(func() { replace("logs/raced") })
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	proxied := open(srv.URL)
	deleter, ok := proxied.(common.ConditionalDeleter)
	if !ok {
		t.Fatalf("the azure backend %T is no common.ConditionalDeleter", proxied)
	}

	objstore.Reset()
	t.Cleanup(objstore.Reset)
	err = objstore.Initialize(&objstore.FacadeConfig{
		Backends:       map[string]common.Storage{"cloud": expiresAtOnce{proxied, deleter}},
		DefaultBackend: "cloud",
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := objstore.ApplyPolicies(t.Context(), "cloud", func(key, action string, err error) {
		t.Errorf("the %s of %s failed: %v", action, key, err)
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.ObjectsProcessed != 1 {
		t.Errorf("objects processed = %d, want 1", result.ObjectsProcessed)
	}
	for key, data := range want {
		if got := content(t, direct, key); got != data {
			t.Errorf("%s has the content %q after the pass, want %q", key, got, data)
		}
	}
}

// content returns the data of key, or "" if it does not exist.
func content(t *testing.T, store common.Storage, key string) string {
	t.Helper()
	exists, err := store.Exists(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		return ""
	}
	r, err := store.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
