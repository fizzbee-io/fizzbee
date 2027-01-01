# Parallel fork/join under detach by default, step by step

[WALKTHROUGH.md](WALKTHROUGH.md) explains each step: what the checker does, how the spec models it, the properties, and the bugs they catch.

Each step adds one rule to the one before. Every thread is an instance of
the role `Thread`. A plain `parallel` forks and the parent runs on. The fork
is a step of its own: the thread creates its branches, moves past the block
and runs no statement, and then any thread may take the next step.
Waiting is explicit: "join" stands for `require not threads.descendants()`,
and from step 5, "join_children" for `require not threads.children()`.
A join has no step of its own: passing it and running the statement after
it are one step. "require_fail" is a require that fails: nothing runs in
that thread after it.

```
./fizz specs/semantics/parallel/walkthrough/01-each-branch-is-a-thread.fizz # 33 states: each branch is a thread
./fizz specs/semantics/parallel/walkthrough/02a-parent-forks.fizz # 75 states: the parent forks
./fizz specs/semantics/parallel/walkthrough/02b-parent-runs-on.fizz # 366 states: the parent runs on beside its branches
./fizz specs/semantics/parallel/walkthrough/03-join.fizz # 560 states: an explicit wait for the branches
./fizz specs/semantics/parallel/walkthrough/04-require-fail.fizz # 1,000 states: a require in a branch blocks only that branch
./fizz specs/semantics/parallel/walkthrough/05-nested-blocks.fizz # 8,398 states: a block inside a branch
./fizz specs/semantics/parallel/walkthrough/06-thread-crash.fizz # 16,898 states: thread crashes, lost branches
./fizz specs/semantics/parallel/walkthrough/07-role-crash.fizz # 1,952 states: role crashes
./fizz specs/semantics/parallel/walkthrough/08-action-slot.fizz # 22,954 states: the action holds its slot until every thread ends
```

`mutants.py` applies 28 plausible bugs to every step each one fits, 109 runs
in all, and checks that each fails on one of the properties named for it:

```
python3 specs/semantics/parallel/walkthrough/mutants.py ./fizz
```
