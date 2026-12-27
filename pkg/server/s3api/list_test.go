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
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jeremyhahn/go-objstore/pkg/common"
	"github.com/jeremyhahn/go-objstore/pkg/server"
)

// listStore answers every listing with one page.
type listStore struct {
	common.Storage
	page common.ListResult
}

func (s *listStore) ListWithOptions(context.Context, *common.ListOptions) (*common.ListResult, error) {
	return &s.page, nil
}

// listPage reads a listing.
func listPage(t testing.TB, r response) listBody {
	t.Helper()
	r.wantStatus(t, 200)
	var got listBody
	if err := xml.Unmarshal([]byte(r.body), &got); err != nil {
		t.Fatalf("body %q: %v", r.body, err)
	}
	return got
}

// entries joins the keys and then the common prefixes of a listing.
func (b *listBody) entries() string {
	var names []string
	for _, object := range b.Contents {
		names = append(names, object.Key)
	}
	for _, prefix := range b.CommonPrefixes {
		names = append(names, prefix.Prefix)
	}
	return strings.Join(names, " ")
}

// count returns the KeyCount, -1 when the answer has none.
func (b *listBody) count() int {
	if b.KeyCount == nil {
		return -1
	}
	return *b.KeyCount
}

func TestListObjectsV2(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := newServer(t, m, nil)
		if got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2", "")); got.count() != 0 || got.IsTruncated {
			t.Errorf("empty bucket: %+v", got)
		}
		for _, key := range []string{"a.txt", "a/1", "a/2", "b&c", "c/d/1"} {
			put(t, store, key, "body", nil)
		}

		for _, tc := range []struct {
			query, entries string
			maxKeys        int
			truncated      bool
		}{
			{"", "a.txt a/1 a/2 b&c c/d/1", 1000, false},
			{"&max-keys=5000", "a.txt a/1 a/2 b&c c/d/1", 1000, false},
			{"&max-keys=5", "a.txt a/1 a/2 b&c c/d/1", 5, false},
			{"&max-keys=2", "a.txt a/1", 2, true},
			{"&max-keys=0", "", 0, false},
			{"&prefix=a", "a.txt a/1 a/2", 1000, false},
			{"&prefix=none", "", 1000, false},
			{"&delimiter=/", "a.txt b&c a/ c/", 1000, false},
			{"&delimiter=/&max-keys=2", "a.txt a/", 2, true},
			{"&delimiter=/&prefix=c/", "c/d/", 1000, false},
			{"&delimiter=.t", "a/1 a/2 b&c c/d/1 a.t", 1000, false},
			{"&start-after=", "a.txt a/1 a/2 b&c c/d/1", 1000, false},
		} {
			got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2"+tc.query, ""))
			if got.entries() != tc.entries || got.count() != len(strings.Fields(tc.entries)) {
				t.Errorf("%q: %d entries %q, want %q", tc.query, got.count(), got.entries(), tc.entries)
			}
			if got.MaxKeys != tc.maxKeys || got.IsTruncated != tc.truncated || (got.NextToken != "") != tc.truncated {
				t.Errorf("%q: max-keys %d, truncated %t, next token %q", tc.query, got.MaxKeys, got.IsTruncated, got.NextToken)
			}
		}

		for _, delimiter := range []string{"", "&delimiter=/"} {
			var seen []string
			token := ""
			for range 10 {
				got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2&max-keys=1"+delimiter+token, ""))
				seen = append(seen, got.entries())
				if !got.IsTruncated {
					break
				}
				token = "&continuation-token=" + url.QueryEscape(got.NextToken)
			}
			want := "a.txt a/1 a/2 b&c c/d/1"
			if delimiter != "" {
				want = "a.txt a/ b&c c/"
			}
			if got := strings.Join(seen, " "); got != want {
				t.Errorf("pages with %q = %q, want %q", delimiter, got, want)
			}
		}

		md, err := store.GetMetadata(t.Context(), "a.txt")
		if err != nil {
			t.Fatal(err)
		}
		got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2&prefix=a.txt&fetch-owner=true", ""))
		if got.Name != "bucket" || got.Prefix != "a.txt" || len(got.Contents) != 1 {
			t.Fatalf("listing = %+v", got)
		}
		object := got.Contents[0]
		if object.ETag != `"`+strings.Trim(md.ETag, `"`)+`"` || object.LastModified != formatTime(md.LastModified) ||
			object.Size == nil || *object.Size != 4 || object.Owner == nil || object.Owner.ID != "alice-id" {
			t.Errorf("object = %+v, want that of %+v", object, md)
		}

		for _, query := range []string{
			"list-type=1", "list-type=", "list-type=2&max-keys=-1", "list-type=2&max-keys=x", "list-type=2&max-keys=",
			"list-type=2&fetch-owner=maybe", "list-type=2&marker=a", "list-type=2&prefix=../a",
		} {
			srv.do(t, "GET", "/bucket?"+query, "").wantError(t, 400, "InvalidArgument")
		}
		srv.do(t, "GET", "/no-bucket?list-type=2", "").wantError(t, 404, "NoSuchBucket")
		srv.do(t, "GET", "/no-bucket?list-type=2&max-keys=0", "").wantError(t, 404, "NoSuchBucket")
	})
}

