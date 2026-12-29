// The answers of a server to a run, and the success that each client reports.
export const applyOutcomes: [string, object, boolean][] = [
  ['a failed action', { success: false, failed_actions: 1 }, false],
  ['success false alone', { success: false }, false],
  ['failed actions without a success field', { failed_actions: 1 }, false],
  ['success true and no failed action', { success: true, failed_actions: 0 }, true],
  ['no outcome, from an older server', {}, true],
];

export const triggerOutcomes: [string, object, boolean][] = [
  ['success false', { success: false }, false],
  ['success true', { success: true }, true],
  ['no outcome, from an older server', {}, true],
];
