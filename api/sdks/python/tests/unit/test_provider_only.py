"""Every transport keeps the provider_only mark of a listed policy.

A policy that only the storage provider can apply does not state its rule in
full. Adding it again would create a rule that matches more objects, so no
client sends it, under any ID.
"""

from __future__ import annotations

import asyncio
from typing import Any, Callable, Dict, List, Tuple
from unittest.mock import AsyncMock, Mock

import pytest

from objstore import ObjectStoreError, ProviderOnlyPolicyError, ValidationError
from objstore.grpc_client import GrpcClient
from objstore.mcp_client import McpClient
from objstore.models import GetPoliciesResponse, LifecyclePolicy, PolicyResponse
from objstore.proto import objstore_pb2
from objstore.quic_client import QuicClient
from objstore.rest_client import RestClient
from objstore.unix_client import UnixClient

LISTING: List[Dict[str, Any]] = [
    {
        "id": "tagged",
        "prefix": "logs/",
        "retention_seconds": 3600,
        "action": "delete",
        "provider_only": True,
    },
    {"id": "plain", "prefix": "tmp/", "retention_seconds": 3600, "action": "delete"},
]

GetPolicies = Callable[[], GetPoliciesResponse]
AddPolicy = Callable[[LifecyclePolicy], PolicyResponse]
# The two calls under test, and the mock that records what reaches the wire.
Opened = Tuple[GetPolicies, AddPolicy, Mock]


def _response(status: int, body: Dict[str, Any]) -> Mock:
    return Mock(status_code=status, json=Mock(return_value=body))


def _open_rest() -> Opened:
    client = RestClient()
    client.session = Mock()
    client.session.get.return_value = _response(200, {"policies": LISTING})
    client.session.post.return_value = _response(201, {})
    return client.get_policies, client.add_policy, client.session.post


def _open_quic() -> Opened:
    client = QuicClient()
    client.client = Mock()
    client.client.get = AsyncMock(return_value=_response(200, {"policies": LISTING}))
    client.client.post = AsyncMock(return_value=_response(201, {}))
    return (
        lambda: asyncio.run(client.get_policies()),
        lambda policy: asyncio.run(client.add_policy(policy)),
        client.client.post,
    )


def _open_grpc() -> Opened:
    client = object.__new__(GrpcClient)
    client.timeout = 30
    client.stub = Mock()
    client.stub.GetPolicies.return_value = objstore_pb2.GetPoliciesResponse(
        policies=[objstore_pb2.LifecyclePolicy(**policy) for policy in LISTING], success=True
    )
    client.stub.AddPolicy.return_value = objstore_pb2.AddPolicyResponse(success=True)
    return client.get_policies, client.add_policy, client.stub.AddPolicy


def _open_mcp() -> Opened:
    client = McpClient()
    added = Mock(return_value={"success": True})
    client._call_tool = lambda name, args: (
        {"success": True, "policies": LISTING} if name == "objstore_get_policies" else added(args)
    )
    return client.get_policies, client.add_policy, added


def _open_unix() -> Opened:
    client = UnixClient(socket_path="/tmp/test.sock")
    added = Mock(return_value={"status": "ok"})
    client._send_request = lambda method, params: (
        LISTING if method == "get_policies" else added(params)
    )
    return client.get_policies, client.add_policy, added


OPENERS = {
    "rest": _open_rest,
    "quic": _open_quic,
    "grpc": _open_grpc,
    "mcp": _open_mcp,
    "unix": _open_unix,
}


@pytest.mark.parametrize("transport", OPENERS)
def test_listed_policy_keeps_its_mark(transport: str) -> None:
    get_policies, _, _ = OPENERS[transport]()
    marks = {policy.id: policy.provider_only for policy in get_policies().policies}
    assert marks == {"tagged": True, "plain": False}


@pytest.mark.parametrize("transport", OPENERS)
def test_marked_policy_is_not_sent(transport: str) -> None:
    get_policies, add_policy, wire = OPENERS[transport]()
    tagged = get_policies().policies[0]
    with pytest.raises(ProviderOnlyPolicyError, match="only the storage provider") as refused:
        add_policy(tagged.model_copy(update={"id": "tagged-copy"}))
    assert isinstance(refused.value, ValidationError)
    assert isinstance(refused.value, ObjectStoreError)
    assert refused.value.status_code == 400
    wire.assert_not_called()


@pytest.mark.parametrize("transport", OPENERS)
def test_plain_policy_can_be_added_again(transport: str) -> None:
    get_policies, add_policy, wire = OPENERS[transport]()
    plain = get_policies().policies[1]
    assert add_policy(plain.model_copy(update={"id": "plain-copy"})).success is True
    wire.assert_called_once()


@pytest.mark.parametrize("open_client", [_open_rest, _open_mcp])
def test_refusal_is_not_retried(
    open_client: Callable[[], Opened], monkeypatch: pytest.MonkeyPatch
) -> None:
    sleep = Mock()
    monkeypatch.setattr("tenacity.nap.time.sleep", sleep)
    _, add_policy, _ = open_client()
    with pytest.raises(ProviderOnlyPolicyError):
        add_policy(LifecyclePolicy(**LISTING[0]))
    sleep.assert_not_called()


def test_mark_survives_serialization() -> None:
    policy = LifecyclePolicy(**LISTING[0])
    assert LifecyclePolicy(**policy.model_dump()).provider_only is True
    assert LifecyclePolicy.model_validate_json(policy.model_dump_json()).provider_only is True


def test_policy_is_not_marked_by_default() -> None:
    assert LifecyclePolicy(id="p", prefix="x/", action="delete").provider_only is False
