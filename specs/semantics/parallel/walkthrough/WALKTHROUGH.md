# Parallel under detach by default, step by step

This walkthrough builds a FizzBee spec of parallel: under the detach-by-default design, one rule per step. The spec doesn’t model a distributed system. It models the checker running one action that holds a parallel block. Each thread is an instance of a role, Thread, with its own Step action that runs one statement. The properties state each rule plainly.

The rules it pins down:

- Each branch is a thread of its own, so branches interleave at every yield. (Step 1)
- parallel: forks and the parent runs on. Nothing waits for the branches unless the parent says so. (Step 2)
- The parent waits with require not threads.descendants(), which holds once everything it forked, at any depth, has ended. (Step 3)
- A require in a branch blocks only that branch. (Step 4)
- A block inside a branch follows the same rules, one level down. require not threads.children() waits only for the thread’s own branches. (Step 5)
- A thread can crash at any yield. Only that thread stops, its branches run on, and a crashed branch counts as ended. (Step 6)
- A role crash stops every thread running that role’s code, and the safe-role rule is unchanged. (Step 7)
- An action holds its concurrency slot until every one of its threads has ended or crashed. (Step 8)

Each rule is checked only from the step named beside it. Until then it is a plan, not a result.

A program is a tuple of statements. A tuple inside it is a parallel block: a tuple of branches, each a program of its own. As in the enabledness spec, a statement is only its kind. atomic\_step stands for anything that runs as one step: a simple statement like x = 1, or a whole atomic: block. Each step is a runnable file in this directory, 01-each-branch-is-a-thread.fizz to 08-action-slot.fizz. See README.md for how to run them and the seeded bugs.

Each step checks a small model, not every program. Through step 2, a block has exactly two branches of one or two statements each, with at most one statement before it and one after. One branch, three or more, an empty branch, two blocks in one program, nesting and blocking aren’t covered until later steps add them, and some never are.

## Step 1: each branch is a thread

In 0.x, a branch that had started ran to its end before another branch could start. Take this action:

```python
action Both:
    parallel:
        serial:
            a = 1
            a = 2
        serial:
            b = 1
            b = 2
```

0.x reaches a == 2, b == 1 and a == 1, b == 0, but never a == 1, b == 1, where both branches are part way. 2.0 reaches it, because each branch is a thread and any thread can take the next step. I ran both checkers on it (tests/specs/parallel-interleave): 0.x fails the exists assertion for that state, and 2.0 passes.

The first model has only the branches, and no parent yet. A thread is an instance of the role Thread. It is created with a name and a program, the statements of its branch, and pc is the index of the next statement it will run. Init picks every pair of branches of one or two statements and makes a thread of each:

```python
BRANCHES = [("atomic_step",), ("atomic_step", "atomic_step")]
# A pair and its mirror image behave the same, so each pair is listed once.
SHAPES = list(itertools.combinations_with_replacement(BRANCHES, 2))

role Thread:
    action Init:
        self.pc = 0        # index of the next statement to run
        self.done = False

action Init:
    locals:  # kept out of the state
        shape = oneof SHAPES
    ran = []   # every statement that ran, in order, as "thread:s<index>"
    threads = []
    for i in range(len(shape)):
        threads.append(Thread(name="main/" + str(i), program=shape[i]))
```

That gives three shapes. Here are two of them, each with an action it stands for. Every atomic\_step is one step, here a simple statement.

The shape ((“atomic\_step”,), (“atomic\_step”, “atomic\_step”)), one statement against two:

```python
action Both:
    parallel:
        a = 1
        serial:
            b = 1
            b = 2
```

The shape ((“atomic\_step”, “atomic\_step”), (“atomic\_step”, “atomic\_step”)), two statements in each branch:

```python
action Both:
    parallel:
        serial:
            a = 1
            a = 2
        serial:
            b = 1
            b = 2
```

The third shape is ((“atomic\_step”,), (“atomic\_step”,)), which is parallel: over a = 1 and b = 1. The first example with its branches swapped isn’t listed: it behaves the same, with main/0 and main/1 trading places. itertools.product(BRANCHES, repeat=2) would list it too.

Take the second one. Its first branch is the thread main/0 and its second is main/1. The model starts just after the fork, with both branches at pc 0 and nothing run. Below, → marks where each pc points:

```
Init                       ran = []
  main/0  pc=0  → a = 1
                  a = 2
  main/1  pc=0  → b = 1
                  b = 2

main/1 steps               ran = ["main/1:s0"]
  main/0  pc=0  → a = 1
                  a = 2
  main/1  pc=1    b = 1
                → b = 2

main/0 steps               ran = ["main/1:s0", "main/0:s0"]
  main/0  pc=1    a = 1
                → a = 2
  main/1  pc=1    b = 1
                → b = 2

main/1 steps               ran = ["main/1:s0", "main/0:s0", "main/1:s1"]
  main/0  pc=1    a = 1
                → a = 2
  main/1  done
```

The third state is the one 0.x never reaches: both branches part way.

ran is the history the properties read. Each entry is a thread name, a colon, then s and the index of the statement it ran. So “main/1:s0” is main/1’s first statement, b = 1. The name is a path: main/1 is main’s branch 1, and a branch of it would be main/1/0. Each thread has its own Step. It runs the thread’s next statement, and a thread that has run its last statement is done. Any thread that isn’t done can take the next step:

