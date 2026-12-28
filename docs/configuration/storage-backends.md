# Storage Backend Configuration

> **Status: NORMATIVE** · Scope: go-objstore · Last verified: 2026-10-09
> Conflicts with this document are defects. Fix them here first.

Configuration reference for all supported storage backends.

## Local Filesystem

**Backend Type**: `local`

### Required Parameters
- `path` - Directory path for object storage

### Optional Parameters
- `create_if_missing` - Create directory if it doesn't exist (default: true)
- `permissions` - Directory permissions in octal (default: 0755)

### Credentials
No credentials required. Uses filesystem permissions for access control.

### Example Configuration
```yaml
backend: local
config:
  path: /var/lib/objstore/data
  create_if_missing: true
  permissions: 0750
```

## Amazon S3

**Backend Type**: `s3`

### Required Parameters
- `region` - AWS region (e.g., us-east-1)
- `bucket` - S3 bucket name

### Optional Parameters
- `endpoint` - Custom endpoint URL (for S3-compatible services)
- `forcePathStyle` - Use path-style addressing on a configured endpoint: the `endpoint` setting, or one from the SDK configuration such as `AWS_ENDPOINT_URL_S3` (`"true"`/`"false"`)
- `storage_class` - S3 storage class every object is written with, on single PUTs and on multipart uploads (`STANDARD`, `STANDARD_IA`, `ONEZONE_IA`, `INTELLIGENT_TIERING`, `GLACIER`, `GLACIER_IR`, `DEEP_ARCHIVE`, `REDUCED_REDUNDANCY`, ...; case-insensitive). Unset leaves the bucket default. An unknown class fails configuration with `ErrUnknownStorageClass`.
  **`GLACIER` and `DEEP_ARCHIVE` are archive classes:** an object written in either cannot be read (`Get`, `GetWithContext`) or have its metadata updated (`UpdateMetadata` self-copies the object, which needs a readable source) until it is restored with an S3 `RestoreObject` request made outside go-objstore, which has no restore call; a restore takes minutes to hours for `GLACIER` and up to 48 hours for `DEEP_ARCHIVE`. `GLACIER_IR` is read immediately like the other classes. The archive classes therefore do not suit a primary store the application reads from; an `archive` lifecycle policy that transitions objects to them (`transition_storage_class`) leaves those objects under the same restore requirement.
- `transition_storage_class` - Class an `archive` lifecycle policy transitions objects to (`GLACIER` by default; any S3 transition class: `STANDARD_IA`, `ONEZONE_IA`, `INTELLIGENT_TIERING`, `GLACIER`, `GLACIER_IR`, `DEEP_ARCHIVE`).

### Large objects
A single S3 PUT carries at most 5 GiB. A `Put` whose body is seekable (a file,
a `bytes.Reader`) and larger than 5 GiB is sent as a multipart upload
automatically: parts are read from the body one at a time, at least 64 MiB
each and larger when needed to keep the object within 10 000 parts (a 6 GiB
object goes as 96 parts of 64 MiB). The limit is 10 000 parts of 5 GiB, about
48.8 TiB; a larger body is refused with an error that wraps
`common.ErrInvalidArgument`. If any part fails the upload is aborted.

A body that cannot seek (a pipe, a network stream) has no known size. A body
that fits in one part of 16 MiB goes as a single PUT; a longer one is a multipart
upload with one part in memory at a time. The part size starts at 16 MiB and
doubles after every 1000 parts, up to 512 MiB. The first 1000 parts hold about
15.6 GiB, so only a very long body needs large parts. While the part buffer
grows, the old and the new buffer exist together, so plan up to 768 MiB of buffers
for each such upload.

