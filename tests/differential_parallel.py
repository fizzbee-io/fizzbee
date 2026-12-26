#!/usr/bin/env python3
"""Differential test of FizzBee 2.0 parallel fork/join against hand-written
twins.

For each shape, a spec runs a parallel block (branches of serial steps that
write state variables, then a statement after the block) as one action.
Its twin writes the same behaviour without parallel: an atomic action per
branch step, guarded by a program counter per branch, a Start action for
the fork and an After action for the statement after the join. With
crash_on_yield, the twin also has an action per branch that ends it at any
yield (including before its first step) and one that kills the parent with
every unfinished branch.

The reachable values of the spec's own variables, at yield points, must be
the same in both. This checks "every interleaving, nothing more" and the
crash rules of docs/specs/parallel/ParallelCrash.fizz on the real engine.

    FIZZBEE_BIN=/path/to/fizzbee python3 tests/differential_parallel.py

It prints each shape that differs and exits non-zero if any does.
"""

import json
import os
import re
import subprocess
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_oneof_vs_constant import read_node_jsons  # noqa: E402

FIZZ = str(Path(__file__).resolve().parent.parent / "fizz")

# Each shape is a list of branches; each branch a list of (var, value)
# writes, one step each.
SHAPES = {
    "two_by_two": [[("a", 1), ("a", 2)], [("b", 1), ("b", 2)]],
    "one_and_three": [[("a", 1)], [("b", 1), ("b", 2), ("b", 3)]],
    "three_single": [[("a", 1)], [("b", 1)], [("c", 1)]],
    "shared_var": [[("a", 1), ("a", 2)], [("a", 3)]],
}


def vars_of(shape):
    return sorted({v for branch in shape for v, _ in branch})


def parallel_spec(shape, crash):
    lines = ["---", "deadlock_detection: false", "options:", "  max_actions: 1",
             f"  crash_on_yield: {'true' if crash else 'false'}", "---", "action Init:"]
    for v in vars_of(shape):
        lines.append(f"    {v} = 0")
    lines.append("    done = 0")
    lines += ["", "action Run:", "    parallel:"]
    for branch in shape:
        if len(branch) == 1:
            v, x = branch[0]
            lines.append(f"        {v} = {x}")
        else:
            lines.append("        serial:")
            for v, x in branch:
                lines.append(f"            {v} = {x}")
    lines.append("    done = 1")
    return "\n".join(lines) + "\n"


def twin_spec(shape, crash):
    n = len(shape)
    lines = ["---", "deadlock_detection: false", "options:", "  max_actions: 100",
             "  crash_on_yield: false", "---", "action Init:"]
    for v in vars_of(shape):
        lines.append(f"    {v} = 0")
    lines += ["    done = 0", "    started = False", "    dead = False"]
    for i in range(n):
        lines.append(f"    pc{i} = 0")
    lines += ["", "atomic action Start:", "    require not started", "    started = True"]
    for i, branch in enumerate(shape):
        lines += ["", f"atomic action Branch{i}:",
                  f"    require started and not dead and pc{i} < {len(branch)}"]
        for k, (v, x) in enumerate(branch):
            kw = "if" if k == 0 else "elif"
            lines += [f"    {kw} pc{i} == {k}:", f"        {v} = {x}"]
        lines.append(f"    pc{i} += 1")
        if crash:
            lines += ["", f"atomic action Crash{i}:",
                      f"    require started and not dead and pc{i} < {len(branch)}",
                      f"    pc{i} = {len(branch)}"]
    ended = " and ".join(f"pc{i} == {len(b)}" for i, b in enumerate(shape))
    lines += ["", "atomic action After:",
              f"    require started and not dead and done == 0 and {ended}", "    done = 1"]
    if crash:
        lines += ["", "atomic action CrashParent:",
                  f"    require started and not dead and not ({ended})", "    dead = True"]
    return "\n".join(lines) + "\n"


def explore(text, keep):
    with tempfile.TemporaryDirectory() as d:
        path = Path(d) / "Spec.fizz"
        path.write_text(text)
        r = subprocess.run([FIZZ, str(path)], capture_output=True, text=True, timeout=300,
                           env=dict(os.environ))
        out = r.stdout + r.stderr
        if not re.search(r"^PASSED", out, re.M):
            raise AssertionError("expected PASSED:\n" + out)
        seen = set()
        for f in sorted((Path(d) / "out").rglob("nodes_0*.pb")):
            for node in read_node_jsons(f):
                if node.get("name") not in ("yield", "init", "crash"):
                    continue
                state = node.get("state") or {}
                seen.add(json.dumps({k: state.get(k) for k in keep}, sort_keys=True))
        return seen


def main():
    bad = 0
    for name, shape in SHAPES.items():
        keep = vars_of(shape) + ["done"]
        for crash in (False, True):
            got = explore(parallel_spec(shape, crash), keep)
            want = explore(twin_spec(shape, crash), keep)
            label = f"{name} crash={crash}"
            if got != want:
                bad += 1
                print(f"DIFF {label}")
                for s in sorted(got - want):
                    print("  only parallel:", s)
                for s in sorted(want - got):
                    print("  only twin:    ", s)
            else:
                print(f"same {label}: {len(got)} valuations")
    print(f"{bad} of {2 * len(SHAPES)} differ")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
