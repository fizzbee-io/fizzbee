#!/usr/bin/env python3
"""Differential test of parallel (detach by default) against the walkthrough
specs in specs/semantics/parallel/walkthrough/.

Each walkthrough step models threads running small programs: a program is
a list of statements, where a statement is "atomic_step", "join",
"join_children", "require_fail", or a parallel block (a list of branches,
each a program). The step's spec chooses the program in Init and records
every statement that ran, in order, in `ran`, as "thread:s<index>" (main,
main/0, main/0/1, ...).

For every program a step chooses, this script writes the same program as a
real FizzBee action:

    atomic_step    ran.append("main/0:s1")
    join           require not threads.descendants()
    join_children  require not threads.children()
    require_fail   require False
    a block        parallel: with one serial: per branch

and runs it on the engine. The set of `ran` values reachable in the engine
must equal the set reachable in the walkthrough spec for that program:
every order of statements the semantics allow, and no other. With crashes
(step 6), a crashed thread runs nothing more, so a crash shows as the
statements that never ran. Step 8 adds a second action, Other, which may
start only while no thread of the first is running.

    python3 tests/differential_walkthrough.py [step ...]    (FIZZ overrides the wrapper)

It prints each program that differs and exits non-zero if any does.
"""

import json
import os
import subprocess
import sys
import tempfile
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from test_oneof_vs_constant import read_node_jsons  # noqa: E402

ROOT = HERE.parent
FIZZ = os.path.abspath(os.environ.get("FIZZ", str(ROOT / "fizz")))
WALKTHROUGH = ROOT / "specs" / "semantics" / "parallel" / "walkthrough"

# step: (spec, crash on yield, a second action Other)
# Step 1 has no main thread (its threads start in Init); step 2a covers its
# programs with a fork first. Step 7 (role crash) has roles and calls, which
# this translation doesn't cover; tests/specs/parallel-role-crash does.
STEPS = {
    "2a": ("02a-parent-forks.fizz", False, False),
    "2b": ("02b-parent-runs-on.fizz", False, False),
    "3": ("03-join.fizz", False, False),
    "4": ("04-require-fail.fizz", False, False),
    "5": ("05-nested-blocks.fizz", False, False),
    "6": ("06-thread-crash.fizz", True, False),
    "8": ("08-action-slot.fizz", True, True),
}


def run(spec_path, workdir):
    """Runs the checker on spec_path and returns its node JSONs."""
    out = subprocess.run([FIZZ, str(spec_path)], cwd=workdir, capture_output=True, text=True)
    text = out.stdout + out.stderr
    if "Model checker completed successfully" not in text and "FAILED" not in text:
        raise RuntimeError(f"{spec_path} did not run:\n{text[-3000:]}")
    nodes = []
    for f in sorted((Path(workdir) / "out").glob("run_*/nodes_0*.pb")):
        nodes.extend(read_node_jsons(f))
    for f in sorted((Path(workdir) / "out").glob("run_*")):
        subprocess.run(["rm", "-rf", str(f)])
    return nodes


def logs_by_program(nodes):
    """The reachable values of ran, for each program the spec chose."""
    out = {}
    for n in nodes:
        state = n.get("state") or {}
        if "program" not in state or "ran" not in state:
            continue
        key = json.dumps(state["program"])
        out.setdefault(key, set()).add(tuple(state["ran"]))
    return out


def logs(nodes):
    out = set()
    for n in nodes:
        state = n.get("state") or {}
        if "ran" in state:
            out.add(tuple(state["ran"]))
    return out


def body(name, program, indent):
    pad = " " * indent
    lines = []
    for i, stmt in enumerate(program):
        if isinstance(stmt, list):
            lines.append(pad + "parallel:")
            for b, branch in enumerate(stmt):
                lines.append(pad + "    serial:")
                lines += body(f"{name}/{b}", branch, indent + 8)
        elif stmt == "atomic_step":
            lines.append(pad + f'ran.append("{name}:s{i}")')
        elif stmt == "join":
            lines.append(pad + "require not threads.descendants()")
        elif stmt == "join_children":
            lines.append(pad + "require not threads.children()")
        elif stmt == "require_fail":
            lines.append(pad + "require False")
        else:
            raise ValueError(f"unknown statement {stmt!r}")
    return lines


def engine_spec(program, crash, other):
    lines = ["---", "deadlock_detection: false", "options:",
             f"  crash_on_yield: {'true' if crash else 'false'}"]
    if other:
        lines += ["  max_concurrent_actions: 1", "action_options:",
                  "  Main:", "    max_actions: 1", "  Other:", "    max_actions: 1"]
    else:
        lines += ["  max_actions: 1"]
    lines += ["---", "import threads", "", "action Init:", "    ran = []"]
    if other:
        lines += ["    main_started = False"]
    lines += ["", "action Main:"]
    if other:
        # The walkthrough's main runs from Init; Other may not start first.
        lines += ["    main_started = True"]
    lines += body("main", program, 4)
    if other:
        lines += ["", "atomic action Other:", "    require main_started", '    ran.append("other:s0")']
    return "\n".join(lines) + "\n"


def check_step(step):
    spec, crash, other = STEPS[step]
    failures = 0
    with tempfile.TemporaryDirectory() as d:
        src = Path(d) / spec
        src.write_text((WALKTHROUGH / spec).read_text())
        expected = logs_by_program(run(src, d))
        for key in sorted(expected):
            program = json.loads(key)
            path = Path(d) / "Engine.fizz"
            path.write_text(engine_spec(program, crash, other))
            got = logs(run(path, d))
            want = expected[key]
            if got != want:
                failures += 1
                print(f"step {step}: program {key} differs")
                for x in sorted(want - got)[:5]:
                    print(f"  only in the walkthrough: {list(x)}")
                for x in sorted(got - want)[:5]:
                    print(f"  only in the engine:      {list(x)}")
        print(f"step {step}: {len(expected)} programs, {failures} differ")
    return failures


def main():
    steps = sys.argv[1:] or list(STEPS)
    failures = sum(check_step(s) for s in steps)
    sys.exit(1 if failures else 0)


if __name__ == "__main__":
    main()
