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
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// queryParam is one encoded query parameter.
type queryParam struct {
	name  string
	value string
}

// ParseQuery splits a raw query as the signature covers it. A plus sign stays a
// plus sign: S3 encodes a space as %20 only. That is why a server must read the
// parameters of a verified request with it, and not with net/url.
func ParseQuery(raw string) (url.Values, error) {
	params := make(url.Values)
	for pair := range strings.SplitSeq(raw, "&") {
		if pair == "" {
			continue
		}
		rawName, rawValue, _ := strings.Cut(pair, "=")
		name, err := url.PathUnescape(rawName)
		if err != nil {
			return nil, malformed("query encoding")
		}
		value, err := url.PathUnescape(rawValue)
		if err != nil {
			return nil, malformed("query encoding")
		}
		params.Add(name, value)
	}
	return params, nil
}

// collectHeaders returns the headers of r by lower-case name, with the two that
// net/http moves out of the header map put back.
func collectHeaders(r *http.Request) map[string][]string {
	headers := make(map[string][]string, len(r.Header)+2)
	for name, values := range r.Header {
		lower := strings.ToLower(name)
		headers[lower] = append(headers[lower], values...)
	}
	delete(headers, headerHost)
	if r.Host != "" {
		headers[headerHost] = []string{r.Host}
	}
	delete(headers, "content-length")
	if r.ContentLength >= 0 {
		headers["content-length"] = []string{strconv.FormatInt(r.ContentLength, 10)}
	}
	return headers
}

// checkSignedHeaders requires host and every x-amz-* header of the request to
// be signed, so that none can be added or changed on the way.
func checkSignedHeaders(headers map[string][]string, signed []string) error {
	if !slices.Contains(signed, headerHost) {
		return ErrUnsignedHeader
	}
	for name := range headers {
		if strings.HasPrefix(name, amzPrefix) && !slices.Contains(signed, name) {
			return ErrUnsignedHeader
		}
	}
	return nil
}

// canonicalRequest builds the canonical request. The path is the decoded one;
// it is encoded again without being cleaned, since `a//b` and `a/../b` are
// different keys.
func canonicalRequest(method, path string, query url.Values, headers map[string][]string,
	signed []string, payload string,
) (string, error) {
	var b strings.Builder
	b.WriteString(method)
	b.WriteByte('\n')
	if path == "" {
		path = "/"
	}
	writeEncoded(&b, path, true)
	b.WriteByte('\n')
	b.WriteString(canonicalQuery(query))
	b.WriteByte('\n')
	for _, name := range signed {
		values, ok := headers[name]
		if !ok {
			return "", fmt.Errorf("%w: a signed header is absent", ErrSignatureMismatch)
		}
		b.WriteString(name)
		b.WriteByte(':')
		for i, value := range values {
			if i > 0 {
				b.WriteByte(',')
			}
			writeCollapsed(&b, value)
		}
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.WriteString(strings.Join(signed, ";"))
	b.WriteByte('\n')
	b.WriteString(payload)
	return b.String(), nil
}

// canonicalQuery encodes the parameters and sorts them by encoded name, then
// by encoded value. The signature itself is left out.
func canonicalQuery(query url.Values) string {
	encoded := make([]queryParam, 0, len(query))
	for name, values := range query {
		if strings.EqualFold(name, querySignature) {
			continue
		}
		for _, value := range values {
			encoded = append(encoded, queryParam{name: encode(name), value: encode(value)})
		}
	}
	slices.SortFunc(encoded, func(a, b queryParam) int {
		return cmp.Or(strings.Compare(a.name, b.name), strings.Compare(a.value, b.value))
	})
	var b strings.Builder
	for i, p := range encoded {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.name)
		b.WriteByte('=')
		b.WriteString(p.value)
	}
	return b.String()
}

// stringToSign builds the string whose HMAC is the request signature.
func stringToSign(auth *authentication, canonical string) string {
	digest := sha256.Sum256([]byte(canonical))
	return algorithm + "\n" + auth.date.Format(dateFormat) + "\n" + auth.scope() + "\n" +
		hex.EncodeToString(digest[:])
}

func encode(s string) string {
	var b strings.Builder
	writeEncoded(&b, s, false)
	return b.String()
}

// writeEncoded percent-encodes every byte S3 does not leave as it is.
func writeEncoded(b *strings.Builder, s string, keepSlash bool) {
	const digits = "0123456789ABCDEF"
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '.', c == '_', c == '~', c == '/' && keepSlash:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(digits[c>>4])
			b.WriteByte(digits[c&0x0f])
		}
	}
}

// writeCollapsed writes a header value trimmed, with each run of spaces inside
// it reduced to one.
func writeCollapsed(b *strings.Builder, value string) {
	value = strings.TrimSpace(value)
	for i := range len(value) {
		if value[i] == ' ' && value[i-1] == ' ' {
			continue
		}
		b.WriteByte(value[i])
	}
}
