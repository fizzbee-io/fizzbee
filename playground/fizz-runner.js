import { spawn } from 'node:child_process'
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { RunStatus } from './public/run-status.js'

// Runs the fizz CLI on a file, one run at a time: a new run kills the previous one.
export class FizzRunner {
  #current = null

  constructor({ bin, timeoutMs, parser }) {
    this.bin = bin
    this.timeoutMs = timeoutMs
    this.parser = parser
  }

  run(file) {
    if (this.#current) {
      this.#kill(this.#current)
    }

    return new Promise((resolve) => {
      const startedAt = Date.now()
      const outputDir = mkdtempSync(join(tmpdir(), 'fizz-playground-'))
      // detached: own process group, because fizz is a bash wrapper and the checker is its child.
      const child = spawn(this.bin, ['--output-dir', outputDir, file], { detached: true, stdio: ['ignore', 'pipe', 'pipe'] })
      let raw = ''
      let timedOut = false
      const timer = setTimeout(() => {
        timedOut = true
        this.#kill(child)
      }, this.timeoutMs)
      this.#current = child

      for (const stream of [child.stdout, child.stderr]) {
        stream.setEncoding('utf8').on('data', (chunk) => (raw += chunk))
      }

      child.on('error', (error) => (raw += error.message))
      child.on('close', () => {
        clearTimeout(timer)

        if (this.#current === child) {
          this.#current = null
        }

        const result = timedOut
          ? { status: RunStatus.TIMEOUT, message: [{ text: `Timed out after ${this.timeoutMs / 1000}s` }] }
          : this.parser.parse(raw)
        const trace = result.status === RunStatus.FAILED ? this.#readTrace(outputDir) : []
        rmSync(outputDir, { recursive: true, force: true })
        resolve({ ...result, trace, raw, durationMs: Date.now() - startedAt })
      })
    })
  }

  // fizz writes the failing path as a list of steps; role instances are merged into the step state.
  #readTrace(outputDir) {
    const file = join(outputDir, 'error-graph.json')

    if (!existsSync(file)) {
      return []
    }

    return JSON.parse(readFileSync(file, 'utf8')).map(({ Name, Node }) => ({
      action: Name,
      state: { ...Node.state, ...Object.fromEntries((Node.roles ?? []).map((role) => [role.ref_string, role.fields])) },
    }))
  }

  #kill(child) {
    process.kill(-child.pid, 'SIGKILL')
  }
}
