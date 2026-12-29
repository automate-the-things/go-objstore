/** The fields of a server answer that say how a run ended. */
interface RunAnswer {
  success?: boolean;
  failed_actions?: number;
  objects_failed?: number;
  errors?: string[] | null;
}

/**
 * succeeded reports whether a lifecycle or replication run succeeded. The
 * success field of the server decides. An older server does not send it, and its
 * answer counts as a success. A run with failed actions, or with the failed
 * objects or the errors that a Unix replication answer lists, is never a success.
 */
export function succeeded(answer: RunAnswer): boolean {
  const failures =
    (answer.failed_actions ?? 0) + (answer.objects_failed ?? 0) + (answer.errors?.length ?? 0);
  return (answer.success ?? true) && failures === 0;
}
