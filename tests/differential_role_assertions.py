#!/usr/bin/env python3
"""Differential test for per-instance role assertions (ghost encoding).

The generator writes small bounded specs with a TaskRunner role that is
created, finished and deleted in different ways (in Init, by a Start
action, by Kill or FinishAndRemove, within one atomic action, or held only
by a local across a yield, once or twice, so the second reuses the id),
and one temporal assertion about a runner. Each spec is written twice:

  role:   the assertion declared inside the role, over self. This needs a
          build with the per-instance tracker.
  ghost:  the same spec checked with top-level assertions only. Each
          creation gets a generation number; deleting a runner records its
          last values (the frozen snapshot); one assertion per generation
          reads the live runner while it exists and the snapshot after.
          The generator knows statically where runners are created and
          dropped, so the ghost spec needs no identity tracking.

The ghost encoding rules are in the design doc ("Ghost encoding rules"):
  - a generation is born at the first state between steps where its runner
    is reachable; a runner created and dropped within one atomic action is
    never born, and its assertion is skipped;
  - self.f reads the live runner, then the snapshot; self.__deleted__ reads
    whether the snapshot exists;
  - formulas are guarded by birth, so an unborn generation passes and the
    states before the birth don't count:
        always P           -> always (not born or P)   (safety: later)
        P unless Q         -> (not born) unless (born and (P unless Q))
        eventually P       -> (not born) unless (eventually (born and P))
        P leadsto Q        -> (born and P) leadsto (born and Q)
        always eventually P -> always eventually (not born or P)
        eventually always P -> eventually always (not born or P)

Usage:
    # Ghost side only, against the worked examples of the design:
    python3 tests/differential_role_assertions.py --examples

    # Both sides; GHOST_FIZZ runs the ghost specs, ROLE_FIZZ the role specs
    # (CI runs a fixed sample with --limit):
    GHOST_FIZZ=./fizz ROLE_FIZZ=./fizz \\
        python3 tests/differential_role_assertions.py [--limit N] [--jobs N] [--keep DIR]

It prints each spec whose verdicts differ and a summary.
"""

import argparse
import concurrent.futures
import itertools
import os
import random
import re
import subprocess
import sys
import tempfile
import textwrap
from dataclasses import dataclass, field
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_FIZZ = str(ROOT / "fizz")

# Atomic predicates over one runner: (role form, ghost form over view v).
PREDICATES = {
    "running": ('self.status == "running"', 'v.status == "running"'),
    "done": ('self.status == "done"', 'v.status == "done"'),
    "deleted": ("self.__deleted__", "v.dead"),
    "live": ("not self.__deleted__", "not v.dead"),
    "done_or_deleted": ('self.status == "done" or self.__deleted__', 'v.status == "done" or v.dead'),
    "running_live": ('self.status == "running" and not self.__deleted__',
                     'v.status == "running" and not v.dead'),
}

# Temporal templates: name -> (role formula, ghost formula), over P and Q.
# The prefixed "always P" is a safety assertion; per-instance safety
# assertions come later (design doc), and role assertions reject it, so it
# is left out until they do:
#     "always": ("always ({P})", "always (not v.born or ({P}))"),
# A safety property written as a formula, such as weak until, is checked
# by the tracker like any formula, so "unless" is in.
TEMPLATES = {
    # Not "born leadsto (born and P)": that asks for P again after every
    # later state. Weak until stops at the birth, and eventually counts
    # from there; a generation never born satisfies "not born" forever.
    "eventually": ("eventually ({P})", "(not v.born) unless (eventually (v.born and ({P})))"),
    "leadsto": ("({P}) leadsto ({Q})", "(v.born and ({P})) leadsto (v.born and ({Q}))"),
    "always_eventually": ("always eventually ({P})", "always eventually (not v.born or ({P}))"),
    "eventually_always": ("eventually always ({P})", "eventually always (not v.born or ({P}))"),
    "unless": ("({P}) unless ({Q})", "(not v.born) unless (v.born and (({P}) unless ({Q})))"),
}


