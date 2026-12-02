#!/usr/bin/env python3
"""Compare two model checker builds on generated function-call shapes.

Each spec has a function F (serial or atomic, ten body shapes) called from
an action Run (serial, atomic or parallel, nine call sites), plus an atomic
Observe action that can snapshot the variables between any two steps of
Run. For every spec, both builds must give the same verdict, the same set
of variable values at yield points, and the same transitions between those
values. A transition is a pair (values before a step, values after it);
steps that change no variable are ignored, so a build that takes an extra
step that changes nothing is not reported as different.

This needs two binaries, so it isn't part of test_references.py:

    OLD_FIZZBEE_BIN=/path/to/main/fizzbee FIZZBEE_BIN=/path/to/new/fizzbee \\
        python3 tests/differential_calls.py [--keep DIR]

It prints each spec that differs and a summary.
"""

import argparse
import itertools
import json
import os
import re
import subprocess
import sys
import tempfile
import textwrap
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_oneof_vs_constant import read_node_jsons, read_varint  # noqa: E402

FIZZ = str(Path(__file__).resolve().parent.parent / "fizz")

BODIES = {
    "plain": "a = 1\na = 2",
    "atomic_last": "a = 1\natomic:\n    a = 2",
    "two_atomic": "atomic:\n    a = 1\natomic:\n    a = 2",
    "serial_last": "a = 1\nserial:\n    a = 2\n    a = 3",
    "if_last": "a = 1\nif a == 1:\n    atomic:\n        a = 2",
    "oneof_last": "a = 1\noneof:\n    atomic:\n        a = 2\n    atomic:\n        a = 3",
    "parallel_last": "a = 1\nparallel:\n    a = 2\n    b = 2",
    "ret_in_atomic": "a = 1\natomic:\n    a = 2\n    return 5",
    "ret_after_atomic": "a = 1\natomic:\n    a = 2\nreturn 5",
    "nested_last": "a = 1\natomic:\n    serial:\n        a = 2",
}

CALLS = {
    "plain": "c = 1\nF()\nc = 2",
    "local": "c = 1\nr = F()\nc = 3",
    "global": "c = 1\ng = F()\nc = 2",
    "label": "lbl:\n    c = 1\n    F()\nc = 2",
    "parallel": "parallel:\n    F()\n    c = 1\nc = 2",
    "atomic": "atomic:\n    c = 1\n    F()\nc = 2",
    "last": "c = 1\nF()",
    "oneof": "oneof:\n    F()\n    c = 5\nc = 2",
    "in_serial_block": "serial:\n    c = 1\n    F()\nc = 2",
}


def indent(s, n):
    return textwrap.indent(s, " " * n)


def spec(fflow, body, aflow, call):
    return f"""---
deadlock_detection: false
options:
  max_actions: 2
  max_concurrent_actions: 2
  crash_on_yield: false
---

action Init:
    a = 0
    b = 0
    c = 0
    g = 0
    snap = ""

{fflow} func F():
{indent(BODIES[body], 4)}

{aflow} action Run:
{indent(CALLS[call], 4)}

atomic action Observe:
    require snap == ""
    snap = str([a, b, c, g])
"""


def fields(data):
    """(field, wire type, value) for each field of a protobuf message."""
    i = 0
    while i < len(data):
        key, i = read_varint(data, i)
        field, wire = key >> 3, key & 7
        if wire == 0:
            v, i = read_varint(data, i)
        elif wire == 1:
            v, i = data[i:i + 8], i + 8
        elif wire == 5:
            v, i = data[i:i + 4], i + 4
        elif wire == 2:
            n, i = read_varint(data, i)
            v, i = data[i:i + n], i + n
        else:
            raise AssertionError(f"unsupported wire type {wire}")
        yield field, wire, v


def read_links(path):
    """(src, dest) of each link in an adjacency_lists_*.pb file (proto.Links,
    `repeated Link links = 2`; Link has `int64 src = 1, dest = 2`)."""
    out = []
    for field, wire, v in fields(path.read_bytes()):
        if field == 2 and wire == 2:
            link = {f: x for f, w, x in fields(v) if w == 0}
            out.append((link.get(1, 0), link.get(2, 0)))
    return out


def explore(spec_path, binary):
    """The verdict, the values at yield points, and the transitions between
    them."""
    env = dict(os.environ, FIZZBEE_BIN=binary)
    r = subprocess.run([FIZZ, spec_path.name], cwd=spec_path.parent, env=env,
                       capture_output=True, text=True, timeout=300)
    out = r.stdout + r.stderr
    verdict = re.search(r"^(PASSED|FAILED)", out, re.M)
    run_dir = re.search(r"to dir (\S+)", out)
    if not verdict or not run_dir:
        raise AssertionError(f"{binary} on {spec_path}: unexpected output:\n{out[-800:]}")
    run_dir = spec_path.parent / run_dir.group(1)
    nodes = []
    for f in sorted(run_dir.glob("nodes_0*.pb")):
        nodes += read_node_jsons(f)
    values = [json.dumps({"state": n.get("state"), "roles": n.get("roles") or []}, sort_keys=True)
              for n in nodes]
    is_yield = [n.get("name") in ("yield", "init") for n in nodes]
    succ = {}
    for f in sorted(run_dir.glob("adjacency_lists_*.pb")):
        for src, dest in read_links(f):
            succ.setdefault(src, []).append(dest)
    states = {values[i] for i in range(len(nodes)) if is_yield[i]}
    transitions = set()
    for u in range(len(nodes)):
        if not is_yield[u]:
            continue
        # A step runs from one yield point through intermediate nodes (action
        # starts, forks) to the next yield point.
        seen, stack = set(), list(succ.get(u, []))
        while stack:
            w = stack.pop()
            if w in seen:
                continue
            seen.add(w)
            if is_yield[w] or w == u:
                if values[w] != values[u]:
                    transitions.add((values[u], values[w]))
            else:
                stack += succ.get(w, [])
    return verdict.group(1), states, transitions


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--keep", help="write the generated specs and outputs here")
    args = ap.parse_args()
    old, new = os.environ.get("OLD_FIZZBEE_BIN"), os.environ.get("FIZZBEE_BIN")
    if not old or not new:
        sys.exit("set OLD_FIZZBEE_BIN and FIZZBEE_BIN")
    root = Path(args.keep) if args.keep else Path(tempfile.mkdtemp())
    same, differ = 0, []
    for fflow, body, aflow, call in itertools.product(["serial", "atomic"], BODIES,
                                                      ["serial", "atomic", "parallel"], CALLS):
        name = f"{fflow}-{body}-{aflow}-{call}"
        results = []
        for label, binary in (("old", old), ("new", new)):
            d = root / name / label
            d.mkdir(parents=True, exist_ok=True)
            path = d / "Spec.fizz"
            path.write_text(spec(fflow, body, aflow, call))
            results.append(explore(path, binary))
        (vo, so, to), (vn, sn, tn) = results
        if (vo, so, to) == (vn, sn, tn):
            same += 1
            continue
        differ.append(name)
        print(f"DIFF {name}: verdict {vo}/{vn}, states {len(so)}/{len(sn)} "
              f"(old only {len(so - sn)}, new only {len(sn - so)}), transitions {len(to)}/{len(tn)} "
              f"(old only {len(to - tn)}, new only {len(tn - to)})")
    print(f"{same} identical, {len(differ)} different, of {same + len(differ)} specs")


if __name__ == "__main__":
    main()
