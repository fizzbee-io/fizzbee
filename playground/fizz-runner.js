import { spawn } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { RunStatus } from './public/run-status.js'

// Runs the fizz CLI on a file, one run at a time: a new run kills the previous one.
export class FizzRunner {
  #cancelCurrent = () => {}

  constructor({ bin, timeoutMs, parser }) {
    this.bin = bin
    this.timeoutMs = timeoutMs
    this.parser = parser
  }

  run(file) {
    this.#cancelCurrent()

    return new Promise((resolve) => {
      const startedAt = Date.now()
      const outputDir = mkdtempSync(join(tmpdir(), 'fizz-playground-'))
      // detached: own process group, because fizz is a bash wrapper and the checker is its child.
      const child = spawn(this.bin, ['--output-dir', outputDir, file], { detached: true, stdio: ['ignore', 'pipe', 'pipe'] })
      let raw = ''
      let killedResult = null

      const kill = (status, text) => {
        killedResult = { status, invariant: null, message: [{ text, line: null }], trace: [] }
        process.kill(-child.pid, 'SIGKILL')
      }
      const cancel = () => kill(RunStatus.ERROR, 'Cancelled by a newer run')
      const timer = setTimeout(kill, this.timeoutMs, RunStatus.TIMEOUT, `Timed out after ${this.timeoutMs / 1000}s`)
      this.#cancelCurrent = cancel

      for (const stream of [child.stdout, child.stderr]) {
        stream.setEncoding('utf8').on('data', (chunk) => (raw += chunk))
      }

      child.on('error', (error) => (raw += error.message))
      child.on('close', () => {
        clearTimeout(timer)
        rmSync(outputDir, { recursive: true, force: true })

        if (this.#cancelCurrent === cancel) {
          this.#cancelCurrent = () => {}
        }

        resolve({ ...(killedResult ?? this.parser.parse(raw)), raw, durationMs: Date.now() - startedAt })
      })
    })
  }
}