```python
    atomic fair action Step:
        require not self.done
        ran.append(self.name + ":s" + str(self.pc))
        self.pc += 1
        if self.pc == len(self.program):
            self.done = True
```

The property is the rule in one sentence. next\_states() gives every state one step away, so the property can ask which statements those steps ran:

```python
always assertion AnyThreadCanGoNext:
    # Every running thread can run its next statement as the next step.
    next_ran = []
    for n in next_states():
        next_ran += n.state.ran[len(ran):]
    return all([t.name + ":s" + str(t.pc) in next_ran for t in threads if not t.done])

eventually always assertion Finishes:
    return all([t.done for t in threads])
```

PASSED, 33 states. The model is still trivially right. Two seeded bugs show the properties have teeth:

| Break | Caught by |
| --- | --- |
| 0.x: only the branch that has started may step until it ends | AnyThreadCanGoNext |
| Step isn’t fair, so a run can stop part way | Finishes |

## Step 2a: the parent forks

**What the checker does.** Take an action with a statement before the block and nothing after it:

```python
action Both:
    x = 1
    parallel:
        a = 1
        b = 1
```

These are the states it reaches:

```
state 0  x=0 a=0 b=0   main at x = 1
   |  main runs x = 1
   v
state 1  x=1 a=0 b=0   main at the parallel: line, the only thread
   |  main forks
   v
state 2  x=1 a=0 b=0   main done, main/0 at a = 1, main/1 at b = 1
   |  main/0 runs a = 1        |  main/1 runs b = 1
   v                           v
state 3  x=1 a=1 b=0        state 4  x=1 a=0 b=1
   |  main/1 runs b = 1        |  main/0 runs a = 1
   v                           v
state 5  x=1 a=1 b=1   every thread done
```

Two things to see in it:

1. The fork is a step of its own. When main is scheduled at the parallel: line, it creates both branches and moves past the block, and runs no statement. State 2 is the result: the branches exist and nothing in them has run. After that, any thread may take the next step.
2. The parent is done once it has forked. Nothing follows the block, so main has nothing left to run, and its branches run on without it, from state 2 on.

State 2 looks like it changes nothing, but another thread can see it. In step 5, a branch that ends with a block is done as soon as it forks, and its parent’s join, which counts only direct children, can pass before any grandchild has run. A fork that also ran a branch’s first statement in the same step would never reach that.

**How the spec models it.** The parent is a thread too, main, and every thread now has a parent: the thread that forked it, or None for main. main’s program holds the whole block as one entry, a tuple of the branch programs. Init starts only main, with or without a statement before the block:

```python
# A statement that is a tuple is a parallel block: a tuple of branches.
def is_parallel_block(stmt):
    return type(stmt) == "tuple"

action Init:
    locals:  # choices that program records, kept out of the state
        shape = oneof SHAPES
        before = oneof [(), ("atomic_step",)]
    program = before + (shape,)
    ran = []   # every statement that ran, in order, as "thread:s<index>"
    threads = [Thread(name="main", program=program, parent=None)]
```

In these terms, state 1 is main at pc 1, the block. State 2 is main done, and main/0 and main/1 at pc 0.

Step now calls go. At a parallel block, go forks. Anywhere else, the thread runs its next statement, as in step 1:

```python
    atomic fair action Step:
        require can_run(self)     # not self.done, for now
        self.go()

    # Runs the thread's next statement, or forks if that is a parallel block.
    atomic func go():
        if is_parallel_block(self.program[self.pc]):
            self.fork()
        else:
            self.run()            # step 1's Step body

    # One thread per branch, each at its first statement. The parent moves
    # past the block, and is done if nothing follows it.
    atomic func fork():
        block = self.program[self.pc]
        branches = []
        for i in range(len(block)):
            branches.append(Thread(name=self.name + "/" + str(i), program=block[i], parent=self))
        threads.extend(branches)
        self.pc += 1
        if self.pc == len(self.program):
            self.done = True
        return branches
```

**The properties.** AnyThreadCanGoNext now covers the fork too. A thread at a block can take its next step if some next state holds its branches. Any other thread must be able to run its next statement:

```python
def next_statements(t):
    # What thread t runs next. At a parallel block, that is the fork, which
    # runs no statement.
    if is_parallel_block(t.program[t.pc]):
        return []
    return [t.name + ":s" + str(t.pc)]

always assertion AnyThreadCanGoNext:
    # Every running thread can take its next step (at a parallel block, the
    # fork).
    next_ran = []
    next_threads = []
    for n in next_states():
        next_ran += n.state.ran[len(ran):]
        next_threads += [x.name for x in n.state.threads]
    for t in threads:
        if t.done:
            continue
        if is_parallel_block(t.program[t.pc]) and t.name + "/0" not in next_threads:
            return False
        if any([s not in next_ran for s in next_statements(t)]):
            return False
    return True
```

Point 1 says a step either runs exactly one statement, or forks and runs none:

```python
transition assertion OneStatementOrForkPerStep(before, after):
    # Threads are never removed, even once done, so a fork always grows
    # the list.
    if len(after.threads) > len(before.threads):
        return after.ran == before.ran
    return len(after.ran) == len(before.ran) + 1
```

The fork must not lose a statement or run one twice. all\_statements(program) lists every statement as thread:s\<index>, the way ran names them:

