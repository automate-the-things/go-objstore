# shellcheck shell=sh disable=SC2034
# tool-pins.sh — the pins of the analysis tools the devcontainer's toolchain
# image carries. Sourced, never run.
#
# Read by the devcontainer's tools stage (scripts/install-tools.sh sources it)
# and by the Makefile, which feeds the file into the toolchain image's content
# tag. NAME=value lines only, comments on their own lines: the file is both
# make and sh, and make would keep a trailing comment's leading space in the
# value.
#
# Every pin tracks the tool's latest upstream release; a pin exists only so a
# build is reproducible. Never @latest, never an older version than upstream's.
#
# Raise with `go list -m github.com/golangci/golangci-lint/v2@latest`, and the
# Makefile's GOLANGCI_LINT_VERSION with it.
GOLANGCI_VERSION=v2.14.0
# Raise with `go list -m github.com/securego/gosec/v2@latest`.
GOSEC_VERSION=v2.30.0
# gosec is built against this x/tools: the v0.49.0 its go.mod names cannot read
# the export data (version 5) Go 1.27 writes, so every import fails to type-check.
XTOOLS_VERSION=v0.53.0
# golang.org/x/net for the build modules of gosec and trivy: the versions their
# own go.mod files name (v0.61.0 and v0.62.0) are older than the release the
# toolchain image's trivy scan accepts (v0.64.0, for CVE-2026-97044).
# Raise with `go list -m golang.org/x/net@latest`; never below the x/net the
# go.mod of x/tools at XTOOLS_VERSION requires (v0.63.0 for x/tools v0.53.0).
XNET_VERSION=v0.65.0
# Raise with `go list -m golang.org/x/vuln@latest`.
GOVULNCHECK_VERSION=v1.8.0
# Raise with `go list -m github.com/rhysd/actionlint@latest`.
ACTIONLINT_VERSION=v1.7.12
# trivy is built from source (see scripts/install-tools.sh): the released binary
# of v0.77.0 carries vulnerabilities that are fixed upstream, in x/net v0.62.0
# and the Go 1.27.4 standard library, and the toolchain image's own scan refuses
# it. Go back to the release archive when a trivy release passes that scan.
# Raise with `go list -m github.com/aquasecurity/trivy@latest`.
TRIVY_VERSION=v0.77.0
#
# The shellcheck pin (actionlint runs it) is a release archive with four
# SHA-256s: the archive per Linux arch and the binary inside it (see
# scripts/install-tools.sh). Raise the version and all four hashes together, or
# not at all. Upstream publishes no checksums; these are the SHA-256s of the
# v0.11.0 release archives and of the binaries inside them, computed from the
# downloads.
SHELLCHECK_VERSION=v0.11.0
SHELLCHECK_SHA256_LINUX_AMD64=8c3be12b05d5c177a04c29e3c78ce89ac86f1595681cab149b65b97c4e227198
SHELLCHECK_SHA256_LINUX_ARM64=12b331c1d2db6b9eb13cfca64306b1b157a86eb69db83023e261eaa7e7c14588
SHELLCHECK_BIN_SHA256_LINUX_AMD64=4da528ddb3a4d1b7b24a59d4e16eb2f5fd960f4bd9a3708a15baddbdf1d5a55b
SHELLCHECK_BIN_SHA256_LINUX_ARM64=127f13925eadd52c341bca0ebaf9ab0dbd78c6468f30a8f262a528bf8de47546
