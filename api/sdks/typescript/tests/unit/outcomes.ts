// The answers of a server to a run, and the success that each client reports.
export const applyOutcomes: [string, object, boolean][] = [
  ['a failed action', { success: false, failed_actions: 1 }, false],
  ['success false alone', { success: false }, false],
  ['failed actions without a success field', { failed_actions: 1 }, false],
  ['success true and no failed action', { success: true, failed_actions: 0 }, true],
  ['no outcome, from an older server', {}, true],
];

// The answers of the Unix server to a replication run. They have no success field.
export const unixTriggerOutcomes: [string, object, boolean][] = [
  ['a failed object', { objects_synced: 1, objects_failed: 1, errors: ['a: refused'] }, false],
  ['a failed object without errors', { objects_synced: 1, objects_failed: 1 }, false],
  ['errors only', { objects_synced: 0, objects_failed: 0, errors: ['list refused'] }, false],
  ['no failure', { objects_synced: 1, objects_failed: 0, errors: [] }, true],
  ['no failure, null errors', { objects_synced: 1, objects_failed: 0, errors: null }, true],
];

// The answers of the other servers to a replication run. They send success true
// for every run that ended, and list the failures in the result.
export const triggerOutcomes: [string, object, boolean][] = [
  ['a failed object', { success: true, result: { policy_id: 'r1', synced: 1, failed: 1, errors: ['a: refused'] } }, false],
  ['a failed object without errors', { success: true, result: { policy_id: 'r1', synced: 1, failed: 1, errors: null } }, false],
  ['errors only', { success: true, result: { policy_id: 'r1', failed: 0, errors: ['list refused'] } }, false],
  ['success false', { success: false, result: { policy_id: 'r1', failed: 0 } }, false],
  ['no failure', { success: true, result: { policy_id: 'r1', synced: 1, failed: 0, errors: null } }, true],
  ['no result', { success: true }, true],
  ['no outcome, from an older server', { result: { policy_id: 'r1', failed: 0 } }, true],
];

// The answers of the gRPC server. The loader writes int64 values as strings.
export const grpcTriggerOutcomes: [string, object, boolean][] = [
  ['a failed object', { success: true, result: { policyId: 'r1', synced: '1', failed: '1', errors: ['a: refused'] } }, false],
  ['a failed object without errors', { success: true, result: { policyId: 'r1', synced: '1', failed: '1', errors: [] } }, false],
  ['errors only', { success: true, result: { policyId: 'r1', synced: '0', failed: '0', errors: ['list refused'] } }, false],
  ['success false', { success: false, result: { policyId: 'r1', failed: '0', errors: [] } }, false],
  ['no failure', { success: true, result: { policyId: 'r1', synced: '1', failed: '0', errors: [] } }, true],
  ['no result', { success: true, result: null }, true],
];
