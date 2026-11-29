#!/usr/bin/env python3
"""A oneof with a single choice explores the same states as the constant.

`c = oneof [True]` and `c = True` describe the same behaviors, so the
model checker must report the same unique states and the same result for
both. A oneof fork used to start not enabled, which lost the yield at the
end of an enclosing atomic block and dropped branches that enabled nothing
after the choice (issue #441). Each case below is one action shape.

    python3 tests/test_oneof_vs_constant.py    (FIZZ overrides the wrapper)
"""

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
  max_actions: 2
  crash_on_yield: false
---
action Init:
    x = 0
    done = 0
    flag = False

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
    return int(states.group(1)), result.group(1)


class OneofVsConstant(unittest.TestCase):
    def check(self, body):
        one = run(HEADER + "\n" + body.replace("CHOICE", "oneof [True]"))
        const = run(HEADER + "\n" + body.replace("CHOICE", "True"))
        self.assertEqual(one, const, "oneof [True] vs True: (unique states, result)")

    def test_cases(self):
        for name, body in CASES.items():
            with self.subTest(name):
                self.check(body + TAIL)

    def test_actions(self):
        for name, body in ACTIONS.items():
            with self.subTest(name):
                self.check(body)


if __name__ == "__main__":
    unittest.main()
