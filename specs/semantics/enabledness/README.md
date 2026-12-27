# Enabledness (FizzBee 2.0)

One action, run step by step under the 2.0 rules.

The 2.0 rules this pins down:

- Only a failing `require`, a `oneof` with nothing to pick, or a symmetry limit
  disables a path. A false `if`, an empty loop or an early `return` doesn't:
  the action completes as a no-op.
- In a serial block every simple statement (`pass` included) and every
  `oneof` choice ends a step. A false `if` and a `require` don't. (A loop's
  exit or a `break` still yields when its atomic body ran, as the end of an
  atomic block does.)

`Enabledness.fizz` generates every program of 3 statements, in a serial and
an atomic action. `run_step` runs one step the way `modelchecker/thread.go`
does, and the properties state the rules plainly. `walkthrough/` builds it up
in four steps.

```
./fizz specs/semantics/enabledness/Enabledness.fizz          # 3,876 states, PASSED
python3 specs/semantics/enabledness/mutants.py ./fizz        # 17 of 17 mutants caught
```

The migration warning fires on a path exactly when v0.6.0 would have dropped
one of its steps. It only reports and never changes the state space, so it
isn't modelled in the spec; `differential.py` is its test.

`differential.py` checks the real checker against Python reference rules:
for every program up to 3 instructions (4,758 specs) it runs the checker and
compares the reachable end states, the pause points, and whether the
migration warning is printed. Besides the spec's statement kinds, it has four
atomic loops, which the spec doesn't model: one whose body writes, one that
writes and breaks, one that loops zero times, and one whose body only skips an
if. A loop yields at its exit or break like the write it ran, and is like a
false if when its body ran no simple statement.

```
python3 specs/semantics/enabledness/differential.py ./fizz --rule 0x    # v0.6.0 behaviour
python3 specs/semantics/enabledness/differential.py ./fizz --rule 2.0   # after the change
```

Two 0.x quirks the reference had to learn from the differential run:

- A `oneof` that is the last statement of the action keeps its step enabled
  (the end-of-block special case in `Thread.Execute`).
- After `pass`, a control statement yields: `pass; if c: ...` ends the step
  after the `if` when it is false, and a passing `require` at the end of a
  resumed step leaves the thread stuck for good.
