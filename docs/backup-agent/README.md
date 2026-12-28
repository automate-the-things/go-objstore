# Backup Agent

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-12-27
> Conflicts with this document are defects. Fix them here first.

`objstore-backup` backs directories up to a repository on an objstore server.
It encrypts everything it stores on the client, uploads only data the
repository does not already hold, restores and verifies snapshots, and removes
old ones by a retention policy. It runs one command at a time or as a scheduled
service on Linux, macOS and Windows.

The agent is its own Go module, `backup/`. It is a client only: it reaches the
server through the Go client SDK (`api/sdks/go`) and adds no server endpoint.

## First run

This sequence runs a server and the agent on one machine, over loopback and
without authentication. Run it from the repository root. The passphrase cannot
be recovered: without it the repository cannot be read.

```sh
# Build the server and the agent.
make build-server
(cd backup && go build -o ../bin/objstore-backup ./cmd/objstore-backup)

# Start the server. gRPC listens on 127.0.0.1:50051.
bin/objstore-server -path "$HOME/objstore-data" &

# Once: write a new passphrase to a file only you can read, then create the
# repository. "set -C" refuses a file that already exists, and init does not run.
(umask 077 && set -C && openssl rand -base64 32 > "$HOME/backup-passphrase") &&
bin/objstore-backup init --address 127.0.0.1:50051 --repo hosts/web1 \
  --passphrase-file "$HOME/backup-passphrase"

# Back a directory up, then list the snapshots.
bin/objstore-backup backup --address 127.0.0.1:50051 --repo hosts/web1 \
  --passphrase-file "$HOME/backup-passphrase" docs
bin/objstore-backup snapshots --address 127.0.0.1:50051 --repo hosts/web1 \
  --passphrase-file "$HOME/backup-passphrase"

# Check the stored data, then restore a snapshot by its ID from the list.
bin/objstore-backup verify --address 127.0.0.1:50051 --repo hosts/web1 \
  --passphrase-file "$HOME/backup-passphrase"
bin/objstore-backup restore --address 127.0.0.1:50051 --repo hosts/web1 \
  --passphrase-file "$HOME/backup-passphrase" <snapshot> "$HOME/restored"

# Show what a retention policy would remove. Drop --dry-run to remove it.
bin/objstore-backup prune --prune-address 127.0.0.1:50051 --repo hosts/web1 \
  --passphrase-file "$HOME/backup-passphrase" --keep-daily 7 --dry-run
```

If the passphrase file already exists, the setup step stops with an error and
leaves the file as it is. Keep that file: an existing repository can be read
only with its own passphrase. If the file is there but `init` has not succeeded
yet, run the `init` command alone.

