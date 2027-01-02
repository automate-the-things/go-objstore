"""REST client implementation for go-objstore."""

import json
from io import BytesIO
from typing import Any, BinaryIO, Callable, Dict, Iterator, List, Optional, Tuple, Union
from urllib.parse import urljoin, urlsplit

import requests
from tenacity import (
    Retrying,
    retry,
    retry_if_not_exception_type,
    stop_after_attempt,
    wait_exponential,
)

from objstore._http import build_auth_headers, handle_http_error
from objstore.exceptions import (
    ConnectionError,
    ObjectNotFoundError,
    ObjectStoreError,
    TimeoutError,
)
from objstore.models import (
    ArchiveResponse,
    ApplyPoliciesResponse,
    DeleteResponse,
    ExistsResponse,
    GetPoliciesResponse,
    GetReplicationPoliciesResponse,
    GetReplicationStatusResponse,
    HealthResponse,
    HealthStatus,
    LifecyclePolicy,
    ListResponse,
    Metadata,
    ObjectInfo,
    PolicyResponse,
    PutResponse,
    ReplicationPolicy,
    SyncResult,
    TriggerReplicationOptions,
    TriggerReplicationResponse,
)


MAX_UPLOAD_REDIRECTS = 5


class _UploadRedirectError(ObjectStoreError):
    """An upload was redirected and cannot follow; another attempt cannot help."""


_Auth = Callable[[requests.PreparedRequest], requests.PreparedRequest]


def _no_auth(request: requests.PreparedRequest) -> requests.PreparedRequest:
    """Send a request without the authentication of the session."""
    return request


def _origin(url: str) -> Optional[Tuple[str, str, int]]:
    """Return scheme, host and port of an HTTP URL, or None if it is not one."""
    try:
        parts = urlsplit(url)
        port = parts.port
    except ValueError:
        return None
    if parts.scheme not in ("http", "https") or not parts.hostname:
        return None
    if port is None:
        port = 443 if parts.scheme == "https" else 80
    return parts.scheme, parts.hostname, port