```python
# Every statement of the program, as "thread:s<index>", nested blocks
# included. A block itself isn't a statement: its branches' statements are.
atomic func all_statements(name, body):
    result = []
    for i in range(len(body)):
        if is_parallel_block(body[i]):
            for b in range(len(body[i])):
                sub = all_statements(name + "/" + str(b), body[i][b])
                result.extend(sub)
        else:
            result.append(name + ":s" + str(i))
    return result

always assertion EachStatementRunsOnce:
    return len(set(ran)) == len(ran)

always assertion EndsAfterEveryStatement:
    # Once every thread is done, every statement has run.
    if not all([t.done for t in threads]):
        return True
    expected = all_statements("main", program)
    return sorted(ran) == sorted(expected)
```

all\_statements is a func rather than a def because a func may call itself. Its result goes into a local first, as with any func call.

For x = 1 then parallel: a = 1, b = 1, all\_statements gives main:s0, main/0:s0 and main/1:s0. main:s1, the block, isn’t in the list.

Point 2 is a state that must be reachable:

```python
exists assertion BranchRunsAfterItsParentIsDone:
    return any([not t.done and t.parent != None and t.parent.done for t in threads])
```

PASSED, 75 states: step 1’s shapes, each with or without x = 1, each gaining its forked state. Each break below is caught:

| Break | First property to fail |
| --- | --- |
| 0.x: a branch that started runs to its end first | AnyThreadCanGoNext |
| The fork also runs a branch’s first statement, in the same step | OneStatementOrForkPerStep. In step 5, JoinPassesBeforeAnyGrandchildRuns fails too, with OneStatementOrForkPerStep removed. |
| A branch is lost at the fork | EndsAfterEveryStatement |
| A branch forgets its parent at the fork | BranchRunsAfterItsParentIsDone |
| Every branch gets the first branch’s program | EndsAfterEveryStatement |
| Step isn’t fair | Finishes |

No property checks the fork’s fields directly. That would restate fork() line by line, and these three fork bugs are caught by what the user can observe: which statements ran, and which states are reachable.

The checker stops at the first property that fails, so a break can break more than the one listed.

## Step 2b: the parent runs on beside its branches

Now a statement may also follow the block:

```python
action Both:
    x = 1
    parallel:
        a = 1
        b = 1
    y = 1
```

Nothing waits for the branches. After main forks, main is at y = 1 and both branches are at their first statement, and any of the three may run next:

```
state 2  x=1 a=0 b=0 y=0   main at y = 1, main/0 at a = 1, main/1 at b = 1
   |  main/0 runs a = 1  |  main/1 runs b = 1  |  main runs y = 1
   v                     v                     v
state 3  a=1          state 4  b=1          state 5  y=1
                                                     main done,
                                                     both branches at pc 0
```

From each of these, the two statements left run in either order, and every run ends with x, a, b and y all 1. State 5 is the new one: main has run on and is done before any branch has run.

The model changes in one place. Init may add a statement after the block:

```python
    locals:  # choices that program records, kept out of the state
        shape = oneof SHAPES
        before = oneof [(), ("atomic_step",)]
        after = oneof [(), ("atomic_step",)]
    program = before + (shape,) + after
```

The fork and Step need no change. Once main has forked, it is a running thread like any other, so AnyThreadCanGoNext already asks that it can run y = 1 next. State 5 must be reachable:

```python
# Where main's parallel block sits in its program.
def block_index(program):
    return [i for i in range(len(program)) if is_parallel_block(program[i])][0]

exists assertion ParentRunsBeforeItsBranches:
    return "main:s" + str(block_index(program) + 1) in ran and not any([entry.startswith("main/") for entry in ran])
```

PASSED, 366 states. Step 2a’s breaks are still caught, and so are these:

| Break | First property to fail |
| --- | --- |
| The parent waits for its branches at the fork, as in the wait-by-default design | AnyThreadCanGoNext |
| A parent that ends stops its branches | EndsAfterEveryStatement, when the bug marks the branches done. When it leaves them stuck instead, AnyThreadCanGoNext fails first, and Finishes fails without it. |

## Step 3: the parent waits only when it says so

**What the checker does.** The parent can now wait for its branches, with a require:

```python
action Both:
    parallel:
        a = 1
        b = 1
    require not threads.descendants()
    y = 1
```

threads.descendants() lists every running thread in the subtrees this thread forked, at any depth, even after a thread in between has ended. The require holds once that list is empty. threads.children() lists only the direct children, and step 5 is where the two differ. Here, with no nesting, they are the same. A require doesn’t yield. It guards the statement after it, so passing it and running y = 1 are one step. These are the states:

```
state 0  a=0 b=0 y=0   main at the parallel: line
   |  main forks
   v
state 1  a=0 b=0 y=0   main at the require, blocked; main/0 at a = 1, main/1 at b = 1
   |  main/0 runs a = 1        |  main/1 runs b = 1
   v                           v
state 2  a=1                state 3  b=1          main still blocked
   |  main/1 runs b = 1        |  main/0 runs a = 1
   v                           v
state 4  a=1 b=1 y=0   both branches done; the require now holds
   |  main passes the require and runs y = 1
   v
state 5  a=1 b=1 y=1   every thread done
```

In states 1 to 3, main can’t go, but the branches can, in any order. Waiting blocks only the thread that waits. Without the require, this is step 2b, and main may run y = 1 first.

**How the spec models it.** The spec writes the require as the statement “join”. Init may now put a join before the statement after the block:

