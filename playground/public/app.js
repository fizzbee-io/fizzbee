import { RunStatus } from './run-status.js'

const ERROR_GUTTER = 'error-gutter'
const Theme = { DARK: 'dark', LIGHT: 'light' }
const THEME_STORAGE_KEY = 'fizz-playground-theme'
const FIZZ_KEYWORDS = [
  'action', 'always', 'any', 'assertion', 'atomic', 'eventually', 'exists', 'fair', 'func', 'invariants',
  'oneof', 'parallel', 'require', 'role', 'serial', 'strong', 'weak',
]

const element = (id) => document.getElementById(id)

const create = (tag, className, text = '') => {
  const node = document.createElement(tag)
  node.className = className
  node.textContent = text

  return node
}

class ThemeSwitch {
  constructor(button, storage) {
    this.button = button
    this.storage = storage
  }

  start() {
    this.#apply(this.storage.getItem(THEME_STORAGE_KEY) ?? Theme.DARK)
    this.button.addEventListener('click', () => this.#apply(this.#other()))
  }

  #other() {
    return document.documentElement.dataset.theme === Theme.DARK ? Theme.LIGHT : Theme.DARK
  }

  #apply(theme) {
    document.documentElement.dataset.theme = theme
    this.storage.setItem(THEME_STORAGE_KEY, theme)
    this.button.textContent = `Theme: ${theme}`
  }
}

class Playground {
  #path = null
  #latestRun = 0
  #savedGeneration = 0

  constructor(editor) {
    this.editor = editor
  }

  async start() {
    this.editor.on('change', () => this.#showSaveState())
    element('run').addEventListener('click', () => this.saveAndRun())
    element('open-form').addEventListener('submit', (event) => {
      event.preventDefault()
      this.open(element('path').value.trim())
    })
    document.addEventListener('keydown', (event) => {
      if ((event.metaKey || event.ctrlKey) && event.key === 's') {
        event.preventDefault()
        this.saveAndRun()
      }
    })
    window.addEventListener('beforeunload', (event) => {
      if (this.#isUnsaved()) {
        event.preventDefault()
      }
    })

    const { path } = await (await fetch('/api/initial-file')).json()

    if (path) {
      await this.open(path)
    }
  }

  async open(path) {
    if (this.#isUnsaved() && !confirm('Discard unsaved changes?')) {
      return
    }

    try {
      const file = await this.#post('/api/open', { path })
      this.#path = file.path
      element('path').value = file.path
      this.editor.setValue(file.content)
      this.editor.clearHistory()
      this.#markSaved()
      this.#render({ status: '', message: [], trace: [], raw: '' })
    } catch (error) {
      this.#renderFailure(error)
    }
  }

  async saveAndRun() {
    if (!this.#path) {
      return
    }

    const run = ++this.#latestRun

    try {
      await this.#post('/api/save', { path: this.#path, content: this.editor.getValue() })
      this.#markSaved()
      this.#render({ status: RunStatus.RUNNING, message: [], trace: [], raw: '' })
      const result = await this.#post('/api/run', { path: this.#path })

      // A newer run superseded this one; its result is the one to show.
      if (run === this.#latestRun) {
        this.#render(result)
      }
    } catch (error) {
      this.#renderFailure(error)
    }
  }

  async #post(endpoint, body) {
    const response = await fetch(endpoint, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    })
    const data = await response.json()

    if (!response.ok) {
      throw new Error(data.error)
    }

    return data
  }

  #isUnsaved() {
    return !this.editor.isClean(this.#savedGeneration)
  }

  #markSaved() {
    this.#savedGeneration = this.editor.changeGeneration(true)
    this.#showSaveState()
  }

  #showSaveState() {
    const unsaved = this.#isUnsaved()
    element('save-state').textContent = unsaved ? '● unsaved' : 'saved'
    element('save-state').classList.toggle('unsaved', unsaved)
  }

  #renderFailure(error) {
    this.#render({ status: RunStatus.ERROR, message: [{ text: error.message, line: null }], trace: [], raw: '' })
  }

  #render({ status, invariant, message, trace, raw, durationMs }) {
    element('badge').className = `badge ${status}`
    element('badge').textContent = invariant ? `${status} (${invariant})` : status
    element('duration').textContent = durationMs === undefined ? '' : `${durationMs} ms`
    element('message').replaceChildren(...message.map((entry) => this.#messageItem(entry)))
    element('trace').replaceChildren(...trace.map((step, index) => this.#traceItem(step, index, trace[index - 1])))
    element('raw').textContent = raw
    element('raw-details').hidden = !raw

    this.editor.clearGutter(ERROR_GUTTER)

    for (const { line } of message.filter((entry) => entry.line)) {
      this.editor.setGutterMarker(line - 1, ERROR_GUTTER, create('div', 'error-marker', '●'))
    }
  }

  #messageItem({ text, line }) {
    const item = create('li', '', text)

    if (line) {
      const link = create('button', 'line-link', `line ${line}`)
      link.addEventListener('click', () => this.#jumpTo(line))
      item.prepend(link)
    }

    return item
  }

  #traceItem(step, index, previousStep) {
    const item = create('li', 'step')
    const title = create('div', 'step-title', step.action)
    title.prepend(create('span', 'step-number', `${index + 1}.`))
    const previousFields = previousStep && new Map(this.#flatten(previousStep.state))

    const fields = this.#flatten(step.state).map(([name, value]) => {
      const changed = previousFields && previousFields.get(name) !== value
      const field = create('div', changed ? 'field changed' : 'field')
      field.append(create('span', 'field-name', name), create('span', 'field-value', value))

      return field
    })

    item.append(title, ...fields)

    return item
  }

  // { a: { b: 1 }, c: [2] } -> [['a.b', '1'], ['c', '[2]']]
  #flatten(value, name = '') {
    const isRecord = value !== null && typeof value === 'object' && !Array.isArray(value)

    if (!isRecord) {
      return [[name, JSON.stringify(value)]]
    }

    return Object.entries(value).flatMap(([key, child]) => this.#flatten(child, name ? `${name}.${key}` : key))
  }

  #jumpTo(line) {
    this.editor.setCursor({ line: line - 1, ch: 0 })
    this.editor.scrollIntoView(null, 120)
    this.editor.focus()
  }
}

const editor = CodeMirror(element('editor'), {
  mode: { name: 'python', extra_keywords: FIZZ_KEYWORDS },
  theme: 'vscode',
  lineNumbers: true,
  gutters: [ERROR_GUTTER, 'CodeMirror-linenumbers'],
  undoDepth: 1000,
  indentUnit: 4,
  tabSize: 4,
  extraKeys: { Tab: 'insertSoftTab' },
})

const playground = new Playground(editor)
window.playground = playground // lets you poke at the editor from devtools
playground.start()
new ThemeSwitch(element('theme'), localStorage).start()
