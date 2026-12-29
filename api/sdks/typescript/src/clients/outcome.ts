/** The fields of a server answer that say how a run ended. */
interface RunAnswer {
  success?: boolean;
  failed_actions?: number;
}

/**
 * succeeded reports whether a lifecycle or replication run succeeded. The
 * success field of the server decides. An older server does not send it, and its
 * answer counts as a success. A run with failed actions is never a success.
 */
export function succeeded(answer: RunAnswer): boolean {
  return (answer.success ?? true) && (answer.failed_actions ?? 0) === 0;
}
