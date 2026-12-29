"""Shared reading of the outcome a server reports for a policy run."""

from typing import Any, Dict


def run_succeeded(answer: Dict[str, Any]) -> bool:
    """Report whether a policy run succeeded.

    The ``success`` field decides, and a run with failed actions is a failure.
    An older server leaves the fields out, and its answer counts as a success.

    Args:
        answer: JSON object the server returned for the run

    Returns:
        False when the server reports a failure, True otherwise
    """
    return answer.get("success") is not False and not (answer.get("failed_actions") or 0) > 0
