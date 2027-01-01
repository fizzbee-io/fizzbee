# FizzBee Language Reference

> Rendered with runnable examples at [fizzbee.io/reference/language/](https://fizzbee.io/reference/language/).

Complete reference guide for the FizzBee specification language for modeling distributed systems and concurrent algorithms.

**Version**: 0.2.0
**Last Updated**: January 2026

---

## Table of Contents

1. [Introduction](#introduction)
2. [File Structure](#file-structure)
3. [Keywords and Reserved Words](#keywords-and-reserved-words)
4. [Actions](#actions)
5. [Functions](#functions)
6. [Roles](#roles)
7. [Flow Modifiers](#flow-modifiers)
8. [Fairness](#fairness)
9. [Assertions](#assertions)
10. [Data Structures](#data-structures)
11. [Control Flow](#control-flow)
12. [Nondeterminism](#nondeterminism)
13. [State Management](#state-management)
14. [Fault Injection](#fault-injection)
15. [Configuration](#configuration)
16. [Symmetry Reduction](#symmetry-reduction)
17. [Best Practices](#best-practices)
18. [Standard Library](#standard-library)

---

## Introduction

FizzBee is a Python-like formal specification language for modeling distributed systems. It is based on Starlark (a Python subset) and provides explicit model checking with automatic fault injection capabilities.

### Key Differentiators from TLA+

1. **Python-like syntax**: Easy to learn and read
2. **Implicit fault injection**: Automatic crash and message loss simulation
3. **Non-atomic actions**: Natural modeling of multi-step operations
4. **Role-based modeling**: Object-oriented approach to distributed actors

### Language Foundation

FizzBee uses Starlark as its expression and statement engine:
- Python-compatible syntax for expressions
- Deterministic execution
- No `import` statement and no arbitrary Python imports — a curated set of
  modules is auto-imported globally (see [Standard Library](#standard-library))
- Built-in support for common data structures

---

## File Structure

### YAML Frontmatter (Optional)

FizzBee files can include YAML frontmatter for configuration:

```yaml
---
# Global options
options:
  max_actions: 100
  max_concurrent_actions: 2
  crash_on_yield: true

# Per-action options
action_options:
  ActionName:
    max_actions: 50
    crash_on_yield: false

# Other settings
deadlock_detection: true
liveness: strict
---
```

### Fizz Specification

After the frontmatter (or at the start if no frontmatter), the FizzBee specification contains:

1. **Top-level constants**: Global constant definitions
2. **Functions**: Pure or stateful functions (atomic or serial)
3. **Actions**: Model checker invoked operations
4. **Roles**: Class-like structures for actors/processes
5. **Assertions**: Safety and liveness properties

---

## Keywords and Reserved Words

### Core Keywords

- `action` - Defines an action (model checker entry point)
- `func` - Defines a function
- `role` - Defines a role (class-like structure)
- `symmetric` - Modifier for roles or values (enables symmetry reduction)
- `assertion` - Defines a property to check

### Flow Modifiers

- `atomic` - Execute without yielding
- `serial` - Execute with yields between statements (default)
- `parallel` - Execute statements concurrently
- `oneof` - Choose one of multiple branches

### Fairness Modifiers

- `fair` - Weak fairness (same as `fair<weak>`)
- `fair<weak>` - Eventually executes if continuously enabled
- `fair<strong>` - Eventually executes if infinitely often enabled
- `fair<fault>` - A modeled fault: assumed to execute only finitely often (actions only, not `any`/`oneof`)

### Assertion Modifiers

- `always` - Safety property (holds in all states)
- `exists` - Existential property (holds in at least one state)
- `eventually always` - Liveness property (eventually reaches stable state)
- `always eventually` - Progress property (always makes progress)
- `transition` - Property about state transitions

### Temporal Formula Keywords

Used in the `return` of an `assertion` with no prefix (see
[Temporal Formulas](#temporal-formulas)):

- `always`, `eventually` - Prefix temporal operators
- `until`, `unless` - Strong and weak until
- `leadsto` - `P leadsto Q` is `always (P implies eventually Q)`
- `implies` - Logical implication
- `possibly` - Some path reaches a state (`exists eventually` is another spelling)

`until`, `unless`, `leadsto`, `implies` and `possibly` are keywords only in
an assertion's return, so they can still be used as names elsewhere.

### Control Flow

- `if`, `elif`, `else` - Conditional branching
- `for` - Iteration over collections
- `while` - Conditional iteration
- `break` - Exit loop early
- `continue` - Skip to next iteration
- `return` - Return from function/action
- `pass` - No-op (explicitly enables action)
- `require` - Guard clause (disables action if false)
- `oneof` - Nondeterministic choice
- `` `checkpoint` `` - Visualization breakpoint (backtick syntax)

### State and Scope

- `self` - Reference to role instance (implicit in role methods)
- `global` - NOT a keyword (state variables are automatically global)
- `@state` - Decorator for role state (durable/ephemeral)

### Built-in Types

- `enum` - Enumeration definition
- `record` - Mutable named structure
- `struct` - Immutable named structure (Starlark)
- `set`, `dict`, `list` - Standard collections
- `genericset`, `genericmap` - Collections for non-hashable types
- `bag` - Multiset (collection with duplicates)
- `symmetric_values` - Creates interchangeable values for symmetry reduction

---

## Actions

### Definition

Actions are the entry points for the model checker. They are automatically invoked by the model checker to explore the state space.

```python
action Init:
    # Initialize state variables
    counter = 0
    items = []

atomic action Increment:
    if counter >= 10:
        return
    counter = counter + 1
```

### Action Syntax

Actions can have optional modifiers that control execution flow and fairness:

```
[flow_modifier] [fairness_modifier] action ActionName:
```

**Modifier Order** (both optional):
1. **Flow modifier**: `atomic` or `serial` (default: `serial`)
2. **Fairness modifier**: `fair`, `fair<weak>`, `fair<strong>`, or `fair<fault>` (default: unfair)
3. **`action` keyword**
4. **Action name**

**Examples**:

```python
# No modifiers - serial, unfair
action Process:
    counter = counter + 1

# Flow only - atomic, unfair
atomic action AtomicUpdate:
    x = x + 1
    y = y + 1

# Fairness only - serial, weakly fair
fair action Progress:
    done = True

# Both modifiers - atomic, weakly fair
atomic fair action ProduceMessage:
    require len(queue) < MAX_SIZE
    queue.append(message)

# Both modifiers - atomic, strongly fair
atomic fair<strong> action SelectValue:
    value = fair<strong> oneof options
```

**Common mistake**: Using `fair atomic action` instead of `atomic fair action` (syntax error)

### Characteristics

1. **No parameters**: Actions cannot take parameters (no parentheses)
2. **Automatic invocation**: Model checker calls actions automatically
3. **Special Init action**: Called once at the start
4. **Default flow**: Serial (yields between statements)
5. **State scope**: Variables in `Init` become global state

### Init Action

The `Init` action is special:
- Called exactly once at the beginning
- Initializes global state variables
- All variables defined in `Init` scope are part of the state
- Must be named exactly `Init`

```python
action Init:
    # These become state variables
    x = 0
    items = []
    config = {"key": "value"}
```

### Enabling Conditions

Actions can be conditionally enabled:

```python
action DoSomething:
    # Option 1: if-return pattern
    if not condition:
        return
    # Action body

action DoSomethingElse:
    # Option 2: require statement
    require condition
    # Action body
```

**Difference**:
- `if-return`: Action executes but does nothing
- `require`: Action is disabled (not executed at all)

### Action Enabling Semantics

**How actions become enabled**:

1. **Start disabled**: Every action starts with `enabled=False`
2. **Enabled by execution**: Action becomes enabled when it executes a simple Python statement (assignment, method call)
3. **Control flow doesn't enable**: `if`, `for`, `while`, `require` alone don't enable
4. **Disabled by require**: `require False` disables and exits immediately

**Examples**:

```python
action Example1:
    if condition:
        x = 1  # This enables the action
    # Action is enabled if condition is True

action Example2:
    require condition  # Disables if False
    # Action never becomes enabled if condition is False

action Example3:
    for i in range(10):
        pass  # for loop doesn't enable, but pass does
    # Action is enabled

action Example4:
    if False:
        x = 1  # Never executed
    # Action stays disabled (no statement executed)
```

**Simple Python statements** that enable actions:
- Assignments: `x = 1`, `list.append(2)`
- Function calls with assignment: `result = func()`
- `pass` statement

**Statements that DON'T enable**:
- Control flow: `if`, `elif`, `else`, `for`, `while`
- Flow control: `break`, `continue`, `return`
- Guards: `require`
- Non-determinism: `oneof` / `any` (but the assignment `x = oneof ...` does enable)

**Critical pitfall**:

```python
# ⚠️ This action is ALWAYS enabled (even when condition is False)
action Pitfall:
    is_ready = (condition == True)  # Assignment enables!
    if is_ready:
        process()

# ✅ Correct version - only enabled when condition is True
action Fixed:
    require condition
    process()
```

**Advanced pattern**: `require` in the middle of an action (after a yield point) can coordinate with other actions. See "Action Coordination with Require and Yield" in Quick Reference.

### Pass Statement

Use `pass` to explicitly enable an action without changing state:

```python
atomic action NoOp:
    pass  # Unconditionally enabled, does nothing
```

---

## Functions

### Definition

Functions are reusable code blocks that can be called from actions or other functions.

```python
atomic func add(x, y):
    return x + y

serial func process_items():
    for item in items:
        # Process each item
        result = transform(item)
```

### Characteristics

1. **Parameters**: Functions can take parameters
2. **Return values**: Can return values
3. **Flow modifiers**: Can be `atomic` or `serial` (default)
4. **Call contexts**: Can be called from atomic, serial, parallel, or oneof blocks, at the top level or within roles
5. **Top-level or role-scoped**: Can be global or part of a role

### Atomic vs Serial Functions

**Atomic functions**:
- Execute without yielding
- All statements run as one indivisible step
- Faster, smaller state space

**Serial functions** (default):
- Yield between statements
- Allows interleaving with other actions
- More realistic for modeling sequential operations

### Calling Contexts

Functions can be called from atomic, serial, parallel, and oneof blocks:

```python
# ✅ Calling from atomic action
atomic action FromAtomic:
    result = some_function()

# ✅ Calling from serial action (default flow)
action FromSerial:
    result = some_function()  # function body yields between statements

# ✅ Calling from a parallel block — each call is one parallel statement;
# the function bodies interleave with the other parallel statements
action FromParallel:
    parallel:
        some_function()
        other_function()

# ✅ Calling from a oneof block
action FromOneof:
    oneof:
        some_function()
        other_function()

# ✅ Calling from role actions
role MyRole:
    action DoWork:
        result = some_function()
```

### Function Call Syntax Limitations

Fizz functions have restricted call syntax. They must follow this pattern:

```
[variable =] [role.]function([parameters])
```

**Cannot use fizz functions in complex expressions**:

```python
# ❌ WRONG: Function call in conditional
if replica.get_state() == State.ACTIVE:
    process()

# ✅ CORRECT: Extract to variable first
state = replica.get_state()
if state == State.ACTIVE:
    process()

# ❌ WRONG: Function call in arithmetic
result = compute() + 10

# ✅ CORRECT: Extract first
value = compute()
result = value + 10
```

**Reason**: Fizz function calls create yield points and must be tracked separately by the model checker.

**Note**: Standard Python/Starlark functions (built-ins like `len()`, `str()`, etc.) have no restrictions.

**Exception: assertions.** Inside an assertion, fizz funcs can be called
anywhere in an expression: in a condition, a list comprehension, a temporal
formula or an `invariants:` line. Each call runs on its own copy of the
state, so it can't change the model, and it must be deterministic (no
`oneof`, `any` or parallel blocks). See `09-13`.

```python
always assertion AllDone:
    return all([c.done() for c in consumers]) or total_received() < MAX
```

---

## Roles

### Definition

Roles are class-like structures representing actors, processes, or components in a distributed system.

```python
role Server:
    action Init:
        self.data = {}
        self.version = 0

    action Process:
        self.version = self.version + 1

    func get_data(key):
        return self.data.get(key, None)
```

### Characteristics

1. **Instance-based**: Create multiple instances
2. **State encapsulation**: Each instance has independent state
3. **Implicit self**: Like Java's `this`, no need to pass `self`
4. **Role Init**: Constructor-like initialization
5. **Actions and functions**: Can have both

### Role Init Action

The `Init` action in a role acts like a constructor:

```python
role Account:
    action Init:
        # Initialize instance state
        self.balance = 0
        self.owner = None

# Create instance with parameters
action Init:
    account = Account(INITIAL_BALANCE=100, ACCOUNT_ID=1)
```

### State Variables

Only `self.*` variables are part of role state:

```python
role Example:
    action Init:
        self.persisted = 0  # Part of state
        temp = 100          # NOT part of state (local variable)
```

### Special Role Fields

**`self.__id__`** - Auto-generated unique identifier:

```python
role Server:
    action Init:
        self.name = "server"
        # self.__id__ is automatically set by FizzBee

    action LogStatus:
        print(f"Server {self.__id__}: {self.status}")

action Init:
    servers = []
    for i in range(3):
        servers.append(Server())
    # servers[0].__id__ != servers[1].__id__ != servers[2].__id__
```

**Use cases**:
- Distinguishing role instances in logs
- Using instance ID in message routing
- Debugging and visualization

**Note**: `__id__` is read-only. Live instances of a role have distinct
ids, but an id can be reused once its instance is deleted.

**`self.__deleted__`** - `True` once the instance has been deleted. It is
only ever `True` inside an [assertion in a role](#assertions-inside-a-role)
checking a deleted instance; everywhere else it reads `False`. The name is
reserved: assigning `self.__deleted__` is an error.

### Durable vs Ephemeral State

Use `@state` decorator to mark ephemeral fields:

```python
@state(ephemeral=['cache'])
role Server:
    action Init:
        self.disk_data = 0  # Durable (persists across crashes)
        self.cache = 0      # Ephemeral (lost on crash)
```

**Alternatively, mark durable fields**:

```python
@state(durable=['disk_data'])
role Server:
    action Init:
        self.disk_data = 0  # Durable
        self.cache = 0      # Ephemeral (not in durable list)
```

**Rules**:
- Cannot specify both `durable` and `ephemeral`
- Default: all state is durable
- On crash: ephemeral fields reset to Init values

### Role Communication

Roles communicate by calling each other's functions:

```python
role Client:
    action SendRequest:
        response = server.process()  # RPC call

role Server:
    func process():
        return "OK"
```

**Automatic fault injection**: Message can be lost (see Fault Injection section)

---

## Flow Modifiers

Flow modifiers control how statements execute and when they yield control.

### Atomic

Executes all statements indivisibly, without yielding:

```python
atomic action UpdateBoth:
    x = x + 1
    y = y + 1
    # Both updates happen atomically
```

**Use cases**:
- Database transactions
- Critical sections
- Operations that must complete together

### Serial (Default)

Yields between statements, allowing interleaving:

```python
action UpdateBoth:  # serial is default
    x = x + 1  # Yield point after this
    y = y + 1  # Yield point after this
```

**Use cases**:
- Multi-step operations
- Modeling real-world sequencing
- Exploring crash scenarios

### Yield Points

Yield points are where the model checker can schedule other actions or inject faults.

**Yield points occur**:
- After each simple Python statement (in serial context)
- At the end of atomic blocks
- Before and after fizz function calls
- Examples: assignments, `pass`, method calls

**NO yield points after**:
- Control flow keywords: `if`, `elif`, `else`
- Loop keywords: `for`, `while`
- Flow control: `break`, `continue`, `return`
- Guards: `require`
- Non-determinism: `any`, `oneof` (yield after the full statement)
- Inside atomic blocks

**Examples**:

```python
action SerialExample:
    x = 1       # Yield point after
    y = 2       # Yield point after
    if x > 0:   # NO yield point
        z = 3   # Yield point after

atomic action AtomicExample:
    x = 1       # NO yield point (inside atomic)
    y = 2       # NO yield point
    # Yield point here (end of atomic block)

action MixedExample:
    x = 1       # Yield point
    atomic:
        y = 2   # NO yield (inside atomic)
        z = 3   # NO yield
    # Yield point here (end of atomic)
    w = 4       # Yield point
```

**Important for**:
- Crash injection (crashes happen at yield points)
- Action interleaving (other actions can run)
- Understanding execution model

### Parallel

Starts each statement of the block as a branch of its own, and moves on:

```python
import threads

action Replicate:
    parallel:
        x = x + 1
        y = y + 1
    # Runs at once: the branches may not have run yet.
    require not threads.children()
    # Runs after both branches have ended.
    done = True
```

**How it runs** (FizzBee 2.0, detach by default):
- Each branch, and each element of a `parallel for`, is a thread. Branches
  interleave with each other, with the thread that forked them and with
  other actions at every yield.
- The fork is a step of its own: it starts every branch and runs no
  statement. The forking thread then runs on. Nothing waits for the
  branches unless the spec says so.
- To wait, write a `require`: `require not threads.children()` waits for the
  branches this thread forked; `require not threads.descendants()` also
  waits for the branches they forked, at any depth. A branch that crashed
  counts as ended. A `require` doesn't yield: it guards the statement after
  it, and the two run as one step.
- A block of more than one statement inside `parallel` must state its
  modifier (`serial:`, `atomic:`, `oneof:` or `parallel:`). That includes
  the body of a `parallel for`.
- A `require` inside a branch blocks only that branch.
- `break`, `continue` or `return` that would leave a branch is an error, and
  so is returning from a function while a branch it forked still runs.
- With `crash_on_yield`, each thread crashes on its own, at any yield: only
  that thread stops, and its branches run on. A branch can crash before its
  first statement, which models a lost request. A role crash stops the
  threads whose current frame is on that role.
- An action holds its `max_concurrent_actions` slot until every thread it
  forked has ended, not only its own. Forking in an action whose
  `max_concurrent_actions` is `-1` is an error.
- Inside an atomic context (an atomic action, function or block), parallel
  keeps its older meaning: the branches run whole, one after another, in
  every order, inside the one step.

**Locals in branches**: state variables are always shared. For locals:
- A name the action or function assigns *before* the block (parameters
  included) is shared by every branch, as a variable, not a value: a write
  in one branch is seen by the others and by the forking thread.
- A name first assigned *inside* a branch is private to that branch, and so
  is the loop variable of a `parallel for`. Reading it after the block is a
  parse error.
- To share a new name, list it on the block's first line. `nonlocal` is a
  declaration, not a step, and is allowed only there:

```python
action Count:
    acks = 0                      # shared: assigned before the loop
    parallel for n in nodes:
        serial:
            ok = n.Ping()         # private: each branch has its own ok
            if ok:
                acks += 1
    require acks > len(nodes) // 2 or not threads.children()
```

The semantics are specified step by step in
`specs/semantics/parallel/walkthrough/`.

**Use cases**:
- Concurrent operations, fan-out and quorums
- Fire-and-forget work
- Race condition detection

### Oneof

Nondeterministically chooses one branch:

```python
atomic action MakeChoice:
    oneof:
        x = 1
        x = 2
        x = 3
    # Explores all three possibilities
```

**Use cases**:
- Modeling failures (success or failure)
- Non-deterministic choices
- Alternative execution paths

### Nested Modifiers

Flow modifiers can be nested:

```python
action Example:
    serial:
        step1 = True  # Yield after this

        atomic:
            # These execute together
            step2 = True
            step3 = True
```

### Blocks Nested Under `parallel` or `oneof`

A block with more than one statement whose nearest stated modifier is
`parallel` or `oneof` must state its own modifier. That covers a branch of
`parallel:` or `oneof:`, the body of a `parallel for`, and any `if`, `elif`,
`else`, `for` or `while` body, or labeled block, inside one of those that has
no modifier of its own. A bare one is a parse error, in atomic actions too:

```python
action Fanout:
    parallel for n in nodes:
        # Error: two statements and no modifier. Before 2.0 each statement
        # silently ran as its own branch.
        resp = send(n)
        replies[n] = resp

action FanoutFixed:
    parallel for n in nodes:
        serial:                 # one after another, within each branch
            resp = send(n)
            replies[n] = resp

action Choose:
    oneof:
        if x == 0:
            atomic:             # without it, only one of the two would run
                x = 1
                y = 1
        x = 2
```

Pick `serial:` (one after another), `atomic:` (as one step), `parallel:`
(each statement its own branch) or `oneof:` (only one of them runs). A
single-statement block needs no modifier, and blocks under `serial:` or
`atomic:` inherit the flow as before.

---

## Fairness

Fairness ensures actions eventually execute under certain conditions.

### Unfair (Default)

No guarantees - action may starve:

```python
action MayStarve:
    counter = counter + 1
    # May never execute even if always enabled
```

### Weak Fairness (`fair` or `fair<weak>`)

Eventually executes if **continuously enabled**:

```python
fair action EventuallyRuns:
    if condition:
        done = True
    # Will execute if condition stays true
```

**Use case**: Actions that should run when persistently enabled

### Strong Fairness (`fair<strong>`)

Eventually executes if **infinitely often enabled**:

```python
fair<strong> action RunsEventually:
    if toggle:
        processed = True
    # Will execute even if toggle alternates
```

**Use case**: Actions enabled intermittently

### Fault Actions (`fair<fault>`)

A fault action is a fault you model yourself, such as a message drop or a
partition. Like the crashes FizzBee injects, it is assumed to happen only
finitely often: any number of times, but not forever. Its steps, including
the ones after its first yield, may be in a liveness counterexample's prefix
but never in its loop, and it creates no obligation to ever start.

Once a fault has started, its next step is strongly fair while it is
enabled, so a run can't leave it half done while other actions run
forever. If that step is disabled for good (for example, a `require` that
never holds), the fault can stay unfinished. Exploration is unchanged:
every state a fault can reach is still checked against safety assertions.

```python
atomic fair<fault> action Break:
    up = False

atomic fair action Repair:
    if not up:
        up = True

eventually always assertion StaysUp:
    return up
    # Passes: Break can't recur forever. As a plain unfair action,
    # Break, Repair, Break, ... would be a counterexample.
```

**Use case**: Faults written as actions (message drops, partitions,
spurious timeouts) that liveness should assume eventually stop

### Assumptions for One Assertion (`@assume`)

`@assume` on a liveness assertion checks that assertion as if the named
actions had different modifiers. Other assertions are not affected.

```python
@assume(finite=["Delete"], weak_fair=["Restore"])
eventually always assertion TrashEmpty:
    return trash == 0
    # If the user eventually stops deleting and keeps restoring,
    # the trash is eventually empty for good.
```

| Argument | Same as the action modifier |
|---|---|
| `finite=[...]` | `fair<fault>`: happens only finitely often |
| `weak_fair=[...]` | `fair` / `fair<weak>` |
| `strong_fair=[...]` | `fair<strong>` |
| `unfair=[...]` | no fairness modifier |

- Name actions as `"Action"` or `"Role.Action"`. An entry overrides the
  action's own modifier for this assertion only, and means exactly what that
  modifier means, for every step of the action (including those after its
  first yield).
- For role actions, the two kinds differ in scope, as they do on the
  modifiers. `weak_fair=["Node.Work"]` and `strong_fair=[...]` are **per
  instance**: each Node's Work must eventually run, so one instance running
  forever can't starve another. `finite=["Node.Break"]` is **aggregate**:
  Break happens only finitely often across all instances together.
- Naming an action that doesn't exist, naming `Init`, or naming the same
  action twice is an error, and so is `@assume` on a safety assertion.
- Only the default (strict) liveness checker applies assumptions;
  simulation ignores them with a warning.

**Use case**: Properties that hold only under assumptions about users or
the environment, such as "the user eventually stops deleting"

### Fairness and Liveness

Fairness is required for liveness properties:

```python
fair action Progress:
    counter = counter + 1

eventually always assertion EventuallyDone:
    return counter >= 10
    # Passes because fair action ensures progress
```

### Combining Flow and Fairness Modifiers

Fairness can be combined with flow modifiers (remember: flow modifier comes first):

```python
# Atomic + weak fairness
atomic fair action ProduceMessage:
    require len(queue) < MAX_SIZE
    message = create_message()
    queue.append(message)
    # Executes atomically AND eventually runs if continuously enabled

# Atomic + strong fairness
atomic fair<strong> action ConsumeMessage:
    require len(queue) > 0
    message = queue.pop(0)
    process(message)
    # Executes atomically AND eventually runs if infinitely often enabled

# Serial (default) + weak fairness
fair action BackgroundTask:
    step1 = prepare()  # Yield point
    step2 = execute()  # Yield point
    # Can crash at yield points, but will eventually run if continuously enabled
```

**Important**: The modifier order is always `atomic fair action`, never `fair atomic action`.

---

## Assertions

Assertions specify properties the model checker should verify.

### Always (Safety)

Must hold in all reachable states:

```python
always assertion Invariant:
    return counter >= 0
```

**Use cases**: Invariants, safety properties

### Exists

Must hold in at least one reachable state:

```python
exists assertion Reachability:
    return counter == 10
```

**Use cases**: Reachability, possibility

### Transition

Must hold for all state transitions:

```python
transition assertion MonotonicIncrease(before, after):
    if after.counter != before.counter:
        return after.counter > before.counter
    return True  # Stutter step
```

**Stutter Invariance** (critical requirement):

Transition assertions **must allow stutter steps** (transitions where state doesn't change):

```python
# ✅ CORRECT: Allows stuttering
transition assertion NoDecrease(before, after):
    if after.value != before.value:
        return after.value >= before.value
    return True  # Stutter allowed

# ❌ WRONG: Requires change every step
transition assertion AlwaysIncreases(before, after):
    return after.value > before.value
    # Fails on stutter steps!
```

**Why stutter invariance matters**:
- Model checker may have steps where only thread-local variables change
- Some actions may execute without changing state variables
- FizzBee automatically passes assertion if no state variables changed

**Automatic handling**: If no state variables changed, assertion assumed satisfied (even if thread-local variables changed)

**Pattern**: Always check `before != after` before asserting a property about the change

### next_states() — One-Step Lookahead (ENABLED-style properties)

Inside an `always assertion`, `next_states()` returns the list of successor
transitions from the state under check — one entry per enabled transition,
each executed to its first yield point. This expresses TLA+ ENABLED-style
safety properties with arbitrary quantifier nesting, e.g. "every item in the
trash must be restorable *right now*":

```python
always assertion EveryTrashItemRestorable:
    for k in items:
        if items[k] == "trash":
            if len([n for n in next_states() if n.state.items[k] == "active"]) == 0:
                return False
    return True
```

Each transition is a struct:

| Field | Type | Example | Notes |
|---|---|---|---|
| `name` | string | `"Customer#0.PlaceOrder"` | Flat label; also `"thread-0"`, `"channel-0-message-1"` |
| `kind` | string | `"action"` | `"action"`, `"thread"`, or `"channel"` |
| `role_ref` | string / None | `"Customer#0"` | None for non-role transitions |
| `role_id` | id value / None | `Customer0` | Same value as the role's `__id__`; compares by value |
| `action_name` | string / None | `"PlaceOrder"` | Bare action name; None for thread/channel |
| `state` | struct | `n.state.items` | Successor state vars — same shape as `before`/`after` in transition assertions |

(`action_name`/`role_ref` — not `action`/`role` — because `action` and `role`
are fizz keywords and cannot appear as attribute names.)

To scope a check to a specific role instance, compare ids — never role
objects (roles compare by pointer and never match across states; see
GOTCHAS):

```python
always assertion EveryIdleWorkerCanWork:
    for w in workers:
        if w.status == "idle":
            if len([n for n in next_states() if n.action_name == "Work" and n.role_id == w.__id__]) == 0:
                return False
    return True
```

Id values also expose their components: `w.__id__.name` → `"Worker"`,
`w.__id__.index` → `0`.

**Semantics**:
- Successors **ignore exploration bounds** (`max_actions` depth,
  `max_concurrent_actions`, per-action caps). Enabledness is a property of
  the state, not the scheduler — so the check does not false-fail at the
  depth frontier or when in-flight actions exhaust the concurrency cap.
- Crash variants are excluded.
- For **non-atomic (serial) actions**, the successor is the action's *first
  yield point* — effects later in the body are not yet visible. Use
  effect predicates (`n.state.x == ...`) with atomic witness actions; use
  name filtering (`n.action_name == ...`) to check a serial action can start.
- Computed lazily, once per checked state. Works in model checking (BFS/DFS),
  simulation, and no-graph modes. Not available in composition specs.
- Reference examples: `09-06` through `09-09`.

### Eventually Always (Liveness)

Eventually reaches a stable state:

```python
eventually always assertion EventuallyStable:
    return done == True
```

**Requires**: Fairness on relevant actions

### Always Eventually (Progress)

Always makes progress:

```python
always eventually assertion AlwaysProgresses:
    return processed_count > 0
```

**Requires**: Strong fairness typically

### Temporal Formulas

An assertion without a prefix returns a temporal formula. The body may
compute locals first, as any assertion can, and must end with a single
`return`:

```python
assertion Answered:
    waiting = [c for c in range(NUM_CLIENTS) if pending[c]]
    return len(waiting) > 0 leadsto len(waiting) == 0

assertion NoRequestsBeforeStart:
    return no_requests() until started

assertion StaysStarted:
    return always (started implies always started)
```

| FizzBee | LTL | TLA+ | Holds on a run when |
|---|---|---|---|
| `always P` | □P or G P | `[]P` | P holds in every state |
| `eventually P` | ◇P or F P | `<>P` | P holds in some state, now or later |
| `P until Q` | P U Q | none built in | Q holds in some state, and P in every state before it |
| `P unless Q` | P W Q | none built in | P holds in every state before the first where Q holds; if Q never holds, in every state |
| `P leadsto Q` | □(P → ◇Q) | `P ~> Q` | every state where P holds is followed, now or later, by one where Q holds |
| `P implies Q` | P → Q | `P => Q` | P is false or Q holds |
| `not`, `and`, `or` | ¬, ∧, ∨ | `~`, `/\`, `\/` | as usual |
| `possibly P` | none; CTL's EF P | none built in | some path from the current state reaches a state where P holds (see Possibility below) |

There is no next operator (LTL X, TLA+ primes): a formula can't tell a
state from a repeat of it.

Operator precedence, from tightest to loosest binding:

| Level | Operators | Meaning |
|---|---|---|
| 1 | any expression | evaluated in a state |
| 2 | `not P`, `always P`, `eventually P`, `possibly P` | prefix |
| 3 | `P and Q` | |
| 4 | `P or Q` | |
| 5 | `P implies Q`, `P until Q`, `P unless Q`, `P leadsto Q` | need parentheses to combine |

`and` and `or` chain (`P and Q and R`). The level 5 operators don't: write
`(P until Q) until R` or `P until (Q until R)`; `P until Q until R` is an
error, and so is mixing two of them without parentheses.

- `P until Q`: Q eventually holds, and P holds in every state before it
  (strong until).
- `P unless Q`: weak until. `P until Q` requires Q to happen. `P unless Q`
  does not: if Q never happens, P must hold forever. Once Q happens,
  neither operator constrains P afterward. It is not "P if not Q": in
  `x == 0 unless done`, a state with `x == 1` before `done` fails it.
- `P leadsto Q`: `always (P implies eventually Q)`.
- `implies`, `until`, `unless`, `leadsto` and `possibly` are keywords only in
  an assertion's return, so they can still be used as names elsewhere.

**Atoms.** Each largest part of the formula with no temporal operator is an
ordinary expression (it may call funcs), evaluated in every state.
**Locals are recomputed in every state**: they are definitions, not
snapshots. So `v = x` then `return eventually x > v` compares `x` with
itself and is always false.

**Parentheses.** Prefix operators bind tightest, so
`always x >= 0 and y >= 0` would mean `(always x >= 0) and y >= 0`. That is
an error; write `always (x >= 0 and y >= 0)`. The same holds for
`eventually`, `possibly` and `not always` on the left of any binary
operator.

**One formula per value.** A `for` clause on the header checks one instance
per value, named like `Answered[0]`. Iterables and filters may use only
constants and builtins, and are evaluated once, before `Init`. The targets
are names; with several, like `for a, b in PAIRS`, each value must be a
tuple or list of that length. Several clauses nest in order, and a later
clause can use an earlier one's names. Inside the assertion (its filters,
later clauses and body), a header name shadows a constant with the same
name, as a loop variable would:

```python
assertion Answered for c in range(NUM_CLIENTS):
    return pending[c] leadsto not pending[c]

assertion Replicated for k in KEYS for r in REPLICAS if r != PRIMARY:
    return written[k] leadsto r in copies[k]
```

A `for` clause also works on prefixed assertions:

```python
always eventually assertion Copied for k in KEYS for r in REPLICAS if r != PRIMARY:
    return r in copies[k]
```

`return always P`, `return always eventually P` and
`return eventually always P` (with P free of temporal operators) are the
same checks as the prefixed `always`, `always eventually` and
`eventually always` assertions.

**One return.** The body computes locals, then returns one formula. A
formula can't be chosen with `if`:

```python
assertion Progress:
    if MODE == 1:                 # error: a single return, as the last statement
        return always x >= 0
    return eventually x == 2
```

Instead, use one of these:

```python
# Separate assertions, when the cases are separate properties.
assertion Bounded:
    return always x >= 0

assertion Reaches:
    return eventually x == 2

# A local for the non-temporal part.
assertion Progress:
    ready = MODE == 1 and x >= 0
    return ready leadsto x == 2

# Connectives. An atom outside every temporal operator, such as MODE == 1
# here, is evaluated in the first state only.
assertion ByMode:
    return (MODE == 1 and always x >= 0) or (MODE != 1 and eventually x == 2)
```

**Common patterns.** For a request that is made and then served:

| Pattern | Formula | Meaning |
|---|---|---|
| Invariance | `always (served implies requested)` | never served without being requested |
| Absence | `always not (served and not requested)` | the bad state never occurs |
| Existence | `eventually served` | served at some point |
| Response | `requested leadsto served` | every request is eventually served |
| Precedence | `(not served) unless requested` | not served before it's requested; it may never be requested |
| Strict precedence | `(not served) until requested` | requested at some point, and not served before then |
| Stays true | `always (served implies always served)` | once served, served forever |
| Stability | `eventually always served` | eventually settles with served true |
| Recurrence | `always eventually served` | served infinitely often |
| Constrained response | `always (requested implies (requested until served))` | once requested, stays requested until served |
| Held until released | `always (held implies (held unless released))` | once held, stays held until released, or forever |
| Conditional | `(always eventually requested) implies (always eventually served)` | if requested infinitely often, served infinitely often |
| Absence after | `always (basic implies always not refunded)` | once basic, never refunded, whatever happens next |

**Properties that start from a condition.** `always (P implies F)` checks
the formula F from every state where P holds: a precondition for the
property. It replaces a history variable in the model. For example, a basic
ticket can't be refunded, but it can be upgraded to premium, which can. The
invariant `not (cabin == "basic" and refunded)` misses the
upgrade-then-cancel loophole, because the ticket is premium by the time it
is refunded. The formula talks about every basic ticket's future instead:

```python
assertion BasicNeverRefunded:
    return always (cabin == "basic" implies always not refunded)
```

It fails, and the counterexample is the loophole: buy basic, `Upgrade`,
`Cancel`. F can be any formula: `always Q` (safety after P),
`eventually Q` (that is `P leadsto Q`), `possibly Q`, or `Q unless R`.
See `09-20`.

`until` is strong and `unless` is weak: `P unless Q` means
`(P until Q) or always P`. Like any formula, a bare `P unless Q` is judged
from the first state only; to check it from every state where P starts,
write `always (start implies (P unless Q))`, as in the held-until-released
pattern.

**Possibility.** The other operators are linear-time, as in LTL: they
describe each fair run. `possibly` is the one branching-time operator,
CTL's EF: `possibly P` holds in a state when some path from it, of zero or
more steps, reaches a state where P holds. It says P *can* happen,
never that it *will*: the path may take any action, fair or not. The
operators around it keep their meaning over fair runs:

```python
# From every booked state, cancelling is still possible.
assertion CanCancel:
    return always (booked implies possibly cancelled)

# The system can always get back to idle.
assertion CanReset:
    return always possibly status == "idle"
```

```python
action Init:
    x = 0

atomic action Leave:        # not fair
    x = 1

atomic fair action Stay:
    x = 0

assertion CanLeave:
    return always possibly (x == 1)   # passes: Leave is a path to x == 1

assertion WillLeave:
    return eventually (x == 1)        # fails: a fair run can repeat Stay forever
```

- What follows `possibly` is a condition on a state: expressions combined
  with `and`, `or`, `not`, `implies` and nested `possibly`. Temporal
  operators can't appear inside it, so `possibly (always P)` is an error,
  and `possibly (eventually P)` is written `possibly P`.
- The path never takes a crash: recovery that needs a fault isn't something
  a user can count on. States reached after a crash are still checked by an
  enclosing `always`.
- `exists eventually P` is another spelling of `possibly P`. An
  `exists assertion` is close to `possibly` checked in the initial state,
  except that it also counts states reached by a crash.
- `next_states()` looks one step ahead; `possibly` looks any number of
  steps ahead.
- When a formula with `possibly` fails, a note under the assertion's name
  gives the step of the counterexample after which that `possibly` is
  false.
- An assertion has at most 64 atoms. Each distinct condition counts once,
  and each use of `possibly` adds one, so
  `always (possibly ready and possibly recovered)` uses four.

**Limitations.**
- Formulas are checked by the default (strict) liveness checker only, not
  with `liveness: eventual`, simulation or `--experimental_no_graph`.
- Only one `return`, at the end (see below).
- Temporal operators and `implies` can't be stored in locals.
- `for` clauses can't iterate over symmetric domains yet.
- There is no release operator (LTL R). `P R Q` is `Q unless (P and Q)`.
- Reference examples: `09-14` (passing) and `09-15` (a violation);
  for `possibly`, `09-16` (passing) and `09-17` (a violation); for
  `unless`, `09-18`; for a property that starts from a condition, `09-20`;
  for `for` clauses, `09-21`.

### Assertions Inside a Role

A temporal assertion declared inside a role is checked for **every instance
of the role on its own**. `self` is the instance being checked.

```python
role TaskRunner:
    action Init:
        self.status = "running"

    atomic fair action Finish:
        require self.status == "running"
        self.status = "done"

    assertion FinishesUnlessDeleted:
        return self.status == "running" leadsto (self.status == "done" or self.__deleted__)
```

**Which assertions.** Any formula assertion (`leadsto`, `until`,
`unless`, `always (...)`, `eventually (...)`, ...) and the prefixed
`always eventually` and `eventually always` forms. Prefixed `always`,
`exists` and `transition` assertions are rejected inside a role for now;
declare them at the top level and loop over the instances (see
[Workarounds](#workarounds)).

**When an instance's check starts.** At the step that creates it (or at
`Init`). States before that don't count, so a formula is judged from the
instance's birth. This also holds for safety properties written as
formulas: `return (phase == 1) unless self.done` only looks at states from
the instance's creation on.

**What counts as alive.** An instance is alive while it can be reached from
the state: a global, another role's field, a message, or a local of a
thread that is still running (so a running action keeps its role alive
until it ends). It is deleted at the step where it stops being reachable.
A role held only by a thread that crashes is deleted at the crash. A
value an action returns isn't part of the state, so a role held only by
a return is deleted at the step that returns it. An instance created and
dropped inside one atomic step (or created and only returned) is never
seen between steps, and its assertion is skipped.

**After deletion.** The rest of the system keeps running, under the same
fairness, and the assertion keeps being checked:
- `self` keeps the values it had at the end of the step that deleted it.
  Everything reached through `self`, including other roles, stays as it
  was then. Globals keep changing.
- `self.__deleted__` reads `True` (and `False` while the instance is
  alive). Use it to allow deletion, as above: without
  `or self.__deleted__`, a runner killed while running never finishes and
  the assertion fails.
- Because fields freeze, "keeps being X" properties can pass for a deleted
  instance that stopped being X only in the sense of no longer existing.
  Add `not self.__deleted__` where that matters.
- A new instance that reuses a deleted one's `__id__` is a different
  instance. It is checked on its own, and fairness owed to the old one
  does not pass to it.

**Fairness and `@assume`.** Role actions are fair per instance, as usual.
`@assume` works on role assertions the same way as on top-level ones.

**Limitations.**
- Not checked in simulation mode (the run prints a warning). Refused with
  `liveness: eventual`, `liveness: nondeterministic` and
  `--experimental_no_graph`, which don't check temporal formulas.
- Not supported yet on `symmetric` roles, or with `possibly`.
- An assertion runs on a private copy of the state: anything it writes is
  discarded.
- Reference example: `09-23`.

### Incremental Liveness Checking (experimental)

By default, liveness assertions and formulas are checked once the whole
state space is explored. With `--experimental_incremental_liveness`, the
checker also checks the part explored so far each time the explored node
count doubles, and stops at the first violation:

```bash
./fizz --experimental_incremental_liveness spec.fizz
```

- It never changes a verdict. A violation found early is a real one, and a
  run with no violation still ends with the usual full check. Only *when* a
  failure is reported changes.
- It helps most on large models where the bad run sits close to `Init`.
- Formulas with `possibly` are checked at the end only.
- It needs the default BFS exploration and strict liveness. It is refused
  with simulation, an explicit `--experimental_processed_queue` and
  `--experimental_no_graph`, and has no effect with `liveness: eventual`.
  It turns off the default processed queue.
- Reference example: `09-19` (the flag is in its `flags.txt`).

---

## Data Structures

### Lists

Ordered, mutable collections:

```python
items = []
items.append(1)
items.insert(0, 2)
items.remove(1)
item = items.pop()
```

### Sets

Unordered collections of unique hashable elements:

```python
s = set()
s.add(1)
s.discard(2)
union = s1.union(s2)
intersection = s1.intersection(s2)
```

### Dicts

Key-value pairs (keys must be hashable):

```python
d = {}
d["key"] = "value"
value = d.get("key", default)
keys = d.keys()
values = d.values()
```

### Generic Collections

For non-hashable elements:

```python
# Generic set (allows dicts, lists as elements)
gs = genericset()
gs.add([1, 2, 3])
gs.add({"key": "value"})  # Dicts allowed

# Generic map (allows dicts, lists as keys)
gm = genericmap()
gm[[1, 2]] = "value"
gm[{"id": 1}] = "data"    # Dict keys allowed
```

**Limitations - Use in local scope only**:

```python
# ❌ WRONG: Generic collections in global state
action Init:
    global_set = genericset()  # Bad - state hashing issue

# ✅ CORRECT: Generic collections in local scope
atomic action Process:
    local_set = genericset()   # OK - local variable
    local_set.add([1, 2])
    process(local_set)
```

**Why this limitation**:
- Model checker needs to hash states for comparison
- Non-hashable types can't be hashed efficiently
- Use for temporary computation only

**When to use each**:
- Use `set`/`dict` when elements/keys are hashable (numbers, strings, tuples)
- Use `genericset`/`genericmap` when you need non-hashable elements (lists, dicts, records)
- Keep generic collections in local function/action scope

### Bags (Multisets)

Collections allowing duplicates:

```python
b = bag()
b.add(1)
b.add(1)  # Can add duplicates
count = b.count(1)  # Returns 2
```

### Enums

Named constants:

```python
State = enum('INIT', 'RUNNING', 'DONE')
current = State.INIT

# Iterate over enum values
for state in dir(State):
    # Process each state
```

### Records

Mutable named structures:

```python
msg = record(id=1, payload="data")
msg.id = 2  # Mutable
```

### Structs

Immutable named structures (Starlark):

```python
config = struct(timeout=30, retries=3)
# config.timeout = 60  # ERROR: immutable
```

---

## Control Flow

### If-Elif-Else

```python
if condition1:
    # Branch 1
elif condition2:
    # Branch 2
else:
    # Default branch
```

### For Loops

Can be atomic, serial, or parallel:

```python
# Atomic: all iterations together
atomic for i in range(10):
    counter = counter + 1

# Serial: yield between iterations
serial for item in items:
    process(item)

# Parallel: concurrent iterations
parallel for i in range(3):
    results[i] = compute(i)
```

### While Loops

```python
while counter < 10:
    counter = counter + 1
    # Yields after each iteration (if serial context)
```

### Break and Continue

```python
for i in range(10):
    if i == 5:
        break  # Exit loop
    if i % 2 == 0:
        continue  # Skip to next iteration
    process(i)
```

### Checkpoints

Checkpoints are visualization breakpoints for debugging and exploration:

```python
action Process:
    step1 = prepare()
    `checkpoint`  # Explicit breakpoint
    step2 = execute()
    `checkpoint`  # Another breakpoint
    step3 = finalize()
```

**Default checkpoints** (automatically created):
- At the start of each action
- At non-deterministic choices (`any`, `oneof`)
- At yield points

**Use cases**:
- Step-through debugging in explorer
- Creating meaningful visualization points
- Breaking down complex actions into observable steps

**Note**: Checkpoints don't affect execution semantics, only visualization

**Reference**: [99-01-checkpoints](99-01-checkpoints/) for a complete example

---

## Nondeterminism

### Any Statement

Nondeterministically chooses from a collection:

```python
# Choose one value
value = oneof [1, 2, 3, 4, 5]

# Choose with condition
value = oneof [x for x in options if x != previous]

# Choose from range
index = oneof range(10)
```

**Behavior**: Model checker explores all possible choices

**Important**: If no elements match the condition, the action is **disabled**:

```python
atomic action ProcessLargeValues:
    # If all values are <= 10, this action is disabled
    x = oneof [1, 2, 3, 4, 5] if x > 10
    # This line never executes
```

**Use case**: Conditional action enabling based on available choices

### Fairness with Oneof

```python
# Fair choice (eventually tries all)
fair action Choose:
    value = fair oneof options
```

### Choosing a Value Before a Block

To run a block with a chosen value, assign the choice and write the block's
statements after it:

```python
n = oneof nodes
require status[n] == "active"
status[n] = "done"
```

The loop-like block form `oneof n in nodes:` (and `any n in nodes:`) was
removed in FizzBee 2.0 and is now a parse error. It chose one value; it never
iterated. To run a block once for every value, use `for n in nodes:`.

### Oneof: Two Meanings

`oneof` is used in two distinct but related ways:

```python
# 1. Choose a value from a collection (∃ — existential)
x = oneof [1, 2, 3]          # picks one value, assigns it

# 2. Choose a branch to execute (∨ — disjunction)
oneof:
    x = 1
    x = 2
    x = 3
```

Both mean "nondeterministically pick one". The syntax makes the semantics clear:
- `x = oneof collection` → pick an element (existential choice)
- `oneof:` block → pick a branch (disjunctive choice)

**Note**: `any` is no longer an alias of `oneof` (removed in FizzBee 2.0). It is
only Python's builtin. `x = any collection` and `x = any(...)` are parse errors
that suggest `x = oneof collection`, or `x = bool(any(...))` for the builtin.

---

## State Management

### Global State Variables

Variables defined in top-level `Init` action are automatically global:

```python
action Init:
    # These are global state variables
    counter = 0
    items = []
    config = {}

atomic action Increment:
    # Access global state directly
    counter = counter + 1
```

**No `global` keyword needed** - state variables are automatically accessible everywhere.

### Top-Level Constants

Variables defined at the top level (outside actions) are read-only constants:

```python
# Constants (read-only)
MAX_VALUE = 100
TIMEOUT = 30

action Init:
    # State variables (read-write)
    counter = 0
```

### Local Variables

Variables in functions/actions (not in Init) are local:

```python
atomic func process():
    temp = 100  # Local variable (not in state)
    return temp * 2
```

### Role State

Only `self.*` variables in roles are part of state:

```python
role Example:
    action Init:
        self.state_var = 0  # Part of state
        local_var = 100     # NOT in state
```

---

## Fault Injection

**FizzBee's key differentiator**: Automatic fault injection at yield points.

### Crash on Yield

By default, crashes can happen at any yield point:

```python
action MultiStep:
    step1 = True  # Yield - crash possible
    step2 = True  # Yield - crash possible
    step3 = True  # Yield - crash possible
```

**Model checker explores**:
- Normal execution (all steps complete)
- Crash after step1
- Crash after step2
- All combinations

### Enabling Crash Injection

```yaml
---
options:
  crash_on_yield: true  # Default
---
```

### Disabling Crash Injection

**Globally**:
```yaml
---
options:
  crash_on_yield: false
---
```

**Per-action**:
```yaml
---
action_options:
  CriticalPath:
    crash_on_yield: false
---
```

### Message Loss in RPC

When roles call each other, messages can be lost:

```python
role Client:
    action SendRequest:
        response = server.process()
        # Message can be lost:
        # 1. Request never sent
        # 2. Request sent, server processes, response lost
        # 3. Success (both ways)
```

**Automatic simulation** of:
- Network failures
- Process crashes
- Timeouts

### Ephemeral vs Durable State

```python
@state(ephemeral=['cache'])
role Server:
    action Init:
        self.disk_data = 0  # Durable
        self.cache = 0      # Ephemeral

    action Process:
        self.disk_data = self.disk_data + 1
        self.cache = self.cache + 1
        # If crash here:
        # - disk_data preserved
        # - cache reset to 0
```

### When Faults Are Injected

**Injected automatically**:
1. Message loss (role-to-role communication)
2. Thread crash (at yield points)
3. Process crash (ephemeral state loss)

**NOT injected (model explicitly)**:
1. Byzantine faults
2. Message duplication
3. Disk corruption
4. Message reordering

---

## Configuration

### Options

Global configuration in YAML frontmatter:

```yaml
---
# Global options
options:
  max_actions: 100              # Max total action executions
  max_concurrent_actions: 2     # Max actions running in parallel
  crash_on_yield: true          # Enable crash fault injection (default: true)

# Deadlock detection
deadlock_detection: true        # Enable deadlock checking (default: true)
                                # Set to false if deadlock is expected/acceptable

# Liveness checking
liveness: "false"               # Disable liveness checking
# liveness: "strict"            # Enable strict liveness checking
# liveness: true                # Enable liveness checking

# Custom seed for reproducibility
seed: 12345                     # Optional: for reproducing specific runs
---
```

**Available global options**:

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `max_actions` | int | unlimited | Total action executions before stopping |
| `max_concurrent_actions` | int | `2` | Maximum actions running in parallel, counted across all actions. `-1`: no limit, with [capped threads](#capped-threads-any-number-of-concurrent-actions) |
| `crash_on_yield` | bool | `true` | Enable automatic crash injection at yield points |
| `deadlock_detection` | bool | `true` | Check for deadlock states |
| `liveness` | string/bool | `false` | Liveness checking mode: `"false"`, `true`, `"strict"` |
| `seed` | int | random | Random seed for reproducible runs |

**Common configurations**:

```yaml
# Fast exploration (no crashes)
---
options:
  crash_on_yield: false
  max_concurrent_actions: 1
---

# Thorough testing
---
options:
  crash_on_yield: true
  max_concurrent_actions: 3
liveness: "strict"
deadlock_detection: true
---

# Debugging specific scenario
---
options:
  max_actions: 50
seed: 12345
---
```

### Action-Level Options

Override options per action:

```yaml
---
action_options:
  HighFrequency:
    max_actions: 50             # Limit this action

  CriticalPath:
    crash_on_yield: false       # No crashes for this

  BackgroundTask:
    max_concurrent_actions: 1   # Only one at a time
---
```

**`max_concurrent_actions` per action** adds a limit for that action; it doesn't replace the global one. The global limit still caps the total number of running actions, so a per-action value above it has no effect: with the default global `2`, `Withdraw: max_concurrent_actions: 4` still runs at most two. Raise the global limit too. The exception is `-1`: an action with `-1` runs as [capped threads](#capped-threads-any-number-of-concurrent-actions), which don't count toward the global limit.

**For role actions**, use special notation:

```yaml
---
action_options:
  # Limit across ALL Server instances combined
  "Server.Process":
    max_actions: 10

  # Limit PER Server instance
  "Server#.Process":
    max_concurrent_actions: 1   # Each instance runs at most 1

  # Thread example: disable crashes, limit concurrency per thread
  "Thread.Run":
    crash_on_yield: false
  "Thread#.Run":
    max_concurrent_actions: 1   # Only 1 Run per Thread instance
---
```

**Notation**:
- `"Role.Action"` - Limits apply **across all instances** of the role
- `"Role#.Action"` - Limits apply **per individual instance** of the role
- Top-level actions - Use action name directly (no quotes needed)

**Example**:

```python
role Worker:
    action Process:
        # Do work
        pass

action Init:
    workers = [Worker(), Worker(), Worker()]

# With "Worker.Process": max_actions: 5
# → Total of 5 Process actions across all 3 workers

# With "Worker#.Process": max_actions: 5
# → Each worker can execute Process 5 times (15 total possible)
```

### Configuration Precedence

1. Action-specific options (highest priority)
2. Global options
3. Default values (lowest priority)

---

## Symmetry Reduction

**Symmetry reduction** is a powerful technique to reduce state space by exploiting symmetries in the model. When values or role instances are truly interchangeable, the model checker can treat permutations as equivalent, dramatically reducing the number of states to explore.

### Symmetric Values (Legacy)

> **Recommendation**: Prefer the [Symmetry Module API](#symmetry-module-api-advanced) for new models. It provides finer-grained control (nominal, ordinal, interval, rotational) and additional features (reflection, divergence, segments). The legacy `symmetric_values()` is equivalent to materialized nominal symmetry:
> ```python
> # Legacy
> KEYS = symmetric_values('k', 3)
> # Equivalent new API
> KEYS = symmetry.nominal(name="k", limit=3, materialize=True).values()
> ```

Use `symmetric_values()` to create interchangeable IDs:

```python
# Create symmetric values
KEYS = symmetric_values('k', 3)  # Creates k0, k1, k2
PROCESS_IDS = symmetric_values(5)  # Creates 0, 1, 2, 3, 4

action Init:
    switches = {}
    for k in KEYS:
        switches[k] = 'OFF'

atomic action TurnOn:
    key = oneof KEYS
    switches[key] = 'ON'
```

**Benefits**: States where `k0=ON,k1=OFF` and `k1=ON,k0=OFF` are recognized as equivalent.

**Example reduction**: With 3 processes, instead of exploring all permutations, only canonical states are explored.

**Reference**: [16-01-symmetric-values](16-01-symmetric-values/)

### Symmetric Roles

Mark roles as symmetric when instances are indistinguishable:

```python
NUM_WORKERS = 3

symmetric role Worker:
    action Init:
        self.status = Status.IDLE

    atomic action DoWork:
        self.status = Status.BUSY

action Init:
    # CRITICAL: Use bag() or set(), NOT list()
    workers = bag()
    for i in range(NUM_WORKERS):
        workers.add(Worker())
```

**Benefits**: Model checker recognizes role instance permutations as equivalent.

**Reduction factor**: For N symmetric role instances, state space reduces by factor of N! (factorial).

**Examples**:
- 2 workers: 2! = 2x reduction (~50%)
- 3 workers: 3! = 6x reduction (~83%)
- 4 workers: 4! = 24x reduction (~96%)

**Reference**: [16-02-symmetric-roles](16-02-symmetric-roles/)

### Critical Pitfall: Lists Break Symmetry

**WRONG - defeats symmetry**:
```python
symmetric role Node:
    # ...

action Init:
    nodes = []  # ❌ Lists are order-dependent!
    for i in range(NUM_NODES):
        nodes.append(Node())
```

**CORRECT - preserves symmetry**:
```python
symmetric role Node:
    # ...

action Init:
    nodes = bag()  # ✅ Bags are order-independent
    for i in range(NUM_NODES):
        nodes.add(Node())
```

**Why**: Lists preserve element order, so `[n0, n1]` ≠ `[n1, n0]`. This breaks symmetry reduction even with `symmetric role`.

**Fix**: Always use `bag()` or `set()` with symmetric roles, never `list()`.

**Reference**: [16-03-list-vs-bag-pitfall](16-03-list-vs-bag-pitfall/)

### When to Use Symmetry

**Use symmetric values/roles when**:
- All instances start in identical states
- Instances are truly indistinguishable
- Identity doesn't matter for correctness
- Order is not semantically meaningful

**Don't use when**:
- Instances have different initial states
- Some instances have special roles (leader, coordinator)
- Instance identity is semantically meaningful
- Order matters for the algorithm

### Order-Independent Collections

For maximum symmetry reduction:

```python
# Prefer bags over lists when order doesn't matter
nodes = bag()  # vs nodes = []

# Use sets for unique elements
completed = set()  # vs completed = []

# Dictionaries with symmetric keys work well
data = {}
for k in symmetric_values('k', 3):
    data[k] = initial_value
```

**Reference**: Compare state spaces in [16-04-symmetry-comparison](16-04-symmetry-comparison/)

### Measuring Impact

To see symmetry reduction in action:

1. Run without symmetry:
   ```python
   role Process:  # Regular role
       # ...

   action Init:
       processes = []  # List
   ```

2. Run with symmetry:
   ```python
   symmetric role Process:  # Symmetric role
       # ...

   action Init:
       processes = bag()  # Bag
   ```

3. Compare state/node counts in output

**Reference**: [16-04-symmetry-comparison](16-04-symmetry-comparison/) provides side-by-side comparison

### Symmetry Module API (Advanced)

The `symmetry` module provides fine-grained control over symmetric value domains with four symmetry types, each preserving different mathematical structure. Unlike `symmetric_values()` (which is nominal-only), the module lets you declare what operations are meaningful for your domain, enabling more aggressive state space reduction.

#### Quick Reference

| Type | Allowed Ops | Canonicalization | Typical Use |
|:---|:---|:---|:---|
| `nominal` | `==`, `!=` | Permutation of IDs | User IDs, session tokens |
| `ordinal` | `==`, `!=`, `<`, `>`, `<=`, `>=` | Rank squashing (0,1,2,...) | Logical timestamps, priorities |
| `interval` | `==`, `!=`, `<`, `>`, `<=`, `>=`, `+int`, `-int`, `val-val` | Zero-shifting (subtract min) | Sequence numbers, counters |
| `rotational` | `==`, `!=`, `+int`, `-int`, `val-val` | Rotate to lex-smallest set | Ring positions, clock arithmetic |

#### Constructors

```python
symmetry.nominal(name, limit, materialize=False)
symmetry.ordinal(name, limit, reflection=False, materialize=False)
symmetry.interval(name, divergence=None, limit=None, start=0, reflection=False, materialize=False)
symmetry.rotational(name, limit, materialize=False, reflection=False)
```

**Parameters**:
- `name` (string): Domain identifier, used in value display (e.g., name="ts" produces ts0, ts1, ...)
- `limit` (int): Maximum number of values in the domain
- `divergence` (int, interval only): Maximum allowed spread (max - min). If only `divergence` given, `limit = divergence + 1`. If only `limit` given, `divergence = limit - 1`.
- `start` (int, interval only): Starting value for first allocation (default 0)
- `reflection` (bool): Enable mirror-state equivalence (not available for nominal)
- `materialize` (bool): Pre-populate all `limit` values at declaration time. When true, `fresh()` is disallowed.

#### Methods by Type

| Method | Nominal | Ordinal | Interval | Rotational | Description |
|:---|:---:|:---:|:---:|:---:|:---|
| `fresh()` | Y | Y | Y | Y | Allocate new canonical value |
| `values()` | Y | Y | Y | Y | List active values (sorted) |
| `choose()` | Y | - | - | Y | Deterministic default value (like TLA+ CHOOSE) |
| `choices()` | Y | - | - | Y | `values()` + one `fresh()` |
| `min()` | - | Y | Y | - | Smallest active value or fresh |
| `max()` | - | Y | Y | - | Largest active value or fresh |
| `segments(after?, before?, include_points?, gt?, ge?, lt?, le?)` | - | Y | - | - | Gaps between active values, optionally with existing values as points |

#### Nominal Symmetry

Values are unordered and interchangeable. Only equality testing is allowed. The model checker treats any permutation of IDs as equivalent.

```python
IDS = symmetry.nominal(name="id", limit=3)

action Init:
    cache = {}

atomic action Put:
    id = oneof IDS.choices()  # existing IDs + one fresh
    cache[id] = "data"
```

`fresh()` allocates the smallest unused ID (canonical form). `choices()` returns all active values plus one fresh value if the limit allows -- use with `oneof` for nondeterministic selection. `choose()` returns a deterministic default value (like TLA+'s CHOOSE) -- use it when you need an initial value, not for nondeterministic selection.

**Reference**: [16-05-nominal-symmetry](16-05-nominal-symmetry/)

#### Ordinal Symmetry

Values are ordered but only relative rank matters. Distances between values are not preserved. The model checker squeezes values to dense ranks (0, 1, 2, ...).

```python
TIMES = symmetry.ordinal(name="ts", limit=4)

action Init:
    events = []

atomic action RecordEvent:
    # fresh() appends after max; min()/max() return the extremes.
    t = TIMES.fresh()
    events = events + [t]

atomic action ProcessEvent:
    require len(events) > 0
    events = events[1:]     # frees a slot for fresh() again
```

`fresh()` always allocates a value greater than all existing values (tail append). Use `segments()` to insert between existing values (see below).

**Reference**: [16-06-ordinal-symmetry](16-06-ordinal-symmetry/)

##### Ordinal Segments (Gap Insertion)

`segments()` returns gap objects between active values. Each gap has a `fresh()` method to allocate a value within that range.

```python
TIMES = symmetry.ordinal(name="ts", limit=6)

action Init:
    t_start = TIMES.fresh()
    t_end = TIMES.fresh()

atomic action InsertBetween:
    # segments(after=v, before=v) filters to gaps in range.
    # Ordinal gaps are always non-empty (the domain is dense).
    gaps = TIMES.segments(after=t_start, before=t_end)
    gap = oneof gaps
    t = gap.fresh()  # guaranteed: t_start < t < t_end
```

With N active values, `segments()` returns N+1 gaps: a head gap (before first), body gaps (between consecutive pairs), and a tail gap (after last). Ordinal gaps are always non-empty since the domain is dense. You can insert into the same gap as many times as you like along a path: the model checker respaces the stored values by rank when a gap gets too small, which keeps their order.

**Reference**: [16-07-ordinal-segments](16-07-ordinal-segments/)

##### Choosing an Existing or New Ordinal Value

`segments(include_points=True)` also returns each existing value as a point segment, interleaved with the gaps in rank order. `value()` resolves the chosen segment: a point returns its existing value, and a gap allocates a new value in that position.

```python
TIMES = symmetry.ordinal(name="ts", limit=3)

action Init:
    deadline = TIMES.fresh()

atomic action Observe:
    # (-inf, deadline)  [deadline]  (deadline, +inf)
    seg = oneof TIMES.segments(include_points=True)
    t = seg.value()   # t < deadline, t == deadline, or t > deadline
```

- With N active values this gives 2N+1 choices: N points and N+1 gaps.
- `value()` on a gap allocates once; calling it again on the same segment returns the same value. At the limit it disables the transition, like `fresh()`.
- `seg.is_point` tells points from gaps. `fresh()` on a point is an error.
- Bounds: `gt`/`lt` exclude the bound, `ge`/`le` include it, and the bound must be a value from the same domain (it need not still be active). Only gaps that lie entirely in range are returned, so an empty or reversed range returns an empty list, and `oneof` over it disables the transition. `after`/`before` are aliases of `gt`/`lt`. For example, `segments(include_points=True, ge=t_start, lt=t_end)` offers `t_start`, every value up to `t_end`, and every gap between them.
- Resolve a segment in the action that selected it. If other values are inserted into its gap before `value()` runs, the new value still lands between the segment's endpoints, but its position relative to those newer values is arbitrary.

**Reference**: [16-14-ordinal-segment-points](16-14-ordinal-segment-points/)

#### Interval Symmetry

Values are ordered and distances are meaningful. Supports arithmetic on values. The model checker normalizes by subtracting the minimum (zero-shifting), so `{5,7,8}` and `{0,2,3}` are equivalent.

```python
TICKS = symmetry.interval(name="t", limit=6)

action Init:
    t1 = TICKS.min()
    t2 = TICKS.min()   # same value as t1

atomic fair action Tick1:
    t1 = t1 + 1        # val + int -> val

atomic fair action Tick2:
    t2 = t2 + 1
```

**Arithmetic**: `val + int` and `val - int` produce new symmetric values. `val1 - val2` produces a plain `int` (the distance). Only the gap pattern matters -- the model checker recognizes that `{t1=0,t2=3}` is equivalent to `{t1=100,t2=103}`.

**Reference**: [16-08-interval-symmetry](16-08-interval-symmetry/)

##### Divergence (Bounding Spread)

The `divergence` parameter limits `max - min` across all active values. Transitions that would exceed this bound are pruned from the state space.

```python
# max spread of 3: states where (max - min) > 3 are unreachable
SEQ = symmetry.interval(name="s", divergence=3)

action Init:
    head = SEQ.fresh()     # s0
    tail = SEQ.fresh()     # s1

atomic fair action AdvanceHead:
    head = head + 1        # pruned if head - tail > 3

atomic fair action AdvanceTail:
    require tail < head
    tail = tail + 1
```

**Derivation rules**: Provide `divergence`, `limit`, or both. If only one is given, the other is derived: `limit = divergence + 1` or `divergence = limit - 1`.

**Reference**: [16-09-interval-divergence](16-09-interval-divergence/)

#### Rotational Symmetry

Values are integers mod `limit` (ring positions). Arithmetic wraps around. No ordering operators (`<`, `>` not supported) since the domain is circular.

```python
RING = symmetry.rotational(name="pos", limit=5)

action Init:
    positions = set()

atomic action Place:
    p = RING.fresh()
    positions.add(p)

atomic action Advance:
    p = oneof positions
    next_p = p + 1          # wraps: 4 + 1 = 0 on ring of 5
    if next_p not in positions:
        positions.remove(p)
        positions.add(next_p)
```

The model checker rotates all values by a constant to find the lexicographically smallest set. So `{0,2}`, `{1,3}`, `{2,4}`, `{3,0}`, `{4,1}` are all the same state (gap pattern = {0,2}).

`val1 - val2` returns a plain `int`: `(a - b) % limit`.

**Reference**: [16-10-rotational-symmetry](16-10-rotational-symmetry/)

#### Reflection Symmetry

Setting `reflection=True` makes mirror-image states equivalent. Available for ordinal, interval, and rotational symmetry (not nominal, since nominal has no structure to reflect).

**Interval reflection**: `{t1=0, t2=3}` is equivalent to `{t1=3, t2=0}`. The model checker considers both `v - min` and `max - v` normalizations and picks the canonical one.

```python
# With reflection: "t1 ahead by 3" = "t2 ahead by 3"
TICKS = symmetry.interval(name="t", limit=6, reflection=True)
```

**Rotational reflection**: Clockwise and counterclockwise orientations are equivalent. On a ring of 6, `{0,1}` (gap=1 clockwise) and `{0,5}` (gap=1 counterclockwise) collapse to one state.

```python
# Undirected ring: CW and CCW are equivalent
RING = symmetry.rotational(name="pos", limit=6, reflection=True)
```

**Impact**: For the two-ticker interval example with `limit=6`: without reflection = 11 states, with reflection = 6 states (~45% reduction).

**Reference**: [16-11-reflection](16-11-reflection/)

#### Materialize

With `materialize=True`, all `limit` values exist from the start. `fresh()` is not allowed. Useful when the value set is fixed and known upfront.

```python
NODES = symmetry.rotational(name="n", limit=4, materialize=True)

action Init:
    status = {}
    for n in NODES.values():  # all 4 values available immediately
        status[n] = "idle"
```

Works with all symmetry types. For interval, values start at `start`: e.g., `symmetry.interval(name="x", limit=3, start=10, materialize=True)` creates values 10, 11, 12.

**Reference**: [16-12-materialize](16-12-materialize/)

#### Gotchas and Tips

1. **`fresh()` is deterministic, not nondeterministic.** It always returns the canonical next value. For nondeterministic choice, use `oneof domain.choices()` (nominal/rotational) or `oneof domain.values()`.

2. **Domain methods cannot be called from assertions.** The symmetry context is only available during action execution. Store values in state variables and check those in assertions instead.

3. **Limit enforcement is automatic.** When `fresh()` would exceed the limit, the transition is disabled (pruned from the state graph), not an error.

4. **Divergence enforcement is automatic.** For interval symmetry, transitions that would make `(max - min) > divergence` are pruned, including arithmetic results.

5. **Use `set()` or `bag()` to store symmetric values**, not `list()`. Lists preserve insertion order, which breaks symmetry reduction (same pitfall as with `symmetric role`).

6. **Choosing the right type**:
   - Only need identity? Use **nominal** (maximum reduction).
   - Need ordering but not distances? Use **ordinal**.
   - Need ordering AND distances/arithmetic? Use **interval**.
   - Values wrap around (mod N)? Use **rotational**.

7. **Choosing the right method for your use case**:

   | Use case | Method | Why |
   |:---|:---|:---|
   | **Unique ID per entity** (UUID, primary key) | `id = DOMAIN.fresh()` | Deterministic, exactly one new value. No `oneof` needed. |
   | **Pick from interchangeable pool** (text, color, category) | `v = oneof DOMAIN.choices()` | Explores existing values + one fresh. First call offers only 1 choice (the canonical fresh value), avoiding spurious branching. |
   | **Fixed known set** (ring nodes, enum-like) | `materialize=True` + `oneof DOMAIN.values()` | All values exist upfront. `fresh()` is disallowed. |

   **Why prefer `choices()` over `materialize=True` + `values()` for pools?** With `materialize=True`, the first nondeterministic choice offers all N values even though they are all equivalent (symmetry would collapse them to one canonical state anyway). With `choices()` (default `materialize=False`), the first call offers just 1 fresh value — no unnecessary branching. Subsequent calls offer previously-used values plus one fresh, naturally growing the pool only as needed. The total number of unique states is the same, but `choices()` avoids redundant transitions.

   ```python
   # Recommended: dynamic pool with choices()
   TEXTS = symmetry.nominal(name="task", limit=3)
   text = oneof TEXTS.choices()  # 1st call: [task0]. 2nd call: [task0, task1]. etc.

   # Also valid but creates unnecessary initial branching:
   TEXTS = symmetry.nominal(name="task", limit=3, materialize=True)
   text = oneof TEXTS.values()  # Always: [task0, task1, task2]
   ```

8. **`require` is a guard, not an assertion.** `require cond` disables the transition when `cond` is false -- the action simply doesn't execute. It does **not** report a failure. To check properties, use `always assertion`. Prefer `require` over `if not cond: return` for enabling conditions -- they have the same effect but `require` is more concise and idiomatic.

### Checking Any Number: 0, 1, MANY

> *"The only reasonable numbers are zero, one and infinity."* (Bruce MacLennan, after Willem van der Poel's **Zero One Infinity rule**)

Most specs need a bound, like three clients or two requests in flight, and a bug that needs one more than the bound is missed. Checking every size at once is called **parameterized model checking**. FizzBee does it with **counter abstraction**, as in Pnueli, Xu and Zuck's [(0,1,∞)-counter abstraction](https://www.wisdom.weizmann.ac.il/~verify/publications/2002/PXZ02.html) (CAV 2002): three features track only whether something is 0, 1 or MANY (two or more), so a PASS holds for any number.

We say MANY, not infinity, because every real count is finite. ONE + ONE is MANY, but 1 + 1 is never ∞. MANY − 1 can be ONE, but ∞ − 1 is always ∞. It's the "many" of data modeling, as in one-to-many and many-to-many: more than one, some finite number.

| Feature | What it counts | How to use it | Example |
|:---|:---|:---|:---|
| Cardinality counter | A plain number: readers, messages, items | `cardinality.counter(0)`, `inc()`, `oneof c.dec()` | [17-01](17-01-cardinality-counter/) |
| Capped threads | Concurrent runs of the same action | `max_concurrent_actions: -1` | [17-02](17-02-capped-threads/) |
| MANY roles | Identical instances of a symmetric role | `cardinality.many(Role)` | [17-03](17-03-many-roles/) |

All three follow the same rules:
- **MANY means two or more, nothing else.** You can't ask how many. Write properties that hold for every count: "no client is ahead", "some thread is waiting", not "exactly three".
- **Safety is checked for every count.** A PASS covers any number of readers, threads or members. The rest of the spec keeps its own bounds: an `int` that grows, or `max_actions`, still limits what is explored.
- **A failure may need confirming.** Removing one from MANY can leave one or several, and both are explored, even when the trace so far only added two. So a trace can do things no fixed count allows. Treat a FAILED result as a candidate: rerun it with a fixed count, using the number of copies or members the trace needs, before calling it a real bug.
- **Liveness needs care.** MANY minus one can stay MANY, so the checker sees runs where a count goes down forever. See the liveness notes for the counter; MANY roles don't support liveness assertions yet.
- **Capped threads and MANY roles can't be combined yet.** A MANY role member that is running an action is kept apart from its group, so with no limit on concurrent actions the number of members would have no bound. A spec with `cardinality.many` and `max_concurrent_actions: -1` anywhere stops with an error. A cardinality counter works with either.

### Cardinality Module: Counting Without a Bound

`cardinality.counter(n)` is an immutable counter that keeps only whether a count is 0, 1 or MANY (two or more). Use it when something can grow without a natural bound, such as readers holding a lock, messages in flight, or members in some state, and the spec only cares whether there are none, one or several. One abstract state then stands for every count, so safety results hold for any number, with no artificial bound.

| Call | Result |
|:---|:---|
| `cardinality.counter(n)` | 0, 1 or MANY for `n` = 0, 1 or 2 and more (`n` defaults to 0) |
| `c.inc()` | A new counter: 0 → 1, 1 → MANY, MANY → MANY |
| `c.dec()` | A list of the possible results, for `oneof`: 1 → [0], MANY → [1, MANY]. An error on 0 |
| `c.is_zero()`, `c.is_one()`, `c.is_many()` | Exact checks |
| `bool(c)` | True unless 0 |
| `c == d` | True when both have the same abstract value. MANY == MANY doesn't mean the counts are equal |

```python
action Init:
    pending = cardinality.counter(0)

atomic action Send:
    pending = pending.inc()

atomic action Ack:
    require not pending.is_zero()
    pending = oneof pending.dec()   # MANY may become 1 or stay MANY
```

**Rules:**
- `dec()` returns a list, so write `c = oneof c.dec()`. On MANY both results are real possibilities, which is what makes the abstraction sound.
- Guard every `dec()` with `require not c.is_zero()`. `dec()` on 0 is an error, like a count going negative.
- `+`, `-`, `<` and `int(c)` are errors. `c == 2` is always False, because Starlark compares values of different types as unequal; use the `is_*` methods.
- Counters are values: they can sit in state variables, role fields, dicts, lists and records.

**Liveness.** `dec()` on MANY can return MANY, so the checker sees runs where a counter goes down forever, which no real count can do. For a liveness property that holds once the count stops growing, say both things (see `ReadersDrain` in [17-01-cardinality-counter](17-01-cardinality-counter/)):
- `@assume(finite=[...])` on the assertion, naming the actions that increment the counter, and
- `fair oneof c.dec()`, so MANY eventually becomes ONE.

### Capped Threads: Any Number of Concurrent Actions

By default, at most 2 actions run at once (`max_concurrent_actions: 2`). Set it to `-1` to drop the limit:

```yaml
---
options:
  max_concurrent_actions: -1
---
```

To drop it for one action only, set `-1` for that action under `action_options:` instead.

Threads of that action that are at the same point with the same locals merge into one group of copies, ONE or MANY. ONE + ONE is MANY. When a copy takes a step, it splits off from its group, which keeps ONE or MANY. So the state space stays finite, and the result holds for every number of concurrent runs.

```python
RESERVE = 5

action Init:
    balance = 10

serial action Withdraw:
    ok = balance >= RESERVE     # check: keep a reserve
    if ok:
        balance -= 1            # debit, a separate step

always assertion NeverOverdrawn:
    return balance >= 0
```

The reserve absorbs up to five requests that pass the check together, so overdrawing needs six running at once. With a fixed `max_concurrent_actions` of 5 or less this passes. With `-1` it fails, and you didn't have to guess the right number of threads (see [17-02-capped-threads](17-02-capped-threads/)).

**Rules:**
- An action with a fixed `max_concurrent_actions` of its own keeps ordinary threads and its limit, even when the global setting is `-1`.
- Capped threads don't count toward the global `max_concurrent_actions`, so `-1` on one action lifts its limit even when the global setting is a number. A per-action number above the global one has no effect.
- `--experimental_capped_threads` makes `-1` the default for actions without a limit of their own.
- A capped group can act again and again, as an action that can run forever does. State that grows with each step, such as an `int` counter, must be bounded by the spec, or use a cardinality counter.
- To ask where threads are, use the `threads` module with `.cardinality()`, not `.count()`: `.count()` is an error when a group stands for MANY copies (see [Block Labels and the threads Module](#block-labels-and-the-threads-module) and [19-02-labels-unbounded-threads](19-02-labels-unbounded-threads/)).
- In traces, a step by one copy of a group shows `copies left=…`.

### MANY Roles: cardinality.many

`cardinality.many(Role)` creates one instance of a symmetric role that stands for MANY identical members. Use it when a system has any number of the same kind of participant: clients, workers, replicas, resource managers.

```python
symmetric role Client:
    action Init:
        self.version = 0

    atomic action Sync:
        require self.version < latest
        self.version = latest

action Init:
    latest = 0
    clients = cardinality.many(Client)

atomic action Publish:
    require latest < 2
    latest += 1

always assertion NoClientAhead:
    return all([c.version <= latest for c in clients.representatives()])
```

(See [17-03-many-roles](17-03-many-roles/), and [17-04-bounded-buffer](17-04-bounded-buffer/) for Cargill's bounded buffer, whose notify() deadlock is found without choosing a thread count.)

**How it works.**
- **Split.** When a member acts, or is picked with `oneof`, one member splits off as its own instance. The group keeps ONE or MANY members, and both cases are explored.
- **Merge.** After each step, two groups merge when they are interchangeable: same fields, and swapping them changes nothing else in the state. Their counts add, so ONE + ONE is MANY.
- **Held members stay apart.** A member something refers to on its own, such as a variable, a field, a local, or a thread running one of its actions, doesn't merge until that reference is gone.
- **Traces** show each group's count as `x1` or `xMANY`.

**The population.** `cardinality.many` returns a population, not a list or set.

| Operation | Result |
|:---|:---|
| `c in clients` | True if `c` is a member |
| `oneof clients` | Picks one member; it splits off |
| `clients.representatives()` | One instance per group, for `all()`, `any()` and comprehensions |
| `clients.remove(c)` | Takes member `c` out of the population; `c` must be one member, picked with `oneof` |
| `cardinality.count(clients)` | How many members: a counter that is 0, ONE or MANY |
| `len(clients)`, `clients[i]`, `for c in clients` | Errors: a group stands for an unknown number of members |

`representatives()` returns one instance per group, not per member. Use it for properties about what members look like. Counting it counts groups, which means nothing: `len(clients.representatives())` can be 1 for a million clients.

The same goes for a set, bag or dict that holds members. A merged group is one element or one key, so with `tally` a dict from candidate to a vote counter, `len([c for c in tally if tally[c].is_many()])` is 1 even when MANY candidates each have MANY votes. Asking whether any member matches is reliable; asking how many with `len()` is not.

**Counting members.** `cardinality.count(x)` returns how many members `x` stands for, as a [cardinality counter](#cardinality-module-counting-without-a-bound): 0, ONE or MANY. `x` can be a population, or a list, set or dict of roles (a dict counts its keys). Each group adds its own count, an ordinary role adds one, and a role listed twice is counted once. So the tally question above is asked with:

```python
exists assertion ManyFrontRunners:
    return cardinality.count([c for c in tally if tally[c].is_many()]).is_many()
```

Use the counter's `is_zero()`, `is_one()` and `is_many()` methods on the result.

**Removing members.** `oneof` doesn't take a member out of the population: the member splits off and merges back once nothing holds it. To retire one, remove it:

```python
gone = oneof workers
workers.remove(gone)        # MANY minus one: ONE or MANY
```

From MANY this leaves ONE or MANY, and both are explored. From ONE it leaves none. Removing a whole group, or a role that isn't in the population, is an error. A population made with `cardinality.many` and one removal right away stands for one or more members.

**Where members may be kept.** A member that splits off can be kept anywhere. The group itself, or its members as a whole, can be kept in a set, bag or population, or as dict keys, including inside a tuple or record that is one of those. A group kept where one member is expected (a field, global, list slot or dict value) is an error, because the checker can't tell which member is meant.

**Assertions.**
- Always and exists assertions, and the atoms of temporal formulas, see the merged state.
- Transition assertions and `next_states()` see the state as the step produced it, before merging.
- A check on what members look like is reliable. A check that depends on how many groups there are, or on their IDs, is not.

**Not supported yet** (each stops with an error):
- Liveness (`eventually`) assertions in a spec with MANY roles.
- `max_concurrent_actions: -1` anywhere in the spec (see above).
- Per-instance `action_options` such as `Client#0.Sync` or `Client#.Sync`. Use `Client.Sync`, which counts the whole role.
- `--no-symmetry-reduction`, and returning a group from an action.
- Crashing one member of a MANY group.

**Cost.** A state holds one instance per group, not one per member, so MANY members cost about as much as one, and checking is usually much faster than with a fixed number of symmetric instances. The cost depends only on how many kinds of member the spec tells apart at once, such as working, prepared and aborted resource managers in two-phase commit. A member partway through an action is held apart from its group, so it counts as its own kind until the action ends. That is typically a handful.

**Init** runs once for the group. An Init that depends on the member count, such as one that increments a global counter, is applied once.

### Block Labels and the threads Module

A block can be named with a label. The label inherits the enclosing flow and adds nothing to the state. The `threads` module asks where threads are paused, so properties about "who is in the critical section" or "who is waiting" need no shadow variables (see [19-01-labels](19-01-labels/)).

```python
import threads

serial action UseResource:
    acquire:
        require not locked  # a guard, not a yield point: the next line runs in the same step
        locked = True
    cs:
        atomic:
            pass  # critical section, first step
        atomic:
            pass  # critical section, second step
    release:
        locked = False

always assertion MutualExclusion:
    return threads.inside("UseResource.cs").count() <= 1

exists assertion TwoWaitingWhileLocked:
    return threads.at("UseResource.acquire").count() == 2 and locked
```

As in the textbook layout, the critical section includes neither the acquire nor the release. Threads blocked on the `require` are at `acquire`. A thread holds the lock while it is at `cs`, inside `cs`, or at `release`.

**Paths.** `"Action.label"` for a top-level action or function, `"Role.Action.label"` for a role's, and `"Action"` or `"Role.Action"` for the whole body. A list of paths is a union: each thread is counted once. For a role path, threads of every instance of the role count; pass a role instance to look at that instance only: `threads.inside("Server.Pass.txn", s)`. A path must name one place: a top-level action `Server` with a label `Pass` and role `Server`'s action `Pass` are both `"Server.Pass"`, and that clash is an error when the spec loads.

| Call | Result |
|:---|:---|
| `threads.inside(path, role=None)` | The group of threads inside the region: entered and not yet finished |
| `threads.at(path, role=None)` | The group of threads about to enter the labeled block: their next step starts it. Needs a label |
| `bool(g)` | True if any thread is in the group |
| `g.count()` | The exact number of threads. An error if any thread in the group is a capped group standing for MANY copies |
| `g.cardinality()` | 0, 1 or MANY (two or more). Always right, even for capped threads, but MANY says nothing about how many |
| `threads.current()` | A handle for the running thread (not in assertions) |
| `threads.all()` | Handles for every live thread: threads that have finished their action are left out |
| `threads.children()` | A group of the live branches the running thread forked with `parallel` (not in assertions) |
| `threads.descendants()` | The same, with the branches those branches forked, at any depth, even after a thread in between has ended (not in assertions) |
| `threads.of(state)` | In a transition assertion: the same `inside`, `at` and `all`, on the `before` or `after` side |
| `t.inside(path)`, `t.at(path)` | True or False for one thread |
| `t.copies` | ONE, or for a capped group ONE or MANY |

**Rules:**
- `threads.at` is about where the thread is now, not where it will eventually be. A thread is at a label when its next step starts the block. That includes a thread blocked on the block's first `require`, so waiting threads are `threads.at(...)`. It is false right after a loop body (the loop may go round again) and at a parallel join with branches left.
- A thread is inside a block while any frame on its call stack is in it, so a thread paused in a function called from inside the block is inside it. A thread whose call just returned is at a label when the labeled statement comes right after the call.
- Compare a group's answers, never the group: `threads.inside(p) == True` is always False, because Starlark compares values of different types as unequal. Write `bool(threads.inside(p)) == x`. Comparing two groups is an error.
- With `max_concurrent_actions: -1` for an action, there is no limit on how many of its threads run at once. Threads at the same point with the same locals are merged into a group standing for ONE or MANY copies, so the exact number is not tracked above one. Then use `.cardinality()`, not `.count()`, and remember that MANY means two or more, not any particular number: `not threads.inside("UseResource.cs").cardinality().is_many()` (see [19-02-labels-unbounded-threads](19-02-labels-unbounded-threads/)).
- Groups and handles are for use within one statement. Keeping one in a variable across a yield or a `oneof` is an error; store the count or the bool instead.

**Transition assertions.** As with bare state variables, the bare queries read the after state. `threads.of(before)` reads the before state. Pass the assertion's own argument, whatever it is named:

```python
# A step that moves a thread into cs starts with no thread inside it.
transition assertion EnterCsOnlyWhenFree(before, after):
    was = threads.of(before).inside("UseResource.cs").count()
    now = threads.of(after).inside("UseResource.cs").count()
    entered = now > was
    return not entered or was == 0
```

The view is not a group: ask it a question, as in `bool(threads.of(before).inside(p))`; the view itself is always true. `threads.of` is an error outside a transition assertion, and like a group, its result can't be stored.

For how many threads are in a region, use a group: `.count()`, or `.cardinality()` with capped threads. `threads.all()` is for a property of each thread. There is no current thread in an assertion, so `threads.current()` is an error there:

```python
always assertion EveryThreadInCsHasTheLock:
    return all([locked or not t.inside("UseResource.cs") for t in threads.all()])
```

Don't count threads with `len([t for t in threads.all() if ...])`. It counts handles, and with capped threads one handle can stand for MANY copies, so the count can be too low. Adding up `t.copies` doesn't work either.

---

## Best Practices

### State Space Management

**Always bound your state**:
```python
# ❌ BAD: Unbounded
action Increment:
    counter = counter + 1  # Grows forever!

# ✅ GOOD: Bounded
action Increment:
    if counter >= MAX_VALUE:
        return
    counter = counter + 1
```

**Use modulo for cyclic behavior**:
```python
counter = (counter + 1) % MAX_VALUE
```

### Guard Clauses

Use early returns for enabling conditions:

```python
action Process:
    if not ready:
        return
    if items_empty:
        return
    # Main logic here
```

### Multiple Assignment for Atomicity

Use tuple assignment to update multiple variables atomically:

```python
# ❌ Creates 3 yield points in serial context
action Update:
    a = 1  # Yield point
    b = 2  # Yield point
    c = 3  # Yield point
    # Other actions can run between these

# ✅ Single statement = atomic in serial context
action Update:
    a, b, c = 1, 2, 3  # Single yield point after
    # All three updated together
```

**Use cases**:
- Swapping values: `x, y = y, x`
- Coordinated updates: `min_val, max_val = 0, 100`
- Avoiding intermediate states visible to other actions

**Note**: This applies to serial contexts. In atomic blocks, all statements are atomic anyway.

### Variable Extraction Changes Behavior

Extracting local variables can alter execution order and atomicity:

```python
# Original: Function called every iteration
action Process:
    for i in range(get_count()):  # get_count() called each iteration
        process(i)

# Extracted: Function called once
action Process:
    count = get_count()  # Called once, creates yield point
    for i in range(count):
        process(i)
```

**Impact**:
- Changes when function is evaluated
- Creates additional yield points
- May change behavior if state changes between calls

**Best practice**: Be deliberate about extraction for clarity, but understand the semantic difference.

### Atomic vs Serial

**Prefer atomic when**:
- Operations must complete together
- Modeling transactions
- Reducing state space

**Use serial when**:
- Modeling real sequencing
- Testing crash scenarios
- Exploring interleavings

### Function Calls

**Remember restrictions**:
```python
# Functions must be called from:
# 1. Atomic context
atomic action CallFunc:
    result = my_function()  # OK

# 2. Roles
role MyRole:
    action DoWork:
        result = my_function()  # OK

# NOT from serial actions
action BadExample:
    result = my_function()  # ERROR!
```

### Role Design

**Encapsulate related state**:
```python
# ✅ GOOD: Cohesive role
role Account:
    action Init:
        self.balance = 0
        self.transactions = []

    func deposit(amount):
        self.balance += amount
```

**Mark ephemeral state explicitly**:
```python
@state(ephemeral=['cache', 'temp_results'])
role Worker:
    # Durable state persists across crashes
    # Ephemeral state is lost
```

### Assertions

**Write clear invariants**:
```python
# ✅ GOOD: Clear condition
always assertion BalanceNonNegative:
    return account.balance >= 0

# ❌ BAD: Complex, unclear
always assertion ComplexCheck:
    return (a > 0 and b < 10) or (c == d and e != f)
```

**Use appropriate assertion types**:
- `always`: Safety (invariants)
- `eventually always`: Liveness (termination)
- `exists`: Reachability
- `transition`: State transition properties

### Fairness

**Add fairness for liveness**:
```python
# Without fairness - may starve
action Progress:
    counter = counter + 1

# With fairness - will execute
fair action Progress:
    counter = counter + 1

eventually always assertion EventuallyDone:
    return counter >= 10  # Requires fairness
```

### Crash Injection

**Use selectively**:
```python
# Enable for fault-sensitive paths
options:
  crash_on_yield: true

# Disable for performance modeling
action_options:
  ComputeMetrics:
    crash_on_yield: false
```

---

## Quick Reference

### Common Patterns

**Mutex**:
```python
action AcquireLock:
    require lock_holder == None
    lock_holder = "me"
```

**Producer-Consumer**:
```python
action Produce:
    if len(buffer) >= CAPACITY:
        return
    buffer.append(item)

action Consume:
    require len(buffer) > 0
    item = buffer.pop(0)
```

**Retry with Backoff**:
```python
action Retry:
    if retries >= MAX_RETRIES:
        return
    if attempt():
        success = True
    else:
        retries = retries + 1
```

**Action Coordination with Require and Yield** ([Example 0083](15-02-action-coordination/)):

Use `require` in the middle of an action to wait for conditions set by other actions:

```python
---
deadlock_detection: false
options:
    crash_on_yield: false
---

action Init:
    a = 0

action Step1:
    require a == 0     # Only start when a is 0
    a = 1              # Update a, then yield point
    require a == 2     # Wait here until a becomes 2
    a = 3              # Continue when condition met

action Step2:
    require a == 1     # Only enabled when a is 1
    a = 2              # Set a to 2, unblocking Step1
```

**How this works**:

1. Step1 starts (a == 0), sets a = 1
2. **Yield point** after `a = 1`
3. Step1 thread tries to continue, hits `require a == 2` which **fails**
4. Step1 continuation is **disabled** (not scheduled)
5. Model checker schedules another action
6. Step2 is now **enabled** (a == 1), runs and sets a = 2
7. Step1 can now be **rescheduled**, `require a == 2` passes
8. Step1 continues to set a = 3

**Effect**: Step1 effectively "waits" for Step2 to update the state before continuing

**Use cases**:
- Synchronization between actions
- Handshake protocols
- Multi-phase coordination
- Waiting for preconditions without busy-waiting

**Key insight**: `require` in the middle of an action + yield points = coordination mechanism

**Note**: This pattern explores interleavings where actions wait for each other, useful for modeling synchronization primitives

### Debugging Tips

1. **Start small**: Test with small bounds first
2. **Check state space**: Monitor node/state counts
3. **Use assertions**: Verify invariants as you go
4. **Disable crashes**: Test happy path first with `crash_on_yield: false`
5. **Add NoOp actions**: Prevent deadlocks at terminal states

---

## Standard Library

FizzBee has no `import` statement. A curated set of modules and top-level
builtins is auto-imported globally and is always available. This list is
authoritative — anything not on it is not available.

### Top-level builtins

Always in scope, no qualifier needed:

| Name | Purpose |
| :--- | :--- |
| `struct(field=val, …)` | **Immutable, hashable.** Anonymous struct (`go.starlark.net` `starlarkstruct`). Can be used in `set`s and as `dict` keys. Use when you want a tuple-with-named-fields that participates in hash-based collections. Cannot be mutated after construction. |
| `record(field=val, …)` | **Mutable, NOT hashable.** FizzBee record — ordered and printable in traces. Cannot be used in `set` or as a `dict` key (the hash-based collections will reject it). To put records in collections, use `genericset` / `genericmap`. |
| `enum(NAME1, NAME2, …)` | Enum factory. `Color = enum("RED", "GREEN")` then `Color.RED`. |
| `genericset()` | Set that supports non-hashable values (records, lists, dicts). Implemented via linear scan rather than hashing — minor performance cost, irrelevant at model-checker scale where collections hold a handful of entries. Use this when you need a set of records. |
| `genericmap()` | Map that supports non-hashable keys (records, lists, dicts). Same linear-scan implementation rationale as `genericset`. |
| `bag()` | Mutable multiset (counts duplicates). Methods: `add`, `add_all`, `clear`, `discard`, `pop`, `remove`. |
| `sum(iterable, start=0)` | Sum a list/set/bag/tuple of numbers. Returns `int` if all values are ints, `float` otherwise. Example: `sum([a.balance for a in accounts])`. |
| `symmetric_values(name, n)` | **Legacy.** Use the `symmetry` module instead (see below). |

Plus everything Starlark provides: `len`, `range`, `min`, `max`,
`sorted`, `reversed`, `zip`, `enumerate`, `all`, `print`, `type`, `int`, `str`,
`bool`, `float`, `list`, `dict`, `set`, `tuple`.

**Note on `any`**: `any` is Python's builtin, as in `if any([v > 0 for v in xs]):`.
On the right side of an assignment it is a parse error in FizzBee 2.0, because
before 2.0 `x = any ...` meant `x = oneof ...`. Write `x = bool(any(...))`.

### `math` module

Standard math functions. From `go.starlark.net/lib/math`:

```python
math.sqrt(x)    math.pow(x, y)   math.exp(x)    math.log(x)
math.log10(x)   math.log2(x)     math.fabs(x)   math.mod(x, y)
math.ceil(x)    math.floor(x)    math.round(x)  math.remainder(x, y)
math.sin(x)     math.cos(x)      math.tan(x)
math.asin(x)    math.acos(x)     math.atan(x)   math.atan2(y, x)
math.sinh(x)    math.cosh(x)     math.tanh(x)
math.gamma(x)   math.hypot(x, y)
```

Constants: `math.pi`, `math.e`, `math.inf`, `math.nan`.

### `itertools` module

**Limited subset.** Only the following five functions are available — all
other Python `itertools` names (`accumulate`, `count`, `cycle`, `repeat`,
`groupby`, `islice`, `tee`, `takewhile`, `dropwhile`, etc.) are **not**
implemented and will fail at parse time:

```python
itertools.chain(*iterables)
itertools.combinations(iterable, r)
itertools.combinations_with_replacement(iterable, r)
itertools.permutations(iterable, r=None)
itertools.product(*iterables, repeat=1)
```

**Use these only when the requirements actually call for "any subset of N
participants" or "any pair / any group of K".** Don't reach for them by
default — most actions just pick one element with `oneof`.

**Pattern A — fixed-size subset (assertions / per-pair checks).** Use
`combinations(items, k)` inside a `for` loop. No `oneof` involved; you
iterate every k-sized subset deterministically:

```python
# Raft "log matching" assertion: every pair of nodes must satisfy a property
always assertion LogMatching:
    for pair in itertools.combinations(nodes, 2):
        # ... check pair[0] and pair[1] ...
```

**Pattern B — variable-size subset (nondeterminism in actions).** Build
a list of subsets across allowed sizes, then `oneof` over that list. Pick
the size bounds deliberately:

```python
# Helper — keep min_len and max_len near the call site so the choice is visible
all_subsets = []
for k in range(min_len, max_len + 1):
    for s in itertools.combinations(items, k):
        all_subsets.append(list(s))
chosen = oneof all_subsets
```

When picking `min_len` / `max_len`:

- **Powerset minus empty** → `min_len=1, max_len=len(items)`. For "split
  this expense among any non-empty subset of group members."
- **Quorum / majority subsets** → `min_len=N//2 + 1, max_len=N`. For
  Raft-style "the leader needs votes from a majority of nodes":
  `all_subsets(eligible, NUM_NODES // 2 + 1, NUM_NODES)`.
- **Bounded committee** → fixed window like `min_len=2, max_len=4`.
  Useful when modeling has tight state-space limits and a true powerset
  (`2^N`) would blow up.

State-space cost is `sum(C(N, k) for k in [min_len..max_len])`. For
N=3 the full powerset is 7 branches; for N=5 it's 31; for N=8 it's 255.
Tighten the bounds before increasing N.

### `symmetry` module

Domain factories for state-space reduction. See
[Symmetry Module API](#symmetry-module-api-advanced) for full semantics:

```python
symmetry.nominal(name, limit, materialize=False)
symmetry.ordinal(name, limit, reflection=False, materialize=False)
symmetry.interval(name, divergence=None, limit=None, start=0, reflection=False, materialize=False)
symmetry.rotational(name, limit, materialize=False, reflection=False)
```

Domain instances expose: `fresh()`, `choices()`, `choose()`, `values()`,
`min()`, `max()`, `segments()` (interval only).

### Method-call form

Built-in methods on dict / set / bag / list / string follow Python naming.
Supported methods (registered in `lib/starlark_types.go`):

- **dict**: `clear`, `get`, `items`, `keys`, `pop`, `popitem`, `setdefault`, `update`, `values`
- **set**: `add`, `clear`, `difference`, `discard`, `intersection`, `issubset`, `issuperset`, `pop`, `remove`, `symmetric_difference`, `union`
- **bag**: `add`, `add_all`, `clear`, `discard`, `pop`, `remove`
- **list / string**: standard Starlark methods

---

## Known Issues and Limitations

### Current Limitations

**Line numbers in error messages**: Line numbers may be incorrect in some error messages (known issue, to be fixed)

**Assertions within roles**: Temporal assertions inside a role are checked per instance (see [Assertions Inside a Role](#assertions-inside-a-role)). Prefixed `always`, `exists` and `transition` assertions are not supported inside a role yet. Use top-level assertions for those.

**Interactive commands**: Commands requiring interactive input (e.g., `git rebase -i`, `git add -i`) are not supported in model checking context

**Python features not supported**:
- `del` statement
- `import` statement — there is no user-level import; a curated set of
  modules is pre-imported globally. See [Standard Library](#standard-library).
- `is` / `is not` operators (use `==` / `!=` instead)
- Tuple unpacking in `for` loops (`for k, v in dict.items()` fails; use `for k in dict` + `dict[k]`)

**Capped threads with MANY roles**: `max_concurrent_actions: -1` and `cardinality.many` can't be used in the same spec. See [Checking Any Number: 0, 1, MANY](#checking-any-number-0-1-many).

**Cross-role function return to `self.*`**: `self.x = otherRole.fn()` crashes. Use a local variable: `result = otherRole.fn()` then `self.x = result`.

For a complete list of gotchas and workarounds, see **[Gotchas and Common Issues](GOTCHAS.md)**.

### Workarounds

**For safety assertions on roles**: Define assertions at top level and reference role state:

```python
role Server:
    action Init:
        self.value = 0

# ✅ Top-level assertion instead of role assertion
always assertion ServerValuePositive:
    for s in servers:
        if s.value < 0:
            return False
    return True
```

**For complex expressions with fizz functions**: Extract to variables first (see Function Call Syntax Limitations). Assertions are the exception: they can call fizz funcs anywhere.

**For generic collections in state**: Use regular collections with hashable types, or restructure to keep generic collections in local scope

---

## Version History

- **0.2.0** (January 2026): Added fault injection documentation
- **0.1.0** (Initial): Core language features

---

## See Also

- [Example Reference](README.md) - 123 runnable examples
- [Performance Guide](PERFORMANCE_GUIDE.md) - Tips for reducing state space and runtime
- [Gotchas and Common Issues](GOTCHAS.md) - Known pitfalls and workarounds
- [Verification Guide](VERIFICATION_GUIDE.md) - Simulation, guided traces, and debugging
- [FizzBee Documentation](https://fizzbee.io/docs/)
- [GitHub Repository](https://github.com/fizzbee-io/fizzbee)

---

*This reference guide covers FizzBee v0.2.0. For the latest updates, visit https://fizzbee.io*
