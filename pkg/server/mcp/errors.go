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

package mcp

import (
	"errors"
	"fmt"

	"github.com/jeremyhahn/go-objstore/pkg/common"
)

var (
	// Tool and parameter errors

	// ErrUnknownTool is returned when an unknown tool is requested.
	ErrUnknownTool = errors.New("unknown tool")

	// ErrMissingParameter is returned when a required parameter is missing.
	ErrMissingParameter = errors.New("missing parameter")

	// ErrInvalidParameter is returned when a parameter has an invalid value or
	// type. It wraps common.ErrInvalidArgument so common.Classify maps it to
	// CodeInvalidArgument.
	ErrInvalidParameter = fmt.Errorf("invalid parameter: %w", common.ErrInvalidArgument)

	// ErrInvalidBase64Data is returned when the data parameter is not valid
	// base64. Object data is base64-encoded on the MCP transport.
	ErrInvalidBase64Data = errors.New("data must be base64-encoded")

	// ErrInvalidAction is returned when an invalid policy action is specified.
	ErrInvalidAction = errors.New("action must be 'delete' or 'archive'")

	// ErrDestinationTypeRequired is returned when destination_type is required for archive action.
	ErrDestinationTypeRequired = errors.New("destination_type required for archive action")

	// Server errors

	// ErrUnknownServerMode is returned when an unknown server mode is specified.
	ErrUnknownServerMode = errors.New("unknown server mode")

	// Resource errors

	// ErrResourceSubscriptionsNotImplemented is returned when resource subscriptions are not yet implemented.
	ErrResourceSubscriptionsNotImplemented = errors.New("resource subscriptions not yet implemented")

	// Policy errors

	// ErrRetentionMustNotBeNegative is returned when retention_seconds is zero,
	// negative, fractional or too large. It wraps common.ErrInvalidRetention so
	// common.Classify maps it to CodeInvalidArgument.
	ErrRetentionMustNotBeNegative = fmt.Errorf("retention_seconds must be greater than zero: %w", common.ErrInvalidRetention)

	// ErrPolicyAlreadyExists is returned when attempting to add a policy that
	// already exists. It wraps common.ErrAlreadyExists so common.Classify maps
	// it (and any error wrapping it) to CodeAlreadyExists.
	ErrPolicyAlreadyExists = fmt.Errorf("policy already exists: %w", common.ErrAlreadyExists)

	// ErrPolicyNotFound is returned when a policy is not found.
	ErrPolicyNotFound = errors.New("policy not found")

	// ErrPolicyNil is returned when a policy is nil.
	ErrPolicyNil = errors.New("policy cannot be nil")
)
