# Using the CLI

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-10-09
> Conflicts with this document are defects. Fix them here first.

Practical guide for the objstore command-line tool.

## Installation

Build the CLI:

```bash
go build -o objstore cmd/objstore/main.go
```

Or install:

```bash
go install ./cmd/objstore
```

## Basic Commands

### Put Objects
Upload objects to storage:

```bash
objstore put <key> <file>
```

From stdin:

```bash
echo "content" | objstore put - object.txt
```

### Get Objects
Download objects:

```bash
objstore get <key>
```

Save to file:

```bash
objstore get <key> output.txt
```

### Delete Objects
Remove objects:

```bash
objstore delete <key>
```

### List Objects
List all objects:

```bash
objstore list
```

With prefix filter:

```bash
objstore list logs/
```

### Archive Objects
Archive an object to different storage:

```bash
# Archive to local directory (e.g., NFS mount)
objstore archive logs/old.log local --destination-path /mnt/backup

# Archive to AWS Glacier
objstore archive old-data.zip glacier

# Archive to Azure Archive
objstore archive backups/2023.tar azurearchive
```

## Common Workflows

### Backup Files
```bash
# Backup directory
for file in /data/*; do
  objstore put "backup/$(basename $file)" "$file"
done
```

### Restore Files
```bash
# Restore all backups
objstore list --prefix backup/ | while read key; do
  objstore get "$key" "/restore/$key"
done
```

### Sync Directory
```bash
# Upload changes
find /data -type f -newer last-sync | while read file; do
  objstore put "data/$file" "$file"
done
```

### Pipeline Integration
```bash
# Process and upload
cat data.txt | process-data | objstore put - processed/data.txt
```

## Configuration

### View Configuration
Check current settings:

```bash
objstore config
objstore config -o json
```

### Override Backend
```bash
objstore --backend s3 --backend-region us-west-2 --backend-bucket mybucket list
```

### Output Formats
```bash
# JSON output
objstore list -o json

# Table format
objstore list -o table

# Text format (default)
objstore list -o text
```

## Advanced Features

### Metadata
Set metadata on upload:

```bash
objstore put file.txt data.txt --content-type text/plain --custom author=user,version=1.0
```

Get metadata only:

```bash
objstore get file.txt --metadata
objstore get file.txt --metadata -o json
```

### Lifecycle Policies
Manage automatic deletion or archiving:

```bash
# Delete logs after 30 days
objstore policy add cleanup-old-logs logs/ 30 delete

# Archive reports after 1 year
objstore policy add archive-reports reports/ 365 archive

# List all policies
objstore policy list

# Apply all policies now
objstore policy apply

# Remove a policy
objstore policy remove cleanup-old-logs
```

With a server configured, `objstore policy apply` asks the server to run the pass. Without one, the CLI runs the pass itself. This local pass has limits:

- It works on the `local` backend only. On other backends the command fails, because the provider applies the policies.
- It acts on the first page of the listing only, which holds up to 1000 objects.
- It deletes or archives an object only if it is still the one it listed.
- It archives only to a destination it can read back. It reads the copy back, compares the SHA-256, and only then removes the object.
- AWS Glacier cannot be read back. A policy with such a destination archives nothing, its objects stay, and the error names the policy.
- `objstore policy add` uses AWS Glacier for every `archive` policy, and the policy file does not keep the destination. So an `archive` policy added with the CLI archives nothing in a local pass.
- The pass waits up to ten seconds for the store lock. If another process still holds the lock then, the pass ends with an error. Run it again later.

See [Lifecycle Policies](../lifecycle/README.md#how-a-pass-archives) for how a pass archives, and for [several processes on one directory](../lifecycle/README.md#several-processes-on-one-directory).

## Scripting

### Error Handling
```bash
if ! objstore get file.txt output.txt; then
  echo "Failed to download file"
  exit 1
fi
```

### Check Existence
```bash
if objstore exists file.txt; then
  echo "File exists"
fi
```

### Batch Operations
```bash
# Delete all with prefix
objstore list --prefix old/ | xargs -I {} objstore delete {}
```

## Troubleshooting

### Check Health
Verify backend connectivity:

```bash
objstore health
objstore health -o json
objstore --backend s3 health  # Test S3 connection
```

### Check Configuration
Review current settings:

```bash
objstore config
objstore config -o json
```

### Test Connection
Try listing objects to verify access:

```bash
objstore list
```

## Help and Examples

All commands show examples when you need help:

```bash
# Show help for any command
objstore put --help
objstore policy add --help

# Examples are also shown when you make an error
objstore policy add  # Shows examples automatically
```
