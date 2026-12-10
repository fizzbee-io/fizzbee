import { createServer } from 'node:http'
import { readFile, writeFile } from 'node:fs/promises'
import { extname, isAbsolute, join, resolve, sep } from 'node:path'
import { json } from 'node:stream/consumers'
import {
  ALLOWED_HOSTNAMES,
  CODEMIRROR_DIR,
  CODEMIRROR_URL_PREFIX,
  CONTENT_TYPES,
  FIZZ_BIN,
  FIZZ_EXTENSION,
  FIZZ_TIMEOUT_MS,
  HOST,
  PORT,
  PUBLIC_DIR,
} from './constants.js'
import { FizzOutputParser } from './fizz-output-parser.js'
import { FizzRunner } from './fizz-runner.js'

class PlaygroundServer {
  constructor({ runner, initialFile }) {
    this.runner = runner
    this.initialFile = initialFile
  }

  listen(port, host) {
    const server = createServer((request, response) => {
      this.#handle(request, response).catch((error) => {
        const status = error.status ?? (error.code === 'ENOENT' ? 404 : 500)
        this.#sendJson(response, status, { error: error.message })
      })
    })

    server.listen(port, host, () => console.log(`FizzBee playground: http://${host}:${port}`))
  }

  async #handle(request, response) {
    const url = new URL(request.url, `http://${request.headers.host}`)

    // DNS-rebinding guard (Host) and cross-site POST guard (Origin).
    if (!ALLOWED_HOSTNAMES.includes(url.hostname) || (request.headers.origin ?? url.origin) !== url.origin) {
      throw this.#httpError(403, 'Forbidden host or origin')
    }

    switch (`${request.method} ${url.pathname}`) {
      case 'GET /api/initial-file':
        return this.#sendJson(response, 200, { path: this.initialFile ?? null })
      case 'POST /api/open': {
        const path = this.#fizzPath(await json(request))

        return this.#sendJson(response, 200, { path, content: await readFile(path, 'utf8') })
      }
      case 'POST /api/save': {
        const body = await json(request)
        await writeFile(this.#fizzPath(body), body.content)

        return this.#sendJson(response, 200, {})
      }
      case 'POST /api/run':
        return this.#sendJson(response, 200, await this.runner.run(this.#fizzPath(await json(request))))
      default:
        return this.#serveStatic(url.pathname, response)
    }
  }

  #fizzPath({ path }) {
    if (typeof path !== 'string' || !isAbsolute(path) || !path.endsWith(FIZZ_EXTENSION)) {
      throw this.#httpError(400, `Path must be absolute and end with ${FIZZ_EXTENSION}`)
    }

    return resolve(path)
  }

  async #serveStatic(pathname, response) {
    const file = pathname.startsWith(CODEMIRROR_URL_PREFIX)
      ? join(CODEMIRROR_DIR, pathname.slice(CODEMIRROR_URL_PREFIX.length))
      : join(PUBLIC_DIR, pathname === '/' ? 'index.html' : pathname)

    if (![CODEMIRROR_DIR, PUBLIC_DIR].some((root) => file.startsWith(root + sep)) || !CONTENT_TYPES[extname(file)]) {
      throw this.#httpError(404, 'Not found')
    }

    const content = await readFile(file)
    response.writeHead(200, { 'Content-Type': CONTENT_TYPES[extname(file)] }).end(content)
  }

  #sendJson(response, status, body) {
    response.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(body))
  }

  #httpError(status, message) {
    return Object.assign(new Error(message), { status })
  }
}

const [initialFile] = process.argv.slice(2)
const runner = new FizzRunner({ bin: FIZZ_BIN, timeoutMs: FIZZ_TIMEOUT_MS, parser: new FizzOutputParser() })

new PlaygroundServer({ runner, initialFile: initialFile && resolve(initialFile) }).listen(PORT, HOST)