```python
    locals:  # choices that program records, kept out of the state
        shape = oneof SHAPES
        before = oneof [(), ("atomic_step",)]
        after = oneof [(), ("atomic_step",), ("join", "atomic_step"), ("join",)]
    program = before + (shape,) + after
```

The last choice ends main with the join. While it fails, main stays there. Once it holds, main ends.

Each thread now carries its ancestors, the names of every thread above it, copied from its parent at the fork. In this model, ended threads stay in the list, so following parent pointers would also work. The ancestor list makes the ancestry explicit and keeps it working even if ended threads’ records are dropped, as the engine may do. The fork passes `ancestors=self.ancestors + [self.name]`, and main starts with none. can\_run is where the join waits:

```python
def can_run(thread, threads):
    # The thread is running, and if it is at a join, nothing it forked is
    # still running.
    if thread.done:
        return False
    if thread.program[thread.pc] != "join":
        return True
    return all([t.done for t in threads if thread.name in t.ancestors])
```

A join is a guard, not a step. When a thread at a join goes, it moves past the join and runs, or forks, what follows, in the same step. ran never records the join:

```python
# A join is a require. It has no step of its own: passing it and running
# the statement after it are one step. A join at the end ends the thread.
def is_guard(stmt):
    return stmt == "join"

    atomic func go():
        if is_guard(self.program[self.pc]):
            self.pc += 1
            if self.pc == len(self.program):
                # A require at the end: once it holds, the thread ends.
                self.done = True
                return
        if is_parallel_block(self.program[self.pc]):
            self.fork()
        else:
            self.run()
```

**The properties.** The join rule is a transition property. Whenever a thread moves past a join, nothing it forked was running just before:

```python
# The running threads in the subtrees a thread forked, at any depth, found
# by name, not by the ancestors field.
def running_descendants(name, threads):
    return [t.name for t in threads if not t.done and t.name.startswith(name + "/")]

transition assertion JoinWaitsForAllDescendants(before, after):
    for t in before.threads:
        if t.done or t.program[t.pc] != "join":
            continue
        now = [x for x in after.threads if x.name == t.name][0]
        if now.pc != t.pc and running_descendants(t.name, before.threads):
            return False
    return True
```

running\_descendants finds the subtree by name, from the program’s structure, rather than by the ancestors field that can\_run reads. So the property doesn’t check the model against itself.

For AnyThreadCanGoNext, what a thread at a join runs next is the statement after it, and a thread at a join with anything still running below it is skipped, since it is meant to wait. Every other thread, the branches included, must still be able to go:

```python
# Where thread t runs next: a join shares its step with the statement after it.
def next_index(t):
    if is_guard(t.program[t.pc]):
        return t.pc + 1
    return t.pc

    for t in threads:
        if t.done or (t.program[t.pc] == "join" and running_descendants(t.name, threads)):
            continue
        ...   # as in step 2b, with next_index(t) in place of t.pc
```

all\_statements leaves the join out, since it is never in ran. OneStatementOrForkPerStep now allows one more kind of step: a thread ending at a join that is its last statement, which runs nothing. AnyThreadCanGoNext expects such a thread to be able to end once its join holds. Finishes now also says that a join eventually holds.

PASSED, 560 states. The earlier breaks are still caught, and so are these:

| Break | First property to fail |
| --- | --- |
| A join doesn’t wait | JoinWaitsForAllDescendants |
| A join holds once any one branch has ended | JoinWaitsForAllDescendants |
| A join never holds | AnyThreadCanGoNext |

A join that waits only for direct children isn’t a break here, since nothing is nested. Step 5 catches it.

## Step 4: a require in a branch blocks only that branch

**What the checker does.** A branch can hold a require too:

```python
action Both:
    parallel:
        serial:
            require b == 1
            a = 1
        b = 1
```

Whether the require holds depends on the interleaving, and each interleaving is its own run, as in the [enabledness walkthrough](../../enabledness/walkthrough/README.md):

- main/1 runs b = 1 first. Then main/0’s require holds, and main/0 runs a = 1 in the same step.
- main/0 goes first. Its require fails, and main/0 is disabled there. Nothing ever runs in main/0 after that, while main/1 still runs b = 1.

So from main/0’s side there are only two cases: a require that holds, which is part of the next statement’s step, and a require that fails, which ends that thread for good. main/1 and main run on either way. A require blocks only its own thread.

**How the spec models it.** A require that holds is just part of an atomic\_step, so the model needs only the failing case. “require\_fail” is a require that fails, and nothing after it matters, so the branch’s program stops there. The thread is not done: it stays stuck at the require\_fail. The first branch may stop before or after its first statement:

```python
FIRST_BRANCHES = [("atomic_step",), ("atomic_step", "atomic_step"), ("require_fail",), ("atomic_step", "require_fail")]
SECOND_BRANCHES = [("atomic_step",), ("atomic_step", "atomic_step")]

    locals:
        shape = oneof itertools.product(FIRST_BRANCHES, SECOND_BRANCHES)
        ...
```

In can\_run, a thread at a require\_fail can never go:

```python
    if stmt == "require_fail":
        return False
```

**The properties.** Three things change. First, a transition property states that a require\_fail ends its thread:

```python
transition assertion RequireFailStopsTheThread(before, after):
    # Nothing ever runs in a thread after a require_fail.
    for t in before.threads:
        if t.done or t.program[t.pc] != "require_fail":
            continue
        now = [x for x in after.threads if x.name == t.name][0]
        if now.pc != t.pc or any([e.startswith(t.name + ":") for e in after.ran[len(before.ran):]]):
            return False
    return True
```

