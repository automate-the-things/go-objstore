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
# golang.org/x/net for the same gosec build module: gosec's own requirement
# (v0.61.0) is older than the release the toolchain image's trivy scan accepts.
# Raise with `go list -m golang.org/x/net@latest`; never below the x/net the
# go.mod of x/tools at XTOOLS_VERSION requires (v0.63.0 for x/tools v0.53.0).
XNET_VERSION=v0.63.0
# Raise with `go list -m golang.org/x/vuln@latest`.
GOVULNCHECK_VERSION=v1.8.0
# Raise with `go list -m github.com/rhysd/actionlint@latest`.
ACTIONLINT_VERSION=v1.7.12
#
# trivy and shellcheck are release archives pinned by four SHA-256s each: the
# archive per Linux arch and the binary inside it (see scripts/install-tools.sh).
# Raise a version and all four of its hashes together, or not at all.
#
# trivy's archive hashes are from the release's trivy_0.77.0_checksums.txt.
TRIVY_VERSION=v0.77.0
TRIVY_SHA256_LINUX_AMD64=c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6
TRIVY_SHA256_LINUX_ARM64=fd74c0251b136a68532f1cdbe38c3a52c2da1b4f11b0b81f643babfbc36ca595
TRIVY_BIN_SHA256_LINUX_AMD64=ced1c210b96d6c27142c6d08b2abcd5a818cc3248c9d98deb23e8f93ed39ac37
TRIVY_BIN_SHA256_LINUX_ARM64=e6534bc9ee81c177b0c780eb555fa738e76f5d3206a359ae3493f2c1b3721c2c
# The shellcheck pin (actionlint runs it). Upstream publishes no checksums;
# these are the SHA-256s of the v0.11.0 release archives and of the binaries
# inside them, computed from the downloads.
SHELLCHECK_VERSION=v0.11.0
SHELLCHECK_SHA256_LINUX_AMD64=8c3be12b05d5c177a04c29e3c78ce89ac86f1595681cab149b65b97c4e227198
SHELLCHECK_SHA256_LINUX_ARM64=12b331c1d2db6b9eb13cfca64306b1b157a86eb69db83023e261eaa7e7c14588
SHELLCHECK_BIN_SHA256_LINUX_AMD64=4da528ddb3a4d1b7b24a59d4e16eb2f5fd960f4bd9a3708a15baddbdf1d5a55b
SHELLCHECK_BIN_SHA256_LINUX_ARM64=127f13925eadd52c341bca0ebaf9ab0dbd78c6468f30a8f262a528bf8de47546
