"""Lifecycle policy checks shared by the transports."""

from objstore.exceptions import ProviderOnlyPolicyError
from objstore.models import LifecyclePolicy


def require_writable(policy: LifecyclePolicy) -> None:
    """Refuse a policy that only the storage provider can apply.

    Args:
        policy: Lifecycle policy about to be added

    Raises:
        ProviderOnlyPolicyError: If the policy is marked provider_only
    """
    if policy.provider_only:
        raise ProviderOnlyPolicyError()