func TestListObjectsV1(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		for _, key := range []string{"a.txt", "a/1", "a/2", "b&c", "c/d/1"} {
			put(t, store, key, "body", nil)
		}
		srv := newServer(t, m, nil)

		for _, tc := range []struct{ query, pages string }{
			{"max-keys=1", "a.txt|a/1|a/2|b&c|c/d/1"},
			{"max-keys=2", "a.txt a/1|a/2 b&c|c/d/1"},
			{"max-keys=5", "a.txt a/1 a/2 b&c c/d/1"},
			{"max-keys=1&delimiter=/", "a.txt|a/|b&c|c/"},
			{"max-keys=1&prefix=a/", "a/1|a/2"},
			{"max-keys=0", ""},
			// None of these markers ever was a key.
			{"max-keys=2&marker=0", "a.txt a/1|a/2 b&c|c/d/1"},
			{"max-keys=2&marker=a/1x", "a/2 b&c|c/d/1"},
			// The entry a/ comes before this marker, though a/2 comes after it.
			{"delimiter=/&marker=a/1x", "b&c c/"},
			{"delimiter=/&marker=a/", "b&c c/"},
			{"marker=z", ""},
			{"marker=", "a.txt a/1 a/2 b&c c/d/1"},
		} {
			var pages []string
			target := "/bucket?" + tc.query
			for range 10 {
				got := listPage(t, srv.do(t, "GET", target, ""))
				pages = append(pages, got.entries())
				if got.IsTruncated != (got.NextMarker != "") || got.NextToken != "" || got.count() != -1 {
					t.Errorf("%q: not an answer of version 1: %+v", target, got)
				}
				if query, err := url.Parse(target); err != nil || got.Marker == nil || *got.Marker != query.Query().Get("marker") {
					t.Errorf("%q: marker = %v (%v)", target, got.Marker, err)
				}
				if !got.IsTruncated {
					break
				}
				query, _, _ := strings.Cut(tc.query, "&marker=")
				target = "/bucket?" + query + "&marker=" + url.QueryEscape(got.NextMarker)
			}
			if got := strings.Join(pages, "|"); got != tc.pages {
				t.Errorf("%q: pages %q, want %q", tc.query, got, tc.pages)
			}
		}

		got := listPage(t, srv.do(t, "GET", "/bucket?prefix=a.txt", ""))
		if len(got.Contents) != 1 || got.Contents[0].Owner == nil || got.Contents[0].Owner.ID != "alice-id" {
			t.Errorf("listing = %+v, want one object with its owner", got)
		}
		if got := srv.do(t, "GET", "/bucket", ""); strings.Contains(got.body, "KeyCount") || !strings.Contains(got.body, "<Marker></Marker>") {
			t.Errorf("answer of version 1 = %s", got.body)
		}
		listPage(t, srv.do(t, "GET", "/bucket?marker="+strings.Repeat("m", server.MaxKeyLength), ""))
		for _, query := range []string{
			"marker=" + strings.Repeat("m", server.MaxKeyLength+1), "max-keys=x",
			"start-after=a", "fetch-owner=true", "continuation-token=" + wrapListToken(listScope("bucket", "", ""), "a.txt"),
		} {
			srv.do(t, "GET", "/bucket?"+query, "").wantError(t, 400, "InvalidArgument")
		}
		srv.do(t, "GET", "/no-bucket", "").wantError(t, 404, "NoSuchBucket")
	})
}

