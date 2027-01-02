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

package sigv4

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	algorithm   = "AWS4-HMAC-SHA256"
	algorithmV4 = "AWS4-ECDSA-P256-SHA256"

	scopeService    = "s3"
	scopeTerminator = "aws4_request"
	scopeDateFormat = "20060102"
	dateFormat      = "20060102T150405Z"

	maxExpiresSeconds = 604800

	headerAuthorization = "authorization"
	headerHost          = "host"
	headerDate          = "x-amz-date"
	headerPayload       = "x-amz-content-sha256"
	headerToken         = "x-amz-security-token" // #nosec G101 -- the name of a header, not a secret
	amzPrefix           = "x-amz-"
)

// The names of the presigned query, in lower case.
const (
	queryAlgorithm     = "x-amz-algorithm"
	queryCredential    = "x-amz-credential" // #nosec G101 -- the name of a parameter, not a secret
	queryDate          = "x-amz-date"
	queryExpires       = "x-amz-expires"
	querySignedHeaders = "x-amz-signedheaders"
	querySignature     = "x-amz-signature"
)

// authentication is the parsed authentication of a request, from either form.
type authentication struct {
	accessKeyID     string
	scopeDate       string
	scopeRegion     string
	scopeService    string
	scopeTerminator string
	date            time.Time
	expires         time.Duration
	signedHeaders   []string
	signature       []byte
	payload         string
	presigned       bool
}

// scope is the credential scope as it stands in a string to sign.
func (a *authentication) scope() string {
	return a.scopeDate + "/" + a.scopeRegion + "/" + a.scopeService + "/" + a.scopeTerminator
}

func malformed(what string) error {
	return fmt.Errorf("%w: %s", ErrMalformedAuthentication, what)
}

// parseAuth reads the authentication of a request from its header or from its
// query, and refuses a request that has both.
func parseAuth(headers map[string][]string, query url.Values) (*authentication, error) {
	params, err := authQuery(query)
	if err != nil {
		return nil, err
	}
	_, inHeader := headers[headerAuthorization]
	inQuery := false
	for _, name := range []string{
		queryAlgorithm, queryCredential, queryDate, queryExpires, querySignedHeaders, querySignature,
	} {
		if _, ok := params[name]; ok {
			inQuery = true
		}
	}
	_, tokenInHeader := headers[headerToken]
	_, tokenInQuery := params[headerToken]

	switch {
	case inHeader && inQuery:
		return nil, ErrAmbiguousAuthentication
	case !inHeader && !inQuery:
		return nil, ErrMissingAuthentication
	case tokenInHeader || tokenInQuery:
		return nil, ErrSessionToken
	case inHeader:
		return parseHeaderAuth(headers)
	default:
		return parseQueryAuth(headers, params)
	}
}

// authQuery picks the authentication parameters out of the query. Names are
// compared without case, so that a second spelling counts as a repetition.
func authQuery(query url.Values) (map[string]string, error) {
	params := make(map[string]string)
	for spelling, values := range query {
		name := strings.ToLower(spelling)
		switch name {
		case queryAlgorithm, queryCredential, queryDate, queryExpires, querySignedHeaders, querySignature,
			headerPayload, headerToken:
			if _, ok := params[name]; ok || len(values) > 1 {
				return nil, ErrAmbiguousAuthentication
			}
			params[name] = values[0]
		}
	}
	return params, nil
}

func parseHeaderAuth(headers map[string][]string) (*authentication, error) {
	value, _, err := single(headers, headerAuthorization)
	if err != nil {
		return nil, err
	}
	scheme, rest, _ := strings.Cut(value, " ")
	if err = checkAlgorithm(scheme); err != nil {
		return nil, err
	}
	fields := make(map[string]string, 3)
	for field := range strings.SplitSeq(rest, ",") {
		name, val, ok := strings.Cut(strings.TrimSpace(field), "=")
		if !ok {
			return nil, malformed("authorization header")
		}
		switch name {
		case "Credential", "SignedHeaders", "Signature":
		default:
			return nil, malformed("unknown authorization parameter")
		}
		if _, dup := fields[name]; dup {
			return nil, ErrAmbiguousAuthentication
		}
		fields[name] = val
	}

	auth := &authentication{}
	if err = auth.parse(fields["Credential"], fields["SignedHeaders"], fields["Signature"]); err != nil {
		return nil, err
	}
	date, _, err := single(headers, headerDate)
	if err != nil {
		return nil, err
	}
	if auth.date, err = parseDate(date); err != nil {
		return nil, err
	}
	payload, ok, err := single(headers, headerPayload)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInvalidPayloadMode
	}
	auth.payload = payload
	return auth, nil
}

