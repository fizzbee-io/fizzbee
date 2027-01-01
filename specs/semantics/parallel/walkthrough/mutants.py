#!/usr/bin/env python3
"""Plausible bugs in the detach-by-default fork, join and crash logic. Each
must make every step it applies to fail on one of the named properties.

Usage: python3 mutants.py /path/to/fizz [workdir] [mutant numbers...]
Exits non-zero unless every mutant is caught.
"""
import os
import re
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
# (step, rank, file). Steps 5 and 7 are the two specs themselves. A
# mutant's first and last steps are ranks: 2 is step 2a and 2.5 is step 2b.
SPECS = [("1", 1, "01-each-branch-is-a-thread.fizz"), ("2a", 2, "02a-parent-forks.fizz"), ("2b", 2.5, "02b-parent-runs-on.fizz"),
         ("3", 3, "03-join.fizz"), ("4", 4, "04-require-fail.fizz"), ("5", 5, "05-nested-blocks.fizz"),
         ("6", 6, "06-thread-crash.fizz"), ("7", 7, "07-role-crash.fizz"),
         ("8", 6, "08-action-slot.fizz")]  # step 8 is step 6 plus the slot

REQUIRES = ("        require can_run(self, threads, ran)\n",
            "        require can_run(self, threads)\n",
            "        require can_run(self)\n",
            "        require not self.done\n")
RUN_END = ("        ran.append(self.name + \":s\" + str(self.pc))\n        self.pc += 1\n"
           "        if self.pc == len(self.program):\n            self.done = True\n")
KILL_DESCENDANTS = ("            for t in threads:\n"
                    "                if t.name.startswith(self.name + \"/\"):\n"
                    "                    t.done = True\n")
JOIN = "    return all([t.done for t in threads if thread.name in t.ancestors])\n"
JOIN_CHILDREN = "        return all([t.done for t in threads if t.parent != None and t.parent.name == thread.name])\n"
CRASH = "        crashed.add(self.name)\n        self.done = True\n"



def FUSED_FORK(old, src):
    # The model before the fork became a step of its own: the parent or a
    # new branch that can run goes in the fork's step.
    args = re.search(r"require can_run\(self((?:, \w+)*)\)", src)
    test = "can_run(t" + args.group(1) + ")" if args else "not t.done"
    return ("            branches = self.fork()\n"
            "            next = oneof [t for t in branches + [self] if " + test + "]\n"
            "            next.go()\n")


