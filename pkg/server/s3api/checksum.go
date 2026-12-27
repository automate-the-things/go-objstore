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
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"net/http"
	"strings"
)

const (
	checksumPrefix          = "X-Amz-Checksum-"
	checksumAlgorithmHeader = "X-Amz-Sdk-Checksum-Algorithm"
	trailerHeader           = "X-Amz-Trailer"

	// The digests that are never accepted.
	md5Header  = "Content-Md5"
	sha1Header = checksumPrefix + "Sha1"
	sha1Name   = "SHA1"
)

var (
	castagnoliTable = crc32.MakeTable(crc32.Castagnoli)
	nvmeTable       = crc64.MakeTable(0x9a6c9329ac4bc9b5) // reflected, as hash/crc64 wants it
)

// checksums holds the algorithms served, by the name of the header or trailer
// that carries the value.
var checksums = map[string]func() hash.Hash{
	checksumPrefix + "Crc32":     func() hash.Hash { return crc32.NewIEEE() },
	checksumPrefix + "Crc32c":    func() hash.Hash { return crc32.New(castagnoliTable) },
	checksumPrefix + "Crc64nvme": func() hash.Hash { return crc64.New(nvmeTable) },
	checksumPrefix + "Sha256":    sha256.New,
}

// checksum is the one a request states for its payload.
type checksum struct {
	name   string
	stated http.Header // the headers or trailer that hold the value
	sum    hash.Hash
}

// refuseWeakChecksum refuses MD5 and SHA-1 by name, in each form a request can
// state them, so that a client learns what to send instead.
func refuseWeakChecksum(header http.Header) error {
	if _, ok := header[md5Header]; ok {
		return errWeakChecksum("Content-MD5")
	}
	_, stated := header[sha1Header]
	for name := range strings.SplitSeq(strings.Join(header.Values(trailerHeader), ","), ",") {
		stated = stated || strings.EqualFold(strings.TrimSpace(name), sha1Header)
	}
	if stated {
		return errWeakChecksum(strings.ToLower(sha1Header))
	}
	for _, name := range []string{checksumAlgorithmHeader, uploadChecksumHeader} {
		for _, algorithm := range header.Values(name) {
			if strings.EqualFold(strings.TrimSpace(algorithm), sha1Name) {
				return errWeakChecksum(sha1Name + " in " + strings.ToLower(name))
			}
		}
	}
	return nil
}

// parseChecksum returns the checksum of a request, or nil when it has none. One
// that cannot be verified is refused, never ignored.
func parseChecksum(req *request) (*checksum, error) {
	header := req.r.Header
	if len(req.r.Trailer) > 0 {
		// A trailer of HTTP itself is not signed and nothing here reads it.
		return nil, errNotImplemented
	}
	var found []*checksum
	add := func(name string, stated http.Header) error {
		create, ok := checksums[http.CanonicalHeaderKey(name)]
		if !ok {
			return errNotImplemented
		}
		found = append(found, &checksum{name: name, stated: stated, sum: create()})
		return nil
	}
	for name, values := range header {
		if !strings.HasPrefix(name, checksumPrefix) {
			continue
		}
		for range values {
			if err := add(name, header); err != nil {
				return nil, err
			}
		}
	}
	if trailers := header.Values(trailerHeader); len(trailers) > 0 {
		for name := range strings.SplitSeq(strings.Join(trailers, ","), ",") {
			if err := add(strings.TrimSpace(name), req.trailer); err != nil {
				return nil, err
			}
		}
	}
	algorithms := header.Values(checksumAlgorithmHeader)
	for _, algorithm := range algorithms {
		if _, ok := checksums[http.CanonicalHeaderKey(checksumPrefix+algorithm)]; !ok {
			return nil, errNotImplemented
		}
	}
	switch {
	case len(found) > 1, len(found) == 0 && len(algorithms) > 0:
		return nil, errInvalidChecksum
	case len(found) == 0:
		return nil, nil
	}
	return found[0], nil
}

// value is the checksum of what was read, as a header states it.
func (c *checksum) value() string {
	return base64.StdEncoding.EncodeToString(c.sum.Sum(nil))
}

// verify compares the checksum of the whole payload with the stated one.
func (c *checksum) verify() error {
	want, err := base64.StdEncoding.DecodeString(c.stated.Get(c.name))
	if err != nil || len(want) != c.sum.Size() {
		return errInvalidChecksum
	}
	if !bytes.Equal(want, c.sum.Sum(nil)) {
		return errBadDigest
	}
	return nil
}
