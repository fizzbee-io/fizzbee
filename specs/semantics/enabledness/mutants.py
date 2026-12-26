#!/usr/bin/env python3
"""Plausible bugs in the step logic: each must make Enabledness.fizz fail on
the named assertion.

Usage: python3 mutants.py /path/to/fizz [workdir]
Exits non-zero unless every mutant is caught.
"""
import os
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
SPEC = "Enabledness.fizz"
OUTCOME = "OnlyRequireOrEmptyChoiceDisables"
YIELDS = "YieldsAfterSimpleStatementsAndChoicesOnly"
WARNS = "WarnsExactlyWhen0xWouldHaveDropped"

# (name, assertion that must fail, old text, new text)
MUTANTS = [
    ("0.x enabledness: a step with no simple statement is disabled", OUTCOME,
     "    if outcome == RUNNING and pc == len(program):\n        outcome = DONE\n",
     "    if outcome == RUNNING and pc == len(program):\n        outcome = DONE\n"
     "    if not thread.started and not progress and outcome != DISABLED:\n        outcome = DISABLED\n"),
    ("0.x yields: a choice joins the next statement", YIELDS,
     "            progress = True\n            new_yield = True\n            resumed = False\n",
     "            resumed = False\n"),
    ("0.x yields: pass doesn't end the step", YIELDS,
     "        if is_simple(stmt):\n            progress = True\n",
     "        if stmt == \"pass\":\n            old_enabled = True\n            continue\n"
     "        if is_simple(stmt):\n            progress = True\n"),
    ("one flag for both, starting enabled: every if and require yields", YIELDS,
     "            continue\n",
     "            if flow == SERIAL and not last:\n                break\n            continue\n"),
    ("check the 0.x flag at a 2.0-only yield instead of carrying it", WARNS,
     "    if outcome == RUNNING and new_yield:\n",
     "    if False:\n"),
    ("keep the carry on the process, not on the thread", WARNS,
     "    thread.carry = carry\n",
     "    thread.carry = carry\n    for other in threads:\n        other.carry = carry\n"),
    ("forget that require clears the resumed mark", WARNS,
     "            if is_require(stmt):\n                resumed = False\n",
     ""),
    ("forget that 0.x ended its step at an if or require after pass", WARNS,
     "(old_enabled or carry == CARRY_ENABLED)",
     "False"),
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