Second, AnyThreadCanGoNext skips a thread at a require\_fail, and every other thread must still be able to go. That is the “blocks only that branch” rule. A witness shows it, with main running on past a stuck branch:

```python
exists assertion OthersRunPastAStuckBranch:
    k = block_index(program) + 1
    stuck = [t for t in threads if not t.done and t.program[t.pc] == "require_fail"]
    return len(stuck) > 0 and k < len(program) and program[k] == "atomic_step" and "main:s" + str(k) in ran
```

Third, Finishes can no longer ask every thread to end. A thread at a require\_fail never does, and neither does a join that waits on one. stuck\_forever says which threads those are, recursively, so a join waiting on a join waiting on a require\_fail counts too. This works only because require\_fail is false in every trace of this model. It isn’t a general test for a require that might hold later:

```python
atomic func stuck_forever(t, threads):
    stmt = t.program[t.pc]
    if stmt == "require_fail":
        return True
    if stmt != "join" and stmt != "join_children":
        return False
    for x in threads:
        if x.done or not x.name.startswith(t.name + "/"):
            continue
        if stmt == "join_children" and "/" in x.name[len(t.name) + 1:]:
            continue
        below = stuck_forever(x, threads)
        if below:
            return True
    return False

eventually always assertion Finishes:
    # Every run ends, except for threads stuck forever.
    for t in threads:
        if t.done:
            continue
        stuck = stuck_forever(t, threads)
        if not stuck:
            return False
    return True
```

Last, a stuck thread must not pass for a finished one. DoneExactlyAtTheEnd, checked from step 2a on, says a thread is done exactly when it has passed its last statement (from step 6, or crashed). Both directions matter: done but not at the end, and at the end but not done:

```python
always assertion DoneExactlyAtTheEnd:
    return all([t.done == (t.pc == len(t.program)) for t in threads])
```

Without it, a model that marks a thread done in the step that brings it to a require\_fail passed step 4.

PASSED, 1,000 states. The earlier breaks are still caught, and so are these:

| Break | First property to fail |
| --- | --- |
| A require\_fail is skipped | RequireFailStopsTheThread |
| A require\_fail stops every thread of the action | AnyThreadCanGoNext |
| A thread is done as soon as it reaches a require\_fail | DoneExactlyAtTheEnd |

## Step 5: a block inside a branch

**What the checker does.** A branch can fork too, and this is where waiting for children and waiting for descendants first differ. Take the replica example:

```python
action Write:
    parallel:
        serial:
            primary = value             # main/0
            parallel:                   # main/0 forks and is done
                replica1 = value        # main/0/0
                replica2 = value        # main/0/1
        log = value                     # main/1
    require not threads.descendants()
    acked = True
```

main/0 writes primary, forks the two replica writes and is done. With descendants(), main’s require still waits for both replicas, so acked = True runs only after every write. With `require not threads.children()` instead, the require counts only main/0 and main/1. Once both are done, it holds, and acked = True can run while replica1 and replica2 are still 0.

The rules are the same one level down. main/0’s block forks with a step of its own, its branches interleave with every other thread, and main/0 may wait for them itself.

**How the spec models it.** The first branch may now hold a block, with or without a join of its own after it. main may end with either kind of join:

```python
INNER = (("atomic_step",), ("atomic_step",))
FIRST_BRANCHES = [("atomic_step",), ("atomic_step", "atomic_step"), ("atomic_step", "require_fail"),
                  ("atomic_step", INNER), ("atomic_step", INNER, "join", "atomic_step"),
                  ("atomic_step", INNER, "join_children", "atomic_step")]

        after = oneof [(), ("atomic_step",), ("join", "atomic_step"), ("join_children", "atomic_step")]
```

The last branch shape forks and uses join\_children itself, so the rule is checked on a nested thread too, not only on main.

“join\_children” stands for `require not threads.children()`. It’s a guard like join, and can\_run checks direct children through the parent field:

```python
    if stmt == "join_children":
        return all([t.done for t in threads if t.parent != None and t.parent.name == thread.name])
```

Nothing else in the model changes. fork, go and the ancestor list already work at any depth.

**The properties.** join\_children gets its own transition property, with the direct children found by name:

```python
def running_children(name, threads):
    return [t.name for t in threads if not t.done and t.name.startswith(name + "/") and "/" not in t.name[len(name) + 1:]]

transition assertion JoinChildrenWaitsForEveryBranch(before, after):
    for t in before.threads:
        if t.done or t.program[t.pc] != "join_children":
            continue
        now = [x for x in after.threads if x.name == t.name][0]
        if now.pc != t.pc and running_children(t.name, before.threads):
            return False
    return True
```

AnyThreadCanGoNext skips a thread at a join\_children only while a direct child runs. Two witnesses show the two joins really differ:

```python
exists assertion JoinWaitsForGrandchildren:
    # main/0 forked an inner block and has ended, and main's join still
    # waits, because a grandchild is running.
    main = threads[0]
    return (not main.done and main.program[main.pc] == "join"
            and any([t.name == "main/0" and t.done for t in threads])
            and len(running_descendants("main/0", threads)) > 0)

exists assertion JoinPassesBeforeAnyGrandchildRuns:
    # main passes its join_children before either of main/0's branches has run.
    j = block_index(program) + 1
    return (j < len(program) and program[j] == "join_children" and "main:s" + str(j + 1) in ran
            and len([t for t in threads if t.name.startswith("main/0/")]) > 0
            and not any([e.startswith("main/0/") for e in ran]))
```

