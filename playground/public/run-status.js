// Shared by the server (parser, runner) and the browser (badge).
export const RunStatus = Object.freeze({
  RUNNING: 'RUNNING',
  PASSED: 'PASSED',
  FAILED: 'FAILED',
  ERROR: 'ERROR',
  TIMEOUT: 'TIMEOUT',
})
