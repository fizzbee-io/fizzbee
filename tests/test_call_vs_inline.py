#!/usr/bin/env python3
"""An assigned call steps like the callee's body inlined, then the assignment.

In serial code, `x = f()` explores the same states as f's body pasted in
place followed by `x = <result>`, however f ends: with `return e`, a bare
`return`, or by running off the end of its body (decided with JP, PR 545).
An unassigned call adds no step for its return: a return is evaluated like
an `if` condition, so `return e` runs with the caller's next statement.

Each case is written twice, as a call and inlined, with a concurrent action
that writes between steps, so a missing or extra step changes what it can
see. Both must reach the same number of unique states and the same set of
states at yield points (state variables and roles; thread frames differ by
construction, since one has a call frame and the other doesn't).

    python3 tests/test_call_vs_inline.py    (FIZZ overrides the wrapper)
"""

import json
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

FIZZ = os.environ.get("FIZZ", str(Path(__file__).resolve().parent.parent / "fizz"))

HEADER = """\
---
deadlock_detection: false
options:
  max_concurrent_actions: 2
  crash_on_yield: false
---
action Init:
    a = 0
    b = 0
    x = 0
    y = 0
    xs = [1, 2, 3]

action Other:
    require y == 0
    b = b + 10
"""


def indent(text, n):
    return "\n".join((" " * n + line) if line else line for line in text.split("\n"))


def assigned(body):
    """x = f() with f's body, against the body inlined then x = None."""
    call = f"""
serial action Run:
    require y == 0
    x = f()
    y = 9

serial func f():
{indent(body, 4)}
"""
    inline = f"""
serial action Run:
    require y == 0
{indent(body, 4)}
    x = None
    y = 9
"""
    return HEADER + call, HEADER + inline


# Bodies of f for x = f(). Each ends without a return, so the assignment of
# None is the step after f's last statement.
NO_RETURN = {
    "last statement a write": "a = 1\nb = 2",
    "ends with an if that runs": "if a == 0:\n    a = 1\n    b = 2",
    "ends with an if that doesn't run": "b = 1\nif a == 7:\n    a = 1",
    "ends with if/else": "a = 1\nif a == 0:\n    b = 1\nelse:\n    b = 2",
    "ends with a for loop": "for i in [1, 2]:\n    a = a + 1",
    "ends with a while loop": "while a < 2:\n    a = a + 1",
    "ends with nested blocks": "serial:\n    a = 1\n    atomic:\n        b = 2",
    "ends with an atomic block": "a = 1\natomic:\n    b = 2\n    a = 3",
}

CASES = {name: assigned(body) for name, body in NO_RETURN.items()}

CASES["bare return"] = (assigned("a = 1\nb = 2\nreturn")[0], assigned("a = 1\nb = 2")[1])
CASES["return value"] = (
    HEADER + """
serial action Run:
    require y == 0
    x = f()
    y = 9

serial func f():
    a = 1
    b = 2
    return 3
""",
    HEADER + """
serial action Run:
    require y == 0
    a = 1
    b = 2
    x = 3
    y = 9
""",
)

CASES["nested assigned call"] = (
    HEADER + """
serial action Run:
    require y == 0
    x = f()
    y = 9

serial func f():
    w = g()

serial func g():
    a = 1
    b = 2
""",
    HEADER + """
serial action Run:
    require y == 0
    a = 1
    b = 2
    w = None
    x = None
    y = 9
""",
)

# An unassigned call: the return adds no step. `return b` reads a variable
# Other writes, and runs with the caller's next statement.
CASES["unassigned, return reads shared state"] = (
    HEADER + """
serial action Run:
    require y == 0
    f()
    y = 9

serial func f():
    a = 1
    return b
""",
    HEADER + """
serial action Run:
    require y == 0
    a = 1
    y = 9
""",
)

PARALLEL_HEADER = """\
---
deadlock_detection: false
options:
  max_concurrent_actions: 1
  crash_on_yield: false
---
action Init:
    x = 0
    y = 0
    r = 0
"""

# The other branch can run between f's last write and the assignment.
CASES["assigned call in a parallel branch"] = (
    PARALLEL_HEADER + """
serial action Both:
    require y == 0
    parallel:
        serial:
            r = f()
            y = 1
        serial:
            x = 5
            y = 2

serial func f():
    x = 1
    x = 2
""",
    PARALLEL_HEADER + """
serial action Both:
    require y == 0
    parallel:
        serial:
            x = 1
            x = 2
            r = None
            y = 1
        serial:
            x = 5
            y = 2
""",
)

ROLE = """\
---
deadlock_detection: false
options:
  max_concurrent_actions: 2
  crash_on_yield: false
---
role R:
    action Init:
        self.a = 0
        self.x = 0
        self.y = 0

    serial action Run:
        require self.y == 0
%s
        self.x = v
        self.y = 9

    serial func f():
        self.a = 1
        self.a = 2

    action Other:
        require self.y == 0
        self.a = self.a + 10

action Init:
    r = R()
"""

CASES["assigned role method call"] = (
    ROLE % "        v = self.f()",
    ROLE % "        self.a = 1\n        self.a = 2\n        v = None",
)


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
    json = 1`), decoded by hand to avoid a protobuf dependency."""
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
    """State variables and roles at each yield point."""
    states = set()
    files = sorted(Path(out_dir).rglob("nodes_0*.pb"))
    if not files:
        raise AssertionError(f"no node files under {out_dir}")
    for f in files:
        for node in read_node_jsons(f):
            if node.get("name") not in ("yield", "init"):
                continue
            states.add(json.dumps({"state": node.get("state"), "roles": node.get("roles")}, sort_keys=True))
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


class CallVsInline(unittest.TestCase):
    def test_cases(self):
        for name, (call, inline) in CASES.items():
            with self.subTest(name):
                call_count, call_states = run(call)
                inline_count, inline_states = run(inline)
                self.assertEqual(call_count, inline_count, "call vs inlined: unique states")
                self.assertEqual(call_states, inline_states, "call vs inlined: states at yield points")


if __name__ == "__main__":
    unittest.main()
