#!/usr/bin/env python3
"""Differential test for MANY roles (cardinality.many).

Each case is one spec template, written twice:

  many:   the members are `cardinality.many(W)`; quantifiers read
          `ws.representatives()`.
  exact:  the members are N plain instances, `set([W() for i in range(N)])`,
          for N = 2 .. MAX_N.

Every stored state of each run (yields and crash states) is projected onto
what a spec can observe without role IDs: the multiset of the members'
(fields, params), with counts capped at MANY (2 or more), and the other
state variables with role references masked. Then:

  missing: a projection some exact run reaches but MANY doesn't. MANY
           would miss a bug. Always a failure.
  extra:   a projection MANY reaches but no exact run up to MAX_N does,
           though it needs at most MAX_N members (a MANY group counts as
           2). Reported, not a failure: MANY over-approximates. After two
           members merge, the group only knows it has 2 or more, and a
           later split may leave MANY behind, as if there had been 3. Such
           a state can make MANY report a violation no fixed N has. A case
           in EXACT_CASES fails on any extra.

The projection reads the states the model checker saves (nodes_*.pb in the
run's output directory), which hold each state as JSON.

Usage:
    python3 tests/differential_many_roles.py [--max-n 5] [--case NAME] [--keep DIR]
FIZZ (default ./fizz) runs the specs; FIZZ_TIMEOUT (seconds) bounds each run.
"""

import argparse
import json
import os
import re
import subprocess
import sys
import tempfile
from collections import Counter
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
FIZZ = os.environ.get("FIZZ", str(ROOT / "fizz"))
TIMEOUT = int(os.environ.get("FIZZ_TIMEOUT", "300"))

# Each case: a spec with @@MEMBERS@@ (the creation expression) and @@ALL@@
# (an iterable for quantifiers).
CASES = {
    # A non-atomic action that calls a helper function between yields:
    # up to two members are suspended at different steps at once.
    "nonatomic-helper": """
---
deadlock_detection: false
options:
  crash_on_yield: false
action_options:
  W.Work:
    max_concurrent_actions: 2
---
symmetric role W:
    action Init:
        self.step = 0
        self.done = False

    func advance(n):
        self.step = n

    action Work:
        require not self.done and self.step == 0
        self.advance(1)
        self.advance(2)
        self.step = 0
        self.done = True

action Init:
    ws = @@MEMBERS@@

always assertion StepsKnown:
    return all([w.step in (0, 1, 2) for w in @@ALL@@])
""",
    # oneof with a condition picks an idle member, records it in a set and
    # as a dict key, and the member later finishes on its own.
    "oneof-set-dict": """
---
deadlock_detection: false
options:
  crash_on_yield: false
---
symmetric role W:
    action Init:
        self.state = "idle"

    atomic action Finish:
        require self.state == "assigned"
        self.state = "finished"

action Init:
    ws = @@MEMBERS@@
    chosen = set()
    jobs = {}
    next_job = 0

atomic action Assign:
    require next_job < 3
    w = oneof @@ALL@@ if w.state == "idle"
    w.state = "assigned"
    chosen.add(w)
    jobs[w] = next_job
    next_job += 1

always assertion ChosenAreAssigned:
    return all([w.state != "idle" for w in chosen])
""",
    # One member calls another's function across a yield: the caller (self)
    # and the callee (a local) stay held by the caller's thread meanwhile.
    # One Ask at a time keeps it small: every held member is its own
    # instance, and symmetry reduction tries every ordering of them.
    "call-other-member": """
---
deadlock_detection: false
options:
  crash_on_yield: false
  max_concurrent_actions: 1
---
symmetric role W:
    action Init:
        self.pings = 0
        self.asked = False

    func Ping():
        self.pings += 1
        return self.pings

    action Ask:
        require not self.asked
        self.asked = True
        other = oneof @@ALL@@ if other != self and other.pings < 1
        reply = other.Ping()
        self.asked = reply > 0

action Init:
    ws = @@MEMBERS@@
""",
}

# Cases whose MANY run must reach no extra projection either.
EXACT_CASES = {"nonatomic-helper", "oneof-set-dict"}

STATE_RE = re.compile(r'\{"channel_messages"')
ROLE_REF = re.compile(r"\brole W#\d+\b|\bW#\d+\b")


def write_spec(template, members, all_expr, path):
    text = template.replace("@@MEMBERS@@", members).replace("@@ALL@@", all_expr)
    path.write_text(text.lstrip("\n"))


