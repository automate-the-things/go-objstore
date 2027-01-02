# Dockerfile for Rust SDK testing

# The lowest Rust version that the crate supports, the rust-version of Cargo.toml.
ARG LOWEST_RUST=1.85

# Build the library with the lowest Rust version. The dependencies are resolved as
# README.md says for an older compiler.
FROM rust:${LOWEST_RUST}-slim AS lowest-rust
ARG LOWEST_RUST

RUN apt-get update && apt-get install -y \
    build-essential \
    pkg-config \
    protobuf-compiler \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

COPY api/proto /proto
COPY api/sdks/rust/Cargo.toml api/sdks/rust/build.rs ./
COPY api/sdks/rust/src ./src
COPY api/sdks/rust/examples ./examples

RUN grep -qx "rust-version = \"${LOWEST_RUST}\"" Cargo.toml || \
    { echo "LOWEST_RUST=${LOWEST_RUST} is not the rust-version of Cargo.toml" >&2; exit 1; }
RUN CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS=fallback cargo update
RUN cargo build --locked --lib && rustc --version > /lowest-rust-built

# The SDK with its tests, on the current Rust version. The integration tests use this
# stage.
FROM rust:1-slim AS sdk

# Install system dependencies (build-essential provides the C linker `cc`
# that rustc needs to link test/bin artifacts).
RUN apt-get update && apt-get install -y \
    build-essential \
    pkg-config \
    libssl-dev \
    curl \
    git \
    protobuf-compiler \
    && rm -rf /var/lib/apt/lists/*

# Set working directory
WORKDIR /app

# Copy proto files (needed by build.rs)
COPY api/proto /proto

# Copy Cargo files and build script for dependency caching
COPY api/sdks/rust/Cargo.toml ./
COPY api/sdks/rust/Cargo.lock* ./
COPY api/sdks/rust/build.rs ./

# Create dummy source to cache dependencies
RUN mkdir src && \
    echo "fn main() {}" > src/main.rs && \
    echo "pub fn dummy() {}" > src/lib.rs

# Build dependencies
RUN cargo build --release && \
    rm -rf src target/release/deps/go_objstore* || true

# Copy actual source code
COPY api/sdks/rust/src ./src
COPY api/sdks/rust/tests ./tests
COPY api/sdks/rust/examples ./examples

# Default command runs unit tests
CMD ["cargo", "test", "--lib", "--bins"]

# The unit tests. The copy makes this stage need the build with the lowest Rust version.
FROM sdk AS unit-tests
COPY --from=lowest-rust /lowest-rust-built /lowest-rust-built