func TestListStartAfter(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		for _, key := range []string{"a.txt", "a/1", "a/2", "b", "c/1"} {
			put(t, store, key, "body", nil)
		}
		srv := newServer(t, m, nil)
		for query, want := range map[string]string{
			"&start-after=a/1":              "a/2 b c/1",
			"&start-after=a/1x":             "a/2 b c/1",
			"&start-after=0":                "a.txt a/1 a/2 b c/1",
			"&start-after=z":                "",
			"&start-after=a/1&prefix=a":     "a/2",
			"&start-after=a/&delimiter=/":   "b c/",
			"&start-after=a/1&max-keys=0":   "",
			"&start-after=a.txt&max-keys=1": "a/1",
		} {
			got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2"+query, ""))
			if got.entries() != want || got.count() != len(strings.Fields(want)) {
				t.Errorf("%q: %d entries %q, want %q", query, got.count(), got.entries(), want)
			}
			if !strings.HasPrefix(query, "&start-after="+got.StartAfter) || got.StartAfter == "" || got.Marker != nil {
				t.Errorf("%q: start-after %q, marker %v", query, got.StartAfter, got.Marker)
			}
		}

		// A client repeats its start-after with each token.
		first := listPage(t, srv.do(t, "GET", "/bucket?list-type=2&max-keys=2&start-after=a.txt", ""))
		next := listPage(t, srv.do(t, "GET", "/bucket?list-type=2&max-keys=2&start-after=a.txt&continuation-token="+
			url.QueryEscape(first.NextToken), ""))
		if first.entries() != "a/1 a/2" || next.entries() != "b c/1" || next.IsTruncated {
			t.Errorf("pages = %q and %q", first.entries(), next.entries())
		}

		long := "/bucket?list-type=2&start-after=" + strings.Repeat("k", server.MaxKeyLength)
		listPage(t, srv.do(t, "GET", long, ""))
		srv.do(t, "GET", long+"k", "").wantError(t, 400, "InvalidArgument")
	})
}

func TestListEncodingType(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		srv := multipartServer(t, m)
		for _, key := range []string{"d +/100%", "d +/a&b~", "d +/é/1", "d +/é/2"} {
			put(t, store, key, "body", nil)
			srv.createUpload(t, "/bucket/"+encodeURL(key))
		}
		const all = "d%20%2B/100%25 d%20%2B/a%26b~ d%20%2B/%C3%A9/1 d%20%2B/%C3%A9/2"
		list := func(query string) listBody {
			t.Helper()
			got := listPage(t, srv.do(t, "GET", "/bucket?encoding-type=url&"+query, ""))
			if got.EncodingType != "url" {
				t.Errorf("%q: encoding type %q", query, got.EncodingType)
			}
			return got
		}

		if got := list("list-type=2&prefix=d%20%2B/&start-after=%20%2B"); got.entries() != all ||
			got.Prefix != "d%20%2B/" || got.StartAfter != "%20%2B" {
			t.Errorf("version 2 = %+v", got)
		}
		if got := list("prefix=d%20%2B/&delimiter=%C3%A9/&marker=d%20%2B/100%25"); got.Marker == nil ||
			*got.Marker != "d%20%2B/100%25" || got.Delimiter != "%C3%A9/" ||
			got.entries() != "d%20%2B/a%26b~ d%20%2B/%C3%A9/" {
			t.Errorf("version 1 = %+v", got)
		}
		// Decoded, the marker leads to the next page.
		first := list("max-keys=1")
		if first.NextMarker != "d%20%2B/100%25" {
			t.Errorf("next marker = %q", first.NextMarker)
		}
		if got := list("max-keys=1&marker=" + first.NextMarker); got.entries() != "d%20%2B/a%26b~" {
			t.Errorf("second page = %q", got.entries())
		}
		// So does a token, which is not encoded.
		if got := list("list-type=2&max-keys=3&continuation-token=" + list("list-type=2&max-keys=1").NextToken); got.entries() !=
			strings.TrimPrefix(all, "d%20%2B/100%25 ") {
			t.Errorf("page after the token = %q", got.entries())
		}

		if got := srv.uploads(t, "&encoding-type=url&prefix=d%20%2B/"); got != all {
			t.Errorf("uploads = %q, want %q", got, all)
		}
		if got := srv.do(t, "GET", "/bucket?uploads&encoding-type=url&prefix=d%20%2B/", "").body; !strings.Contains(got,
			"<Prefix>d%20%2B/</Prefix><EncodingType>url</EncodingType>") {
			t.Errorf("upload listing = %s", got)
		}

		for _, listing := range []string{"", "list-type=2&", "uploads&"} {
			for _, value := range []string{"", "URL", "base64"} {
				srv.do(t, "GET", "/bucket?"+listing+"encoding-type="+value, "").wantError(t, 400, "InvalidArgument")
			}
			if got := srv.do(t, "GET", "/bucket?"+strings.TrimSuffix(listing, "&"), ""); strings.Contains(got.body, "EncodingType") {
				t.Errorf("%q: encoding named without being asked for: %s", listing, got.body)
			}
		}
	})
}

