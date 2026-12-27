# go-objstore devcontainer: one Dockerfile, the shipped stages built FROM base.
#
#   tools        build-only: the pinned tools, built or downloaded into /out
#   base         the Go toolchain, the C compiler -race and the C API need, a
#                non-root user and the verified module cache of every module
#                in the tree; GOPROXY=off
#   toolchain    base + every tool the Makefile calls. CI runs `make lint`,
#                `make build`, `make coverage`, `make security`, `make
#                deps-check`, `make backup-lint` and `make backup-test` here
#                (scripts/in-toolchain-image.sh). The checkout is COPIED in,
#                never baked; `make toolchain-image` prints its
#                content-addressed tag.
#   capi         the same Go release on glibc (Debian) with base's module
#                cache: CI runs `make lib-test` here. A Go c-shared library
#                cannot load on musl: the Go runtime reads argc and argv from
#                the arguments of its ELF constructor, which glibc passes and
#                musl does not, so on Alpine it segfaults before main.
#                `make capi-image` prints its tag.
#   min-go       build-only: every module compiled on the minimum Go version,
#                the go line of go.mod (scripts/build-min-go.sh). CI builds it
#                with `make docker-build`, to the build cache alone (`make
#                docker-build-min-go`): it is never an image, and no stage
#                copies from it.
#   integration  base + the Go source, BAKED IN: the image CI names with
#                `make it-image` and scans with `trivy image`. The integration
#                suites under test/integration build their own images through
#                their compose files.
#
# Build with `make docker-build`, which passes GO_IMAGE, GO_GLIBC_IMAGE and the
# goproxy and gomodauth secrets.
#
# THE GO TOOLCHAIN is GO_IMAGE, the official Alpine image: never older than the
# go line of a go.mod, or than its toolchain line where it has one. Raise the
# tag in the same change that moves go.mod; to pin by digest, `docker buildx
# imagetools inspect golang:<ver>-alpine<branch>` and append
# `@sha256:<index digest>` to the tag. The minimum version, the one on the go
# line, is GO_MIN_IMAGE; only the min-go stage uses it. The two are the same
# release now.
#
# MODULE AUTHENTICATION: github.com/jeremyhahn/go-enclave is fetched with the
# forge credentials, which reach the build ONLY as the BuildKit secret
# `gomodauth` (`make stage-gomodauth`): an env file of GOPRIVATE,
# GIT_CONFIG_COUNT, GIT_CONFIG_KEY_0 and GIT_CONFIG_VALUE_0, `KEY=value` or
# `export KEY=value` lines. scripts/gomodauth.sh reads it as data, never as
# shell code, and refuses any other name and any git option but the rewrite of an
# https address. A secret mount is never written to a layer, and the RUN that reads it prints no value of it. An empty or absent
# secret means the modules resolve without credentials.
#
# FETCHING happens only at build time and only through the module proxy, the
# BuildKit secret `goproxy`: the value of GOPROXY for the steps that fetch. It is
# a secret because the image history records a build argument, and a proxy
# address can carry a credential. No step prints it. An empty or absent secret
# means the public proxy alone: a public module that it does not have fails the
# step. A private module that GOPRIVATE names does not use the proxy. The
# images' ENV is GOPROXY=off, so a gate that reaches for a module fails instead
# of fetching it. CI runs `make security` and `make
# deps-check` with the network on, and they set their own proxy.
#
# There is deliberately no `# syntax=` directive: it would make every build
# pull a frontend image by a floating tag. BuildKit's built-in frontend
# supports everything used here, Dockerfile.dockerignore included.
#
# Every file a COPY in the tools, base or toolchain stage reads is in the
# Makefile's TOOLCHAIN_INPUTS, so a change to one is a new toolchain tag.

#
# The Go base images are pinned by tag and multi-arch index digest; the
# Makefile reads both from the two ARG lines below.
ARG GO_IMAGE=golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868
# The capi stage's base: the same Go release as GO_IMAGE, on glibc. Raise the
# two tags, and their digests, together.
ARG GO_GLIBC_IMAGE=golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50
# The minimum Go version, for the min-go stage alone. Raise the tag and its
# digest in the same change that moves the go line of go.mod.
ARG GO_MIN_IMAGE=golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868

# ---------------------------------------------------------------------------
FROM ${GO_IMAGE} AS tools

# GOTOOLCHAIN=local: the Go tools are built by THIS toolchain. CGO_ENABLED=0:
# static binaries.
ENV GOTOOLCHAIN=local \
    CGO_ENABLED=0

