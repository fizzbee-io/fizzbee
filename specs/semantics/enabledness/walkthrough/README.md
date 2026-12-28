# Enabledness.fizz, step by step

The spec doesn’t model a distributed system. It models the checker running one action: Init picks a tiny action body, Step runs one step of it the way `modelchecker/thread.go` does, and the properties state each rule plainly. Each step below is a runnable file in this folder (`step1.fizz` to `step4.fizz`), and `../Enabledness.fizz` is the full spec.

## Step 1: only require disables

Start with the 2.0 rule and nothing else. `program` is the sequence of statements along one path through an action, not its source: an `if` or a loop is unrolled into the statements on that path. The run can stop before the end of the sequence, at a failing require or a return; the statements after that are in `program` but never run. Init picks every sequence of length 2 from three kinds:

- `write`: an ordinary statement, like `x = 1`, `tmp = x + 1` (a local), `items.clear()` or `print(x)`. Calls to a func are outside this walkthrough.
- `if_false`: an `if` whose condition is false, or a loop whose condition is false, so it exits. In 0.x this could disable the action; in 2.0 it can’t.

  A true `if`, or a loop condition that holds, isn’t a statement of its own: the statements it runs are in the sequence. One case doesn’t unroll: an `atomic` block, or an `atomic` loop, inside a serial action runs its statements as one step and yields once at its end. The model leaves that out, and `differential.py` checks atomic loops against the real checker.
- `require_fail`: a `require` that fails.

```
STATEMENTS = ["write", "if_false", "require_fail"]
LEN = 2

action Init:
    program = ()
    for i in range(LEN):
        stmt = oneof STATEMENTS
        program = program + (stmt,)
    status = "not_started"
```

The files write this loop as one choice, with the loop kept as a comment: `program = oneof itertools.product(STATEMENTS, repeat=LEN)`. It gives the same states.

So `program` is a value like `("if_false", "write")`. `status` goes from `"not_started"` to `"done"` or `"disabled"`. Run executes the whole body in one go and stops at the first failing require:

```
atomic action Run:
    require status == "not_started"
    status = "done"
    for stmt in program:
        if stmt == "require_fail":
            status = "disabled"
            break
```

The property is option D in one line: the action is disabled exactly when the body has a failing require. An `if_false` never disables.

```
always assertion OnlyRequireDisables:
    if status == "disabled":
        return "require_fail" in program
    if status == "done":
        return "require_fail" not in program
    return True
```

PASSED, 18 states. Run is still trivially correct here; the rest of the walkthrough makes it look more like the checker.

### Why a disabled run can just end

In the model a disabled run is over. `disabled` is the model’s own record that this sequence has no next step; the checker adds no such state to a real spec’s graph. The model doesn’t park the run at the failing require or wake it later, and it doesn’t need to. In a real spec another action can run at a yield before the require, so the require sees the changed state. Each way that can go is a different sequence. Take:

```
serial action A:
    require not done
    x = 1
    require x == 2
    done = True

atomic action B:
    require not done and x == 1
    x = 2
```

If B doesn’t run between A’s two steps, A runs `require`, `write`, `require_fail`, and that sequence is disabled. If B runs after A’s `x = 1`, A runs `require`, `write`, `require` (which now holds), `write`, and it finishes. The checker explores both, so disabling the first sequence is enough. I ran this spec: it passes, and the state with `done = True` is reached.

This doc covers only enabledness and yields, not how threads interleave.

## Step 2: steps and yields

The checker doesn’t run an action whole. It runs one step, yields, and lets other actions interleave. Two new fields say where we are:

- `flow`: `"serial"` or `"atomic"`.
- `pc`: the index of the next statement to run.

```
    flow = oneof ["serial", "atomic"]
    pc = 0
    status = "not_started"  # "running" once a step has paused part way
```

The action Run is renamed to Step, and each call runs one step. In a serial body a `write` ends the step (unless it is the last statement); an `if_false` doesn’t. An atomic body is one step.

```
atomic func run_step():
    for stmt in program[pc:]:
        if stmt == "require_fail":
            return "disabled"
        pc += 1
        if flow == "serial" and stmt == "write" and pc < len(program):
            return "running"
    return "done"

atomic action Step:
    require status in ["not_started", "running"]
    status = run_step()
```

`run_step` is a `func`, which FizzBee runs like an action body, so it reads and moves `pc` directly and returns only the new status. It is marked `atomic` so that it runs as one step, since a `func` is serial by default.

