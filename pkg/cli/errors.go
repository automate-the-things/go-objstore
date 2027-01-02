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

package cli

import (
	"errors"
	"fmt"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var (
	// Configuration errors

	// ErrBackendPathRequired is returned when backend-path is required but not set.
	ErrBackendPathRequired = errors.New("backend-path is required for local backend")

	// ErrBackendBucketRequired is returned when backend-bucket is required but not set.
	ErrBackendBucketRequired = errors.New("backend-bucket is required")

	// ErrBackendRegionRequired is returned when backend-region is required but not set.
	ErrBackendRegionRequired = errors.New("backend-region is required")

	// ErrUnsupportedBackend is returned when an unsupported backend is specified.
	ErrUnsupportedBackend = errors.New("unsupported backend")

	// ErrUnsupportedOutputFormat is returned when an unsupported output format is specified.
	ErrUnsupportedOutputFormat = errors.New("unsupported output format")

	// ErrPolicyManagedByProvider is returned when trying to apply policies that are managed by the cloud provider.
	ErrPolicyManagedByProvider = errors.New("policy application is managed by cloud provider")

	// errPolicyActionsFailed is returned when some actions of the lifecycle policies failed.
	errPolicyActionsFailed = errors.New("lifecycle policies applied with errors, failed actions")

	// ErrMetadataNotFound is returned when metadata is not found.
	ErrMetadataNotFound = errors.New("metadata not found")

	// ErrGlacierArchiverUnavailable is returned when an archive lifecycle
	// policy is added in local mode but the glacier archiver is not compiled
	// into the binary.
	ErrGlacierArchiverUnavailable = errors.New("archive policies require the glacier archiver, which is not compiled into this binary (rebuild with -tags glacier)")

	// ErrArchiveVaultRequired is returned when an archive lifecycle policy is
	// added in local mode without a configured glacier vault.
	ErrArchiveVaultRequired = errors.New("archive policies require a glacier vault: set archive-vault-name (and optionally archive-region) in the CLI configuration")

	// ErrReplicationRequiresServer is returned when a replication command is
	// run in local mode. It wraps common.ErrReplicationNotSupported so callers
	// can still match the typed error with errors.Is.
	ErrReplicationRequiresServer = fmt.Errorf("%w in local CLI mode: connect to an objstore server with --server to manage replication", common.ErrReplicationNotSupported)
)

// CredentialUnavailableError reports that a backend credential is configured
// but could not be read out of the locked memory holding it — the enclave was
// destroyed, e.g. by a credential rotation or a Config teardown after the
// protected path was chosen.
//
// It is deliberately NOT a fallback to the deprecated plain-string field:
// authenticating with whatever stale value happens to sit there after the
// protected path was chosen is a fail-open. Callers match the underlying
// cause, which Unwrap exposes — typically enclave.ErrEnclaveDestroyed.
type CredentialUnavailableError struct {
	// Credential names the credential, for example "backend access key".
	Credential string

	// Err is why it could not be read.
	Err error
}

// Error implements error.
func (e *CredentialUnavailableError) Error() string {
	return "cli: " + e.Credential + " unavailable: " + e.Err.Error()
}

// Unwrap returns the underlying cause, so errors.Is reaches
// enclave.ErrEnclaveDestroyed.
func (e *CredentialUnavailableError) Unwrap() error { return e.Err }