# Build-time only: install-tools.sh builds the Go tools, gosec and trivy among
# them, from source that the Go checksum database verifies. It downloads
# shellcheck alone with curl, unpacks it with tar/xz and trusts it only through
# the SHA-256s in tool-pins.sh.
RUN apk add --no-cache curl tar xz

WORKDIR /build
COPY scripts/tool-pins.sh scripts/install-tools.sh scripts/
RUN --mount=type=secret,id=goproxy \
    set -eu; \
    proxy=https://proxy.golang.org; \
    if [ -s /run/secrets/goproxy ]; then proxy=$(cat /run/secrets/goproxy); fi; \
    GOPROXY="$proxy" sh scripts/install-tools.sh /out

# ---------------------------------------------------------------------------
FROM ${GO_IMAGE} AS base

# GOTOOLCHAIN=local makes a go.mod asking for a newer toolchain FAIL rather
# than download it. CGO_ENABLED=1 is for -race and for the C shared library
# (`make lib`). The caches sit at fixed paths outside any home; the module
# cache is /opt/go/mod, the path ci.yml's `trivy image` step skips.
ENV GOTOOLCHAIN=local \
    CGO_ENABLED=1 \
    GOFLAGS=-mod=readonly \
    GOMODCACHE=/opt/go/mod \
    GOCACHE=/gocache \
    GOTMPDIR=/tmp

# `apk upgrade` first, so the OS layer carries every published security fix
# and the image gate (`trivy image --ignore-unfixed`) scans the result. git:
# the authenticated fetch of the private module goes through it.
RUN set -eux; \
    apk upgrade --no-cache; \
    apk add --no-cache 'gcc~15.2' 'musl-dev~1.2.6' git; \
    addgroup -S -g 10001 dev; \
    adduser -S -D -H -u 10001 -G dev -h /home/dev -s /sbin/nologin dev; \
    install -d -o root -g root -m 0755 /opt/go/mod; \
    install -d -m 0755 -o 10001 -g 10001 /src; \
    install -d -o root -g root -m 0777 /gocache

# Dependencies first: a source-only change reuses this layer. Every module's
# go.mod and go.sum, at its own path, because the nested modules replace the
# root module by relative path. The credentials are exported from the secret
# in this RUN's shell only; nothing echoes them and nothing writes them down.
# GOPROXY is exported the same way, because go mod verify can fetch too.
WORKDIR /build
COPY go.mod go.sum ./
COPY backup/go.mod backup/go.sum backup/
COPY api/sdks/go/go.mod api/sdks/go/go.sum api/sdks/go/
COPY examples/encryption/go.mod examples/encryption/go.sum examples/encryption/
RUN --mount=type=secret,id=gomodauth \
    --mount=type=secret,id=goproxy \
    --mount=type=bind,source=scripts/gomodauth.sh,target=/run/gomodauth.sh \
    set -eu; \
    . /run/gomodauth.sh; \
    load_gomodauth /run/secrets/gomodauth; \
    proxy=https://proxy.golang.org; \
    if [ -s /run/secrets/goproxy ]; then proxy=$(cat /run/secrets/goproxy); fi; \
    export GOPROXY="$proxy"; \
    for m in . backup api/sdks/go examples/encryption; do \
        (cd "$m" && go mod download && go mod verify); \
    done; \
    chmod -R a+rX /opt/go/mod; \
    find /opt/go/mod/cache -type d -exec chmod a+w {} +

# Pre-warm the build cache: the race-instrumented standard library, plain and
# FIPS 140-3 (GOFIPS140=latest and the pinned v1.26.0, FIPS_MODULE in the
# Makefile), then open it to every uid. The pinned build unpacks its module
# below /opt/go/mod, so the permissions of the step above are set again.
RUN set -eux; \
    go build -race std; \
    GOFIPS140=latest go build -race std; \
    GOFIPS140=v1.26.0 go build -race std; \
    chmod -R a+rX /opt/go/mod; \
    find /opt/go/mod/cache -type d -exec chmod a+w {} +; \
    chmod -R a+rwX /gocache

WORKDIR /src
RUN rm -rf /build

# From here on, and in both images, nothing fetches a module.
ENV GOPROXY=off

# ---------------------------------------------------------------------------
FROM base AS toolchain

ENV HOME=/tmp