The second witness also needs the fork to be a step of its own. A fork that ran a branch’s first statement in the same step would never leave main/0 done with both of its branches unstarted.

PASSED, 8,398 states. The earlier breaks are still caught, and so are these:

| Break | First property to fail |
| --- | --- |
| A join waits only for direct children | JoinWaitsForAllDescendants |
| A join\_children also waits for its branches’ branches | AnyThreadCanGoNext |
| The fork also runs a branch’s first statement (from step 2a) | OneStatementOrForkPerStep, and JoinPassesBeforeAnyGrandchildRuns without it |

## Step 6: a thread crashes

**What the checker does.** With crash on yield, a thread can stop at any yield point, that is, between any two of its steps. Take:

```python
action Both:
    parallel:
        a = 1
        b = 1
    require not threads.descendants()
    c = 1
```

Any running thread may crash between steps, and only that thread stops:

- **A branch part way.** Whatever it ran stays. Nothing is undone.
- **A branch before its first statement.** main/0 crashes right after the fork, so a = 1 never runs. This is a lost branch.
- **The parent at the join, or anywhere else.** Its branches are detached, so they run on.

A crashed branch counts as ended. So the join doesn’t wait for it: if main/0 is lost, main passes the join once main/1 ends, and c = 1 runs with a never set.

**How the spec models it.** Step 6 is step 5 with one more action on each thread, and back to join only (step 5 already covered join\_children). Crash is a step of its own. It marks the thread done and adds its name to a crashed set, and it touches nothing else:

```python
    # Crash on yield of this thread. Nothing it ran is undone, and nothing
    # else stops.
    atomic action Crash:
        require not self.done
        self.crash()

    atomic func crash():
        crashed.add(self.name)
        self.done = True
```

can\_run doesn’t change. A join waits for running descendants, and a crashed one isn’t running.

**The properties.** A crash runs nothing and undoes nothing, so OneStatementOrForkPerStep gets one more case:

```python
    if len(after.crashed) > len(before.crashed):
        return after.ran == before.ran
```

Nothing runs in a thread after it crashes:

```python
transition assertion CrashedThreadsStayStopped(before, after):
    return all([entry.split(":")[0] not in before.crashed for entry in after.ran[len(before.ran):]])
```

EndsAfterEveryStatement can no longer compare ran with the whole program, since a crash cuts a thread short. It checks each thread that didn’t crash instead: every statement ran, and every block forked. A crashed thread’s branches are threads of their own, so they are checked too:

```python
always assertion EndsAfterEveryStatement:
    if not all([t.done for t in threads]):
        return True
    names = [t.name for t in threads]
    for t in threads:
        if t.name in crashed:
            continue
        for i in range(len(t.program)):
            if is_parallel_block(t.program[i]):
                if any([t.name + "/" + str(b) not in names for b in range(len(t.program[i]))]):
                    return False
            elif not is_guard(t.program[i]) and t.program[i] != "require_fail" and t.name + ":s" + str(i) not in ran:
                return False
    return True
```

Two witnesses show the cases from the example. Every branch can be lost while main still passes its join, and branches run on after main crashes:

```python
exists assertion AllBranchesLost:
    lost = [t for t in threads if t.parent != None and t.parent.name == "main"]
    join = block_index(program) + 1
    if join >= len(program) or program[join] != "join":
        return False
    return "main:s" + str(join + 1) in ran and all([t.name in crashed and t.pc == 0 for t in lost])

exists assertion BranchesRunOnAfterParentCrash:
    return "main" in crashed and any([not t.done for t in threads])
```

Finishes needs no change, since a crashed thread is done. DoneExactlyAtTheEnd gets the crash exception:

```python
always assertion DoneExactlyAtTheEnd:
    return all([t.done == (t.pc == len(t.program) or t.name in crashed) for t in threads])
```

PASSED, 16,898 states. The earlier breaks are still caught, and so are these:

| Break | First property to fail |
| --- | --- |
| A crashed branch blocks its parent’s join | AnyThreadCanGoNext |
| A parent’s crash stops its branches | EndsAfterEveryStatement |
| A crashed thread keeps running | OneStatementOrForkPerStep |
| A crash undoes what the crashed thread ran | OneStatementOrForkPerStep |
| A branch can’t crash before its first statement | AllBranchesLost (never reached) |

## Step 7: a role crashes

**What the checker does.** Step 6 crashed one thread at a time. A role crash stops every thread running in that role’s code at once. It also resets the role’s ephemeral state to its Init values, but this spec models no role state, so that part doesn’t show here. Take:

```python
role Client:
    action Both:
        parallel:
            self.a = 1
            server.Write()
        require not threads.descendants()
        self.c = 1
```

The action’s threads belong to Client. While main/1 is inside server.Write(), though, it is running Server’s code. So a role crash picks threads by the code they are running, not by the role that owns them:

- **Server crashes while main/1 is in the call.** main/1 crashes. main and main/0 run on, and main passes the join as in step 6.
- **Client crashes.** Every thread running Client’s code crashes. The safe-role rule, unchanged from 0.x, means this can’t happen while a thread is in the middle of a call to Server. So a thread in a call never loses its caller part way through.

