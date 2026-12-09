import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { test } from 'node:test'
import { FizzOutputParser } from './fizz-output-parser.js'
import { RunStatus } from './public/run-status.js'

// Fixtures are output of fizz 0.5.4, cut off where the trace or the stack dump starts.
const parse = (fixture) => new FizzOutputParser().parse(readFileSync(join(import.meta.dirname, 'fixtures', fixture), 'utf8'))

test('passed', () => {
  assert.deepEqual(parse('pass.out'), {
    status: RunStatus.PASSED,
    invariant: undefined,
    message: [{ text: 'PASSED: Model checker completed successfully', line: null }],
  })
})

test('failed: invariant, liveness, deadlock', () => {
  assert.equal(parse('invariant.out').status, RunStatus.FAILED)
  assert.equal(parse('invariant.out').invariant, 'maxParallelProvisions')
  assert.equal(parse('liveness.out').invariant, 'Done')
  assert.equal(parse('deadlock.out').status, RunStatus.FAILED)
  assert.equal(parse('deadlock.out').message[0].text, 'DEADLOCK detected')
})

test('runtime error: goroutine dump stripped, line extracted', () => {
  assert.deepEqual(parse('runtime.out'), {
    status: RunStatus.ERROR,
    message: [
      { text: 'Error evaluating expr: runtime.fizz:5:12: undefined: y', line: 5 },
      { text: 'panic: Line 5: Error evaluating expr: y <= 2', line: 5 },
    ],
  })
})

test('syntax error that fizz recovered from: verdict is not trusted', () => {
  assert.deepEqual(parse('syntax-recovered.out'), {
    status: RunStatus.ERROR,
    message: [{ text: "line 12:4 missing ':' at ''", line: 12 }],
  })
})
