# Enabledness (FizzBee 2.0)

One action, run step by step under the 2.0 rules, next to the 0.x rule that
the migration warning compares against.

The 2.0 rules this pins down:

- Only a failing `require`, a `oneof` with nothing to pick, or a symmetry limit
  disables a path. A false `if`, an empty loop or an early `return` doesn't:
  the action completes as a no-op.
- In a serial block every simple statement and every `oneof` choice ends a
  step. `pass`, a false `if` and a `require` don't. (A loop's exit or a
  `break` still yields when its atomic body ran, as the end of an atomic
  block does.)
  Atomic blocks never yield inside.
- The migration warning fires on a path exactly when v0.6.0 would have
  dropped one of its steps. The 0.x flag is computed beside the new one and,
  at a yield only 2.0 has (right after a choice), carried per thread into
  the next step instead of being checked.

`Enabledness.fizz` generates every program of 3 instructions, in a serial and
an atomic action, with two threads running it. Step runs one step the way
`modelchecker/thread.go` does it; three assertions compare the result with
plain reference functions over the whole path.

```
./fizz specs/semantics/enabledness/Enabledness.fizz     # 20,724 states, PASSED
for b in warn_at_choice shared_carry no_choice_yield control_yields \
         legacy_tp if_disables no_old_control_yield; do
  ./fizz --preinit-hook "BUG = \"$b\"" specs/semantics/enabledness/Enabledness.fizz
done                                                     # each FAILED
```

`differential.py` checks the reference functions against the real checker:
for every program up to 3 instructions (1,638 specs) it runs the checker and
compares the reachable end states.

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
