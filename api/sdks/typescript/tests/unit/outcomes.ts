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

export const triggerOutcomes: [string, object, boolean][] = [
  ['success false', { success: false }, false],
  ['success true', { success: true }, true],
  ['no outcome, from an older server', {}, true],
];
