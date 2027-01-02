# Dockerfile for TypeScript SDK testing
FROM node:22-slim

# Install system dependencies
RUN apt-get update && apt-get install -y \
    git \
    curl \
    python3 \
    build-essential \
    && rm -rf /var/lib/apt/lists/*

# Set working directory
WORKDIR /app

# Copy package files for dependency caching
COPY sdks/typescript/package*.json ./
COPY sdks/typescript/tsconfig.json ./
COPY sdks/typescript/tsconfig.cjs.json ./
COPY sdks/typescript/tsconfig.esm.json ./
# jest.config.js is required to run the tests. It used to arrive via a bind
# mount of the source tree, which hid the fact that the image was incomplete.
COPY sdks/typescript/jest.config.js ./

# Install dependencies
RUN npm ci

# The build copies the contract into the package, from ../../proto as in the
# repository.
COPY proto/objstore.proto /proto/objstore.proto

# Copy build helper scripts and source code
COPY sdks/typescript/scripts ./scripts
COPY sdks/typescript/src ./src
COPY sdks/typescript/tests ./tests

# Build TypeScript
RUN npm run build

# Default command runs unit tests
CMD ["npm", "run", "test:unit"]
