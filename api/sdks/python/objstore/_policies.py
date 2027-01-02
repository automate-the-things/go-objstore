"""Lifecycle policy checks shared by the transports."""

from typing import Any, Dict

from objstore.exceptions import InvalidKeepNewestError, ProviderOnlyPolicyError
from objstore.models import LifecyclePolicy

# The errors of require_writable. The same policy is refused again on a retry.
REFUSED_POLICY_ERRORS = (ProviderOnlyPolicyError, InvalidKeepNewestError)

_MAX_KEEP_NEWEST = 2**31 - 1


def require_writable(policy: LifecyclePolicy) -> None:
    """Refuse a policy that a server cannot store as it is stated.

    Args:
        policy: Lifecycle policy about to be added

    Raises:
        ProviderOnlyPolicyError: If the policy is marked provider_only
        InvalidKeepNewestError: If keep_newest is not a whole number in the int32 range
    """
    if policy.provider_only:
        raise ProviderOnlyPolicyError()
    # The model does not check an assigned value, and a bool is an int in Python.
    count: Any = policy.keep_newest
    if type(count) is not int or not 0 <= count <= _MAX_KEEP_NEWEST:
        raise InvalidKeepNewestError()


def policy_body(policy: LifecyclePolicy) -> Dict[str, Any]:
    """Return the JSON body of an add-policy request.

    Args:
        policy: Lifecycle policy about to be added

    Returns:
        The fields of the policy, without keep_newest when it is not set
    """
    body = policy.model_dump(exclude_none=True)
    if not policy.keep_newest:
        del body["keep_newest"]
    return body
