### Fixed

- Python SDK: a retried upload sends the full body. Before, a second attempt of
  `put` (REST and MCP) or `put_stream` (REST) from a file could store an empty
  or cut object and report success. A REST `put_stream` from a source that
  cannot seek is now sent once, and its error reaches the caller.