func parseQueryAuth(headers map[string][]string, params map[string]string) (*authentication, error) {
	if err := checkAlgorithm(params[queryAlgorithm]); err != nil {
		return nil, err
	}
	auth := &authentication{presigned: true}
	err := auth.parse(params[queryCredential], params[querySignedHeaders], params[querySignature])
	if err != nil {
		return nil, err
	}
	if auth.date, err = parseDate(params[queryDate]); err != nil {
		return nil, err
	}
	seconds, err := strconv.ParseUint(params[queryExpires], 10, 32)
	if err != nil || seconds < 1 || seconds > maxExpiresSeconds {
		return nil, malformed("expiry")
	}
	auth.expires = time.Duration(seconds) * time.Second

	// A presigned request does not have to name its payload mode. When it
	// does, a signer may have left the value in the header or moved it to the
	// query.
	inHeader, hasHeader, err := single(headers, headerPayload)
	if err != nil {
		return nil, err
	}
	inQuery, hasQuery := params[headerPayload]
	switch {
	case hasHeader && hasQuery:
		return nil, ErrAmbiguousAuthentication
	case hasHeader:
		auth.payload = inHeader
	case hasQuery:
		auth.payload = inQuery
	default:
		auth.payload = payloadUnsigned
	}
	return auth, nil
}

// parse fills in the three values both forms share.
func (a *authentication) parse(credential, signedHeaders, signature string) error {
	// The access key is what stands before the last four parts, so one that
	// contains a slash still parses.
	parts := strings.Split(credential, "/")
	n := len(parts) - 4
	if n < 1 {
		return malformed("credential")
	}
	a.accessKeyID = strings.Join(parts[:n], "/")
	if a.accessKeyID == "" {
		return malformed("credential")
	}
	a.scopeDate, a.scopeRegion, a.scopeService, a.scopeTerminator = parts[n], parts[n+1], parts[n+2], parts[n+3]

	a.signedHeaders = strings.Split(signedHeaders, ";")
	for i, name := range a.signedHeaders {
		// Strictly ascending order also excludes a repeated name.
		if !isLowerToken(name) || (i > 0 && a.signedHeaders[i-1] >= name) {
			return malformed("signed headers")
		}
	}

	var ok bool
	if a.signature, ok = decodeDigest(signature); !ok {
		return malformed("signature")
	}
	return nil
}

func checkAlgorithm(name string) error {
	switch name {
	case algorithm:
		return nil
	case algorithmV4:
		return ErrNotImplemented
	default:
		return malformed("algorithm")
	}
}

func parseDate(value string) (time.Time, error) {
	// time.Parse also accepts fractions of a second; the length excludes them.
	if len(value) != len(dateFormat) {
		return time.Time{}, malformed("date")
	}
	date, err := time.Parse(dateFormat, value)
	if err != nil {
		return time.Time{}, malformed("date")
	}
	return date, nil
}

// single returns the value of a header that may be sent only once.
func single(headers map[string][]string, name string) (value string, ok bool, err error) {
	values := headers[name]
	switch len(values) {
	case 0:
		return "", false, nil
	case 1:
		return strings.TrimSpace(values[0]), true, nil
	default:
		return "", false, ErrAmbiguousAuthentication
	}
}

// decodeDigest decodes a SHA-256 or HMAC-SHA-256 value from hexadecimal.
func decodeDigest(s string) ([]byte, bool) {
	if len(s) != hex.EncodedLen(sha256.Size) {
		return nil, false
	}
	b, err := hex.DecodeString(s)
	return b, err == nil
}

// isLowerToken reports whether s is a header name in lower case.
func isLowerToken(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return s != ""
}
