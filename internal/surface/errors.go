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

package surface

import "errors"

// The errors of a baseline and its comparison. The error that wraps one names
// the surface, file or symbol, so most texts are the end of a sentence.
var (
	errNotSemver       = errors.New("is not a semantic version")
	errIncompatible    = errors.New("has an incompatible change")
	errReopened        = errors.New("reopens a frozen major version")
	errUnrecorded      = errors.New("has a compatible addition that is not recorded")
	errUnendedLine     = errors.New("the last line has no end")
	errMalformedLine   = errors.New("names no symbol and kind")
	errNoUpgradeData   = errors.New("has none")
	errNoTags          = errors.New("the repository has no release tag")
	errUpgradeChanged  = errors.New("of a release must stay as the main branch has it")
	errNoPackages      = errors.New("no Go packages")
	errNoDescriptor    = errors.New("the generated code has no descriptor")
	errProtoSource     = errors.New("changed since the generated code was last compared with it")
	errNotGenerated    = errors.New("the generated code has another contract")
	errNotRegistered   = errors.New("the generated server does not have the RPCs of the contract")
	errNoTrustedBase   = errors.New("no baseline of the main branch to compare with")
	errNoCgoFile       = errors.New("has no cgo file")
	errHeaderSections  = errors.New("the header does not have the sections cgo writes")
	errHeaderLine      = errors.New("has a declaration that cannot be listed")
	errHeaderFunctions = errors.New("the header declares no function")
	errToolSchema      = errors.New("want object")
	errListedTwice     = errors.New("is listed twice")
	errNoArgument      = errors.New("has no schema")
	errArgumentType    = errors.New("the argument has no type")
)

// The errors of the list of surfaces and the version sources it names.
var (
	errTrailingData    = errors.New("data after the value")
	errSourceForm      = errors.New("the version source is contradictory")
	errNoPattern       = errors.New("a form without a version field needs a pattern that finds it")
	errNotOneVersion   = errors.New("the content is not one version")
	errNoMatch         = errors.New("nothing matches")
	errCapture         = errors.New("must capture the version in its one group")
	errConstant        = errors.New("no usable constant")
	errVersionMismatch = errors.New("which is not the project version")
	errName            = errors.New("the name is empty or used twice")
	errKind            = errors.New("unknown kind")
	errNoRule          = errors.New("a compatibility rule is missing")
	errNoNote          = errors.New("a form without a version field needs a note")
	errBaselinePath    = errors.New("is not a path from the repository root")
	errNoSpecRow       = errors.New("the SPEC has no public-surface-stability row")
	errSpecList        = errors.New("the SPEC row has no list of surfaces")
	errNotInSpec       = errors.New("the SPEC row does not name")
	errNotInList       = errors.New("the SPEC row names a surface without an entry")
	errSDKName         = errors.New("an SDK's name is \"sdk-\" and its directory in")
	errSDKSource       = errors.New("the version source is not in the SDK's directory")
	errNoSDK           = errors.New("has no entry named")
	errNoKind          = errors.New("the list has no surface of kind")
)
