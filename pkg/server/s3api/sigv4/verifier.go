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

// Package sigv4 verifies S3 requests signed with AWS Signature Version 4.
//
// It checks the signature of a request, in the Authorization header or in a
// presigned query, and returns the principal behind the access key with a body
// reader that checks the payload while it is read. It knows nothing about
// storage.
//
// Signature Version 4 has no nonce: a request captured in transit can be sent
// again until its date is more than MaxClockSkew old, and a presigned request
// until it expires. TLS is the guard against that.
package sigv4

import (
	"context"
	"crypto/hmac"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jeremyhahn/go-enclave"

	"github.com/jeremyhahn/go-objstore/pkg/adapters"
)

// MaxClockSkew is how far the date of a request may be from the clock of the
// verifier, in either direction.
const MaxClockSkew = 15 * time.Minute

var (
	// ErrMisconfigured reports a Verifier without a key resolver or a region.
	ErrMisconfigured = errors.New("sigv4: verifier has no key resolver or no region")

	// ErrMissingAuthentication reports a request that carries no signature.
	ErrMissingAuthentication = errors.New("sigv4: request is not signed")

	// ErrAmbiguousAuthentication reports a request signed both in the header
	// and in the query, or one that repeats an authentication parameter.
	ErrAmbiguousAuthentication = errors.New("sigv4: more than one authentication value")

	// ErrMalformedAuthentication reports authentication parameters that are
	// missing or cannot be parsed.
	ErrMalformedAuthentication = errors.New("sigv4: malformed authentication")

	// ErrNotImplemented reports Signature Version 4A, which is not verified.
	ErrNotImplemented = errors.New("sigv4: signature version 4A is not implemented")

	// ErrSessionToken reports temporary credentials. A KeyResolver has no way
	// to check a session token, so one is refused and never ignored.
	ErrSessionToken = errors.New("sigv4: session tokens are not supported")

	// ErrInvalidScope reports a credential scope for another day, region or
	// service.
	ErrInvalidScope = errors.New("sigv4: credential scope does not match")

	// ErrRequestTimeTooSkewed reports a date further than MaxClockSkew from
	// the clock of the verifier.
	ErrRequestTimeTooSkewed = errors.New("sigv4: request time too skewed")

	// ErrRequestExpired reports a presigned request used after its expiry.
	ErrRequestExpired = errors.New("sigv4: presigned request has expired")

	// ErrUnsignedHeader reports a host or x-amz-* header that is not signed.
	ErrUnsignedHeader = errors.New("sigv4: a header that must be signed is not")

	// ErrUnknownAccessKey is returned by a KeyResolver, possibly wrapped, for
	// an access key that does not exist or may not be used.
	ErrUnknownAccessKey = errors.New("sigv4: unknown access key")

	// ErrSignatureMismatch reports a request, chunk or trailer signature that
	// does not match.
	ErrSignatureMismatch = errors.New("sigv4: signature does not match")

	// ErrInvalidPayloadMode reports an x-amz-content-sha256 value that is
	// missing or not known.
	ErrInvalidPayloadMode = errors.New("sigv4: missing or invalid x-amz-content-sha256")

	// ErrInsecurePayload reports an unsigned payload on a connection without
	// TLS.
	ErrInsecurePayload = errors.New("sigv4: an unsigned payload needs TLS")
)

// KeyResolver finds the principal and the secret behind an access key.
type KeyResolver interface {
	// ResolveAccessKey returns the principal and the secret key of
	// accessKeyID. The identifier comes from the client and is not yet
	// authenticated. The resolver keeps ownership of the returned handle: the
	// verifier reads it during Verify and does not destroy it. An access key
	// that does not exist is an error that wraps ErrUnknownAccessKey.
	ResolveAccessKey(ctx context.Context, accessKeyID string) (*adapters.Principal, enclave.ByteAccess, error)
}

// Verifier verifies signed requests. Its fields are set before first use and
// not changed after; Verify may then be called concurrently.
type Verifier struct {
	// Keys resolves access keys. Required.
	Keys KeyResolver

	// Region is the only region accepted in a credential scope. Required.
	Region string

	// Now is the clock; nil means time.Now.
	Now func() time.Time

	// TLSTerminated states that TLS ends in front of this server, so a request
	// that arrives without TLS did cross the network with it. Only then are
	// unsigned payloads accepted on a plain connection.
	TLSTerminated bool
}

