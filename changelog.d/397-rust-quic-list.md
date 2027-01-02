### Fixed

- Rust SDK: `list` of the QUIC client decodes the answer of the QUIC server. It
  failed on every listing with objects in it and dropped the common prefixes.
