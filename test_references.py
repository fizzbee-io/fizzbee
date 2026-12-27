#!/usr/bin/env python3
"""
Test runner for FizzBee reference examples.

Runs all examples that have a baseline.txt, normalizes the output
(strips timestamps, file paths, elapsed times), and compares key metrics.

Usage:
    python3 test_references.py
"""

import os
import re
import subprocess
import sys
import time
from pathlib import Path

REFS_DIR = Path("examples/references")
# ANTLR syntax errors ("line 3:4 ...") and the parser's own spec errors
# ("Error: Spec.fizz: Line 3: ...", such as syntax removed in 2.0).
SYNTAX_ERROR_RE = re.compile(r"^(?:line \d+:\d+ .*|Error: .*: Line \d+: .*)$", re.MULTILINE)
# Regression specs for checker behavior. Run like references, but kept out of
# examples/references, which is published as documentation.
TEST_SPECS_DIR = Path("tests/specs")
LOVABLE_DIR = Path("examples/requirements/lovable")
# Override to test a specific build, e.g. the CI release artifact:
#   FIZZ=./fizzbee-test-linux_x86/fizz python3 test_references.py
FIZZ = os.environ.get("FIZZ", "./fizz")
# Per-spec wall clock limit: a hung spec fails fast instead of stalling the
# whole run (CI would otherwise wait for the 6h job kill). Worst known spec
# is lovable Kanban at ~170s on CI. FIZZ_TIMEOUT overrides for testing.
TIMEOUT_SECONDS = int(os.environ.get("FIZZ_TIMEOUT", "600"))

# Patterns to KEEP in normalized output for comparison
KEEP_PREFIXES = (
    "StateSpaceOptions:",
    "fizz.yaml",           # "fizz.yaml not found. Using default options"
    "Valid Nodes:",
    "IsLive:",
    "Checking ",           # liveness assertion names
    "PASSED:",
    "FAILED:",
    "Trace stopped at the failure",   # trace replay: how far the failing branch got
    "WARNING: Trace execution incomplete",
    "Skipping dotfile",    # "Skipping dotfile generation. Too many Nodes: N"
    "TIMEOUT:",            # synthesized by run_spec; cannot appear in real output
    "Migration warning:",  # 2.0: a step 0.x treated as disabled (once per action)
)

# Patterns to explicitly SKIP (before the keep check)
SKIP_PREFIXES = (
    "Model checking ",     # has file path
    "configFileName:",     # has file path
    "Time taken",
    "Writen",
    "To generate",
    "dot ",
    "open ",
    "Downloading",
)
SKIP_PATTERNS = [
    re.compile(r"run_\d{4}-\d{2}-\d{2}"),   # timestamp in paths
    re.compile(r"^\./fizz.*\d+s user"),       # shell timing line
]


def normalize(text: str) -> list[str]:
    """Extract stable, comparison-worthy lines from model checker output."""
    result = []
    for raw in text.splitlines():
        s = raw.strip()
        if not s:
            continue

        # Nodes line: only keep the final line (queued: 0), strip elapsed
        if re.match(r"^Nodes:\s*\d+", s):
            if re.search(r",\s*queued:\s*0\b", s):
                s = re.sub(r",\s*elapsed:.*$", "", s)
                result.append(s)
            # skip intermediate progress lines (queued > 0)
            continue

        # Skip noisy lines
        if any(s.startswith(p) for p in SKIP_PREFIXES):
            continue
        if any(p.search(s) for p in SKIP_PATTERNS):
            continue

        # Keep important stable lines
        if any(s.startswith(p) for p in KEEP_PREFIXES):
            # Normalise proto whitespace (e.g. "key:value  key2:value" → single space)
            if s.startswith("StateSpaceOptions:"):
                s = re.sub(r'\s{2,}', ' ', s)
            result.append(s)

    return result


def find_fizz_file(d: Path) -> Path | None:
    """Return the first .fizz file in a directory, or None."""
    files = sorted(d.glob("*.fizz"))
    return files[0] if files else None


def read_flags(d: Path) -> list[str]:
    """Optional per-example flags: a `flags.txt` next to the spec, one flag
    (or flag+value) per line. Lets reference examples pin behavior of modes
    the default invocation doesn't cover (e.g. --experimental_no_graph)."""
    flags_file = d / "flags.txt"
    if not flags_file.exists():
        return []
    flags = []
    for line in flags_file.read_text().splitlines():
        line = line.strip()
        if line and not line.startswith("#"):
            flags.extend(line.split())
    return flags


def read_env(d: Path) -> dict[str, str]:
    """Optional per-example environment: an `env.txt` next to the spec, one
    KEY=VALUE per line. Lets reference examples pin modes that are chosen by
    environment variable, such as FIZZ_LIVENESS_ENGINE=shadow, which runs
    both liveness engines and prints whether they agree."""
    env_file = d / "env.txt"
    env = {}
    if env_file.exists():
        for line in env_file.read_text().splitlines():
            line = line.strip()
            if line and not line.startswith("#") and "=" in line:
                key, value = line.split("=", 1)
                env[key.strip()] = value.strip()
    return env


