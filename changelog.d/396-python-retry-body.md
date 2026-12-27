### Fixed

- Python SDK: a retried upload sends the full body. Before, a second attempt of
  `put` (REST and MCP) or `put_stream` (REST) from a file could store an empty
  or cut object and report success. A REST `put_stream` from a source that
  cannot seek is now sent once, and its error reaches the caller.
- Python SDK: a REST upload that is redirected sends the full body to the new
  address. Before, `put_stream` could store an empty object there and report
  success. `put` and `put_stream` follow up to five 307 or 308 answers; any
  other redirect is an error, and so is one for a source that cannot seek.
  Another host does not get the token, the tenant or the custom headers.
- Python SDK: a fresh install can start the QUIC client. The packages now ask
  for `httpx[http2]`, which brings `h2`; `httpx` has no extra named `http3`.
