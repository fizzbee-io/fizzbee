import { join } from 'node:path'

export const HOST = '127.0.0.1'
export const PORT = Number(process.env.PORT ?? 8420)
export const ALLOWED_HOSTNAMES = ['127.0.0.1', 'localhost']

export const FIZZ_BIN = process.env.FIZZ_BIN ?? 'fizz'
export const FIZZ_EXTENSION = '.fizz'
export const FIZZ_TIMEOUT_MS = Number(process.env.FIZZ_TIMEOUT_MS ?? 60_000)

export const PUBLIC_DIR = join(import.meta.dirname, 'public')
export const CODEMIRROR_DIR = join(import.meta.dirname, 'node_modules', 'codemirror')
export const CODEMIRROR_URL_PREFIX = '/codemirror/'

export const CONTENT_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
}