def run_spec(fizz_file: Path, extra_flags: list[str] = []) -> tuple[str, str, float]:
    t0 = time.monotonic()
    cmd = [FIZZ] + read_flags(fizz_file.parent) + extra_flags + [str(fizz_file)]
    env = {**os.environ, **read_env(fizz_file.parent)}
    try:
        r = subprocess.run(cmd, capture_output=True, text=True, timeout=TIMEOUT_SECONDS, env=env)
        stdout, stderr = r.stdout, r.stderr
    except subprocess.TimeoutExpired:
        # The TIMEOUT: line is kept by normalize(), so the mismatch diff
        # names the cause instead of just showing missing baseline lines.
        stdout, stderr = "", f"TIMEOUT: {fizz_file} exceeded {TIMEOUT_SECONDS}s"
    elapsed = time.monotonic() - t0
    return stdout, stderr, elapsed


def diff_lines(expected: list[str], actual: list[str]) -> list[str]:
    """Return a simple unified-style diff for two line lists."""
    lines = []
    i = j = 0
    while i < len(expected) or j < len(actual):
        e = expected[i] if i < len(expected) else None
        a = actual[j] if j < len(actual) else None
        if e == a:
            lines.append(f"   {e}")
            i += 1; j += 1
        elif e is not None and e not in actual[j:]:
            lines.append(f"-  {e}")
            i += 1
        elif a is not None and a not in expected[i:]:
            lines.append(f"+  {a}")
            j += 1
        else:
            lines.append(f"-  {e}")
            lines.append(f"+  {a}")
            i += 1; j += 1
    return lines


def main() -> int:
    # Collect examples with baseline.txt and a .fizz file
    examples = []
    dirs = sorted(REFS_DIR.iterdir())
    if TEST_SPECS_DIR.exists():
        dirs += sorted(TEST_SPECS_DIR.iterdir())
    for d in dirs:
        if not d.is_dir():
            continue
        baseline = d / "baseline.txt"
        fizz = find_fizz_file(d)
        if baseline.exists() and fizz:
            name = d.name if d.parent == REFS_DIR else f"{TEST_SPECS_DIR}/{d.name}"
            examples.append((name, fizz, baseline))

    print(f"Found {len(examples)} examples with baselines\n")

    passed = failed = 0
    total_wall = 0.0

    for name, fizz_file, baseline_file in examples:
        expected = normalize(baseline_file.read_text())
        stdout, stderr, wall = run_spec(fizz_file)
        total_wall += wall
        actual = normalize(stdout + "\n" + stderr)

        # A parser syntax error is never an intended result, even when the
        # baseline recorded it: the spec didn't run as written.
        syntax_errors = SYNTAX_ERROR_RE.findall(stdout + "\n" + stderr)
        if syntax_errors:
            status = "FAIL"
            failed += 1
        elif actual == expected:
            status = "PASS"
            passed += 1
        else:
            status = "FAIL"
            failed += 1

        # The migration warning only reports: turning it off must change
        # nothing but the warning itself.
        warning_check = None
        if status == "PASS" and any(l.startswith("Migration warning:") for l in actual):
            q_stdout, q_stderr, q_wall = run_spec(fizz_file, ["--no-migration-warnings"])
            total_wall += q_wall
            quiet = normalize(q_stdout + "\n" + q_stderr)
            loud = [l for l in actual if not l.startswith("Migration warning:")]
            if quiet != loud:
                status = "FAIL"
                passed -= 1
                failed += 1
                warning_check = diff_lines(loud, quiet)

        print(f"  {status}  [{wall:.2f}s]  {name}")

        if warning_check is not None:
            print("       --no-migration-warnings changed the result:")
            for line in warning_check:
                print(f"       {line}")
            print()

        if status == "FAIL" and syntax_errors:
            for line in syntax_errors:
                print(f"       syntax error: {line}")
            print()
        elif status == "FAIL" and warning_check is None:
            for line in diff_lines(expected, actual):
                print(f"       {line}")
            print()

    # Lovable specs (no baseline — just run and report status). They check
    # nothing (failures are not counted), so CI skips them to save ~4 min.
    skip_lovable = "--skip-lovable" in sys.argv
    lovable_specs = sorted(LOVABLE_DIR.rglob("*.fizz")) if LOVABLE_DIR.exists() and not skip_lovable else []
    if lovable_specs:
        print(f"\n{'='*60}")
        print(f"Lovable specs ({len(lovable_specs)} files, no baseline — status only)")
        print(f"{'='*60}")
        for fizz_file in lovable_specs:
            stdout, stderr, wall = run_spec(fizz_file)
            total_wall += wall
            combined = stdout + "\n" + stderr
            # Extract a few key fields inline
            m_nodes = re.search(r"Nodes:\s*(\d+),\s*queued:\s*0", combined)
            m_valid = re.search(r"Valid Nodes:\s*(\d+)\s+Unique states:\s*(\d+)", combined)
            m_status = "PASSED" if "PASSED:" in combined else ("DEADLOCK" if "DEADLOCK detected" in combined else ("FAILED" if "FAILED:" in combined else "UNKNOWN"))
            nodes_str = m_nodes.group(1) if m_nodes else "?"
            valid_str = f"{m_valid.group(1)}/{m_valid.group(2)}" if m_valid else "?"
            print(f"  {m_status:8s}  [{wall:.2f}s]  nodes={nodes_str} valid(nodes/states)={valid_str}  {fizz_file}")

    # Summary
    print(f"\n{'='*60}")
    print(f"Results: {passed} passed, {failed} failed  (total wall time: {total_wall:.1f}s)")

    return 1 if failed > 0 else 0


if __name__ == "__main__":
    sys.exit(main())
