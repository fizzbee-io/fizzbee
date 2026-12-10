import { RunStatus } from './public/run-status.js'

const VERDICT_LINE = /^(DEADLOCK|FAILED|PASSED|Invariant:)/
const INVARIANT_NAME = /Invariant:\s+(\S+)/
const SYNTAX_ERROR_LINE = /^line \d+:\d+ /
const LINE_REFERENCE = /(?:\.fizz:|^panic: Line |^line )(\d+)/
const GO_STACK_DUMP_START = 'goroutine '
const PROGRESS_NOISE = /^(Model checking |configFileName:|fizz\.yaml not found|StateSpaceOptions:|Nodes: |Logs at )/
const GLOG_PREFIX = /^[A-Z]\d{4} [\d:.]+\s+\d+ \S+\] /

// Turns raw `fizz` CLI output into { status, invariant, message: [{ text, line }] }.
// The exit code is no help: fizz exits 0 on a failed invariant.
export class FizzOutputParser {
  parse(output) {
    const lines = output.split('\n')
    const syntaxErrors = lines.filter((line) => SYNTAX_ERROR_LINE.test(line))
    const verdict = lines.filter((line) => VERDICT_LINE.test(line))

    // fizz can recover from a syntax error and still check the mis-parsed spec; that verdict means nothing.
    if (syntaxErrors.length || !verdict.length) {
      return { status: RunStatus.ERROR, message: this.#toMessage(syntaxErrors.length ? syntaxErrors : this.#errorLines(lines)) }
    }

    return {
      status: verdict.some((line) => line.startsWith('PASSED')) ? RunStatus.PASSED : RunStatus.FAILED,
      invariant: output.match(INVARIANT_NAME)?.[1],
      message: this.#toMessage(verdict),
    }
  }

  // Everything before the Go goroutine dump, minus progress chatter.
  #errorLines(lines) {
    const dumpStart = lines.findIndex((line) => line.startsWith(GO_STACK_DUMP_START))
    const beforeDump = dumpStart === -1 ? lines : lines.slice(0, dumpStart)

    return beforeDump.filter((line) => line.trim() && !PROGRESS_NOISE.test(line))
  }

  #toMessage(lines) {
    return lines.map((line) => ({ text: line.replace(GLOG_PREFIX, ''), line: Number(line.match(LINE_REFERENCE)?.[1]) || null }))
  }
}