// opaqueStore says itself that its tokens are no keys.
type opaqueStore struct{ common.Storage }

func (opaqueStore) KeyTokens() bool { return false }

func TestListMarkerUnsupportedStore(t *testing.T) {
	for name, inner := range map[string]common.Storage{
		"no capability":    &listStore{},
		"answered with no": opaqueStore{&listStore{}},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newServer(t, &storeManager{store: inner}, nil)
			for _, query := range []string{
				"", "?marker=a", "?marker=", "?max-keys=0", "?list-type=2&start-after=a", "?list-type=2&start-after=a&max-keys=0",
			} {
				srv.do(t, "GET", "/bucket"+query, "").wantError(t, 501, "NotImplemented")
			}
			srv.do(t, "GET", "/bucket?list-type=2&encoding-type=url", "").wantStatus(t, 200)
			srv.do(t, "GET", "/bucket?list-type=2&start-after=", "").wantStatus(t, 200)
		})
	}
}

// storeManager has one store for every bucket.
type storeManager struct {
	common.BucketManager
	store common.Storage
}

func (m *storeManager) Bucket(context.Context, string) (common.Storage, error) { return m.store, nil }

// A token belongs to the listing it was made for.
func TestListTokenMismatch(t *testing.T) {
	eachManager(t, func(t *testing.T, m common.BucketManager) {
		store := openBucket(t, m)
		if err := m.CreateBucket(t.Context(), "other"); err != nil {
			t.Fatal(err)
		}
		srv := newServer(t, m, nil)
		// The longest prefix and keys still give a token the server accepts.
		dir := strings.Repeat(strings.Repeat("d", 199)+"/", 5)
		for _, key := range []string{"p/1", "p/2", dir + "1", dir + "2"} {
			put(t, store, key, "body", nil)
		}
		first := func(query string) string {
			t.Helper()
			got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2&max-keys=1"+query, ""))
			if got.NextToken == "" {
				t.Fatalf("%q: no token", query)
			}
			return got.NextToken
		}
		next := func(target, token string) response {
			return srv.do(t, "GET", target+"&continuation-token="+url.QueryEscape(token), "")
		}

		token := first("&prefix=p/&delimiter=/")
		good := listPage(t, next("/bucket?list-type=2&prefix=p/&delimiter=/", token))
		if good.entries() != "p/2" || good.Token != token {
			t.Errorf("second page = %+v", good)
		}
		if got := listPage(t, next("/bucket?list-type=2&prefix="+dir, first("&prefix="+dir))); got.entries() != dir+"2" {
			t.Errorf("second page of a long prefix = %q", got.entries())
		}

		scope := listScope("bucket", "p/", "/")
		for name, tc := range map[string][2]string{
			"bucket":        {"/other?list-type=2&prefix=p/&delimiter=/", token},
			"prefix":        {"/bucket?list-type=2&prefix=p&delimiter=/", token},
			"no prefix":     {"/bucket?list-type=2&delimiter=/", token},
			"delimiter":     {"/bucket?list-type=2&prefix=p/&delimiter=1", token},
			"no delimiter":  {"/bucket?list-type=2&prefix=p/", token},
			"empty":         {"/bucket?list-type=2&prefix=p/&delimiter=/", ""},
			"not base64url": {"/bucket?list-type=2&prefix=p/&delimiter=/", "%" + token},
			"store's own":   {"/bucket?list-type=2&prefix=p/&delimiter=/", "p/1"},
			"cut short":     {"/bucket?list-type=2&prefix=p/&delimiter=/", token[:20]},
			"nothing after": {"/bucket?list-type=2&prefix=p/&delimiter=/", wrapListToken(scope, "")},
			"too long": {"/bucket?list-type=2&prefix=p/&delimiter=/",
				wrapListToken(scope, strings.Repeat("k", server.MaxContinueTokenLength))},
			"no keys wanted": {"/bucket?list-type=2&max-keys=0", token},
		} {
			t.Run(name, func(t *testing.T) {
				next(tc[0], tc[1]).wantError(t, 400, "InvalidArgument")
			})
		}
	})
}

