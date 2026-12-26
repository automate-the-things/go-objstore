# Filesystem Watcher

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-23
> Conflicts with this document are defects. Fix them here first.

`replication.FSNotifyWatcher` (`pkg/replication/watcher.go`) reports file changes under a directory tree. It is a building block for embedding applications: the replication manager, the servers and the CLI do not use it, and replicate on an interval instead ([Replication](README.md)).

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

`NewFSNotifyWatcher(config FSNotifyWatcherConfig) (*FSNotifyWatcher, error)` creates one:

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

- `Watch` covers the directory and everything below it, including directories created later.
- Create and write events are `put`. Remove and rename events are `delete`. Permission changes are ignored.
- Names that start with `.` or end in `.metadata.json`, `~` or `.tmp` are ignored.
- `Stop` closes the event channel. `Watch` after `Stop` returns a `*WatcherError` that wraps `ErrWatcherStopped`.

## Limits

- **A write can go unreported.** The first write to a path is reported at once, and later writes within `DebounceDelay` are dropped with no closing event. Deletes are never dropped this way.
- **A full channel drops events**, with a logged warning. Read the channel without blocking, or raise `EventBuffer`.
- **Changes made while the watcher is not running are not reported.**

Because of these limits, run a periodic sync as well as the watcher.

On Linux each directory uses one inotify watch. Raise `fs.inotify.max_user_watches` for a large tree.
