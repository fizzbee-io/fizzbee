import { RunStatus } from './public/run-status.js'

const TRACE_SEPARATOR = /^------$/m
const STATE_PREFIX = 'state: '
const FAILURE_LINE = /^(DEADLOCK|FAILED|Invariant:)/
const INVARIANT_NAME = /Invariant:\s+(\S+)/
const GO_STACK_DUMP_START = 'goroutine '
const PROGRESS_NOISE = /^(Model checking |configFileName:|fizz\.yaml not found|StateSpaceOptions:|Nodes: |Logs at )/
const GLOG_PREFIX = /^[A-Z]\d{4} [\d:.]+\s+\d+ \S+\] /
const SYNTAX_ERROR_LINE = /^line (\d+):\d+ /
const LINE_REFERENCES = [/\.fizz:(\d+):\d+/, /^panic: Line (\d+):/, SYNTAX_ERROR_LINE]

// Turns raw `fizz` CLI output into { status, invariant, message: [{ text, line }], trace: [{ action, state }] }.
export class FizzOutputParser {
  parse(output) {
    const lines = output.split('\n')
    const syntaxErrors = lines.filter((line) => SYNTAX_ERROR_LINE.test(line))

    // fizz can recover from a syntax error and still check the mis-parsed spec; that verdict means nothing.
    if (syntaxErrors.length) {
      return { status: RunStatus.ERROR, invariant: null, message: this.#toMessage(syntaxErrors), trace: [] }
    }

    if (lines.some((line) => line.startsWith('FAILED'))) {
      return {
        status: RunStatus.FAILED,
        invariant: output.match(INVARIANT_NAME)?.[1] ?? null,
        message: this.#toMessage(lines.filter((line) => FAILURE_LINE.test(line))),
        trace: this.#parseTrace(output),
      }
    }

    if (lines.some((line) => line.startsWith('PASSED'))) {
      const message = this.#toMessage(lines.filter((line) => line.startsWith('PASSED')))

      return { status: RunStatus.PASSED, invariant: null, message, trace: [] }
    }

    return { status: RunStatus.ERROR, invariant: null, message: this.#toMessage(this.#decisiveErrorLines(lines)), trace: [] }
  }

  // Everything before the Go goroutine dump, minus progress chatter.
  #decisiveErrorLines(lines) {
    const dumpStart = lines.findIndex((line) => line.startsWith(GO_STACK_DUMP_START))
    const beforeDump = dumpStart === -1 ? lines : lines.slice(0, dumpStart)

    return beforeDump.filter((line) => line.trim() && !PROGRESS_NOISE.test(line))
  }

  #toMessage(lines) {
    return lines.map((line) => ({ text: line.replace(GLOG_PREFIX, ''), line: this.#referencedLine(line) }))
  }

  #referencedLine(text) {
    const match = LINE_REFERENCES.map((pattern) => text.match(pattern)).find(Boolean)

    return match ? Number(match[1]) : null
  }

  // A step block is: action name, `--`, `state: {json}`, then one `Role#n: fields(...)` line per role instance.
  #parseTrace(output) {
    return output
      .split(TRACE_SEPARATOR)
      .map((block) => block.trim().split('\n'))
      .filter((blockLines) => blockLines[1] === '--')
      .map(([action, , stateLine, ...roleLines]) => ({
        action,
        state: { ...JSON.parse(stateLine.slice(STATE_PREFIX.length)), ...Object.fromEntries(roleLines.map(this.#roleEntry)) },
      }))
  }

  #roleEntry(roleLine) {
    const separator = roleLine.indexOf(': ')

    return [roleLine.slice(0, separator), roleLine.slice(separator + 2)]
  }
}
