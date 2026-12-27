#!/bin/bash

# Generate the Go code of api/proto/objstore.proto.
#
# Usage: scripts/generate-proto.sh           write the generated files
#        scripts/generate-proto.sh --check   compare them with the committed
#                                            files, change nothing
#
# protoc and both plugins are pinned. They live in bin/proto-tools and are
# called from there, so a protoc or a plugin already on the machine is not
# used. Raise a version together with the generated files, and protoc with all
# four of its hashes (the digests on the release page).

set -euo pipefail

# The header of objstore.pb.go names protoc 36.2 as v7.36.2: 7 is the C++ major
# version, which neither `protoc --version` nor the release name carries.
PROTOC_VERSION=36.2
PROTOC_SHA256_LINUX_X86_64=121f6c7afe1d4d0e3ea6aab9432038599250134cbf4474cb1167d2c7decd4278
PROTOC_SHA256_LINUX_AARCH_64=8b8f18bd2b30346efbc698dd5a73dd7c805f3ef8380f6dfc95c768f3f1852f6a
PROTOC_SHA256_OSX_X86_64=228cc7add4616cc14ca5e80dee83209d44449a7aee95a914ae748fa374efb078
PROTOC_SHA256_OSX_AARCH_64=9cd98a532c5c5e0c4161314de0225de27e4c8a323917b6ea7b1b714d3ae23466
PROTOC_GEN_GO_VERSION=v1.36.12
PROTOC_GEN_GO_GRPC_VERSION=v1.6.2

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m' # No Color

die() {
    echo -e "${RED}Error: $*${NC}" >&2
    exit 1
}

check=false
case "$#:${1:-}" in
    0:) ;;
    1:--check) check=true ;;
    *) die "usage: $0 [--check]" ;;
esac

PROJECT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PROTO_DIR="${PROJECT_ROOT}/api/proto"
TOOLS_DIR="${PROJECT_ROOT}/bin/proto-tools"
PROTOC="${TOOLS_DIR}/protoc/bin/protoc"

WORK_DIR="$(mktemp -d)"
trap 'rm -rf "${WORK_DIR:?}"' EXIT

# version_of TOOL: what TOOL --version prints, or nothing when it cannot run.
version_of() {
    "$1" --version 2>/dev/null </dev/null || true
}

sha256_of() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | cut -d ' ' -f 1
    else
        shasum -a 256 "$1" | cut -d ' ' -f 1
    fi
}

install_protoc() {
    local platform want got archive
    case "$(uname -s)/$(uname -m)" in
        Linux/x86_64) platform=linux-x86_64 want=$PROTOC_SHA256_LINUX_X86_64 ;;
        Linux/aarch64 | Linux/arm64) platform=linux-aarch_64 want=$PROTOC_SHA256_LINUX_AARCH_64 ;;
        Darwin/x86_64) platform=osx-x86_64 want=$PROTOC_SHA256_OSX_X86_64 ;;
        Darwin/arm64) platform=osx-aarch_64 want=$PROTOC_SHA256_OSX_AARCH_64 ;;
        *) die "no pinned protoc for $(uname -s)/$(uname -m)" ;;
    esac
    archive="${WORK_DIR}/protoc.zip"
    echo -e "${YELLOW}Installing protoc ${PROTOC_VERSION}...${NC}"
    curl -fsSL --retry 3 -o "${archive:?}" \
        "https://github.com/protocolbuffers/protobuf/releases/download/v${PROTOC_VERSION}/protoc-${PROTOC_VERSION}-${platform}.zip" ||
        die "cannot download protoc ${PROTOC_VERSION}"
    got=$(sha256_of "$archive")
    [ "$got" = "$want" ] || die "protoc ${PROTOC_VERSION} (${platform}): SHA-256 is ${got}, want ${want}"
    rm -rf "${TOOLS_DIR:?}/protoc"
    mkdir -p "${TOOLS_DIR}/protoc"
    unzip -q -o "$archive" -d "${TOOLS_DIR}/protoc" </dev/null
}

mkdir -p "$TOOLS_DIR"

if [ "$(version_of "$PROTOC")" != "libprotoc ${PROTOC_VERSION}" ]; then
    install_protoc
fi
got=$(version_of "$PROTOC")
[ "$got" = "libprotoc ${PROTOC_VERSION}" ] ||
    die "${PROTOC} is '${got}', want 'libprotoc ${PROTOC_VERSION}'"

if [ "$(version_of "${TOOLS_DIR}/protoc-gen-go")" != "protoc-gen-go ${PROTOC_GEN_GO_VERSION}" ]; then
    echo -e "${YELLOW}Installing protoc-gen-go ${PROTOC_GEN_GO_VERSION}...${NC}"
    GOBIN="$TOOLS_DIR" go install "google.golang.org/protobuf/cmd/protoc-gen-go@${PROTOC_GEN_GO_VERSION}"
fi

# protoc-gen-go-grpc prints its version without the v.
if [ "$(version_of "${TOOLS_DIR}/protoc-gen-go-grpc")" != "protoc-gen-go-grpc ${PROTOC_GEN_GO_GRPC_VERSION#v}" ]; then
    echo -e "${YELLOW}Installing protoc-gen-go-grpc ${PROTOC_GEN_GO_GRPC_VERSION}...${NC}"
    GOBIN="$TOOLS_DIR" go install "google.golang.org/grpc/cmd/protoc-gen-go-grpc@${PROTOC_GEN_GO_GRPC_VERSION}"
fi

# generate DIR: write the generated files into DIR.
generate() {
    "$PROTOC" \
        --plugin=protoc-gen-go="${TOOLS_DIR}/protoc-gen-go" \
        --plugin=protoc-gen-go-grpc="${TOOLS_DIR}/protoc-gen-go-grpc" \
        --proto_path="$PROTO_DIR" \
        --go_out="$1" \
        --go_opt=paths=source_relative \
        --go-grpc_out="$1" \
        --go-grpc_opt=paths=source_relative \
        "${PROTO_DIR}/objstore.proto"
}

if [ "$check" = true ]; then
    mkdir "${WORK_DIR}/out"
    generate "${WORK_DIR}/out"
    stale=false
    for f in objstore.pb.go objstore_grpc.pb.go; do
        diff -u "${PROTO_DIR}/${f}" "${WORK_DIR}/out/${f}" || stale=true
    done
    [ "$stale" = false ] ||
        die "the generated files do not match api/proto/objstore.proto; run make generate-proto and commit the result"
    exit 0
fi

echo -e "${GREEN}Generating Go code from protobuf definitions...${NC}"
generate "$PROTO_DIR"
echo -e "${GREEN}Successfully generated protobuf code!${NC}"
echo "Generated files:"
echo "  - ${PROTO_DIR}/objstore.pb.go"
echo "  - ${PROTO_DIR}/objstore_grpc.pb.go"