class RestClient:
    """REST client for go-objstore."""

    def __init__(
        self,
        base_url: str = "http://localhost:8080",
        api_version: str = "v1",
        timeout: int = 30,
        max_retries: int = 3,
        token: Optional[str] = None,
        headers: Optional[Dict[str, str]] = None,
        tenant_id: Optional[str] = None,
    ) -> None:
        """Initialize REST client.

        Args:
            base_url: Base URL of the go-objstore server
            api_version: API version to use
            timeout: Request timeout in seconds
            max_retries: Maximum number of retry attempts
            token: Optional bearer token for Authorization header
            headers: Optional dict of additional request headers
            tenant_id: Optional tenant identifier (sent as X-Tenant-ID)
        """
        self.base_url = base_url.rstrip("/")
        self.api_version = api_version
        self.timeout = timeout
        self.max_retries = max_retries
        self.token = token
        self.extra_headers = headers or {}
        self.tenant_id = tenant_id
        self.session = requests.Session()
        self._apply_session_headers()

    def _apply_session_headers(self) -> None:
        """Apply auth and custom headers to the underlying session.

        Called once on construction so every request inherits them.
        """
        self.session.headers.update(
            build_auth_headers(self.token, self.tenant_id, self.extra_headers)
        )

    def _url(self, path: str) -> str:
        """Construct full URL from path.

        Args:
            path: API path

        Returns:
            Full URL
        """
        path = path.lstrip("/")
        if self.api_version and not path.startswith(self.api_version):
            return f"{self.base_url}/api/{self.api_version}/{path}"
        return f"{self.base_url}/{path}"

    def _handle_error(self, response: requests.Response) -> None:
        """Handle HTTP error responses.

        Args:
            response: HTTP response

        Raises:
            ObjectStoreError: For various error conditions
        """
        handle_http_error(response)

    @staticmethod
    def _parse_custom_header(response: requests.Response) -> Dict[str, str]:
        """Parse the custom metadata map from the X-Object-Metadata header.

        The server returns custom metadata as a JSON string->string object in
        the X-Object-Metadata response header. A missing or malformed header
        yields an empty map.

        Args:
            response: HTTP response

        Returns:
            Custom metadata map
        """
        header = response.headers.get("X-Object-Metadata")
        if not header:
            return {}
        try:
            parsed = json.loads(header)
        except (ValueError, TypeError):
            return {}
        if not isinstance(parsed, dict):
            return {}
        return {str(k): str(v) for k, v in parsed.items()}

    def put(
        self,
        key: str,
        data: Union[bytes, BinaryIO],
        metadata: Optional[Metadata] = None,
    ) -> PutResponse:
        """Upload an object.

        A file-like object is read once, before the first attempt, so that
        every attempt sends the full body. Redirects are handled as in
        ``put_stream``.

        Args:
            key: Object key/path
            data: Object data (bytes or file-like object)
            metadata: Optional metadata

        Returns:
            PutResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        body = data if isinstance(data, bytes) else data.read()
        return self._put_bytes(key, body, metadata)

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        retry=retry_if_not_exception_type(_UploadRedirectError),
        reraise=True,
    )
    def _put_bytes(
        self,
        key: str,
        body: bytes,
        metadata: Optional[Metadata],
    ) -> PutResponse:
        """Upload bytes, with up to three attempts."""
        return self._upload(key, metadata, lambda: body, can_resend=True)

    def _upload(
        self,
        key: str,
        metadata: Optional[Metadata],
        body: Callable[[], Union[bytes, Iterator[bytes]]],
        can_resend: bool,
    ) -> PutResponse:
        """Make one attempt to upload, and follow its redirects.

        ``requests`` must not follow them: it would send a used-up generator
        again, which stores an empty object, or turn the PUT into a GET.

        Args:
            key: Object key/path
            metadata: Optional metadata
            body: Returns the full body, each time it is called
            can_resend: Whether ``body`` can be called more than once

        Returns:
            PutResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"objects/{key}")
        headers: Dict[str, Any] = {}
        if metadata:
            if metadata.content_type:
                headers["Content-Type"] = metadata.content_type
            if metadata.content_encoding:
                headers["Content-Encoding"] = metadata.content_encoding
            if metadata.custom:
                headers["X-Object-Metadata"] = json.dumps(metadata.custom)

        redirects = 0
        targets: List[str] = []

        def _on_response(answer: requests.Response, **_: object) -> None:
            """Check a redirect before requests reads its target."""
            if 300 <= answer.status_code < 400:
                targets.append(
                    self._redirect_target(answer, url, redirects + 1, can_resend)
                )

        try:
            auth: Optional[_Auth] = None  # None: the one of the session
            while True:
                response = self.session.put(
                    url,
                    data=body(),
                    headers=headers,
                    timeout=self.timeout,
                    auth=auth,
                    allow_redirects=False,
                    hooks={"response": _on_response},
                )
                if not targets:
                    break
                redirects += 1
                target = targets.pop()
                if _origin(target) != _origin(url):
                    # None removes a header of the session from the request,
                    # also for the redirects that follow. The metadata headers
                    # come last, so that they win.
                    credentials = build_auth_headers(
                        self.token, self.tenant_id, self.extra_headers
                    )
                    headers = {**dict.fromkeys(credentials), **headers}
                    auth = _no_auth
                url = target

            if response.status_code == 201:
                result = response.json()
                return PutResponse(
                    success=True,
                    message=result.get("message", "Object uploaded successfully"),
                    etag=result.get("data", {}).get("etag"),
                )

            self._handle_error(response)
            return PutResponse(success=False, message="Upload failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    def _redirect_target(
        self, response: requests.Response, url: str, redirects: int, can_resend: bool
    ) -> str:
        """Return the URL to which a redirected upload must be sent again.

        Args:
            response: The 3xx answer to the upload
            url: URL of the upload that got the answer
            redirects: Number of redirects so far, with this one
            can_resend: Whether the body can be sent again

        Raises:
            ObjectStoreError: If the upload cannot follow the redirect
        """
        status = response.status_code
        location = self.session.get_redirect_target(response) or ""
        # The query of a target can hold a signature; keep it out of the error.
        redirect = f"HTTP {status} to {location.split('?')[0] or 'no location'}"

        problem = None
        target = ""
        if status not in (307, 308):
            problem = "is not one that an upload can follow"
        elif redirects > MAX_UPLOAD_REDIRECTS:
            problem = f"comes after more than {MAX_UPLOAD_REDIRECTS} redirects"
        elif not can_resend:
            problem = "needs the body again, and the source cannot seek"
        else:
            try:
                target = urljoin(url, location) if location else ""
                requests.Request("PUT", target).prepare()
            except ValueError:
                target = ""
            if _origin(target) is None:
                problem = "has no usable target"
        if problem:
            raise _UploadRedirectError(
                f"Upload was redirected: {redirect} {problem}", status_code=status
            )
        return target

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def get(self, key: str) -> tuple[bytes, Metadata]:
        """Download an object.

        Args:
            key: Object key/path

        Returns:
            Tuple of (data, metadata)

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"objects/{key}")

        try:
            response = self.session.get(url, timeout=self.timeout)

            if response.status_code == 200:
                metadata = Metadata(
                    content_type=response.headers.get("Content-Type"),
                    content_encoding=response.headers.get("Content-Encoding"),
                    size=int(response.headers.get("Content-Length", 0)),
                    etag=response.headers.get("ETag"),
                    custom=self._parse_custom_header(response),
                )
                return response.content, metadata

            self._handle_error(response)
            return b"", Metadata()

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def get_stream(self, key: str) -> Iterator[bytes]:
        """Download an object as a stream.

        Args:
            key: Object key/path

        Yields:
            Chunks of object data

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"objects/{key}")

        try:
            response = self.session.get(url, stream=True, timeout=self.timeout)

            if response.status_code == 200:
                for chunk in response.iter_content(chunk_size=8192):
                    if chunk:
                        yield chunk
            else:
                self._handle_error(response)

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    def put_stream(
        self,
        key: str,
        data: Union[bytes, BinaryIO],
        metadata: Optional[Metadata] = None,
        chunk_size: int = 8192,
    ) -> PutResponse:
        """Upload an object from a stream or file-like object.

        Streams the data directly from the provided source without loading
        the entire payload into memory, using chunked transfer encoding.

        Bytes and seekable sources get up to three attempts. A seekable
        source is rewound to the position it had at the call before each
        attempt. A source that cannot seek is sent once only, and its error
        is raised to the caller, because a second attempt would send only
        what is left of it.

        A 307 or 308 answer is followed up to five times, with the full body
        each time, and does not count as a failed attempt. Another host does
        not get the authentication and custom headers of this client. Any
        other redirect, or one for a source that cannot seek, is an error.

        Args:
            key: Object key/path
            data: Byte stream or file-like object to upload
            metadata: Optional metadata
            chunk_size: Size of chunks to read from the source (bytes)

        Returns:
            PutResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        start: Optional[int] = 0
        if not isinstance(data, bytes):
            seekable = getattr(data, "seekable", None)
            start = data.tell() if seekable is not None and seekable() else None
        if start is None:
            return self._put_stream_once(key, data, metadata, chunk_size, start)

        return Retrying(
            stop=stop_after_attempt(3),
            wait=wait_exponential(multiplier=1, min=1, max=10),
            retry=retry_if_not_exception_type(_UploadRedirectError),
            reraise=True,
        )(self._put_stream_once, key, data, metadata, chunk_size, start)

    def _put_stream_once(
        self,
        key: str,
        data: Union[bytes, BinaryIO],
        metadata: Optional[Metadata],
        chunk_size: int,
        start: Optional[int],
    ) -> PutResponse:
        """Make one attempt to upload the source from its start position.

        A start of None means that the source cannot seek.
        """

        def _chunks() -> Iterator[bytes]:
            """Yield fixed-size chunks of the source, from its start."""
            if isinstance(data, bytes):
                for i in range(0, len(data), chunk_size):
                    yield data[i:i + chunk_size]
                return
            if start is not None:
                data.seek(start)
            while True:
                chunk = data.read(chunk_size)
                if not chunk:
                    break
                yield chunk

        return self._upload(key, metadata, _chunks, can_resend=start is not None)

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def delete(self, key: str) -> DeleteResponse:
        """Delete an object.

        Args:
            key: Object key/path

        Returns:
            DeleteResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"objects/{key}")

        try:
            response = self.session.delete(url, timeout=self.timeout)

            # The server returns 204 No Content (no body); tolerate 200 + JSON
            # from older servers.
            if response.status_code == 204:
                return DeleteResponse(success=True, message="Object deleted successfully")

            if response.status_code == 200:
                result = response.json()
                return DeleteResponse(
                    success=True, message=result.get("message", "Object deleted successfully")
                )

            # Handle server returning 500 for non-existent objects (should be 404)
            if response.status_code == 500:
                # Check if it's a "not found" error
                try:
                    error_data = response.json()
                    message = error_data.get("message", "").lower()
                    if "not found" in message or "does not exist" in message:
                        raise ObjectNotFoundError("Object not found")
                except (ValueError, KeyError):
                    pass

            self._handle_error(response)
            return DeleteResponse(success=False, message="Delete failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def list(
        self,
        prefix: str = "",
        delimiter: str = "",
        max_results: int = 100,
        continue_from: Optional[str] = None,
    ) -> ListResponse:
        """List objects.

        Args:
            prefix: Filter objects by prefix
            delimiter: Delimiter for hierarchical listing
            max_results: Maximum number of results
            continue_from: Pagination token

        Returns:
            ListResponse with matching objects

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url("objects")
        params: Dict[str, Union[str, int]] = {"limit": max_results}

        if prefix:
            params["prefix"] = prefix
        if delimiter:
            params["delimiter"] = delimiter
        if continue_from:
            params["token"] = continue_from

        try:
            response = self.session.get(url, params=params, timeout=self.timeout)

            if response.status_code == 200:
                data = response.json()
                objects = [
                    ObjectInfo(
                        key=obj["key"],
                        metadata=Metadata(
                            size=obj.get("size"),
                            etag=obj.get("etag"),
                            custom=obj.get("metadata", {}),
                        ),
                    )
                    for obj in data.get("objects", [])
                ]
                return ListResponse(
                    objects=objects,
                    common_prefixes=data.get("common_prefixes", []),
                    next_token=data.get("next_token"),
                    truncated=data.get("truncated", False),
                )

            self._handle_error(response)
            return ListResponse()

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def exists(self, key: str) -> ExistsResponse:
        """Check if an object exists.

        Args:
            key: Object key/path

        Returns:
            ExistsResponse indicating existence

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"objects/{key}")

        try:
            response = self.session.head(url, timeout=self.timeout)

            if response.status_code == 200:
                return ExistsResponse(exists=True)

            if response.status_code == 404:
                return ExistsResponse(exists=False)

            self._handle_error(response)
            return ExistsResponse(exists=False)

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def get_metadata(self, key: str) -> Metadata:
        """Get object metadata.

        Args:
            key: Object key/path

        Returns:
            Object metadata

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"metadata/{key}")

        try:
            response = self.session.get(url, timeout=self.timeout)

            if response.status_code == 200:
                data = response.json()
                # Custom metadata is carried in the X-Object-Metadata response
                # header (JSON string->string map). The /metadata/{key} body
                # also returns the custom map under the "metadata" key, so fall
                # back to that when the header is absent.
                custom = self._parse_custom_header(response)
                if not custom:
                    body_custom = data.get("metadata")
                    if isinstance(body_custom, dict):
                        custom = {str(k): str(v) for k, v in body_custom.items()}
                return Metadata(
                    content_type=data.get("content_type")
                    or response.headers.get("Content-Type"),
                    content_encoding=response.headers.get("Content-Encoding"),
                    size=data.get("size"),
                    etag=data.get("etag"),
                    custom=custom,
                )

            self._handle_error(response)
            return Metadata()

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def update_metadata(self, key: str, metadata: Metadata) -> PolicyResponse:
        """Update object metadata.

        Args:
            key: Object key/path
            metadata: New metadata

        Returns:
            PolicyResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"metadata/{key}")

        try:
            response = self.session.put(
                url,
                json=metadata.model_dump(exclude_none=True),
                headers={"Content-Type": "application/json"},
                timeout=self.timeout,
            )

            if response.status_code == 200:
                result = response.json()
                return PolicyResponse(
                    success=True, message=result.get("message", "Metadata updated successfully")
                )

            self._handle_error(response)
            return PolicyResponse(success=False, message="Update failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def health(self) -> HealthResponse:
        """Check server health.

        Returns:
            HealthResponse with server status

        Raises:
            ObjectStoreError: On failure
        """
        # Health endpoint doesn't use API version prefix
        url = f"{self.base_url}/health"

        try:
            response = self.session.get(url, timeout=self.timeout)

            if response.status_code == 200:
                data = response.json()
                status_str = data.get("status", "UNKNOWN").upper()
                try:
                    status = HealthStatus(status_str)
                except ValueError:
                    status = HealthStatus.UNKNOWN

                return HealthResponse(status=status, message=data.get("message"))

            self._handle_error(response)
            return HealthResponse(status=HealthStatus.UNKNOWN)

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def archive(self, key: str, destination_type: str, settings: Dict[str, str]) -> ArchiveResponse:
        """Archive an object to a different storage backend.

        Args:
            key: Object key/path
            destination_type: Destination backend type (e.g., "s3", "gcs", "azure")
            settings: Backend-specific settings

        Returns:
            ArchiveResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url("archive")

        try:
            request_data = {
                "key": key,
                "destination_type": destination_type,
                "destination_settings": settings,
            }

            response = self.session.post(
                url,
                json=request_data,
                headers={"Content-Type": "application/json"},
                timeout=self.timeout,
            )

            if response.status_code == 200:
                result = response.json()
                return ArchiveResponse(
                    success=True, message=result.get("message", "Object archived successfully")
                )

            self._handle_error(response)
            return ArchiveResponse(success=False, message="Archive failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def add_policy(self, policy: LifecyclePolicy) -> PolicyResponse:
        """Add a lifecycle policy.

        Args:
            policy: Lifecycle policy to add

        Returns:
            PolicyResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url("policies")

        try:
            response = self.session.post(
                url,
                json=policy.model_dump(exclude_none=True),
                headers={"Content-Type": "application/json"},
                timeout=self.timeout,
            )

            if response.status_code in (200, 201):
                result = response.json()
                return PolicyResponse(
                    success=True, message=result.get("message", "Policy added successfully")
                )

            self._handle_error(response)
            return PolicyResponse(success=False, message="Add policy failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def remove_policy(self, policy_id: str) -> PolicyResponse:
        """Remove a lifecycle policy.

        Args:
            policy_id: Policy ID to remove

        Returns:
            PolicyResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"policies/{policy_id}")

        try:
            response = self.session.delete(url, timeout=self.timeout)

            if response.status_code == 200:
                result = response.json()
                return PolicyResponse(
                    success=True, message=result.get("message", "Policy removed successfully")
                )

            self._handle_error(response)
            return PolicyResponse(success=False, message="Remove policy failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def get_policies(self, prefix: str = "") -> GetPoliciesResponse:
        """Get lifecycle policies.

        Args:
            prefix: Filter policies by prefix

        Returns:
            GetPoliciesResponse with list of policies

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url("policies")
        params = {}
        if prefix:
            params["prefix"] = prefix

        try:
            response = self.session.get(url, params=params, timeout=self.timeout)

            if response.status_code == 200:
                data = response.json()
                policies = [
                    LifecyclePolicy(**policy_data) for policy_data in data.get("policies", [])
                ]
                return GetPoliciesResponse(
                    policies=policies,
                    success=True,
                    message=data.get("message", "Policies retrieved successfully"),
                )

            self._handle_error(response)
            return GetPoliciesResponse(policies=[], success=False, message="Get policies failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def apply_policies(self) -> ApplyPoliciesResponse:
        """Apply all lifecycle policies.

        Returns:
            ApplyPoliciesResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url("policies/apply")

        try:
            response = self.session.post(url, timeout=self.timeout)

            if response.status_code == 200:
                data = response.json()
                return ApplyPoliciesResponse(
                    success=True,
                    policies_count=data.get("policies_count", 0),
                    objects_processed=data.get("objects_processed", 0),
                    message=data.get("message", "Policies applied successfully"),
                )

            self._handle_error(response)
            return ApplyPoliciesResponse(
                success=False, policies_count=0, objects_processed=0, message="Apply policies failed"
            )

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def add_replication_policy(self, policy: ReplicationPolicy) -> PolicyResponse:
        """Add a replication policy.

        Args:
            policy: Replication policy to add

        Returns:
            PolicyResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url("replication/policies")

        try:
            response = self.session.post(
                url,
                json=policy.model_dump(exclude_none=True),
                headers={"Content-Type": "application/json"},
                timeout=self.timeout,
            )

            if response.status_code in (200, 201):
                result = response.json()
                return PolicyResponse(
                    success=True, message=result.get("message", "Replication policy added successfully")
                )

            self._handle_error(response)
            return PolicyResponse(success=False, message="Add replication policy failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def remove_replication_policy(self, policy_id: str) -> PolicyResponse:
        """Remove a replication policy.

        Args:
            policy_id: Policy ID to remove

        Returns:
            PolicyResponse with operation result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"replication/policies/{policy_id}")

        try:
            response = self.session.delete(url, timeout=self.timeout)

            if response.status_code == 200:
                result = response.json()
                return PolicyResponse(
                    success=True, message=result.get("message", "Replication policy removed successfully")
                )

            self._handle_error(response)
            return PolicyResponse(success=False, message="Remove replication policy failed")

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def get_replication_policies(self) -> GetReplicationPoliciesResponse:
        """Get all replication policies.

        Returns:
            GetReplicationPoliciesResponse with list of policies

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url("replication/policies")

        try:
            response = self.session.get(url, timeout=self.timeout)

            if response.status_code == 200:
                data = response.json()
                policies = [
                    ReplicationPolicy(**policy_data) for policy_data in data.get("policies", [])
                ]
                return GetReplicationPoliciesResponse(policies=policies)

            self._handle_error(response)
            return GetReplicationPoliciesResponse(policies=[])

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def get_replication_policy(self, policy_id: str) -> ReplicationPolicy:
        """Get a specific replication policy.

        Args:
            policy_id: Policy ID to retrieve

        Returns:
            ReplicationPolicy

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"replication/policies/{policy_id}")

        try:
            response = self.session.get(url, timeout=self.timeout)

            if response.status_code == 200:
                data = response.json()
                # The server responds with a bare ReplicationPolicyResponse
                # object (no "policy" wrapper key).
                return ReplicationPolicy(**data)

            self._handle_error(response)
            return ReplicationPolicy(
                id="",
                source_backend="",
                destination_backend="",
            )

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def trigger_replication(self, opts: TriggerReplicationOptions) -> TriggerReplicationResponse:
        """Trigger replication synchronization.

        Args:
            opts: Trigger options

        Returns:
            TriggerReplicationResponse with sync result

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url("replication/trigger")

        try:
            response = self.session.post(
                url,
                json=opts.model_dump(exclude_none=True),
                headers={"Content-Type": "application/json"},
                timeout=self.timeout,
            )

            if response.status_code == 200:
                data = response.json()
                result_data = data.get("result")
                sync_result = SyncResult(**result_data) if result_data else None
                return TriggerReplicationResponse(
                    success=True,
                    result=sync_result,
                    message=data.get("message", "Replication triggered successfully"),
                )

            self._handle_error(response)
            return TriggerReplicationResponse(
                success=False, result=None, message="Trigger replication failed"
            )

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    @retry(
        stop=stop_after_attempt(3),
        wait=wait_exponential(multiplier=1, min=1, max=10),
        reraise=True,
    )
    def get_replication_status(self, policy_id: str) -> GetReplicationStatusResponse:
        """Get replication status for a policy.

        Args:
            policy_id: Policy ID to get status for

        Returns:
            GetReplicationStatusResponse with status

        Raises:
            ObjectStoreError: On failure
        """
        url = self._url(f"replication/status/{policy_id}")

        try:
            response = self.session.get(url, timeout=self.timeout)

            if response.status_code == 200:
                data = response.json()
                from objstore.models import ReplicationStatus

                # The server responds with a bare ReplicationStatusResponse
                # object (no "status" wrapper key).
                status = ReplicationStatus(**data)
                return GetReplicationStatusResponse(
                    success=True,
                    status=status,
                    message="Status retrieved successfully",
                )

            self._handle_error(response)
            return GetReplicationStatusResponse(
                success=False, status=None, message="Get replication status failed"
            )

        except requests.exceptions.Timeout:
            raise TimeoutError("Request timed out")
        except requests.exceptions.ConnectionError as e:
            raise ConnectionError(f"Connection failed: {str(e)}")

    def close(self) -> None:
        """Close the HTTP session."""
        self.session.close()

    def __enter__(self) -> "RestClient":
        """Context manager entry."""
        return self

    def __exit__(self, *args: object) -> None:
        """Context manager exit."""
        self.close()