@dataclass(frozen=True)
class Shape:
    """One generated spec, without its assertion."""
    finish: str          # "fair", "strong" or "unfair": fairness of Finish
    capacity: int        # how many runners can exist at once
    init_runners: int    # runners created in Init (0 or 1)
    starts: int          # max_actions of Start (creations after Init)
    start_fair: bool
    kill: str            # "none", "once" or "any": Kill pops the oldest runner
    finish_remove: bool  # FinishAndRemove: status = "done", then pop
    temp: bool           # Temp creates and drops a runner in one atomic action
    holds: int = 0       # max_actions of Hold, which keeps a runner only in a
                         # local across a yield; a second Hold reuses the id

    def generations(self):
        return self.init_runners + self.starts + self.holds


@dataclass(frozen=True)
class Assertion:
    template: str
    p: str
    q: str = ""

    def role_formula(self):
        role, _ = TEMPLATES[self.template]
        return role.format(P=PREDICATES[self.p][0], Q=PREDICATES[self.q][0] if self.q else "")

    def ghost_formula(self):
        _, ghost = TEMPLATES[self.template]
        return ghost.format(P=PREDICATES[self.p][1], Q=PREDICATES[self.q][1] if self.q else "")

    def name(self):
        return "_".join(x for x in (self.template, self.p, self.q) if x)


def frontmatter(shape):
    opts = ["deadlock_detection: false", "action_options:"]
    opts.append('    "Start":')
    opts.append(f"        max_actions: {shape.starts}")
    if shape.kill == "once":
        opts.append('    "Kill":')
        opts.append("        max_actions: 1")
    if shape.temp:
        opts.append('    "Temp":')
        opts.append("        max_actions: 1")
    if shape.holds:
        opts.append('    "Hold":')
        opts.append(f"        max_actions: {shape.holds}")
    return "---\n" + "\n".join(opts) + "\n---\n"


def finish_decl(shape):
    return {"fair": "atomic fair action", "strong": "atomic fair<strong> action",
            "unfair": "atomic action"}[shape.finish]


def role_block(shape, ghost, assertion):
    lines = ["role TaskRunner:",
             "    action Init:",
             '        self.status = "running"',
             "",
             f"    {finish_decl(shape)} Finish:",
             '        require self.status == "running"',
             '        self.status = "done"']
    if not ghost:
        lines += ["", f"    assertion {assertion.name()}:",
                  f"        return {assertion.role_formula()}"]
    return "\n".join(lines) + "\n"


def actions_block(shape, ghost):
    """The top-level actions. In the ghost spec, each creation passes the
    next generation, and each drop records the snapshot.

    Both specs count creations in next_gen, so their state graphs match.
    Without it, the role spec would merge states the ghost keeps apart (the
    ghost's next generation differs), and a reused id could close a loop
    that exists only in the role spec, such as two Holds that recreate the
    same state. That loop is a real behavior, so the verdicts could differ
    for a reason other than the tracker. Loops through reused ids are
    tested by the role-ids-restart-* specs."""
    out = []

    def new_runner():
        return "TaskRunner(gen=next_gen)" if ghost else "TaskRunner()"

    init = ["action Init:", "    runners = []", "    next_gen = 0"]
    if ghost:
        init += ["    snap = {}", "    held = {}"]
    for _ in range(shape.init_runners):
        init.append(f"    runners.append({new_runner()})")
        init.append("    next_gen += 1")
    out.append("\n".join(init))

    start = [f"atomic {'fair ' if shape.start_fair else ''}action Start:",
             f"    require len(runners) < {shape.capacity}",
             f"    runners.append({new_runner()})",
             "    next_gen += 1"]
    out.append("\n".join(start))

    def drop(prefix=""):
        lines = [f"    r = runners.pop(0)"]
        if ghost:
            lines.append("    snap[r.gen] = record(status=r.status)")
        return lines

    if shape.kill != "none":
        out.append("\n".join(["atomic action Kill:", "    require len(runners) > 0"] + drop()))
    if shape.finish_remove:
        out.append("\n".join(["atomic action FinishAndRemove:",
                              '    require len(runners) > 0 and runners[0].status == "running"',
                              '    runners[0].status = "done"'] + drop()))
    if shape.temp:
        temp = ["atomic action Temp:", f"    t = {new_runner()}"]
        if ghost:
            # Never reachable at a state between steps: not born, so no
            # generation is spent on it either.
            temp = ["atomic action Temp:", "    t = TaskRunner(gen=-1)"]
        # It stays running: if it counted as born, "running leadsto done"
        # would fail on its frozen status.
        temp += ["    t = None"]
        out.append("\n".join(temp))
    if shape.holds:
        # A plain action: the runner is reachable only through the local h
        # at the state between the two steps, so it is born there, and it
        # dies when h is dropped. The ghost keeps it in held while the
        # local holds it, so the assertion can read it.
        if ghost:
            out.append("\n".join([
                "action Hold:",
                "    atomic:",
                "        h = TaskRunner(gen=next_gen)",
                "        next_gen += 1",
                "        held[h.gen] = h",
                "    atomic:",
                "        snap[h.gen] = record(status=h.status)",
                "        held.pop(h.gen)",
                "        h = None"]))
        else:
            out.append("\n".join([
                "action Hold:",
                "    atomic:",
                "        h = TaskRunner()",
                "        next_gen += 1",
                "    h = None"]))
    return "\n\n".join(out) + "\n"