// What a token points at is gone before the next page is asked for.
func TestListAcrossDeletedKey(t *testing.T) {
	keys := []string{"a.txt", "a/1", "a/2", "b", "c/1", "d"}
	for _, tc := range []struct{ query, want string }{
		{"&max-keys=1", "a.txt a/1 a/2 b c/1 d"},
		{"&max-keys=2", "a.txt a/1 a/2 b c/1 d"},
		{"&max-keys=4", "a.txt a/1 a/2 b c/1 d"},
		{"&max-keys=1&delimiter=/", "a.txt a/ b c/ d"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			eachManager(t, func(t *testing.T, m common.BucketManager) {
				store := openBucket(t, m)
				for _, key := range keys {
					put(t, store, key, "body", nil)
				}
				srv := newServer(t, m, nil)
				var seen []string
				token := ""
				for range len(keys) {
					got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2"+tc.query+token, ""))
					entries := strings.Fields(got.entries())
					seen = append(seen, entries...)
					if !got.IsTruncated {
						break
					}
					if len(entries) == 0 {
						t.Fatal("a page before the last one is empty")
					}
					last := entries[len(entries)-1]
					for _, key := range keys {
						if key == last || strings.HasSuffix(last, "/") && strings.HasPrefix(key, last) {
							srv.do(t, "DELETE", "/bucket/"+key, "").wantStatus(t, 204)
						}
					}
					token = "&continuation-token=" + url.QueryEscape(got.NextToken)
				}
				if got := strings.Join(seen, " "); got != tc.want {
					t.Errorf("pages = %q, want %q", got, tc.want)
				}
			})
		})
	}
}

// A listing states only what the store knows about an object.
func TestListObjectDetails(t *testing.T) {
	written := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	store := &fakeStore{Storage: &listStore{page: common.ListResult{Objects: []*common.ObjectInfo{
		{Key: "bare"},
		{Key: "encrypted", Metadata: &common.Metadata{Size: 99, ETag: `W/"tag"`, LastModified: written,
			Custom: map[string]string{markerFields[0]: "x"}}},
		{Key: "dir/key", Metadata: &common.Metadata{}},
	}}}}
	srv := newServer(t, &fakeManager{store: store}, nil)
	got := listPage(t, srv.do(t, "GET", "/bucket?list-type=2", ""))
	if got.entries() != "bare encrypted dir/key" {
		t.Fatalf("entries = %q", got.entries())
	}
	if bare := got.Contents[0]; bare != (listObject{Key: "bare"}) {
		t.Errorf("object without metadata = %+v", bare)
	}
	if want := (listObject{Key: "encrypted", ETag: `"tag"`, LastModified: "2025-01-02T03:04:05.000Z"}); got.Contents[1] != want {
		t.Errorf("encrypted object = %+v, want %+v", got.Contents[1], want)
	}
	if size := got.Contents[2].Size; size == nil || *size != 0 {
		t.Errorf("size of an empty object = %v", size)
	}

	// This store ignores the delimiter.
	srv.do(t, "GET", "/bucket?list-type=2&delimiter=/", "").wantError(t, 501, "NotImplemented")
	srv.do(t, "GET", "/bucket?list-type=2&delimiter=/&prefix=dir/", "").wantStatus(t, 200)
}
