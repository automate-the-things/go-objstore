"""Every transport sends and reads the number of backup sets a policy keeps."""

from __future__ import annotations

import asyncio
from typing import Any, Callable, Dict, List, Tuple
from unittest.mock import AsyncMock, Mock

import pytest

from objstore import InvalidKeepNewestError, ValidationError
from objstore.grpc_client import GrpcClient
from objstore.mcp_client import McpClient
from objstore.models import GetPoliciesResponse, LifecyclePolicy, PolicyResponse
from objstore.proto import objstore_pb2
from objstore.quic_client import QuicClient
from objstore.rest_client import RestClient
from objstore.unix_client import UnixClient

# A server leaves the count out of a listing when it is zero.
LISTING: List[Dict[str, Any]] = [
    {
        "id": "keep",
        "prefix": "backups/",
        "retention_seconds": 3600,
        "action": "delete",
        "keep_newest": 3,
    },
    {"id": "plain", "prefix": "tmp/", "retention_seconds": 3600, "action": "delete"},
]

GetPolicies = Callable[[], GetPoliciesResponse]
AddPolicy = Callable[[LifecyclePolicy], PolicyResponse]
# The two calls under test, and the add-policy arguments that reach the wire.
Opened = Tuple[GetPolicies, AddPolicy, List[Dict[str, Any]]]


def _response(status: int, body: Dict[str, Any]) -> Mock:
    return Mock(status_code=status, json=Mock(return_value=body))


def _open_rest() -> Opened:
    sent: List[Dict[str, Any]] = []
    client = RestClient()
    client.session = Mock()
    client.session.get.return_value = _response(200, {"policies": LISTING})
    client.session.post.side_effect = lambda url, json, **_: (
        sent.append(json) or _response(201, {})
    )
    return client.get_policies, client.add_policy, sent


def _open_quic() -> Opened:
    sent: List[Dict[str, Any]] = []
    client = QuicClient()
    client.client = Mock()
    client.client.get = AsyncMock(return_value=_response(200, {"policies": LISTING}))
    client.client.post = AsyncMock(
        side_effect=lambda url, json: sent.append(json) or _response(201, {})
    )
    return (
        lambda: asyncio.run(client.get_policies()),
        lambda policy: asyncio.run(client.add_policy(policy)),
        sent,
    )


def _open_grpc() -> Opened:
    sent: List[Dict[str, Any]] = []

    def add(request: Any, **_: Any) -> Any:
        sent.append({field.name: value for field, value in request.policy.ListFields()})
        return objstore_pb2.AddPolicyResponse(success=True)

    client = object.__new__(GrpcClient)
    client.timeout = 30
    client.stub = Mock()
    client.stub.GetPolicies.return_value = objstore_pb2.GetPoliciesResponse(
        policies=[objstore_pb2.LifecyclePolicy(**policy) for policy in LISTING], success=True
    )
    client.stub.AddPolicy.side_effect = add
    return client.get_policies, client.add_policy, sent


def _open_mcp() -> Opened:
    sent: List[Dict[str, Any]] = []
    client = McpClient()
    client._call_tool = lambda name, args: (
        {"success": True, "policies": LISTING}
        if name == "objstore_get_policies"
        else sent.append(args) or {"success": True}
    )
    return client.get_policies, client.add_policy, sent


def _open_unix() -> Opened:
    sent: List[Dict[str, Any]] = []
    client = UnixClient(socket_path="/tmp/test.sock")
    client._send_request = lambda method, params: (
        LISTING if method == "get_policies" else sent.append(params)
    )
    return client.get_policies, client.add_policy, sent


OPENERS = {
    "rest": _open_rest,
    "quic": _open_quic,
    "grpc": _open_grpc,
    "mcp": _open_mcp,
    "unix": _open_unix,
}


def _policy(count: Any = 0) -> LifecyclePolicy:
    policy = LifecyclePolicy(id="p", prefix="backups/", retention_seconds=3600, action="delete")
    policy.keep_newest = count
    return policy


@pytest.mark.parametrize("transport", OPENERS)
def test_listing_is_read_with_the_count(transport: str) -> None:
    get_policies, _, _ = OPENERS[transport]()
    counts = {policy.id: policy.keep_newest for policy in get_policies().policies}
    assert counts == {"keep": 3, "plain": 0}


@pytest.mark.parametrize("count", [3, 2147483647])
@pytest.mark.parametrize("transport", OPENERS)
def test_add_policy_sends_the_count(transport: str, count: int) -> None:
    _, add_policy, sent = OPENERS[transport]()
    assert add_policy(_policy(count)).success is True
    assert [args["keep_newest"] for args in sent] == [count]


@pytest.mark.parametrize("transport", OPENERS)
def test_add_policy_leaves_out_a_zero_count(transport: str) -> None:
    _, add_policy, sent = OPENERS[transport]()
    assert add_policy(_policy()).success is True
    assert ["keep_newest" in args for args in sent] == [False]


@pytest.mark.parametrize("count", [-1, 2147483648, 1.5, 3.0, True, "3", None])
@pytest.mark.parametrize("transport", OPENERS)
def test_bad_count_is_not_sent(transport: str, count: Any, monkeypatch: pytest.MonkeyPatch) -> None:
    sleep = Mock()
    monkeypatch.setattr("tenacity.nap.time.sleep", sleep)
    _, add_policy, sent = OPENERS[transport]()
    with pytest.raises(InvalidKeepNewestError, match="keep_newest") as refused:
        add_policy(_policy(count))
    assert isinstance(refused.value, ValidationError)
    assert refused.value.status_code == 400
    assert sent == []
    sleep.assert_not_called()