def ghost_assertion(shape, assertion):
    g = shape.generations()
    return textwrap.dedent(f"""\
        func view(g):
            for r in runners:
                if r.gen == g:
                    return record(born=True, dead=False, status=r.status)
            if g in held:
                return record(born=True, dead=False, status=held[g].status)
            if g in snap:
                return record(born=True, dead=True, status=snap[g].status)
            return record(born=False, dead=False, status="")

        assertion {assertion.name()} for g in range({g}):
            v = view(g)
            return {assertion.ghost_formula()}
        """)


def spec(shape, assertion, ghost):
    parts = [frontmatter(shape), role_block(shape, ghost, assertion), actions_block(shape, ghost)]
    if ghost:
        parts.append(ghost_assertion(shape, assertion))
    return "\n".join(parts)


def shapes():
    for finish, capacity, init_runners, starts, start_fair, kill, finish_remove, temp, holds in itertools.product(
            ["fair", "strong", "unfair"], [1, 2], [0, 1], [1, 2], [True, False],
            ["none", "once", "any"], [False, True], [False, True], [0, 1, 2]):
        yield Shape(finish, capacity, init_runners, starts, start_fair, kill, finish_remove, temp, holds)


def assertions():
    for template in TEMPLATES:
        for p in PREDICATES:
            if template in ("leadsto", "unless"):
                for q in PREDICATES:
                    if q != p:
                        yield Assertion(template, p, q)
            else:
                yield Assertion(template, p)


def verdict(fizz, path):
    """PASS, FAIL or ERROR (with the tail of the output)."""
    res = subprocess.run([fizz, str(path)], capture_output=True, text=True, timeout=300)
    out = res.stdout + res.stderr
    if re.search(r"^PASSED", out, re.M):
        return "PASS", ""
    # Only a failed check counts as FAIL; a spec the build rejects (for
    # example a role assertion it doesn't support) is an error.
    if re.search(r"^FAILED: (Model checker failed|Liveness check failed)", out, re.M):
        return "FAIL", ""
    return "ERROR", "\n".join(out.strip().splitlines()[-5:])


def run_pair(shape, assertion, ghost_fizz, role_fizz, workdir):
    base = Path(workdir)
    g_path = base / "Ghost.fizz"
    g_path.write_text(spec(shape, assertion, ghost=True))
    gv = verdict(ghost_fizz, g_path)
    rv = None
    if role_fizz:
        r_path = base / "Role.fizz"
        r_path.write_text(spec(shape, assertion, ghost=False))
        rv = verdict(role_fizz, r_path)
    return gv, rv


