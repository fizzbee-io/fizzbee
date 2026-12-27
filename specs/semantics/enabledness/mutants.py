#!/usr/bin/env python3
"""Plausible bugs in the step logic: each must make Enabledness.fizz fail on
the named property.

Usage: python3 mutants.py /path/to/fizz [workdir]
Exits non-zero unless every mutant is caught.
"""
import os
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = "Enabledness.fizz"

LOOP = """    for stmt in program[pc:]:
        if fails(stmt, last_pick):"""

# (name, property that must fail, old text, new text)
MUTANTS = [
    ("the oneof always picks 0", "ForksAtEveryOneof",
     "last_pick = oneof [0, 1]", "last_pick = 0"),
    ("require_alt0 never fails", "NoFailingStatementRan",
     'or (stmt == "require_alt0" and last_pick != 0)\n\natomic func',
     'or (stmt == "require_alt0" and False)\n\natomic func'),
    ("require_alt0 always fails", "DisabledOnlyByAFailingStatement",
     'or (stmt == "require_alt0" and last_pick != 0)\n\natomic func',
     'or (stmt == "require_alt0" and True)\n\natomic func'),
    ("require_alt0 fails on 0 instead of 1", "DisabledOnlyByAFailingStatement",
     'or (stmt == "require_alt0" and last_pick != 0)\n\natomic func',
     'or (stmt == "require_alt0" and last_pick == 0)\n\natomic func'),
    ("require_alt0 reads the first pick, not the last", "NoFailingStatementRan",
     "        if fails(stmt, last_pick):",
     "        if fails(stmt, picks[0] if picks else 0):"),
    ("failure is checked only at the first statement of a step", "NoFailingStatementRan",
     LOOP,
     "    start = pc\n" + LOOP.replace("        if fails(", "        if pc == start and fails(")),
    ("require_alt0 is skipped inside atomic steps", "NoFailingStatementRan",
     "        if fails(stmt, last_pick):",
     '        if fails(stmt, last_pick) and not (stmt == "require_alt0" and flow == "atomic"):'),
    ("an empty oneof doesn't disable", "NoFailingStatementRan",
     'DISABLES = ["require_fail", "oneof_empty"]', 'DISABLES = ["require_fail"]'),
    ("0.x: a false if disables", "DisabledOnlyByAFailingStatement",
     'DISABLES = ["require_fail", "oneof_empty"]', 'DISABLES = ["require_fail", "oneof_empty", "if_false"]'),
    ("a return disables", "DisabledOnlyByAFailingStatement",
     'DISABLES = ["require_fail", "oneof_empty"]', 'DISABLES = ["require_fail", "oneof_empty", "action_return"]'),
    ("0.x: a oneof doesn't end the step", "YieldEndsTheStep",
     'YIELDS = ["write", "pass", "oneof_nonempty"]', 'YIELDS = ["write", "pass"]'),
    ("0.x: pass doesn't end the step", "YieldEndsTheStep",
     'YIELDS = ["write", "pass", "oneof_nonempty"]', 'YIELDS = ["write", "oneof_nonempty"]'),
    ("a false if ends the step", "PausesOnlyAfterYield",
     'YIELDS = ["write", "pass", "oneof_nonempty"]', 'YIELDS = ["write", "pass", "oneof_nonempty", "if_false"]'),
    ("a require ends the step", "PausesOnlyAfterYield",
     'YIELDS = ["write", "pass", "oneof_nonempty"]', 'YIELDS = ["write", "pass", "oneof_nonempty", "require_ok"]'),
    ("an atomic action pauses at a yield", "AtomicIsOneStep",
     'if flow == "serial" and stmt in YIELDS', "if stmt in YIELDS"),
    ("a return doesn't end the action", "NothingRunsAfterReturn",
     '        if stmt == "action_return":\n            return "done"\n', ""),
    ("Step isn't fair", "Finishes",
     "atomic fair action Step", "atomic action Step"),
]


def main():
    fizz = os.path.abspath(sys.argv[1])
    work = sys.argv[2] if len(sys.argv) > 2 else "/tmp/enabledness-mutants"
    src = open(os.path.join(HERE, SPEC)).read()
    missed = 0
    for n, (name, expect, old, new) in enumerate(MUTANTS):
        assert src.count(old) == 1, f"mutant '{name}' no longer applies"
        d = os.path.join(work, str(n))
        os.makedirs(d, exist_ok=True)
        path = os.path.join(d, SPEC)
        with open(path, "w") as f:
            f.write(src.replace(old, new))
        out = subprocess.run([fizz, path], capture_output=True, text=True, cwd=d)
        text = out.stdout + out.stderr
        caught = "FAILED" in text and expect in text
        missed += not caught
        print(f"{'caught' if caught else 'MISSED'}  {name}")
    print(f"{len(MUTANTS) - missed} of {len(MUTANTS)} mutants caught")
    sys.exit(1 if missed else 0)


if __name__ == "__main__":
    main()
