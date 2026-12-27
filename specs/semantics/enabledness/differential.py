#!/usr/bin/env python3
"""Differential test of the real checker against reference rules.

For every program of length LEN over the statement kinds of Enabledness.fizz
and four kinds of atomic loop,
in a serial and an atomic action, this writes a small .fizz spec, runs the
checker, and compares which end states (thread finished) are reachable with
what the Python reference functions below predict:

  --rule 0x   reachable iff the path completes and 0.x would not drop it
              (rule_0x_drops); this checks the warning's reference
              against v0.6.0 behaviour.
  --rule 2.0  reachable iff the path completes (rule_outcome == done), and
              the checker prints a migration warning iff some path would
              have been dropped by 0.x.

With --rule 2.0 it also checks the states where the thread is paused at a
yield point against rule_yields.

This is the test for the migration warning. Enabledness.fizz doesn't model
the warning: it only reports and never changes the state space.

Usage: differential.py FIZZ --rule {0x,2.0} [--len N] [--jobs N] [--only OP,OP]
"""
import argparse
import itertools
import json
import os
import re
import subprocess
import sys
import tempfile
from concurrent.futures import ThreadPoolExecutor

OPS = ["write", "pass", "oneof_nonempty", "oneof_empty", "if_false",
       "require_ok", "require_alt0", "require_fail", "action_return",
       "loop_write", "loop_break", "loop_empty", "loop_skip"]

# Loops are not in Enabledness.fizz. An atomic loop whose body ran a
# simple statement ends like the write it ran (it yields at its exit or at
# its break). One whose body ran none, because it looped zero times or its
# body only skipped an if, is like if_false.
WRITES = ("write", "loop_write", "loop_break")


def aborts(ins, alt):
    return ins == "oneof_empty" or ins == "require_fail" or (ins == "require_alt0" and alt != 0)


def walk(prog, opts):
    """The pcs a path runs, the choices it takes, and whether it completes."""
    alt, k, ran = 0, 0, []
    for pc, ins in enumerate(prog):
        if aborts(ins, alt):
            return ran, False
        ran.append(pc)
        if ins == "oneof_nonempty":
            alt = opts[k]
            k += 1
        if ins == "action_return":
            break
    return ran, True


def rule_0x_drops(prog, opts, flow):
    alt, k, first, enabled, tp = 0, 0, True, False, False
    for pc, ins in enumerate(prog):
        if aborts(ins, alt):
            return False
        if ins == "action_return":
            break
        if ins == "oneof_nonempty":
            alt = opts[k]
            k += 1
            tp = False
            if pc == len(prog) - 1:
                # A choice that ends the action: its fork only drains the
                # end of the block, and Thread.Execute keeps it enabled.
                enabled = True
        elif ins in ("require_ok", "require_alt0"):
            tp = False
        elif ins in WRITES + ("pass",):
            enabled = True
        # A statement other than pass or a choice yields if the step has
        # enabled, so after pass even a control statement yields.
        if flow == "serial" and ins not in ("pass", "oneof_nonempty") and enabled and pc + 1 < len(prog):
            first, enabled, tp = False, False, True
    return not enabled and (first or not tp)


def stmt(prog, pc):
    ins = prog[pc]
    last_choose = max([i for i in range(pc) if prog[i] == "oneof_nonempty"], default=None)
    return {
        "write": f"w{pc} = 1",
        "pass": "pass",
        "oneof_nonempty": f"c{pc} = oneof [0, 1]",
        "oneof_empty": "e = oneof []",
        "if_false": "if t == 5:\n        t = 6",
        "require_ok": "require t == 0",
        "require_alt0": f"require c{last_choose} != 1" if last_choose is not None else "require t == 0",
        "require_fail": "require t == 1",
        "action_return": "return",
        "loop_write": f"atomic for i in range(1):\n        w{pc} = 1",
        "loop_break": f"atomic for i in range(2):\n        w{pc} = 1\n        break",
        "loop_empty": f"atomic for i in range(0):\n        w{pc} = 1",
        "loop_skip": "atomic for i in range(1):\n        if t == 5:\n            t = 6",
    }[ins]


def spec_text(prog, flow):
    init = ["t = 0", "e = 0"] + [f"w{i} = 0" for i in range(len(prog))] + [f"c{i} = -1" for i in range(len(prog))]
    body = "\n".join("    " + stmt(prog, pc) for pc in range(len(prog)))
    return ("---\ndeadlock_detection: false\noptions:\n  crash_on_yield: false\n"
            "action_options:\n  A:\n    max_actions: 1\n---\n"
            "action Init:\n" + "\n".join("    " + s for s in init) + "\n"
            f"{flow} action A:\n{body}\n")


def rule_yields(prog, opts, flow):
    """2.0: the pcs after each yield, as in Enabledness.fizz."""
    out, alt, k = [], 0, 0
    for pc, ins in enumerate(prog):
        if aborts(ins, alt) or ins == "action_return":
            return out
        if ins == "oneof_nonempty":
            alt = opts[k]
            k += 1
        if flow == "serial" and ins in WRITES + ("pass", "oneof_nonempty") and pc + 1 < len(prog):
            out.append(pc + 1)
    return out