Each property is one sentence. The first two are checked in every state; the third looks at each step, from the state before it to the state after:

```
always assertion AtomicIsOneStep:
    # An atomic action never pauses part way.
    return flow == "atomic" implies status != "running"

always assertion PausesOnlyAfterWrite:
    # A step that paused part way ended on a write, with statements left.
    return status == "running" implies (program[pc - 1] == "write" and pc < len(program))

transition assertion WriteEndsTheStep(before, after):
    # In a serial action, no write runs before the last statement of a step.
    ran = after.program[before.pc:after.pc]
    return after.flow == "serial" implies ("write" not in ran[:-1])
```

OnlyRequireDisables is unchanged: it checks only a finished run, so a paused action (“running”) passes.

```
always assertion OnlyRequireDisables:
    if status == "disabled":
        return "require_fail" in program
    if status == "done":
        return "require_fail" not in program
    return True
```

`run_step` mirrors `thread.go`, and each property is a sentence from the docs. I checked that each one catches its own bug: a pause after a false `if`, no pause after a write, a pause in an atomic action, a pause after the last write, and a false `if` that disables. PASSED, 123 states, with LEN 3.

## Step 3: oneof

Now add `oneof`, as two statement kinds:

- `oneof_nonempty`: `x = oneof [0, 1]`. In a serial body it ends the step, like `write`.
- `oneof_empty`: `x = oneof []`. It disables, like a failing require.

```
STATEMENTS = ["write", "if_false", "require_fail", "oneof_nonempty", "oneof_empty"]
```

Which option a `oneof_nonempty` picks doesn’t matter yet, so the spec doesn’t fork on it. Two lists say what the new statements do:

```
YIELDS = ["write", "oneof_nonempty"]
DISABLES = ["require_fail", "oneof_empty"]
```

The properties are step 2’s, with write widened to YIELDS and require\_fail widened to DISABLES:

```
always assertion PausesOnlyAfterYield:
    return status == "running" implies (program[pc - 1] in YIELDS and pc < len(program))

transition assertion YieldEndsTheStep(before, after):
    ran = after.program[before.pc:after.pc]
    return after.flow == "serial" implies all([stmt not in YIELDS for stmt in ran[:-1]])

always assertion OnlyRequireOrEmptyOneofDisables:
    if status == "disabled":
        return any([stmt in DISABLES for stmt in program])
    if status == "done":
        return not any([stmt in DISABLES for stmt in program])
    return True
```

The model changes the same way:

```
atomic func run_step():
    for stmt in program[pc:]:
        if stmt in DISABLES:
            return "disabled"
        pc += 1
        if flow == "serial" and stmt in YIELDS and pc < len(program):
            return "running"
    return "done"
```

AtomicIsOneStep is unchanged. PASSED, 580 states. Each property catches its own break: a pause after a false `if`, a oneof that doesn’t end the step, an empty oneof that doesn’t disable, a false `if` that disables, and a pause in an atomic action.

## Step 4: each pick is judged on its own

In step 3, both picks of a `oneof_nonempty` do the same thing, so the spec doesn’t fork on the pick.

In real specs the pick matters, because something later can fail for one value and pass for another. For example:

- a later `require` reads the value;
- a statement computes something from the value, and a later `require` or `oneof` fails on that;
- another thread sees the value and changes the state so that this thread’s next step is blocked.

Here is a small example. A withdrawal picks an amount, and pays a fee computed from it:

```
---
deadlock_detection: false   # at balance 5 nothing can run
---

action Init:
    balance = 60

atomic action Withdraw:
    amount = oneof [10, 50]
    fee = amount // 10
    require balance >= amount + fee
    balance -= amount + fee
```

Whether `Withdraw` can go ahead depends on the balance and on the pick:

| balance | pick 10 (needs 11) | pick 50 (needs 55) |
| --- | --- | --- |
| 60 | goes ahead, balance 49 | goes ahead, balance 5 |
| 49 | goes ahead, balance 38 | disabled |
| 5 | disabled | disabled |

At 49, the pick 50 branch is disabled but the pick 10 branch still goes ahead. I ran it: the 60 state has a transition for each pick, and the 49 state has only the pick 10 transition (6 states, PASSED).

Our model doesn’t need balances and fees. It needs one statement that, like the require above, fails for some picks and not others: `require_alt0`, a require that passes only when the pick was 0. So `(oneof_nonempty, require_alt0)` ends done when the pick is 0 and disabled when it is 1.

Step 3’s property only checked which statements a program contains:

