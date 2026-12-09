import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { test } from 'node:test'
import { FizzOutputParser } from './fizz-output-parser.js'
import { RunStatus } from './public/run-status.js'

// Fixtures are unedited output of fizz 0.5.4.
const parse = (fixture) => new FizzOutputParser().parse(readFileSync(join(import.meta.dirname, 'fixtures', fixture), 'utf8'))

test('passed', () => {
  const result = parse('pass.out')

  assert.equal(result.status, RunStatus.PASSED)
  assert.deepEqual(result.message, [{ text: 'PASSED: Model checker completed successfully', line: null }])
})

test('invariant failure with trace', () => {
  const result = parse('invariant.out')

  assert.equal(result.status, RunStatus.FAILED)
  assert.equal(result.invariant, 'maxParallelProvisions')
  assert.deepEqual(result.trace.map((step) => step.action), ['Init', 'reconcileFleet', 'updateMaxParallelProvision', 'Any:proposed=5'])
  assert.equal(result.trace[3].state.config.MAX_PARALLEL_PROVISIONS, 5)
})

test('liveness failure and deadlock', () => {
  assert.equal(parse('liveness.out').invariant, 'Done')
  assert.equal(parse('liveness.out').trace.length, 2)

  const deadlock = parse('deadlock.out')
  assert.equal(deadlock.status, RunStatus.FAILED)
  assert.equal(deadlock.invariant, null)
  assert.equal(deadlock.message[0].text, 'DEADLOCK detected')
})

test('runtime error: goroutine dump stripped, line extracted', () => {
  assert.deepEqual(parse('runtime.out'), {
    status: RunStatus.ERROR,
    invariant: null,
    message: [
      { text: 'Error evaluating expr: runtime.fizz:5:12: undefined: y', line: 5 },
      { text: 'panic: Line 5: Error evaluating expr: y <= 2', line: 5 },
    ],
    trace: [],
  })
})

test('syntax error', () => {
  const result = parse('syntax.out')

  assert.equal(result.status, RunStatus.ERROR)
  assert.deepEqual(result.message[0], { text: "line 2:8 no viable alternative at input 'action Init:\\n    x = ='", line: 2 })
})

test('syntax error that fizz recovered from: verdict is not trusted', () => {
  assert.deepEqual(parse('syntax-recovered.out'), {
    status: RunStatus.ERROR,
    invariant: null,
    message: [{ text: "line 12:4 missing ':' at ''", line: 12 }],
    trace: [],
  })
})