# The GNU userland the CI runners have, so a Makefile recipe behaves here as it
# does there. safe.directory: the checkout copied in is owned by whoever ran
# it, and the releasability test reads its .git as any uid.
RUN apk add --no-cache \
        bash make git curl jq nodejs \
        coreutils grep sed gawk findutils diffutils tar xz; \
    git config --system --add safe.directory '*'

COPY --from=tools /out/ /usr/local/bin/

USER dev:dev
CMD ["go", "version"]

# ---------------------------------------------------------------------------
FROM ${GO_GLIBC_IMAGE} AS capi

# The official Debian image already carries gcc, libc6-dev, make and git. The
# module cache is base's, verified there; a module cache is the same on any
# libc, and nothing here fetches one.
ENV GOTOOLCHAIN=local \
    CGO_ENABLED=1 \
    GOFLAGS=-mod=readonly \
    GOMODCACHE=/opt/go/mod \
    GOCACHE=/gocache \
    GOTMPDIR=/tmp \
    GOPROXY=off \
    HOME=/tmp

RUN set -eux; \
    install -d -m 0755 -o 10001 -g 10001 /src; \
    install -d -o root -g root -m 0777 /gocache; \
    git config --system --add safe.directory '*'

COPY --from=base /opt/go/mod /opt/go/mod

USER 10001:10001
WORKDIR /src
CMD ["go", "version"]

# ---------------------------------------------------------------------------
# Build-only: nothing copies from this stage, and it is never tagged, run or
# published. `make docker-build-min-go` builds it to the build cache.
FROM ${GO_MIN_IMAGE} AS min-go

# The base stage's Go settings, on the minimum version. CGO_ENABLED=1: the C API
# package is part of the build.
ENV GOTOOLCHAIN=local \
    CGO_ENABLED=1 \
    GOFLAGS=-mod=readonly

RUN apk add --no-cache 'gcc~15.2' 'musl-dev~1.2.6' git

# Dependencies first, as in base, with the credentials and GOPROXY in this RUN's
# shell only.
WORKDIR /src
COPY go.mod go.sum ./
COPY backup/go.mod backup/go.sum backup/
COPY api/sdks/go/go.mod api/sdks/go/go.sum api/sdks/go/
COPY examples/encryption/go.mod examples/encryption/go.sum examples/encryption/
RUN --mount=type=secret,id=gomodauth \
    --mount=type=secret,id=goproxy \
    --mount=type=bind,source=scripts/gomodauth.sh,target=/run/gomodauth.sh \
    set -eu; \
    . /run/gomodauth.sh; \
    load_gomodauth /run/secrets/gomodauth; \
    proxy=https://proxy.golang.org; \
    if [ -s /run/secrets/goproxy ]; then proxy=$(cat /run/secrets/goproxy); fi; \
    export GOPROXY="$proxy"; \
    for m in . backup api/sdks/go examples/encryption; do \
        (cd "$m" && go mod download && go mod verify); \
    done

# The whole context, not a list of directories: Dockerfile.dockerignore admits
# every Go file of the checkout, so a new directory is built without a line
# here. scripts/build-min-go_test.sh checks that no tracked Go file is left out.
COPY . .

# GOPROXY=off, so a GO_MIN_IMAGE that is not the go line's version fails the
# build and go does not fetch the right one. The Makefile passes the root
# module's build tags.
ARG GO_BUILD_TAGS
RUN : "${GO_BUILD_TAGS?use make docker-build-min-go}"; \
    GOPROXY=off sh scripts/build-min-go.sh backup api/sdks/go examples/encryption

# ---------------------------------------------------------------------------
FROM base AS integration

ENV HOME=/home/dev
RUN install -d -o dev -g dev -m 0700 /home/dev
# For a CI `container:` job's actions only.
RUN apk add --no-cache bash git tar nodejs
USER dev:dev
WORKDIR /src

# By name, not `COPY . .`: the context also carries the toolchain's inputs and
# the Go files only the min-go stage builds.
COPY --chown=root:root go.mod go.sum ./
COPY --chown=root:root api/proto/ api/proto/
COPY --chown=root:root cmd/ cmd/
COPY --chown=root:root pkg/ pkg/
COPY --chown=root:root internal/ internal/
COPY --chown=root:root test/integration/ test/integration/

# Fail the BUILD, not a run, if the tree that arrived cannot be compiled.
RUN go vet -tags "local awss3 gcpstorage azureblob glacier azurearchive integration" ./test/integration/...

CMD ["go", "version"]