```
always assertion OnlyRequireOrEmptyOneofDisables:
    if status == "disabled":
        return any([stmt in DISABLES for stmt in program])
    if status == "done":
        return not any([stmt in DISABLES for stmt in program])
    return True
```

That was a simplification. It worked because in step 3 each statement either always fails or never fails. `require_alt0` fails or passes depending on what an earlier `oneof_nonempty` picked, so the property now has to look at how statements relate, not just at which ones are there.

So the property has to know which pick each `require_alt0` saw. Step 3’s other properties don’t change.

### The model

One new statement, `require_alt0`, stands for `require last_pick == 0`, where `last_pick` is what the last `oneof_nonempty` picked. It reads only the last pick, which keeps the model small.

```
STATEMENTS = ["write", "if_false", "require_fail",
              "oneof_nonempty", "oneof_empty", "require_alt0"]
```

The pick has to be a real fork, as it is in FizzBee, so `run_step` runs `last_pick = oneof [0, 1]` itself.

The model also keeps every pick so far in `picks`. Only the properties read it.

```
action Init:
    program = oneof itertools.product(STATEMENTS, repeat=LEN)
    flow = oneof ["serial", "atomic"]
    pc = 0
    last_pick = 0           # what the last oneof_nonempty picked
    picks = ()              # every pick so far, in order; only the properties read it
    status = "not_started"

def fails(stmt, last_pick):
    return stmt in DISABLES or (stmt == "require_alt0" and last_pick != 0)

atomic func run_step():
    for stmt in program[pc:]:
        if fails(stmt, last_pick):
            return "disabled"
        if stmt == "oneof_nonempty":
            last_pick = oneof [0, 1]
            picks = picks + (last_pick,)
        pc += 1
        if flow == "serial" and stmt in YIELDS and pc < len(program):
            return "running"
    return "done"

atomic fair action Step:
    require status in ["not_started", "running"]
    status = run_step()
```

### The properties

OnlyRequireOrEmptyOneofDisables is replaced by three properties.

The plainest way to say “a failing statement disables” is: once pc is at a statement that fails, it stays there. In both flows a disabled run ends with pc on the statement that failed, and `last_pick` is the pick that statement saw, so this needs no extra fields:

```
def fails_at(program, pc, last_pick):
    if pc >= len(program):
        return False
    stmt = program[pc]
    return stmt in ["require_fail", "oneof_empty"] or (stmt == "require_alt0" and last_pick != 0)

assertion StopsAtAFailingStatement:
    return always (fails_at(program, pc, last_pick) implies always fails_at(program, pc, last_pick))
```

It isn’t enough on its own, because it only sees a failing statement that some state stops at. A model that runs straight past one partway through a step never has a state with pc there, so the rule has nothing to check. Two such breaks pass it: checking for failure only at the first statement of a step, and skipping `require_alt0` inside atomic steps. The atomic case is the hard one, since a oneof and the require after it run in one step and the pick isn’t in any state.

That is what `picks` is for. NoFailingStatementRan looks at every statement before pc, whether or not a state stopped there. It works out the pick a `require_alt0` saw from `program` and `picks`: the pick of the last `oneof_nonempty` before it, or 0 if there is none. It catches both breaks above.

The third, DisabledOnlyByAFailingStatement, checks the other direction: a disabled run stopped at a statement that really fails.

```
def pick_before(program, picks, i):
    n = len([s for s in program[:i] if s == "oneof_nonempty"])
    return picks[n - 1] if n > 0 else 0

always assertion NoFailingStatementRan:
    # Every statement before pc ran and passed: no failing require, no empty
    # oneof, and every require_alt0 saw a pick of 0.
    for i in range(pc):
        stmt = program[i]
        if stmt in ["require_fail", "oneof_empty"]:
            return False
        if stmt == "require_alt0" and pick_before(program, picks, i) != 0:
            return False
    return True

always assertion DisabledOnlyByAFailingStatement:
    # A disabled run stopped at a failing require or an empty oneof.
    if status != "disabled":
        return True
    stmt = program[pc]
    return stmt in ["require_fail", "oneof_empty"] or (stmt == "require_alt0" and last_pick != 0)
```

They spell each rule out again, not reusing `fails`, YIELDS or DISABLES, so a mistake in the model can’t hide in a shared helper.

One more assertion checks the model, not FizzBee: that Step really tries both picks. Without it, a model that always picks 0 still passes (I checked: 984 states, PASSED), and the branches that pick 1 are never looked at.

