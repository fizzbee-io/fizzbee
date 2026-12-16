# FizzBee local playground

Local mini IDE for [FizzBee](https://fizzbee.io) specs: editor on the left, model checker result on the right.

## Run

Needs Node 24+ and a `fizz` binary (on `PATH`, or pointed to with `FIZZ_BIN`).

```sh
cd playground
npm install                      # once; only dependency is codemirror@5
node server.js [path/to/file.fizz]
open http://127.0.0.1:8420
```

With a source build, use the wrapper script from the repo root: `FIZZ_BIN=../fizz node server.js spec.fizz`.

- **Cmd+S / Ctrl+S** or **Save & Run** writes the editor content to the file, then runs `fizz` on it.
- The result panel shows the verdict, the error lines that matter (Go stack dumps stripped) with `line N`
  buttons that jump the editor, the failing trace with changed fields highlighted, and the raw output.
- Path field + **Open** opens another `.fizz` file by absolute path. **Theme** switches dark / light.

## Settings

| Env var | Default | Meaning |
|---|---|---|
| `PORT` | `8420` | HTTP port (always bound to `127.0.0.1`) |
| `FIZZ_TIMEOUT_MS` | `60000` | A run is killed after this long |
| `FIZZ_BIN` | `fizz` | Model checker executable |

## Known limits

- `fizz` writes its parsed AST as `<name>.json` next to the `.fizz` file. `--output-dir` (a temp dir, removed
  after each run) only relocates the `out/` folder.
- One run at a time for the whole server: a new run kills the one in flight, also from another tab.
- Safety: binds `127.0.0.1`, rejects foreign `Host` / `Origin` headers, reads and writes only `*.fizz` paths.
