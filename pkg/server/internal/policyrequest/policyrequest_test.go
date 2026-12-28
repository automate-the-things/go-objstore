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

package policyrequest

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// TestRefuseBucket: an empty body names no bucket, and a body that cannot
// be decoded in full is refused instead of read as one without a bucket.
func TestRefuseBucket(t *testing.T) {
	for body, want := range map[string]error{
		"":                                  nil,
		" \n":                               nil,
		"null":                              ErrMalformed,
		" null\n":                           ErrMalformed,
		"{}":                                nil,
		`{"bucket":""}`:                     nil,
		`{"bucket":null}`:                   nil,
		`{"bucket":"photos"}`:               ErrNamesBucket,
		`{"bucket":7}`:                      ErrNamesBucket,
		`{"bucket":"photos","bucket":""}`:   ErrNamesBucket,
		`{"bucket":"","bucket":"photos"}`:   ErrNamesBucket,
		`{"bucket":"photos","bucket":null}`: ErrNamesBucket,
		`{"bucket":`:                        ErrMalformed,
		`[{"bucket":"photos"}]`:             ErrMalformed,
		`{}{"bucket":"photos"}`:             ErrMalformed,
		"bucket=photos":                     ErrMalformed,
	} {
		if err := RefuseBucket([]byte(body)); !errors.Is(err, want) {
			t.Errorf("RefuseBucket(%q) = %v, want %v", body, err, want)
		}
	}
}

// TestRefuseBucket_BodyLimit: a body of the limit is accepted, and one byte more
// is refused by its size, also when it could not be decoded.
func TestRefuseBucket_BodyLimit(t *testing.T) {
	object := []byte(`{"id":"` + strings.Repeat("x", maxBody-len(`{"id":""}`)) + `"}`)
	if err := RefuseBucket(object); err != nil {
		t.Errorf("%d bytes: error %v, want none", len(object), err)
	}
	for name, body := range map[string][]byte{
		"object": append([]byte(" "), object...),
		"spaces": bytes.Repeat([]byte(" "), maxBody+1),
		"broken": bytes.Repeat([]byte("{"), maxBody+1),
	} {
		err := RefuseBucket(body)
		var tooLarge *http.MaxBytesError
		if !errors.Is(err, ErrMalformed) || !errors.As(err, &tooLarge) || tooLarge.Limit != maxBody {
			t.Errorf("%s of %d bytes: error %v, want a limit of %d", name, len(body), err, maxBody)
		}
	}
}

// TestRefuseBucketRequest_RepeatedParameter: a bucket parameter given more
// than once is refused whatever the order and the values, so no value is ignored.
func TestRefuseBucketRequest_RepeatedParameter(t *testing.T) {
	for query, want := range map[string]error{
		"":                      nil,
		"bucket=":               nil,
		"bucket=photos":         ErrNamesBucket,
		"bucket=&bucket=photos": ErrNamesBucket,
		"bucket=photos&bucket=": ErrNamesBucket,
		"bucket=&bucket=":       ErrNamesBucket,
	} {
		r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "/policies?"+query, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if err := RefuseBucketRequest(r); !errors.Is(err, want) {
			t.Errorf("RefuseBucketRequest(%q) = %v, want %v", query, err, want)
		}
	}
}

// TestRefuseBucketRequest_MalformedQuery: a query pair that cannot be
// decoded is refused, since it could name a bucket.
func TestRefuseBucketRequest_MalformedQuery(t *testing.T) {
	for _, query := range []string{"bucket=%zz", "bucket=photos%", "%zz=photos", "bucket=&bucket=%zz", "prefix=a;bucket=photos"} {
		r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "/policies/apply?"+query, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if err := RefuseBucketRequest(r); !errors.Is(err, ErrQueryMalformed) {
			t.Errorf("RefuseBucketRequest(%q) = %v, want %v", query, err, ErrQueryMalformed)
		}
	}
}

// endlessSpaces is a body without an end. It counts the bytes that were read.
type endlessSpaces struct{ read int }

func (e *endlessSpaces) Read(p []byte) (int, error) {
	if e.read > 4*maxBody {
		return 0, errors.New("read past every limit")
	}
	for i := range p {
		p[i] = ' '
	}
	e.read += len(p)
	return len(p), nil
}

// TestRefuseBucketRequest_BodyLimit: the body is read up to a limit of
// this package, and up to a lower one that the caller has set.
func TestRefuseBucketRequest_BodyLimit(t *testing.T) {
	for _, tc := range []struct{ callerLimit, want int64 }{
		{0, maxBody},
		{64, 64},
		{2 * maxBody, maxBody},
	} {
		body := &endlessSpaces{}
		r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "/policies/apply", body)
		if err != nil {
			t.Fatal(err)
		}
		if tc.callerLimit > 0 {
			r.Body = http.MaxBytesReader(nil, r.Body, tc.callerLimit)
		}
		err = RefuseBucketRequest(r)
		var tooLarge *http.MaxBytesError
		if !errors.As(err, &tooLarge) || tooLarge.Limit != tc.want {
			t.Errorf("caller limit %d: error %v, want a limit of %d", tc.callerLimit, err, tc.want)
		}
		if body.read > 2*maxBody {
			t.Errorf("caller limit %d: %d bytes were read", tc.callerLimit, body.read)
		}
	}
}
