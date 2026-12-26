### Fixed

- `StorageFS.RemoveAll` removes the path, everything below it and the metadata on every provider. Before, it removed nothing on a real provider and returned nil. It now returns the first error and refuses the root with `os.ErrInvalid`.
- `StorageFS` directory listings show files whose name ends in `.dir`.
