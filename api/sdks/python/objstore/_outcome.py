"""Shared reading of the outcome a server reports for a policy run."""

from typing import Any, Dict


def run_succeeded(answer: Dict[str, Any]) -> bool:
    """Report whether a lifecycle or replication run succeeded.

    The ``success`` field decides. An older server leaves it out, and its answer
    counts as a success. A run with failed actions, failed objects or errors is
    never a success: a Unix replication answer lists them itself, and the answers
    of the other transports list them in their ``result``.

    Args:
        answer: JSON object the server returned for the run

    Returns:
        False when the server reports a failure, True otherwise
    """
    result = answer.get("result") or {}
    failures = (
        answer.get("failed_actions"),
        answer.get("objects_failed"),
        answer.get("errors"),
        result.get("failed"),
        result.get("errors"),
    )
    return answer.get("success") is not False and not any(failures)