# The worked examples of the design doc, as ghost specs: each row is a shape
# and the expected verdicts of Finishes (running leadsto done) and
# FinishesUnlessDeleted (running leadsto done or deleted).
EXAMPLES = [
    # FinishAndRemove: deletes only after finishing.
    (Shape("fair", 1, 0, 1, True, "none", True, False), "PASS", "PASS"),
    # Kill may delete a running runner.
    (Shape("fair", 1, 0, 1, True, "once", False, False), "FAIL", "PASS"),
    # Created and dropped in one atomic action: never observed, skipped.
    (Shape("fair", 1, 0, 1, False, "none", False, True), "PASS", "PASS"),
    # Finish unfair: a runner can stay running forever.
    (Shape("unfair", 1, 0, 1, True, "none", False, False), "FAIL", "FAIL"),
    # Hold's runner, held only by a local across a yield, is observed while
    # running and dropped before Finish must run.
    (Shape("fair", 1, 0, 1, True, "none", True, False, holds=1), "FAIL", "PASS"),
    # Twice: the second Hold's runner reuses the first one's id, and each
    # is its own instance.
    (Shape("fair", 1, 0, 1, True, "none", True, False, holds=2), "FAIL", "PASS"),
]


def check_examples(ghost_fizz, role_fizz):
    """Checks the ghost side, and the role side when role_fizz is set,
    against the worked examples."""
    failures = 0
    with tempfile.TemporaryDirectory() as tmp:
        for shape, finishes, unless_deleted in EXAMPLES:
            for assertion, want in ((Assertion("leadsto", "running", "done"), finishes),
                                    (Assertion("leadsto", "running", "done_or_deleted"), unless_deleted)):
                (got, detail), role = run_pair(shape, assertion, ghost_fizz, role_fizz, tmp)
                ok = got == want and (role is None or role[0] == want)
                failures += not ok
                rgot = f", role {role[0]} {role[1]}" if role else ""
                print(f"{'ok  ' if ok else 'FAIL'} {assertion.name():40} {shape}: want {want}, got {got} {detail}{rgot}")
    print(f"{len(EXAMPLES) * 2 - failures} of {len(EXAMPLES) * 2} examples as expected")
    return failures == 0


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--examples", action="store_true", help="check against the worked examples: the ghost side, and the role side when ROLE_FIZZ is set")
    ap.add_argument("--limit", type=int, default=0, help="run a random sample of this many pairs (0: all)")
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--keep", help="directory to write the differing specs to")
    ap.add_argument("--jobs", type=int, default=1, help="pairs to run at once")
    args = ap.parse_args()

    ghost_fizz = os.environ.get("GHOST_FIZZ", DEFAULT_FIZZ)
    role_fizz = os.environ.get("ROLE_FIZZ")
    if args.examples:
        sys.exit(0 if check_examples(ghost_fizz, role_fizz) else 1)

    pairs = list(itertools.product(shapes(), assertions()))
    if args.limit:
        random.Random(args.seed).shuffle(pairs)
        pairs = pairs[:args.limit]
    differ = errors = 0
    counts = {}

    def run(i):
        shape, assertion = pairs[i]
        with tempfile.TemporaryDirectory() as tmp:
            return run_pair(shape, assertion, ghost_fizz, role_fizz, tmp)

    with concurrent.futures.ThreadPoolExecutor(max_workers=args.jobs) as pool:
        for i, ((gv, gdetail), role) in enumerate(pool.map(run, range(len(pairs)))):
            shape, assertion = pairs[i]
            rv, rdetail = role if role else (None, "")
            counts[gv] = counts.get(gv, 0) + 1
            if gv == "ERROR" or rv == "ERROR":
                errors += 1
                print(f"ERROR {assertion.name()} {shape}\n  ghost: {gv} {gdetail}\n  role: {rv} {rdetail}")
            elif rv is not None and rv != gv:
                differ += 1
                print(f"DIFF  {assertion.name()} {shape}: ghost {gv}, role {rv}")
                if args.keep:
                    d = Path(args.keep) / f"{i:05d}_{assertion.name()}"
                    d.mkdir(parents=True, exist_ok=True)
                    (d / "Ghost.fizz").write_text(spec(shape, assertion, ghost=True))
                    (d / "Role.fizz").write_text(spec(shape, assertion, ghost=False))
    print(f"{len(pairs)} pairs, ghost verdicts {counts}, {differ} differ, {errors} errors")
    sys.exit(1 if differ or errors else 0)


if __name__ == "__main__":
    main()