def prefix_state(prog, opts, upto):
    """The state after running the path's first upto instructions."""
    s = {"t": 0, "e": 0}
    k = 0
    for i in range(len(prog)):
        s[f"w{i}"] = 1 if (i < upto and prog[i] in WRITES) else 0
        s[f"c{i}"] = -1
        if prog[i] == "oneof_nonempty":
            if i < upto:
                s[f"c{i}"] = opts[k]
            k += 1
    return json.dumps(s, sort_keys=True)


def end_state(prog, opts):
    ran, ok = walk(prog, opts)
    s = {"t": 0, "e": 0}
    for i in range(len(prog)):
        s[f"w{i}"] = 1 if (i in ran and prog[i] in WRITES) else 0
    k = 0
    for i in range(len(prog)):
        if prog[i] == "oneof_nonempty":
            s[f"c{i}"] = opts[k] if i in ran else -1
            k += 1
        else:
            s[f"c{i}"] = -1
    return ok, json.dumps(s, sort_keys=True)


NODE = re.compile(r'^\s*"(0x[0-9a-f]+)" \[label="(\w+)\nActions: (\d+), Forks: \d+\nState: (.*?)\n(Threads: [^\n]*\n)?', re.M | re.S)


def run(fizz, prog, flow, tmp):
    d = tempfile.mkdtemp(dir=tmp)
    path = os.path.join(d, "Spec.fizz")
    with open(path, "w") as f:
        f.write(spec_text(prog, flow))
    out = subprocess.run([fizz, path], capture_output=True, text=True, cwd=d)
    if "PASSED" not in out.stdout + out.stderr:
        return None, out.stdout + out.stderr
    warned = "Migration warning" in out.stderr
    runs = sorted(os.listdir(os.path.join(d, "out")))
    dot = open(os.path.join(d, "out", runs[-1], "graph.dot")).read()
    # An end state equal to the initial one is merged into it, so count a
    # node with no threads as finished when any edge leads into it.
    targets = set(re.findall(r'-> "(0x[0-9a-f]+)"', dot))
    finished, paused = set(), set()
    for m in NODE.finditer(dot):
        node, name, state, threads = m.group(1), m.group(2), m.group(4), m.group(5)
        st = json.dumps(json.loads(state.replace('\\"', '"')), sort_keys=True)
        if name == "yield" and not threads and node in targets:
            finished.add(st)
        if name == "yield" and threads:
            paused.add(st)
    return (finished, paused, warned), None


def check(args, prog, flow, tmp):
    res, err = run(args.fizz, prog, flow, tmp)
    if res is None:
        return [f"{flow} {prog}: checker error: {err[-300:]}"]
    finished, paused, warned = res
    nchoose = prog.count("oneof_nonempty")
    want, may = set(), set()
    want_paused = set()
    should_warn = False
    for opts in itertools.product([0, 1], repeat=nchoose):
        for pc in rule_yields(prog, opts, flow):
            want_paused.add(prefix_state(prog, opts, pc))
        ok, s = end_state(prog, opts)
        if not ok:
            continue
        should_warn = should_warn or rule_0x_drops(prog, opts, flow)
        if args.rule == "2.0" or not rule_0x_drops(prog, opts, flow):
            want.add(s)
        else:
            may.add(s)
    # A state dropped on one path can still be reached on another.
    missing = want - finished
    extra = finished - want - (may & want)
    errs = []
    if missing:
        errs.append(f"{flow} {prog}: missing end states {sorted(missing)}")
    if extra:
        errs.append(f"{flow} {prog}: unexpected end states {sorted(extra)}")
    if args.rule == "2.0" and paused != want_paused:
        errs.append(f"{flow} {prog}: paused states {sorted(paused)}, expected {sorted(want_paused)}")
    if args.rule == "2.0" and warned != should_warn:
        errs.append(f"{flow} {prog}: migration warning {'given' if warned else 'missing'}, expected {'one' if should_warn else 'none'}")
    return errs


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("fizz")
    ap.add_argument("--rule", choices=["0x", "2.0"], required=True)
    ap.add_argument("--len", type=int, default=3)
    ap.add_argument("--jobs", type=int, default=os.cpu_count())
    ap.add_argument("--only", default="")
    args = ap.parse_args()
    ops = args.only.split(",") if args.only else OPS
    cases = [(p, f) for n in range(1, args.len + 1) for p in itertools.product(ops, repeat=n) for f in ("serial", "atomic")]
    with tempfile.TemporaryDirectory() as tmp, ThreadPoolExecutor(args.jobs) as ex:
        results = list(ex.map(lambda c: check(args, c[0], c[1], tmp), cases))
    errs = [e for r in results for e in r]
    for e in errs:
        print(e)
    print(f"{len(cases) - sum(1 for r in results if r)} of {len(cases)} programs match the {args.rule} reference")
    sys.exit(1 if errs else 0)


if __name__ == "__main__":
    main()
