#!/usr/bin/env python3
"""A oneof with a single choice explores the same states as the constant.

`c = oneof [True]` and `c = True` describe the same behaviors, so the
model checker must reach the same states for both: the same count of
unique states, and the same set of states at yield points (variables,
roles and thread frames), so a wrong state can't stand in for a right one.
Every case is expected to pass, so its full graph is written.

A oneof fork used to start not enabled, which lost the yield at the end
of an enclosing atomic block and dropped branches that enabled nothing
after the choice (issue #441). Each case below is one action shape.

    python3 tests/test_oneof_vs_constant.py    (FIZZ overrides the wrapper)
"""

import json
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

FIZZ = os.environ.get("FIZZ", str(Path(__file__).resolve().parent.parent / "fizz"))

INIT = """\
---
deadlock_detection: false
options:
  max_actions: 2
  crash_on_yield: false
---
action Init:
    x = 0
    done = 0
    flag = False
"""

HEADER = INIT + """
exists assertion LostUpdate:
    return done == 2 and x == 1
"""

# Each body reads x, makes the choice CHOICE, and the shared tail writes x,
# so two concurrent actions can lose an update only if a yield follows the
# block holding the choice.
TAIL = """\
    atomic:
        x = v + 1
        done += 1
"""

CASES = {
    "atomic block, choice last": """\
serial action Inc:
    atomic:
        v = x
        c = CHOICE
""",
    "choice in an if branch": """\
serial action Inc:
    atomic:
        v = x
        if True:
            c = CHOICE
""",
    "choice in a for loop": """\
serial action Inc:
    atomic:
        v = x
        for i in [1]:
            c = CHOICE
""",
    "choice in a nested atomic block": """\
serial action Inc:
    atomic:
        v = x
        atomic:
            c = CHOICE
""",
    "choice last in a called function": """\
func Read():
    atomic:
        v = x
        c = CHOICE
    return v

serial action Inc:
    v = Read()
""",
    "choice in a parallel branch": """\
serial action Inc:
    v = 0    # assigned before the block, so the branch shares it (2.0)
    parallel:
        atomic:
            v = x
            c = CHOICE
        d = 1
""",
    "choice first in the block": """\
serial action Inc:
    atomic:
        c = CHOICE
        v = x
""",
}

# Whole atomic actions with no tail: the branch after the choice writes
# nothing (issue #441).
ACTIONS = {
    "branch writes nothing after an earlier write": """\
atomic action Go:
    require done == 0
    done = 1
    c = CHOICE
    if not c:
        flag = True
""",
}


def read_varint(data, i):
    n, shift = 0, 0
    while True:
        b = data[i]
        i += 1
        n |= (b & 0x7F) << shift
        shift += 7
        if b < 0x80:
            return n, i


def read_node_jsons(path):
    """The node JSONs of a nodes_*.pb file (proto.Nodes, `repeated string
    json = 1`), decoded by hand to avoid a protobuf dependency. Fields
    other than json are skipped by wire type."""
    data = path.read_bytes()
    out, i = [], 0
    while i < len(data):
        key, i = read_varint(data, i)
        field, wire = key >> 3, key & 7
        if wire == 0:
            _, i = read_varint(data, i)
        elif wire == 1:
            i += 8
        elif wire == 5:
            i += 4
        elif wire == 2:
            n, i = read_varint(data, i)
            if field == 1:
                out.append(json.loads(data[i:i + n]))
            i += n
        else:
            raise AssertionError(f"unsupported wire type {wire} in {path}")
    return out


def yield_states(out_dir):
    """The set of states at yield points: the variables, roles and each
    thread's frames (as a multiset, ignoring thread ids), which is what the
    next step runs from."""
    states = set()
    files = sorted(Path(out_dir).rglob("nodes_0*.pb"))
    if not files:
        raise AssertionError(f"no node files under {out_dir}")
    for f in files:
        for node in read_node_jsons(f):
            if node.get("name") not in ("yield", "init"):
                continue
            # Thread ids are allocation order, which the extra fork of a
            # oneof shifts; the thread itself is its stack and fairness.
            threads = sorted(
                json.dumps({k: v for k, v in t.items() if k != "id"}, sort_keys=True)
                for t in node.get("threads") or []
            )
            key = {"state": node.get("state"), "roles": node.get("roles"), "threads": threads}
            states.add(json.dumps(key, sort_keys=True))
    return states


def run(spec_text):
    with tempfile.TemporaryDirectory() as d:
        path = Path(d) / "Spec.fizz"
        path.write_text(spec_text)
        r = subprocess.run([FIZZ, str(path)], capture_output=True, text=True, timeout=300)
        out = r.stdout + r.stderr
        states = re.search(r"Unique states: (\d+)", out)
        result = re.search(r"^(PASSED|FAILED)", out, re.M)
        if not states or not result:
            raise AssertionError("unexpected output:\n" + out)
        if result.group(1) != "PASSED":
            raise AssertionError("expected PASSED:\n" + out)
        return int(states.group(1)), yield_states(Path(d) / "out")


class OneofVsConstant(unittest.TestCase):
    def check(self, header, body):
        one_count, one_states = run(header + "\n" + body.replace("CHOICE", "oneof [True]"))
        const_count, const_states = run(header + "\n" + body.replace("CHOICE", "True"))
        self.assertEqual(one_count, const_count, "oneof [True] vs True: unique states")
        self.assertEqual(one_states, const_states, "oneof [True] vs True: states at yield points")

    def test_cases(self):
        for name, body in CASES.items():
            with self.subTest(name):
                self.check(HEADER, body + TAIL)

    def test_actions(self):
        for name, body in ACTIONS.items():
            with self.subTest(name):
                self.check(INIT, body)


if __name__ == "__main__":
    unittest.main()