// Result is a verified request.
type Result struct {
	// Principal is what the KeyResolver returned for the access key.
	Principal *adapters.Principal

	// Body replaces the body of the request. It yields the payload without its
	// transfer framing and checks it on the way: a payload that fails returns
	// an error where io.EOF would be. The payload is therefore only verified
	// once Body has returned io.EOF. It is never nil.
	Body io.ReadCloser

	// ContentLength is the length of what Body yields, or -1 when the request
	// does not state it. For a streamed payload it is the decoded length.
	ContentLength int64

	// PayloadSigned reports whether the signature covers the payload. If not,
	// Body yields whatever arrived.
	PayloadSigned bool

	// Trailer holds the trailer of a streamed payload, such as a checksum. It
	// is empty until Body has returned io.EOF. The names are those the request
	// declared; comparing a checksum with the payload is left to the caller.
	Trailer http.Header
}

// Verify checks the signature of r, a request as an http.Server received it:
// the path, the query and the headers must not have been rewritten. The body
// is not read; read Result.Body in its place and close it when done.
func (v *Verifier) Verify(r *http.Request) (*Result, error) {
	if v.Keys == nil || v.Region == "" {
		return nil, ErrMisconfigured
	}
	query, err := parseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	headers := collectHeaders(r)
	auth, err := parseAuth(headers, query)
	if err != nil {
		return nil, err
	}
	if err = v.checkScope(auth); err != nil {
		return nil, err
	}
	if err = v.checkTime(auth); err != nil {
		return nil, err
	}
	if err = checkSignedHeaders(headers, auth.signedHeaders); err != nil {
		return nil, err
	}
	mode, err := parsePayload(auth.payload)
	if err != nil {
		return nil, err
	}
	if mode.unsigned() && r.TLS == nil && !v.TLSTerminated {
		return nil, ErrInsecurePayload
	}
	canonical, err := canonicalRequest(r.Method, r.URL.Path, query, headers, auth.signedHeaders, auth.payload)
	if err != nil {
		return nil, err
	}

	principal, key, err := v.deriveKey(r.Context(), auth)
	if err != nil {
		return nil, err
	}
	want, err := key.sign(stringToSign(auth, canonical))
	if err != nil {
		key.clear()
		return nil, err
	}
	if !hmac.Equal(want, auth.signature) {
		key.clear()
		return nil, ErrSignatureMismatch
	}
	return v.result(r, headers, auth, mode, principal, key)
}

// result builds the Result of a request whose signature matched. It takes over
// key.
func (v *Verifier) result(r *http.Request, headers map[string][]string, auth *authentication,
	mode payloadMode, principal *adapters.Principal, key *signingKey,
) (*Result, error) {
	src := r.Body
	if src == nil {
		src = http.NoBody
	}
	res := &Result{Principal: principal, ContentLength: r.ContentLength, PayloadSigned: !mode.unsigned()}
	switch mode {
	case modeUnsigned:
		key.clear()
		res.Body = src
	case modeDigest:
		key.clear()
		body, err := newDigestReader(src, auth.payload, r.ContentLength)
		if err != nil {
			return nil, err
		}
		res.Body = body
	default:
		body, err := newChunkReader(r.Context(), src, headers, auth, mode, key)
		if err != nil {
			key.clear()
			return nil, err
		}
		res.Body, res.Trailer, res.ContentLength = body, body.trailer, body.left
	}
	return res, nil
}

// checkScope compares the credential scope with the request date and with the
// region this verifier serves.
func (v *Verifier) checkScope(auth *authentication) error {
	if auth.scopeDate != auth.date.Format(scopeDateFormat) || auth.scopeRegion != v.Region ||
		auth.scopeService != scopeService || auth.scopeTerminator != scopeTerminator {
		return ErrInvalidScope
	}
	return nil
}

// checkTime refuses a request dated too far from now, and a presigned one
// after its expiry. A presigned request may be older than MaxClockSkew: its own
// expiry bounds it.
func (v *Verifier) checkTime(auth *authentication) error {
	now := time.Now
	if v.Now != nil {
		now = v.Now
	}
	age := now().Sub(auth.date)
	if age < -MaxClockSkew {
		return ErrRequestTimeTooSkewed
	}
	if auth.presigned {
		if age > auth.expires {
			return ErrRequestExpired
		}
		return nil
	}
	if age > MaxClockSkew {
		return ErrRequestTimeTooSkewed
	}
	return nil
}