**How the spec models it.** “remote” is a statement that runs on Server, and two in a row make one call, so between them the thread is in Server’s code. Each thread gets a home, the role whose action it runs, and branches inherit it at the fork. frame\_role says which role’s code a thread is running:

```python
def in_a_call(thread):
    return thread.pc > 0 and thread.program[thread.pc - 1] == "remote" and thread.program[thread.pc] == "remote"

def frame_role(thread):
    return "Server" if in_a_call(thread) else thread.home
```

RoleCrash is a top-level action. It crashes each running thread whose frame is on that role, using the same crash() as step 6:

```python
atomic action RoleCrash:
    crashing = oneof ["Client", "Server"]
    require crashing not in crashed_roles
    if crashing == "Client":
        # The safe-role rule: Client doesn't crash while one of its threads
        # is in the middle of a call to Server.
        require all([frame_role(t) == "Client" for t in threads if not t.done and t.home == "Client"])
    crashed_roles.add(crashing)
    for t in threads:
        if not t.done and frame_role(t) == crashing:
            t.crash()
```

The shapes are smaller than in step 6. Each shape now has many more crash points, and step 6 already checks nested crashes, so there is no nesting, and after the block there is either nothing or a join:

```python
FIRST_BRANCHES = [("atomic_step",), ("atomic_step", "require_fail")]
SECOND_BRANCHES = [("atomic_step",), ("remote", "remote", "atomic_step")]

        after = oneof [(), ("join", "atomic_step")]
```

**The properties.** Three new ones. They need to know which threads are in a call. They must not use the model’s in\_a\_call, though, or a bug there would go unseen. So mid\_call works it out from ran: the thread ran the call’s first remote and not its second.

```python
def mid_call(t, ran):
    p = t.program
    return any([p[i] == "remote" and p[i + 1] == "remote" and t.name + ":s" + str(i) in ran and t.name + ":s" + str(i + 1) not in ran for i in range(len(p) - 1)])
```

A role crash stops exactly the threads running on that role:

```python
transition assertion RoleCrashStopsItsThreads(before, after):
    crashing = [r for r in after.crashed_roles if r not in before.crashed_roles]
    if len(crashing) == 0:
        return True
    newly = sorted([name for name in after.crashed if name not in before.crashed])
    running = sorted([t.name for t in before.threads if not t.done and ("Server" if mid_call(t, before.ran) else t.home) == crashing[0]])
    return newly == running
```

The safe-role rule holds:

```python
transition assertion SafeRoleRule(before, after):
    if "Client" in before.crashed_roles or "Client" not in after.crashed_roles:
        return True
    return not any([mid_call(t, before.ran) for t in before.threads if not t.done])
```

And a witness shows that a Server crash really does take a thread in a call:

```python
exists assertion ServerCrashStopsACaller:
    return "Server" in crashed_roles and any([t.name in crashed and mid_call(t, ran) for t in threads])
```

OneStatementOrForkPerStep treats a role crash like a thread crash: it runs nothing. Everything else is the same as step 6, except for one witness. OthersRunPastAStuckBranch is left out, because no shape here has a plain statement after the block.

PASSED, 1,952 states. The earlier breaks are still caught, and so are these:

| Break | First property to fail |
| --- | --- |
| Client crashes in the middle of a call to Server | SafeRoleRule |
| A role crash picks threads by their own role, not the code they run | RoleCrashStopsItsThreads |
| A Server crash also crashes the caller’s parent | RoleCrashStopsItsThreads |
| in\_a\_call never sees a call, so a thread in a call isn’t on Server | RoleCrashStopsItsThreads |

**A note on the safe-role rule.** This is independent of the parallel design. The rule, and this gap, are the same in 0.x for any thread in a call, with or without a parallel block. What this design changes is which threads a role crash takes, not when one can happen. For the calling thread, a Client crash in the middle of a call ends the same way as one right after the call returns. Server’s work is done, and nothing after the call runs. So putting off the crash loses nothing for that thread. What it may leave out is a restarted Client, with its ephemeral state back at its Init values, doing new work while Server is still on the old call. A retry racing the original request is one example. Under the rule, new Client work that overlaps the old call always sees Client’s state from before the crash. This may be covered in another form, and it matters only when the reset state changes what the new work does.

## Step 8: the action holds its slot until every thread ends

**What the checker does.** With `max_concurrent_actions: 1`, a running action holds the only slot. As in a serial action, it frees the slot only once every one of its threads has ended or crashed. Under detach, main can end while its branches still run, so main ending is not enough:

```python
action Both:
    parallel:
        a = 1
        b = 1
    c = 1

action Other:
    d = 1
```

Other can start only after main has run c = 1 and both branches have ended or crashed.

A require\_fail needs no special case. A trace that schedules it ends there, so no trace that schedules a require\_fail frees the slot. A branch whose next statement is a require\_fail can still crash at the yield before it, and then its share of the slot is freed. So Other runs only in traces where every branch got past its requires, or crashed before one was scheduled.

**How the spec models it.** Step 8 is step 6 plus a second action, Other. The rule is stated for any limit. An action is running while any of its threads hasn’t ended or crashed, and a new action starts only while fewer than MAX\_CONCURRENT\_ACTIONS are running. Each thread carries the action it belongs to (owner), and its branches inherit it at the fork. The runs use a limit of 1, so Other waits for the whole parallel action. A higher limit is judged by the same rule. Other is atomic, so it holds a slot only for its own step, and it runs one statement, once:

```python
MAX_CONCURRENT_ACTIONS = 1

def running_actions(threads):
    return set([t.owner for t in threads if not t.done])

atomic action Other:
    require "other:s0" not in ran
    require len(running_actions(threads)) < MAX_CONCURRENT_ACTIONS
    ran.append("other:s0")
```

**The properties.** OtherWaitsForTheSlot checks the rule. It counts running actions from pc and crashed, not done, so it doesn’t share running\_actions, and DoneExactlyAtTheEnd ties the two together:

```python
transition assertion OtherWaitsForTheSlot(before, after):
    if "other:s0" in before.ran or "other:s0" not in after.ran:
        return True
    running = set([t.owner for t in before.threads if t.pc < len(t.program) and t.name not in before.crashed])
    return len(running) < MAX_CONCURRENT_ACTIONS
```

Two witnesses show the slot is freed at all, including after a crash:

```python
exists assertion OtherRunsAfterTheAction:
    return "other:s0" in ran

exists assertion OtherRunsAfterACrash:
    return "other:s0" in ran and len(crashed) > 0
```

PASSED, 22,954 states. All of step 6’s breaks are still caught, and so are these:

| Break | First property to fail |
| --- | --- |
| The slot is freed once main ends | OtherWaitsForTheSlot |
| The slot is freed once only stuck threads are left | OtherWaitsForTheSlot |
| A crashed thread keeps holding the slot | OtherRunsAfterACrash (never reached) |

## All properties

The last column says whether a property checks the model from outside, or repeats the model’s own code. A property that repeats the code can’t catch a bug in that code.

| Property | Kind | Steps | What it checks | Independent of the model? |
| --- | --- | --- | --- | --- |
| AnyThreadCanGoNext | always | 1–8 | Every running thread that may go has its step among next\_states() | Partly. It reads the checker’s real next states, but picks who may go with can\_run’s two rules (a join, a require\_fail). Its join test goes by name, not ancestors |
| Finishes | eventually always | 1–8 | Every run ends, except for threads stuck forever | Yes. stuck\_forever repeats the join and require\_fail rules, only to exempt threads, and relies on require\_fail being false in every trace |
| OneStatementOrForkPerStep | transition | 2a–8 | Each step runs one statement, or forks, ends at a guard or crashes and runs none | Yes. It counts ran entries |
| EachStatementRunsOnce | always | 2a–8 | No ran entry repeats | Yes |
| DoneExactlyAtTheEnd | always | 2a–8 | A thread is done exactly when it has passed its last statement, or (from 6) crashed. A stuck thread is never done | Yes. It reads pc and the program, on every thread |
| EndsAfterEveryStatement | always | 2a–8 | Once all are done, every statement ran (from 6 on, of every thread that didn’t crash, and every block forked) | Yes. The expected list comes from the program text |
| BranchRunsAfterItsParentIsDone | exists | 2a–8 | Detach: a branch still runs after its parent is done | Yes, a witness |
| ParentRunsBeforeItsBranches | exists | 2b–8 | Detach: main runs past the block before any branch runs | Yes, a witness |
| JoinWaitsForAllDescendants | transition | 3–8 | No thread passes a join while anything it forked, at any depth, runs | Yes. It finds descendants by name, while the model uses ancestors |
| RequireFailStopsTheThread | transition | 4–8 | Nothing runs in a thread after a require\_fail | Yes. It reads pc and ran, not can\_run |
| OthersRunPastAStuckBranch | exists | 4–6, 8 | main runs on while a branch is stuck | Yes, a witness |
| JoinChildrenWaitsForEveryBranch | transition | 5 | No thread passes a join\_children while a direct child runs, at main or in a nested branch | Yes. By name, while the model uses parent |
| JoinPassesBeforeAnyGrandchildRuns | exists | 5 | join\_children passes before any grandchild runs | Yes, a witness |
| JoinWaitsForGrandchildren | exists | 5 | The join still waits after main/0 ended, for main/0’s branches | Yes, a witness |
| CrashedThreadsStayStopped | transition | 6–8 | Nothing runs in a crashed thread | Yes. It reads ran |
| AllBranchesLost | exists | 6–8 | main passes its join with every branch lost | Yes, a witness |
| BranchesRunOnAfterParentCrash | exists | 6–8 | Branches run on after main crashes | Yes, a witness |
| RoleCrashStopsItsThreads | transition | 7 | A role crash crashes exactly the threads running on that role | Yes. It finds calls with mid\_call, from ran |
| SafeRoleRule | transition | 7 | Client never crashes while a thread is in a call to Server | Mostly. It repeats RoleCrash’s rule, but finds calls from ran |
| ServerCrashStopsACaller | exists | 7 | A Server crash takes a thread in a call | Yes, a witness |
| OtherWaitsForTheSlot | transition | 8 | A second action starts only once every thread has ended or crashed | Yes. It reads pc and crashed, not done |
| OtherRunsAfterTheAction | exists | 8 | The slot is freed at all | Yes, a witness |
| OtherRunsAfterACrash | exists | 8 | The slot is freed after a crash | Yes, a witness |

RoleCrashStopsItsThreads and SafeRoleRule first called the model’s in\_a\_call. With in\_a\_call changed to always return False, step 7 still passed. They now use mid\_call, which reads ran, and that break is caught. AnyThreadCanGoNext is the one partial case left. It picks who may go with can\_run’s rules, but JoinWaitsForAllDescendants and RequireFailStopsTheThread check those rules separately.
