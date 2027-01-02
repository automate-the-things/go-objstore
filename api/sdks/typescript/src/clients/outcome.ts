/** The fields of a replication result that say what failed. */
interface RunResult {
  failed?: number;
  errors?: string[] | null;
}

/** The fields of a server answer that say how a run ended. */
interface RunAnswer {
  success?: boolean;
  failed_actions?: number;
  objects_failed?: number;
  errors?: string[] | null;
  result?: RunResult | null;
}

/**
 * succeeded reports whether a lifecycle or replication run succeeded. The
 * success field of the server decides. An older server does not send it, and its
 * answer counts as a success. A run with failed actions, failed objects or
 * errors is never a success: a Unix replication answer lists them itself, and
 * the answers of the other transports list them in their result.
 */
export function succeeded(answer: RunAnswer): boolean {
  const failures =
    (answer.failed_actions ?? 0) +
    (answer.objects_failed ?? 0) +
    (answer.errors?.length ?? 0) +
    (answer.result?.failed ?? 0) +
    (answer.result?.errors?.length ?? 0);
  return (answer.success ?? true) && failures === 0;
}
