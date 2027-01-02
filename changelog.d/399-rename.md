### Fixed

- `StorageFS.Rename` no longer loses a file when the delete of the old name fails. It copies the data and the metadata first, and it keeps the new file on a delete error.
- `StorageFS.Rename` of a path onto itself changes nothing. Before, it deleted the file.
- `StorageFS.Rename` of a directory moves everything below it. Before, the files stayed below the old name. It returns `os.ErrExist` when the new name is a directory that is not empty, and `os.ErrInvalid` when the new name is inside the old directory or one of the names is the root.
