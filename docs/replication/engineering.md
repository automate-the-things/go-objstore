# Filesystem Watcher

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

`replication.FSNotifyWatcher` (`pkg/replication/watcher.go`) reports file changes under a directory tree. It is a building block for embedding applications: the replication manager, the servers and the CLI do not use it ([Replication](README.md)).

## API

```go
type FileSystemWatcher interface {
    Watch(path string) error
    Stop() error
    Events() <-chan FileSystemEvent
}

type FileSystemEvent struct {
    Path      string
    Operation string // "put" or "delete"
    Timestamp time.Time
}
```

`NewFSNotifyWatcher(config FSNotifyWatcherConfig) (*FSNotifyWatcher, error)` creates one. A config without fields is valid:

| Field | Zero value means | Purpose |
|---|---|---|
| `Logger` | no logging | `adapters.Logger` for warnings |
| `DebounceDelay` | 100 ms | Window in which repeated writes to one path are dropped |
| `EventBuffer` | 100 | Capacity of the event channel |

## Example

```go
watcher, err := replication.NewFSNotifyWatcher(replication.FSNotifyWatcherConfig{
    DebounceDelay: 200 * time.Millisecond,
    EventBuffer:   1000,
})
if err != nil {
    return err
}
defer func() { _ = watcher.Stop() }()

if err := watcher.Watch("/var/lib/objstore"); err != nil {
    return err
}

for event := range watcher.Events() {
    log.Printf("%s %s", event.Operation, event.Path)
}
```

`event.Path` is a filesystem path, not an object key. To replicate on a change, call `SyncPolicy` or `SyncAll` on the replication manager.

## Behavior

- `Watch` covers the directory and everything below it, including directories created later. It also accepts the path of one file. It can be called for more than one path. A new directory is itself reported as a `put`.
- Create and write events are `put`. Remove and rename events are `delete`. A file renamed inside the tree is reported as a `delete` of the old name and a `put` of the new one. Permission changes are ignored.
- Names that start with `.` or end in `.metadata.json`, `~` or `.tmp` are ignored. Only the last element of the path is checked: a hidden directory that exists when `Watch` is called is watched, and its files are reported.
- `Watch` returns a `*WatcherError` when the path cannot be watched, for example because it does not exist. The cause is available to `errors.Is` and `errors.As`.
- `Stop` closes the event channel, which ends the loop in the example. `Watch` after `Stop` returns a `*WatcherError` that wraps `ErrWatcherStopped`. Calling `Stop` again does nothing and returns `nil`.

## Limits

- **A write can go unreported.** The first write to a path is reported at once, and later writes within `DebounceDelay` are dropped with no closing event. Deletes are never dropped this way.
- **Some directories are not watched.** A directory created later is not watched when its name is one of the ignored names above. Neither is a directory that is deleted or renamed and then created again at the same path, even if `Watch` is called for it again. The same holds for a single file given to `Watch` that is replaced. `Watch` does not look below symbolic links; when its own path is a link to a directory, it watches that directory but not its subdirectories.
- **Some errors are only logged.** If a subdirectory cannot be watched, `Watch` still returns `nil`. Errors from the operating system while the watcher runs, such as a queue overflow, are not returned either. Set `Logger` to see them.
- **Files written to a new directory can go unreported** until the watcher has added the directory. When a directory is moved into the tree, the files and subdirectories already in it are not reported.
- **A full channel drops events**, with a logged warning. Read the channel without blocking, or raise `EventBuffer`.
- **Changes made while the watcher is not running are not reported.**
- **Network filesystems may not deliver events.** On NFS or SMB, changes made by another host are usually not reported.

Because of these limits, run a periodic sync as well as the watcher.

On Linux each directory uses one inotify watch. When the limit is reached, further subdirectories are not watched and a warning is logged. Raise `fs.inotify.max_user_watches` for a large tree.