The limit of a body that cannot seek is therefore about 2.9 TiB (10 000 parts),
less than the 48.8 TiB of a seekable one: parts of 5 GiB would each have to fit
in memory. A longer body is refused with the same error, but only after the
parts before the limit were sent; the upload is then aborted. Use a seekable
body for a larger object. An error from the reader stores nothing. A canceled
context stops the upload before the next read and aborts it; a read that is
blocked is not interrupted, so close the source as well.

`UpdateMetadata` copies the object onto itself: with one `CopyObject` up to
5 GiB and with a multipart upload above that. At every size the object keeps its
server-side encryption (algorithm, KMS key, bucket key); S3 does not report a KMS
encryption context, so one of your own is not kept. An object whose encryption
cannot be repeated, such as one encrypted with a key of the customer, is refused
with an error that wraps `common.ErrNotSupported`, before anything is written.

The object keeps its Cache-Control, Content-Disposition, Content-Language, Expires
and website redirect. An object whose Expires value is not a date is refused with
`common.ErrNotSupported`.

The object also keeps its Object Lock settings: the legal hold, the event hold, and
the mode and date of a retention that has not ended. In a bucket with versions the
caller needs permission to read them (`s3:GetObjectRetention`,
`s3:GetObjectLegalHold`) and, for an object that has them, to set them (`s3:PutObjectRetention`,
`s3:PutObjectLegalHold`). When they cannot be read or set again the update fails
and nothing is written. An object with a legal hold or an event hold that is neither
`ON` nor `OFF` is refused with `common.ErrNotSupported`.

The owner of the object keeps full control of it, also when another account makes
the update. An object whose ACL grants anything else is refused with an error that
wraps `common.ErrNotSupported`: an update that repeats the grants could give back
one that is revoked in the meantime. The caller needs permission to read the ACL
(`s3:GetObjectAcl`) and to name the owner in the copy (`s3:PutObjectAcl`), in a
bucket with ACLs disabled too. An endpoint that names no owner gets a copy without
a grant. A directory bucket has no ACLs: an update there needs neither permission.

An object that another writer replaces with other bytes during the update is
kept, and the update fails with `s3.ErrObjectChanged`. `s3.ErrObjectChanged` wraps
`common.ErrFailedPrecondition`: REST answers 412 and gRPC `FailedPrecondition`.

Directly before the write the object is read again. The update fails with
`s3.ErrObjectChanged` when it is another version, was written again, or has other
user metadata, headers, storage class, encryption, legal hold, retention or event
hold. S3 cannot guard the short time that remains, for small objects too: a change
that keeps the ETag, made between that read and the end of the copy, is lost. This
includes a legal hold or a longer retention. For an object up to 5 GiB, the ACL is
read just before that check and not again.

The rest of this section is about objects over 5 GiB.

The object keeps its tags. An upload cannot carry annotations, so an
object that has any is refused with an error that wraps `common.ErrNotSupported`.
The caller needs permission to read and write object tags (`s3:GetObjectTagging`,
`s3:PutObjectTagging`) and to list annotations; without it the update fails and
the object stays as it is. A store without object annotations cannot update the
metadata of an object above 5 GiB: when an endpoint answers the annotation query
with `NotImplemented` or `MethodNotAllowed`, the update is refused with
`common.ErrNotSupported`. An endpoint that answers that query, or the tag query,
with something else, such as the object itself, gets the same error. The objects of
a directory bucket have neither tags nor annotations: an update there asks for none
and needs none of these permissions.

The check directly before the write comes before the completion of the upload. It
also covers the tags, annotations, owner and grants of the object.

### Checksums
On AWS the SDK default applies, which adds a CRC32 to a single PUT and to every
part of an automatic multipart upload. On any other endpoint a request carries a
checksum only where the API requires one, unless `AWS_REQUEST_CHECKSUM_CALCULATION`
or `request_checksum_calculation` is set to `when_supported`. The endpoint
that counts is the one in use: the `endpoint` setting, or one from the SDK
configuration, such as `AWS_ENDPOINT_URL_S3`. Only the host names of the S3 service itself count as AWS.
A compatible store behind an AWS load balancer or on EC2 does not count as AWS,
although its host name also ends in `amazonaws.com`: it is treated as any other
endpoint. The check of a downloaded object follows the SDK configuration
(`AWS_RESPONSE_CHECKSUM_VALIDATION`), on every endpoint.