# (name, first step it applies to or (first, last), properties of which one
# must fail, edits).
# An edit is (old, new); old may be a tuple of alternatives, the first found
# is used, and new may be a function of the old text.
MUTANTS = [
    ("0.x: a branch that started runs to its end first", 1, ("AnyThreadCanGoNext",),
     [(REQUIRES, lambda old: old + "        require len([t for t in threads if not t.done and \"/\" in t.name and t.pc > 0 and t.name != self.name]) == 0\n")]),
    ("the fork also runs a branch's first statement, in the same step", 2, ("OneStatementOrForkPerStep", "AnyThreadCanGoNext", "JoinPassesBeforeAnyGrandchildRuns"),
     [("            self.fork()\n", FUSED_FORK)]),
    # Steps 2b to 6 only: step 2a has nothing after the block, and in step 7
    # the parent has no statement after the block that it could run before
    # its branches without a join.
    ("the parent waits at the fork, as in the wait-by-default design", (2.5, 6), ("AnyThreadCanGoNext", "ParentRunsBeforeItsBranches"),
     [(REQUIRES, lambda old: old + "        require all([t.done for t in threads if t.parent != None and t.parent.name == self.name])\n")]),
    ("a branch is lost at the fork", 2, ("AnyThreadCanGoNext", "EndsAfterEveryStatement"),
     [("        for i in range(len(block)):", "        for i in range(1):")]),
    # Steps 2a and 2b only, for now.
    ("a branch forgets its parent at the fork", (2, 2.5), ("BranchRunsAfterItsParentIsDone",),
     [("program=block[i], parent=self)", "program=block[i], parent=None)")]),
    ("every branch gets the first branch's program", (2, 2.5), ("EndsAfterEveryStatement",),
     [("program=block[i], parent=self)", "program=block[0], parent=self)")]),
    ("a parent that ends stops its branches", (2.5, 6), ("AnyThreadCanGoNext", "DoneExactlyAtTheEnd", "EndsAfterEveryStatement", "BranchRunsAfterItsParentIsDone"),
     [(RUN_END, RUN_END + KILL_DESCENDANTS)]),
    ("a join doesn't wait", 3, ("JoinWaitsForAllDescendants",),
     [(JOIN, "    return True\n")]),
    ("a join holds once any one branch has ended", 3, ("JoinWaitsForAllDescendants",),
     [(JOIN, JOIN.replace("return all(", "return any("))]),
    ("a join never holds", 3, ("Finishes", "AnyThreadCanGoNext"),
     [(JOIN, "    return False\n")]),
    # Steps 5 and 6: step 7 has no nested blocks.
    ("a join waits only for direct children", (5, 6), ("JoinWaitsForAllDescendants", "JoinWaitsForGrandchildren"),
     [(JOIN, "    return all([t.done for t in threads if t.parent != None and t.parent.name == thread.name])\n")]),
    # Step 5 only: join_children is only there.
    ("a join_children also waits for its branches' branches", (5, 5), ("AnyThreadCanGoNext", "JoinPassesBeforeAnyGrandchildRuns"),
     [(JOIN_CHILDREN, "        return all([t.done for t in threads if thread.name in t.ancestors])\n")]),
    ("a require_fail is skipped", 4, ("RequireFailStopsTheThread",),
     [("    if stmt == \"require_fail\":\n        return False\n", "    if stmt == \"require_fail\":\n        return True\n")]),
    ("a require_fail stops every thread of the action", 4, ("AnyThreadCanGoNext", "OthersRunPastAStuckBranch"),
     [(REQUIRES[1:2], lambda old: old + "        require not any([not t.done and t.program[t.pc] == \"require_fail\" for t in threads])\n")]),
    ("a crashed branch blocks its parent's join", 6, ("Finishes", "AnyThreadCanGoNext"),
     [(JOIN, JOIN.replace("[t.done for", "[t.done and t.pc == len(t.program) for"))]),
    ("a parent's crash stops its branches", 6, ("BranchesRunOnAfterParentCrash", "DoneExactlyAtTheEnd", "EndsAfterEveryStatement", "RoleCrashStopsItsThreads"),
     [(CRASH, CRASH + KILL_DESCENDANTS.replace("            ", "        ", 1).replace("\n                ", "\n            ", 1).replace("\n                    ", "\n                ", 1))]),
    ("a crashed thread keeps running", 6, ("CrashedThreadsStayStopped", "OneStatementOrForkPerStep", "DoneExactlyAtTheEnd"),
     [(CRASH, "        crashed.add(self.name)\n")]),
    ("a crash undoes what the crashed thread ran", 6, ("OneStatementOrForkPerStep",),
     [(CRASH, CRASH + "        for entry in [entry for entry in ran if entry.startswith(self.name + \":\")]:\n"
       "            ran.remove(entry)\n")]),
    ("a branch can't crash before its first statement", 6, ("AllBranchesLost",),
     [("    atomic action Crash:\n        require not self.done\n", "    atomic action Crash:\n        require not self.done and (self.parent == None or self.pc > 0)\n")]),
    ("Client crashes in the middle of a call to Server", 7, ("SafeRoleRule",),
     [("        require all([frame_role(t) == \"Client\" for t in threads if not t.done and t.home == \"Client\"])\n",
       "        pass\n")]),
    ("a role crash picks threads by their own role, not the code they run", 7, ("RoleCrashStopsItsThreads",),
     [("if not t.done and frame_role(t) == crashing:", "if not t.done and t.home == crashing:")]),
    ("a Server crash also crashes the caller's parent", 7, ("RoleCrashStopsItsThreads",),
     [("            t.crash()\n",
       "            t.crash()\n"
       "            if crashing == \"Server\" and t.parent != None:\n"
       "                p = t.parent\n"
       "                if not p.done:\n"
       "                    p.crash()\n")]),
    ("a thread in a call to Server isn't seen as on Server", 7, ("SafeRoleRule", "RoleCrashStopsItsThreads", "ServerCrashStopsACaller"),
     [("    return thread.pc > 0 and thread.program[thread.pc - 1] == \"remote\" and thread.program[thread.pc] == \"remote\"\n",
       "    return False\n")]),
    ("a thread is done as soon as it reaches a require_fail", 4, ("DoneExactlyAtTheEnd",),
     [("        if self.pc == len(self.program):\n            self.done = True\n\n    # One thread per branch",
       "        if self.pc == len(self.program) or self.program[self.pc] == \"require_fail\":\n            self.done = True\n\n    # One thread per branch")]),
    # Step 8 only: the action slot.
    ("the slot is freed once main ends", "8", ("OtherWaitsForTheSlot",),
     [("    return set([t.owner for t in threads if not t.done])\n", "    return set([t.owner for t in threads[:1] if not t.done])\n")]),
    ("the slot is freed once only stuck threads are left", "8", ("OtherWaitsForTheSlot",),
     [("    return set([t.owner for t in threads if not t.done])\n",
       "    return set([t.owner for t in threads if not t.done and t.program[t.pc] != \"require_fail\"])\n")]),
    ("a crashed thread keeps holding the slot", "8", ("OtherRunsAfterACrash",),
     [("    require len(running_actions(threads)) < MAX_CONCURRENT_ACTIONS\n",
       "    require len(running_actions(threads)) < MAX_CONCURRENT_ACTIONS and len(crashed) == 0\n")]),
    ("Step isn't fair", 1, ("Finishes",),
     [("atomic fair action Step", "atomic action Step")]),
]