```
always assertion ForksAtEveryOneof:
    if status not in ["not_started", "running"] or program[pc] != "oneof_nonempty":
        return True
    picks_made = [n.state.picks[len(picks)] for n in next_states()]
    return 0 in picks_made and 1 in picks_made
```

Step 3’s AtomicIsOneStep, PausesOnlyAfterYield and YieldEndsTheStep carry over with the lists written out. `DoneRunsEveryStatement` (`status == "done" implies pc == len(program)`) and a liveness check, `Finishes`, complete it. Finishes says every run ends done or disabled, which is why Step is `fair`.

PASSED, 1,242 states. I broke the model thirteen ways, and each break is caught. The table names the property the checker reports first; StopsAtAFailingStatement also catches the two marked \*.

| Break | Caught by |
| --- | --- |
| The oneof always picks 0 | ForksAtEveryOneof |
| `require_alt0` never fails \* | NoFailingStatementRan |
| `require_alt0` always fails | DisabledOnlyByAFailingStatement |
| `require_alt0` fails on 0 instead of 1 | DisabledOnlyByAFailingStatement |
| `require_alt0` reads the first pick, not the last | NoFailingStatementRan |
| An empty oneof doesn’t disable \* | NoFailingStatementRan |
| Failure is checked only at the first statement of a step | NoFailingStatementRan |
| `require_alt0` is skipped inside atomic steps | NoFailingStatementRan |
| A false `if` disables | DisabledOnlyByAFailingStatement |
| A oneof doesn’t end the step | YieldEndsTheStep |
| A false `if` ends the step | PausesOnlyAfterYield |
| An atomic action pauses at a yield | AtomicIsOneStep |
| Step isn’t `fair` | Finishes |

## From step 4 to Enabledness.fizz

The full spec is step 4 with every statement kind back. There are three more:

- `pass`: a simple statement, so in a serial action it ends the step, like `write`.
- `require_ok`: a require that holds. It neither ends the step nor disables.
- `action_return`: an early `return`. It ends the action, and the run is done, not disabled.

An early return and a require can look alike, but they are different. With `ready` false:

```
atomic action Process:
    if not ready:
        return
    processed = True
```

runs as a step that changes nothing, and the checker prints the migration warning, because 0.x disabled it. But

```
atomic action Process:
    require ready
    processed = True
```

is disabled. I ran both: the first has one transition, back to the same state, and the second has none. A guard meant to disable an action should be a `require`.

The model changes in two places. `pass` joins YIELDS, and `run_step` returns `"done"` right after a `action_return`:

```
YIELDS = ["write", "pass", "oneof_nonempty"]

        pc += 1
        if stmt == "action_return":
            return "done"
```

The properties are step 4’s, with `pass` added to the yield lists. For `action_return`, DoneRunsEveryStatement now lets a run stop at a return, and a new property says nothing runs after one:

```
always assertion NothingRunsAfterReturn:
    return "action_return" in program[:pc] implies (program[pc - 1] == "action_return" and status == "done")

always assertion DoneRunsEveryStatement:
    return status == "done" implies (pc == len(program) or program[pc - 1] == "action_return")
```

With LEN 3 the spec has 3,876 states and PASSES. `mutants.py` breaks it 17 ways and all 17 are caught. Those include the 0.x behaviours 2.0 changes (a false `if` disables, a oneof or a `pass` doesn’t end the step), and a return that disables or doesn’t end the action.

## The migration warning

The migration warning isn’t in the spec. It only reports, and never changes which states or transitions exist. What it reports is a comparison with 0.x, and 0.x ends its steps in different places from 2.0, so a property for it would have to work out 0.x’s steps itself.

Instead `differential.py` tests the real checker against a reference rule for 0.x. It covers every program of up to 3 statements, in serial and atomic. The statements are the spec’s kinds plus four kinds of atomic loop, which comes to 4,758 specs. For each one it checks the reachable end states and pause points against the 2.0 rules. It also checks that the checker prints the warning exactly when 0.x would have dropped a step. All 4,758 match. The loops found one bug, now fixed: after `pass`, a loop whose body ran nothing didn’t warn.

The programs are flat sequences, the same unrolled view as the spec, and most real programs come down to that. Calls to a func aren’t covered, since where they yield is still being decided, and neither are roles or parallel blocks.

The warning must never change the result. `test_references.py` runs each reference spec that warns a second time, with `--no-migration-warnings`, and checks that everything but the warning is the same.