An automatic multipart upload whose parts carry a CRC32 is created with a CRC32 of
the full object.
An upload that you start with `InitiateMultipartUpload` names no checksum
algorithm, because S3 completes an upload that names one only with the parts 1,
2, 3 and so on. A part of it whose body can seek is signed with its SHA-256. On AWS
the part also has a `Content-MD5`, with every checksum setting, except in a
directory bucket, which does not take the header. Another endpoint gets the
`Content-MD5` only with the checksum setting `when_supported`. A bucket with an
Object Lock retention on a compatible endpoint needs that setting. FIPS 140 mode
does not allow MD5: there the part has neither a `Content-MD5` nor a checksum, so a
bucket with an Object Lock retention refuses it. A part whose body cannot seek is sent unsigned, without a checksum and only
over https; a bucket with an Object Lock retention may refuse it, so use a
seekable body there.

An upload that was started with a checksum algorithm may refuse the parts that
this version sends for it: complete or abort such uploads before you update.

### Credentials
Static credentials are given as the `Key` and `Secret` handles of
`common.Credentials`, never as settings: `Configure` refuses `accessKey` and
`secretKey` in the settings map. The backend is built on the AWS SDK for Go v2
(`aws-sdk-go-v2`). Without these handles it uses the SDK's default credential
chain, in order:
1. Environment variables (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`)
2. Web identity token from the environment (`AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_ROLE_ARN`)
3. Shared config and credentials files (`~/.aws/config`, `~/.aws/credentials`; `AWS_PROFILE` selects the profile, including SSO and role profiles). `~/.aws/config` is always read; `AWS_SDK_LOAD_CONFIG` is no longer needed
4. Container credentials (ECS task role, EKS Pod Identity)
5. EC2 instance role (IMDSv2)

### Example Configuration
```yaml
backend: s3
config:
  region: us-east-1
  bucket: my-application-data
  max_retries: 5
  timeout: 60
```

### S3-Compatible Services
An S3-compatible service (for example the Floci local emulator) is configured
with the s3 provider's `endpoint` option:
```yaml
backend: s3
config:
  region: us-east-1
  bucket: data
  endpoint: https://s3.example.com:9000
  forcePathStyle: "true"
```

## Google Cloud Storage

**Backend Type**: `gcs`

### Required Parameters
- `bucket` - GCS bucket name

### Optional Parameters
- `project_id` - GCP project ID (uses default if not specified)
- `timeout` - Request timeout in seconds (default: 30)
- `retry_max_attempts` - Maximum retry attempts (default: 3)

### Credentials
Uses Google Application Default Credentials in order:
1. Environment variable `GOOGLE_APPLICATION_CREDENTIALS` pointing to service account key
2. Default service account on GCE/GKE
3. gcloud CLI credentials

### Example Configuration
```yaml
backend: gcs
config:
  bucket: my-gcs-bucket
  project_id: my-project-123
  timeout: 60
```

## Azure Blob Storage

**Backend Type**: `azure`

### Required Parameters
- `accountName` - Azure storage account name
- `containerName` - Blob container name

### Credential Parameters (one required)
- `accountKey` - Storage account access key
- `sasToken` - Shared access signature token
- `connectionString` - Complete connection string

### Optional Parameters
- `endpoint` - Custom endpoint (for Azurite or custom domains)
- `timeout` - Request timeout in seconds (default: 30)
- `max_retries` - Maximum retry attempts (default: 3)

### Credentials
Multiple authentication methods:
1. Account key (shared key)
2. SAS token (scoped access)
3. Connection string (includes key)
4. Azure AD (managed identity, requires additional setup)

### Example Configuration
```yaml
backend: azure
config:
  accountName: mystorageaccount
  accountKey: base64_encoded_key==
  containerName: application-data
  max_retries: 5
```

## AWS Glacier

**Backend Type**: `glacier`

Archive-only backend for long-term storage.

### Required Parameters
- `region` - AWS region
- `vaultName` - Glacier vault name

### Optional Parameters
- `timeout` - Request timeout in seconds (default: 300)

### Credentials
Uses AWS SDK credential chain (same as S3).

### Example Configuration
```yaml
backend: glacier
config:
  region: us-east-1
  vaultName: long-term-archives
```

### Important Notes
- Write-only from application perspective
- Retrieval requires restore request (hours to days)
- Minimum storage duration charges apply
- Use as lifecycle policy destination only

## Azure Archive

**Backend Type**: `azurearchive`

Archive-only backend using Azure Archive tier.

### Required Parameters
- `accountName` - Azure storage account name
- `accountKey` - Storage account access key
- `containerName` - Container name

### Optional Parameters
- `timeout` - Request timeout in seconds (default: 300)

### Example Configuration
```yaml
backend: azurearchive
config:
  accountName: archiveaccount
  accountKey: base64_encoded_key==
  containerName: archives
```

### Important Notes
- Objects written to Archive tier
- Retrieval requires rehydration (hours)
- Minimum 180-day storage duration
- Use as lifecycle policy destination only

## Backend Selection Guide

### Development
Use `local` backend for:
- Fast iteration
- No cloud costs
- Simple setup
- Testing

### Production - Hot Data
Use `s3`, `gcs`, or `azure` for:
- Frequently accessed data
- Low-latency requirements
- Standard availability SLAs
- Feature-rich APIs

### Production - Archival
Use `glacier` or `azurearchive` for:
- Long-term retention
- Infrequently accessed data
- Cost optimization
- Compliance requirements

### On-Premises
Use `local`, or `s3` with a custom `endpoint`, for:
- Data sovereignty requirements
- Existing infrastructure
- Air-gapped environments
- Cost control

## Multi-Backend Configuration

Applications can use multiple backends simultaneously:

```yaml
backends:
  primary:
    type: s3
    config:
      region: us-east-1
      bucket: hot-data

  archive:
    type: glacier
    config:
      region: us-west-2
      vault: cold-storage

  local_cache:
    type: local
    config:
      path: /var/cache/objstore
```

## Credential Management

### Environment Variables
Never hardcode credentials. Use environment variables:

```yaml
backend: s3
config:
  region: ${AWS_REGION}
  bucket: ${S3_BUCKET}
  # Credentials from AWS SDK credential chain
```

### Cloud-Native IAM
Prefer cloud provider IAM roles:
- AWS: EC2/ECS/EKS IAM roles
- GCP: GCE/GKE service accounts
- Azure: Managed identities

### Secrets Managers
Use secret management services:
- AWS Secrets Manager
- GCP Secret Manager
- Azure Key Vault
- HashiCorp Vault

## Connection Pooling

All backends support connection pooling. Configure through:

```yaml
backend: s3
config:
  # ... other config ...
  connection_pool:
    max_idle_conns: 100
    max_idle_conns_per_host: 10
    idle_conn_timeout: 90
```

## Timeout Configuration

Configure timeouts for reliability:

```yaml
backend: s3
config:
  # ... other config ...
  timeout: 30  # Request timeout in seconds
  max_retries: 3  # Retry attempts
  retry_wait_min: 1  # Minimum retry backoff (seconds)
  retry_wait_max: 30  # Maximum retry backoff (seconds)
```

## Validation

Backend configuration is validated on initialization:
- Required parameters checked
- Credential validity tested
- Connectivity verified (optional)
- Bucket/container existence confirmed (optional)

Failed validation returns descriptive errors with resolution steps.