def apply(src, edits, step):
    for old, new in edits:
        olds = old if isinstance(old, tuple) else (old,)
        found = [o for o in olds if src.count(o) == 1]
        if not found:
            return None
        o = found[0]
        if callable(new):
            new = new(o, src) if new.__code__.co_argcount == 2 else new(o)
        src = src.replace(o, new)
    return src


# The properties a run failed on, read from the checker's FAILED report: the
# property on the FAILED line, or for unreached witnesses, the "Invariant N:
# name" lines after it. Empty if the run passed or the checker crashed.
def failed_properties(lines):
    for i, l in enumerate(lines):
        if "FAILED: " not in l:
            continue
        m = re.search(r"Invariant(?: \d+)?:\s+(\w+)", l[l.index("FAILED: "):])
        if m:
            return [m.group(1)]
        names = []
        for nxt in lines[i + 1:]:
            m = re.match(r"Invariant(?: \d+)?:\s+(\w+)", nxt)
            if not m:
                break
            names.append(m.group(1))
        return names
    return []


def main():
    fizz = os.path.abspath(sys.argv[1])
    work = sys.argv[2] if len(sys.argv) > 2 else "/tmp/parallel-mutants"
    only = sys.argv[3:]
    missed = total = 0
    for step, rank, file in SPECS:
        path = os.path.join(HERE, file)
        spec = os.path.basename(path)
        src = open(path).read()
        for n, (name, first, expects, edits) in enumerate(MUTANTS):
            if isinstance(first, str):  # one step, by its label
                applies = step == first
            else:
                first_step, last_step = first if isinstance(first, tuple) else (first, 7)
                applies = first_step <= rank <= last_step
            if not applies or (only and str(n) not in only):
                continue
            mutated = apply(src, edits, step)
            total += 1
            if mutated is None:
                missed += 1
                print(f"NO-EDIT step {step}: {name}")
                continue
            d = os.path.join(work, f"step{step}-{n}")
            os.makedirs(d, exist_ok=True)
            path = os.path.join(d, spec)
            with open(path, "w") as f:
                f.write(mutated)
            out = subprocess.run([fizz, path], capture_output=True, text=True, cwd=d)
            text = out.stdout + out.stderr
            lines = text.splitlines()
            got = "?"
            for i, l in enumerate(lines):
                if "FAILED" in l or "PASSED" in l or "panic:" in l:
                    got = l + (" " + lines[i + 1] if i + 1 < len(lines) else "")
                    break
            # Caught only if the checker reports a property violation and the
            # property it names is one of those expected. A panic, a parse
            # error, or a different property doesn't count.
            failed = failed_properties(lines)
            caught = any([p in expects for p in failed])
            missed += not caught
            print(f"{'caught' if caught else 'MISSED'}  step {step}: {name}  [{got[:140]}]")
    print(f"{total - missed} of {total} caught")
    sys.exit(1 if missed else 0)


if __name__ == "__main__":
    main()