To back up on a schedule, write a configuration file (see [Service](#service)),
check it, and start the service. The service does not create the repository;
run `init` first.

```sh
bin/objstore-backup service --config config.json --check
bin/objstore-backup service --config config.json
```

Build the agent from a checkout: `backup/go.mod` has `replace` directives, so
`go install` of the module at a version does not work.

For a server on another host, turn on TLS and client certificates; see
[Connection and identities](#connection-and-identities).

## Commands

| Command | What it does |
|---|---|
| `init` | Creates a repository. `--iterations` sets the PBKDF2 iteration count (default and minimum 600000, maximum 100000000). |
| `backup [--host <name>] <path>...` | Backs up one or more directories and writes one snapshot for each. `--snapshot` and its related flags read from volume snapshots; see [Source snapshots](#source-snapshots). |
| `snapshots [--json]` | Lists the snapshots. |
| `restore [--overwrite] <snapshot> <target>` | Restores a snapshot into a directory, creating it if it is missing. Without `--overwrite`, a file or symbolic link that already exists is refused; a directory that exists is used and gets the snapshot's mode and time. |
| `verify [--json] [<snapshot>...]` | Checks every index, every pack an index names and its chunks, and the files of the named snapshots (default: all). Writes no files. |
| `prune` | Forgets snapshots by a retention policy and marks unused data, which a run after the grace period removes; see [Prune](#prune). |
| `service --config <file> [--check]` | Backs up on a schedule; see [Service](#service). |
| `help [<command>]` | Shows help. `<command> -h` lists a command's flags. |

A snapshot is named by its ID or by a prefix that matches one snapshot only.

A path given to `backup` must be a directory. A symbolic link to one is refused,
but followed when the run reads from a source snapshot. A file or directory that cannot be read fails the backup of that path,
and no snapshot of it is written. `backup` stops at the first path that fails;
the snapshots of the paths before it stay.

Exit status: 0 success, 1 failure, 2 usage error, 3 `verify` found problems.

Every command except `service` and `help` takes these flags:

- `--repo`: the prefix the repository lives under. The default is the server's
  root.
- `--passphrase-file` or `--passphrase-stdin`, exactly one. The file must be a
  regular file with no group or other permission bits. The passphrase is never
  taken from an argument or the environment.

A passphrase or token file, or the passphrase on standard input, is at most 4096
bytes, its line ending included, and not empty. One line ending at its end is
dropped.

## Connection and identities

Every command except `prune`, `service` and `help` takes these flags:

| Flag | Meaning |
|---|---|
| `--protocol` | `grpc` (default), `rest`, `quic`, `mcp` or `unix` |
| `--address` | Server address: `host:port`, without `http://` or `https://`, or the socket path for `unix`. Required. |
| `--tls` | Connect over TLS. `quic` always does. For `grpc`, `rest` and `mcp`, `--ca-file`, `--cert-file` and `--key-file` have no effect without it. |
| `--ca-file` | CA certificate that verifies the server |
| `--cert-file`, `--key-file` | Client certificate and private key |
| `--token-file` | File that holds a bearer token, under the passphrase file's permission rule. Sent with each request over `grpc`, `rest` and `mcp`, with uploads and downloads only over `quic`, and never over `unix`. |
| `--tenant` | Tenant ID. Sent with the same requests as the token. |
| `--timeout` | Request timeout, as a Go duration such as `5m`. The default, 0, is the SDK's: 30 seconds for `rest` and `mcp`, no limit for `quic` and `unix`. `grpc` ignores it. |

`prune` takes the same set under a `--prune-` prefix (`--prune-address`,
`--prune-cert-file` and so on), so that it can connect with its own identity. Use
different credentials for the two connections, and give only the prune identity
the right to delete; the backup identity does not need it.

The server binaries in this repository do not accept bearer tokens. With the
`auth` section set in the server's configuration, they authenticate network
clients by client certificate: use `--tls`, `--ca-file`, `--cert-file` and
`--key-file` with them. Without that section they serve every client
unauthenticated, and the two identities have the same rights. `--token-file` and `--tenant` are for
a server or proxy that reads those headers. Reach such a server or proxy over
`rest` or `grpc`, not `quic`: see the warning below. Over the Unix socket the identity
is the operating system user (read on Linux only; elsewhere a server with `auth`
set refuses socket clients), and no certificate or token applies.
[Server Authentication](../configuration/auth.md) shows matching roles for a
backup and a prune identity.

**Do not use `quic` where a proxy or server depends on the token or the tenant.**
Over `quic` the agent sends both headers when it uploads or downloads an object,
and neither when it checks that an object exists, lists objects or deletes one.
It makes that check before each upload, and `prune` lists and deletes. A proxy
that requires the headers refuses these requests. A proxy with a default tenant
can send them to a different repository from the one that holds the uploads.

```sh
objstore-backup backup --address objstore.example.com:50051 --tls \
  --ca-file ca.pem --cert-file backup.crt --key-file backup.key \
  --repo hosts/web1 --passphrase-file passphrase /srv
```

**Message size.** Each pack, index and snapshot manifest is uploaded in one
request. The index grows with the number of new chunks and the manifest with the
number of entries in the source, so a source with very many files needs higher
server limits than a pack does. A pack holds up to
16 MiB of encrypted chunks, and a list with one 44-byte entry for each chunk;
the binary has no setting for the pack size. The gRPC receive limit of the
server (`grpc.max_recv_msg_size`, 32 MiB by default) must stay above the
largest of these objects. The
REST, QUIC and MCP servers take request bodies of up to 100 MiB; for MCP that
includes the base64 encoding, so an object of about 75 MiB. Only the QUIC limit
has a setting in the server binaries, `quic.max_body_size`.
The Unix socket server reads at most 10 MiB per request, base64 encoding
included, so a full pack does not fit: do not use `--protocol unix` for a
backup that can fill a pack or write a manifest or index of that size.

## What a snapshot holds

A snapshot records directories, regular files and symbolic links, with their
permission mode and modification time, file sizes and SHA-256 digests, and link
targets.

- Owner and group, ACLs, extended attributes and hard-link relations are not
  recorded.
- Devices, sockets and FIFOs are skipped and counted.
- There is no exclude setting: a source is backed up whole.

`restore` sets the permission bits and modification times of files and
directories. Restored entries belong to the user that runs the command. File
content is written under temporary names, and renamed into place only after
every digest has matched. The setuid, setgid and sticky bits are not restored.
`--overwrite` replaces files and symbolic links, never a directory, and leaves
entries the snapshot does not hold as they are.

A snapshot that holds a symbolic link with an absolute target, or one that
leads outside the restored tree, is refused as a whole before anything is
written, except that a missing target directory is created. Do not rely on a backup of a tree that has such links, `/etc` on many
systems included, until a test restore has succeeded. `backup` reports no error
for such a link; `verify` does.

`verify` also reports a pack that no index names, unless an index could not be
read. An interrupted backup leaves
such packs, and one that is still running has them until it writes its index.
`prune` removes them like any other unused pack. Run `verify` while no backup
runs: it lists the snapshots last, so it reports the new chunks of a backup that
finishes during the check as missing from the index.

## Repository format

Objects are written once under `config`, `keys/`, `packs/`, `index/`,
`snapshots/` and `marks/`. Packs, indexes and snapshots are named by a keyed ID
of their content. Host names, paths and times are only inside encrypted objects.

- **Chunking.** FastCDC splits each file into content-defined chunks of 512 KiB
  to 8 MiB, with 1 MiB as the target size. The last chunk of a file can be
  smaller, a smaller file is one chunk, and an empty file has none. An
  edit inside a large file uploads only the changed chunks.
- **Chunk identity.** A chunk ID is the HMAC-SHA-256 of the chunk under a
  repository secret. Chunks the index already holds are not uploaded again,
  unless `prune` has marked their pack.
- **Packing.** Chunks are encrypted and grouped into packs. Data is not
  compressed: the format records a compression identifier, and `none` is the
  only one implemented.
- **Encryption.** Packs, indexes, snapshots, marks and the configuration object
  are sealed with AES-256-GCM under subkeys derived from the repository data key
  with HKDF-SHA-256.
- **Indexes and manifests.** A backup that stores new chunks writes an index
  that maps chunk IDs to packs. The snapshot manifest is written last, so an
  interrupted backup leaves no partial snapshot.

## Keys

The binary has one key provider: a passphrase. It derives a key-encryption key
with PBKDF2-HMAC-SHA-256 from the passphrase and a random 16-byte salt, and that
key wraps the repository data key. Only the wrapped data key is stored.

The agent holds its secrets in
[protected memory](../protected-memory/architecture.md):

- The data key and the keys derived from it are held while the repository is
  open, and destroyed when it closes.
- The key-encryption key is derived for each wrap or unwrap, and destroyed when
  that call returns.
- The passphrase is held until the key provider closes.

Some working copies, a bearer token and the TLS client key stay in ordinary
memory; see
[Residual plain-memory boundaries](../protected-memory/architecture.md#residual-plain-memory-boundaries).

`keyseam.Provider` (`backup/pkg/keyseam`) is the Go interface for a key
provider, with the methods `WrapKey` and `UnwrapKey`. The passphrase provider is
the only implementation, and no flag or setting of the binary selects another.

## Not built

Everything else on this page is in the code. These parts of the `backup-agent`
row in the [specification](../SPEC.md) are not:

- **Planned:** a go-xkms key provider behind `keyseam.Provider`.
- **Planned:** key management commands. The binary has no command to change the
  passphrase.
- **Planned:** zstd compression. Chunks are stored uncompressed.
- **Planned:** a provider opened in process as the repository store. The binary
  reaches a repository only through an objstore server.
- **Planned:** a check of the server's lifecycle policies. No command looks at
  them, so make sure that no `delete` or `archive` policy covers the repository
  prefix: it would remove data that snapshots need.
- **Planned:** a schedule for `verify` in the service. Run the command yourself.

## Prune

```
objstore-backup prune --prune-address <host:port> --repo <prefix> --passphrase-file <file> \
                      [--keep-last n] [--keep-within 30d] [--keep-daily n] [--keep-weekly n] \
                      [--keep-monthly n] [--keep-yearly n] [--grace 24h] [--dry-run] [--json]
```

A policy keeps the last N snapshots, those within a duration, and the newest
snapshot of each of the N most recent days, ISO weeks, months and years (UTC)
that hold a snapshot. A snapshot that any rule keeps is kept. The policy applies
on its own to each group of snapshots with the same host and source directory. A policy that would keep no
snapshot of a group is refused, and so is a run on a repository without
snapshots.

Prune takes no lock. It marks unused packs first and removes them later:

1. A run writes a mark that names the packs no kept snapshot uses, with the
   time a run first marked each one.
2. A backup does not reuse a marked pack. It stores those chunks again.
3. A run removes a pack only if it is still unused and was marked at least the
   grace period ago (`--grace`, 24 hours by default).

The grace period must be longer than the longest backup, and only one prune may
run at a time. The command does not check either.

A run that has to replace the index writes the new one before it removes
anything, so an interrupted run leaves every kept snapshot restorable, and a
rerun completes it. Partly used packs are kept and their unused bytes reported;
they are not repacked.

## Service

`objstore-backup service --config <file>` runs the agent as a long-lived process that backs its sources up on a schedule, and prunes after each backup if the configuration has a `prune` section. `--check` loads and checks the file and exits; it does not read the passphrase or connect to a server. Each run reads the passphrase (and any token) from its file, opens the repository, backs each source up to its own snapshot, and closes the repository. If all of that succeeded, it prunes, reading the passphrase again and opening the repository as the prune identity. The data key and the passphrase are destroyed at each close. A source that fails does not stop the ones after it, but the run then counts as failed. A failed run is logged and the service waits for the next. SIGTERM, SIGINT or a Windows service stop request cancels the current run, abandoning any pack upload (a rerun reuses a pack that reached the server only if it builds the same pack again), closes the repository and exits 0.

### Configuration file

One JSON object of at most 1 MiB (see [config.example.json](../../backup/packaging/config.example.json); its token files suit only a server that reads bearer tokens, so use `cert_file` and `key_file` with this repository's servers). The file must be a regular file that group and others cannot write (on Windows: whose ACL grants no write right to Everyone, Authenticated Users, Users, Guests or Anonymous). Unknown settings, a missing required setting, and a passphrase or token given inline are refused, naming the setting and never its value.

| Setting | Required | Meaning |
|---|---|---|
| `connection` | yes | The backup identity's server connection: `protocol` (rest, grpc, quic, mcp, unix; default grpc), `address` (required), `tls`, `ca_file`, `cert_file`, `key_file`, `token_file`, `tenant`, `timeout`. These are the CLI's connection flags. |
| `repo` | no | The repository prefix, as `--repo`. |
| `passphrase_file` | yes | The passphrase file, under the CLI's rule: a regular file with no group or other permission (on Windows: no ACL entry that grants those groups read or write). `passphrase` is refused. |
| `sources` | yes | The directories to back up, absolute paths; each run writes one snapshot per source. There is no exclude setting. |
| `host` | no | The host name recorded in the snapshots (default: the system's). |
| `schedule` | yes | Exactly one of `every` and `daily`, and optional `jitter` (below). |
| `prune` | no | `connection`, the prune identity's own connection (required; the backup identity's is never used for it), `keep_last`, `keep_within`, `keep_daily`, `keep_weekly`, `keep_monthly`, `keep_yearly` (at least one) and `grace` (default 24h): the `prune` command's policy. Prune runs only after a backup run that succeeded. |
| `log_file` | no | Append the log to this file, instead of standard error. A new file gets no group or other permission (on Windows: the ACL of its directory); an existing one keeps its permissions. Needed on Windows, where a service has no standard error. |
| `log_format` | no | `text` (default) or `json`. |
| `source_snapshot` | no | `method` (`none`, the default, `auto`, `lvm`, `btrfs`, `zfs`, `apfs` or `vss`), `on_failure` (`fail`, the default, or `fallback`), `dir` (the snapshot directory), `lvm.size` and `btrfs.dir` (both directories are absolute paths): see Source snapshots. An unknown method or an option for another method is refused. |

Durations are strings: a Go duration (`90m`, `6h`) or a whole number of days (`30d`).

### Schedule forms

- `"every": "6h"`: a fixed interval of at least 1m. The first run starts when the service starts; later runs stay on that grid.
- `"daily": "02:30"`: once a day at a local time of day, `HH:MM`, 24-hour, following daylight saving time.
- `"jitter": "30m"`: delays each run by a random time from 0 up to the jitter, which must be shorter than the period, so many hosts on one schedule do not start together.

Runs never overlap: a due time that passes while a run is still going is skipped, not queued. The scheduler rereads the wall clock at least once a minute, so a run missed while the machine slept starts once, within a minute of waking; due times missed during the sleep are not made up. The schedule keeps no state on disk: a daily run missed while the machine was off waits for the next day.

### Logging

Records are written with `log/slog`: `service started`, `next run`, `run started`, `snapshot saved` (source, snapshot ID, files, dirs, symlinks, skipped, bytes, new chunks and bytes, deduplicated chunks, packs written, duration), `backup failed`, `prune group` for each host and source directory (host, root, kept, forgotten), `prune finished` (kept, forgotten, marked, removed packs and bytes, partial packs, unused bytes, duration), `run finished` or `run failed` (snapshots, duration, error), `service failed` (error), and `service stopped` (runs). With source snapshots on, each step is logged with its method, volume and snapshot name: `source snapshot created`, `mounted`, `unmounted`, `removed`, `leftover removed` and `leftover unmounted`, and warnings for `source snapshot sweep failed` and, under the fallback policy, `source snapshot failed; backing up the live sources`. No passphrase, key, token or credential is ever logged; errors name a secret's file, never its content.

### Linux (systemd)

`backup/packaging/systemd/objstore-backup.service` is a long-running service; the schedule is in the configuration, so there is no timer unit. It runs as the dedicated `objstore-backup` user with only `CAP_DAC_READ_SEARCH`, which lets it read every source except `/tmp` and `/var/tmp` (`PrivateTmp` gives it empty ones) and grants nothing else, under `NoNewPrivileges`, `ProtectSystem=strict` (the whole file system read-only), `ProtectHome=read-only`, `PrivateTmp`, `PrivateDevices`, a system call filter and the other directives in the file.

```
useradd --system --no-create-home --shell /usr/sbin/nologin objstore-backup
install -m 0755 objstore-backup /usr/local/bin/objstore-backup
install -d -m 0700 -o objstore-backup -g objstore-backup /etc/objstore-backup
install -m 0600 -o objstore-backup -g objstore-backup config.json /etc/objstore-backup/config.json
install -m 0400 -o objstore-backup -g objstore-backup passphrase /etc/objstore-backup/passphrase
install -m 0644 objstore-backup.service /etc/systemd/system/
systemctl daemon-reload && systemctl enable --now objstore-backup
journalctl -u objstore-backup -f
```

The unit makes the file system read-only for the service. If you set `log_file`, add a drop-in with `ReadWritePaths=` for its directory.

### macOS (launchd)

`backup/packaging/launchd/com.github.jeremyhahn.objstore-backup.plist` is a launch daemon: launchd starts it at boot and restarts it if it fails. It runs as root, which macOS needs to read other users' files; give the binary Full Disk Access (System Settings, Privacy and Security) to read the folders macOS protects. The log goes to `/var/log/objstore-backup.log`.

```
sudo install -m 0755 objstore-backup /usr/local/bin/objstore-backup
sudo install -d -m 0700 /usr/local/etc/objstore-backup
sudo install -m 0600 config.json /usr/local/etc/objstore-backup/config.json
sudo install -m 0400 passphrase /usr/local/etc/objstore-backup/passphrase
sudo install -m 0644 com.github.jeremyhahn.objstore-backup.plist /Library/LaunchDaemons/
sudo launchctl bootstrap system /Library/LaunchDaemons/com.github.jeremyhahn.objstore-backup.plist
```

### Windows (service control manager)

The binary runs as a Windows service through `golang.org/x/sys/windows/svc` when the service control manager starts it, and in the foreground otherwise. It has no install subcommand: install it from an elevated PowerShell with the steps below, which take `objstore-backup.exe`, `config.json` and `passphrase` from the current directory. It runs as LocalSystem, which can read every source. Set `log_file` (for example `C:\\ProgramData\\objstore-backup\\service.log` in the JSON) and lock the directory down to SYSTEM and Administrators, so the configuration, passphrase and token files pass the ACL check:

```
New-Item -ItemType Directory "C:\Program Files\objstore-backup"
Copy-Item objstore-backup.exe "C:\Program Files\objstore-backup\"
New-Item -ItemType Directory C:\ProgramData\objstore-backup
icacls C:\ProgramData\objstore-backup /inheritance:r /grant:r "SYSTEM:(OI)(CI)F" "Administrators:(OI)(CI)F"
Copy-Item config.json, passphrase C:\ProgramData\objstore-backup\
New-Service -Name objstore-backup -Description "objstore-backup scheduled backup agent" -BinaryPathName '"C:\Program Files\objstore-backup\objstore-backup.exe" service --config C:\ProgramData\objstore-backup\config.json'
sc.exe config objstore-backup start= delayed-auto
sc.exe failure objstore-backup reset= 86400 actions= restart/30000/restart/30000/restart/30000
sc.exe start objstore-backup
```

To remove it: `sc.exe stop objstore-backup`, then `sc.exe delete objstore-backup`. A stop request cancels the current run and closes the repository before the service reports stopped.

## Source snapshots

A backup of a live file system can catch a file halfway through a write, or two files out of step. With `source_snapshot` in the service configuration, or `--snapshot <method>` on `backup`, each run snapshots every volume that holds a source, once per volume, reads the sources inside the snapshots, and removes them when the run ends: on success, on failure, on cancellation and when a panic unwinds the run. The removal has at most 2 minutes, and the shipped systemd unit and launchd plist kill the service 60 seconds after a stop request; what is left then stays until a later sweep (see Names). The result is crash consistent: what the volume would hold had the power failed at that instant. The snapshots record the original source paths, so a restore is the same as one of a backup without a snapshot. Code: `backup/pkg/srcsnap` (`Snapshotter.Create` and `Sweep`, `Set.Path` and `Close`), with `backup.Options.ReadFrom` pointing the walk into the snapshot.

| Method | Tool | What it does | Privileges |
|---|---|---|---|
| `lvm` | `lvs`, `lvcreate`, `mount`, `umount`, `lvremove` | `lvcreate --snapshot` of the source's logical volume, sized by `lvm.size` (`--snapshot-lvm-size`; a size such as `4G`, or 1 to 100 percent of `ORIGIN`, `FREE` or `VG` such as `10%ORIGIN`, the default), mounted read-only (`nouuid` for XFS) under the snapshot directory; cleanup unmounts and runs `lvremove`. A snapshot that fills its copy-on-write space becomes invalid and the run fails. | root (`CAP_SYS_ADMIN`) |
| `btrfs` | `btrfs` | A read-only `btrfs subvolume snapshot -r` of the subvolume that holds the source, made beside it or in `btrfs.dir` (`--snapshot-btrfs-dir`), which must be on the same file system; cleanup runs `btrfs subvolume delete`. When the subvolume is the mount point itself, as with btrfs at `/home` on another root file system, the default is a private `.objstore-backup-snapshots` directory at the top of that mount, which the run creates and removes when empty, the sweep covers, and the backup never reads. Nested subvolumes and other mounts below a source are not part of the snapshot. | root |
| `zfs` | `zfs` | `zfs snapshot` of the source's dataset, read through its `.zfs/snapshot/<name>` directory; cleanup runs `zfs destroy`. A source under a bind mount of a directory in a dataset is refused before any snapshot is made: the bind mount has no `.zfs`; name the source under the dataset's own mount point. | root, or `zfs allow` of snapshot, destroy and mount |
| `apfs` | `tmutil`, `mount_apfs`, `umount` | `tmutil localsnapshot`, which snapshots every local APFS volume, not only those with a source, then `mount_apfs -s` of that snapshot read-only under the snapshot directory; cleanup unmounts and runs `tmutil deletelocalsnapshots`. macOS only. | root, and Full Disk Access |
| `vss` | Windows PowerShell | The `Win32_ShadowCopy` CIM class: `Create` with the `ClientAccessible` context, then reading through the shadow copy's `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopyN\` device; cleanup removes the shadow copy. Windows only; Microsoft documents this class for Windows Server, not for client editions. | Administrator or LocalSystem |
| `auto` | as picked | Picks per volume by file system: btrfs, zfs, apfs, NTFS or ReFS to VSS, and ext2/3/4 or XFS to LVM when the device is a device-mapper device. Any other file system is an error, handled by the failure policy. | as picked |

The default, `none`, reads the live sources.

- **Tools.** Each tool is resolved once, by absolute path, from the system's tool directories (never `$PATH`), and run with an argument vector, never through a shell.
- **Names.** Every LVM, btrfs and ZFS snapshot, mount point and record is named `objstore-backup-` and 16 random hex digits, checked before it is used. The system chooses the names of APFS and VSS snapshots, so the agent writes a record for each and removes only recorded ones. At service start and before each run, leftovers of an interrupted run that carry the prefix or have a record are removed and logged; no other snapshot is touched. This sweep covers only the configured method (with `auto`, the methods picked for the current sources), the records and mount points in the configured `dir`, and the btrfs snapshot directories of the current sources. After a change of `method`, `dir`, `btrfs.dir` or `sources`, look for older leftovers by hand.
- **Snapshot directory.** `dir` (`--snapshot-dir`) holds the mount points, the records of APFS and VSS snapshots, and a lock. Default `/run/objstore-backup` on Linux, `/var/run/objstore-backup` on macOS and `%ProgramData%\objstore-backup\snapshots` on Windows. It must be private: on Linux and macOS, a directory owned by the agent's user that group and others cannot write; on Windows, one owned by SYSTEM, Administrators or the agent's user whose DACL exists and grants no one else write, delete, permission or ownership change (entries for CREATOR OWNER and OWNER RIGHTS are allowed), and so must every record and the lock file in it. A missing directory is made private: with mode 0700 on Linux and macOS, with a protected DACL on Windows. One that is not private is refused before anything in it is read.
- **Host lock.** Every run also takes a host lock, in the default snapshot directory whatever `dir` is (on Windows, under the system's ProgramData folder), so it must exist or be creatable, private, for the agent's user even when `dir` is elsewhere. The ZFS and LVM sweeps remove prefixed snapshots anywhere on the host, and the btrfs one those in its snapshot directory, the hidden one included; the host lock keeps any sweep from running beside a live run, whatever directories the two use. One snapshotting run at a time per host: a second does not wait; its snapshot fails as busy, and the failure policy applies.
- **Failure policy.** `on_failure` (`--snapshot-on-failure`) is `fail`, the default: a run whose snapshot cannot be made backs nothing up and fails. `fallback` logs a warning and backs all the live sources up instead, also when only one volume failed. Cancellation is never a fallback.
- **No fsfreeze.** There is no `fsfreeze` mode. Freezing a mounted file system blocks every writer on it for the whole backup, which can take hours, and a process that dies while it holds the freeze leaves the file system frozen until an operator thaws it; freezing the root file system can hang the host that would thaw it. A snapshot needs a consistent point only for an instant: LVM suspends the file system for that instant itself, btrfs, ZFS and APFS snapshots are atomic without one, and VSS holds writes to the volume while it makes the shadow copy. The agent's `ClientAccessible` shadow copies do not involve the applications' VSS writers, so a database is crash consistent, not application consistent.
- **systemd.** The shipped unit runs with `CAP_DAC_READ_SEARCH` only, which cannot make snapshots. To use them, add a drop-in (`systemctl edit objstore-backup`) that runs the service as root, or keeps the user and adds `CAP_SYS_ADMIN` to `AmbientCapabilities` and `CapabilityBoundingSet`, and that sets `PrivateDevices=no` (LVM needs `/dev/mapper`), an empty `SystemCallFilter=` to clear the unit's filter (the tools mount and make privileged calls), `ReadWritePaths=` for the btrfs snapshot directory (`ProtectSystem=strict` leaves it read-only), and `RuntimeDirectory=objstore-backup` with `RuntimeDirectoryMode=0700` for the snapshot directory.

## Standards

| Concern | Standard | Use |
|---|---|---|
| Encryption | NIST SP 800-38D (AES-GCM) | AES-256-GCM over every pack, index, snapshot, mark and configuration object |
| Key derivation | RFC 5869 (HKDF-SHA-256) | Subkeys for each purpose from the repository data key |
| Passphrase keys | NIST SP 800-132 (PBKDF2-HMAC-SHA-256) | The key-encryption key |
| Chunk identity | FIPS 198-1 and FIPS 180-4 (HMAC-SHA-256) | Deduplication without exposing plaintext hashes |
| Chunking | FastCDC (Xia et al., USENIX ATC 2016) | Incremental uploads below file size |

`make test-fips` runs the agent's tests with the rest of the repository's.
