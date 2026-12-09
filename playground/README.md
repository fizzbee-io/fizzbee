# FizzBee local playground

Local mini IDE for [FizzBee](https://fizzbee.io) specs: editor on the left, model-checker result on the right.

## Run

Needs Node 24+ and a `fizz` binary (on `PATH`, or pointed to with `FIZZ_BIN`).

```sh
cd playground
npm install                      # once; only dependency is codemirror@5
node server.js [path/to/file.fizz]
open http://127.0.0.1:8420
```

With a source build, use the wrapper script from the repo root: `FIZZ_BIN=../fizz node server.js spec.fizz`.

- **Cmd+S / Ctrl+S** or **Save & Run**: writes the editor content to the opened file, then runs `fizz` on it.
- Path field + **Open**: open any other `.fizz` file by absolute path.
- Result panel: status badge (`PASSED`, `FAILED (invariant)`, `ERROR`, `TIMEOUT`, `RUNNING`), the decisive
  message lines (Go stack dumps stripped), clickable `line N` buttons that jump the editor, the failing trace
  with changed fields highlighted, and the collapsible raw output.
- **Theme** button: VS Code style dark / light, remembered in `localStorage`.
- Undo history keeps 1000 steps.

## Settings

| Env var | Default | Meaning |
|---|---|---|
| `PORT` | `8420` | HTTP port (always bound to `127.0.0.1`) |
| `FIZZ_TIMEOUT_MS` | `60000` | A run is killed after this long |
| `FIZZ_BIN` | `fizz` | Model checker executable |

## Files

| File | Role |
|---|---|
| `server.js` | HTTP server: static files, `/api/open`, `/api/save`, `/api/run` |
| `fizz-runner.js` | Spawns `fizz`, timeout, kills the previous run |
| `fizz-output-parser.js` | Raw `fizz` output to status / message / trace |
| `public/` | UI (CodeMirror 5 served from `node_modules`, no build step) |
| `fixtures/` | Real `fizz` 0.5.4 outputs used by `node --test` |

## Known limits

- `fizz` writes its parsed AST as `<name>.json` next to the `.fizz` file. `--output-dir` (a temp dir, removed
  after each run) only relocates the `out/` folder.
- One run at a time for the whole server: a new run kills the one in flight, also from another tab.
- Safety: binds `127.0.0.1`, rejects foreign `Host` / `Origin` headers, reads and writes only `*.fizz` paths.