def run(spec):
    """Runs spec and returns its output directory."""
    proc = subprocess.run([FIZZ, str(spec)], capture_output=True, text=True, timeout=TIMEOUT,
                          cwd=spec.parent)
    out = proc.stdout + proc.stderr
    if "PASSED" not in out and "FAILED" not in out:
        raise RuntimeError(f"{spec} did not finish:\n{out[-3000:]}")
    runs = sorted((spec.parent / "out").glob("run_*"))
    if not runs:
        raise RuntimeError(f"{spec}: no output directory")
    return runs[-1]


def states(run_dir):
    for f in sorted(run_dir.glob("nodes_*.pb")):
        data = f.read_bytes().decode("latin1")
        dec = json.JSONDecoder()
        for m in STATE_RE.finditer(data):
            try:
                obj, _ = dec.raw_decode(data, m.start())
            except json.JSONDecodeError:
                continue
            if "roles" in obj and "state" in obj:
                yield obj


def normalize(v):
    """Replaces role references by "W" and roles written out in full (as
    dict keys are) by their fields, dropping IDs and counts."""
    if isinstance(v, dict):
        # Pairs, not a dict: keys that differ only in a role ID would
        # collapse into one.
        return sorted(([normalize_key(k), normalize(x)] for k, x in v.items()),
                      key=lambda x: json.dumps(x, sort_keys=True))
    if isinstance(v, list):
        return sorted((normalize(x) for x in v), key=lambda x: json.dumps(x, sort_keys=True))
    if isinstance(v, str):
        return ROLE_REF.sub("W", v)
    return v


def normalize_key(k):
    if k.startswith('{"name"'):
        try:
            r = json.loads(k)
            return json.dumps({"W": normalize(r.get("fields", {}))}, sort_keys=True)
        except json.JSONDecodeError:
            pass
    return ROLE_REF.sub("W", k)


def mask(v):
    return json.dumps(normalize(v), sort_keys=True)


def project(state):
    members = Counter()
    for r in state["roles"]:
        if r["name"] != "W":
            continue
        n = 2 if r.get("copies") == "MANY" else 1
        members[mask({"f": r["fields"], "p": r["params"]})] += n
    capped = tuple(sorted((k, min(c, 2)) for k, c in members.items()))
    others = mask({k: v for k, v in state["state"].items() if k != "ws"})
    return capped, others


def reached(spec):
    return {project(s) for s in states(run(spec))}


def check_case(name, template, max_n, work):
    d = work / name
    d.mkdir(parents=True, exist_ok=True)
    many = d / "many" / "Spec.fizz"
    many.parent.mkdir(exist_ok=True)
    write_spec(template, "cardinality.many(W)", "ws.representatives()", many)
    abstract = reached(many)
    union = set()
    for n in range(2, max_n + 1):
        exact = d / f"n{n}" / "Spec.fizz"
        exact.parent.mkdir(exist_ok=True)
        write_spec(template, f"set([W() for i in range({n})])", "ws", exact)
        union |= reached(exact)
    missing = union - abstract
    # A projection that needs more members than MAX_N (MANY counts as 2)
    # cannot be checked against the exact runs.
    extra = {p for p in abstract - union if sum(c for _, c in p[0]) <= max_n}
    ok = not missing and (not extra or name not in EXACT_CASES)
    print(f"{'PASS' if ok else 'FAIL'}  {name}: MANY {len(abstract)} projections, "
          f"exact N=2..{max_n} {len(union)}, missing {len(missing)}, extra {len(extra)}")
    for label, items in (("missing", missing), ("extra", extra)):
        for it in sorted(items)[:5]:
            print(f"    {label}: {it}")
    return ok


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--max-n", type=int, default=5)
    ap.add_argument("--case", action="append")
    ap.add_argument("--keep")
    args = ap.parse_args()
    names = args.case or list(CASES)
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(args.keep) if args.keep else Path(tmp)
        results = []
        for n in names:
            try:
                results.append(check_case(n, CASES[n], args.max_n, work))
            except (RuntimeError, subprocess.TimeoutExpired) as e:
                print(f"FAIL  {n}: {str(e).splitlines()[0]}")
                results.append(False)
    print(f"{sum(results)} of {len(results)} cases match")
    sys.exit(0 if all(results) else 1)


if __name__ == "__main__":
    main()
