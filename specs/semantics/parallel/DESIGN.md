# Parallel in FizzBee 2.0: detach by default, explicit waits

Status: accepted for FizzBee 2.0.

A plain `parallel` forks and the parent moves on. Waiting is an ordinary `require`, and two queries in the `threads` module, `threads.children()` and `threads.descendants()`, let the parent ask about the threads it forked and cancel them. Every fan-out pattern below, including quorums, timeouts and first-success, is written with these three pieces and nothing else.

- **Fork.** `parallel:` and `parallel for` start one thread per branch. The fork is a step of its own, and then the parent runs on beside its branches.
- **Wait.** `require cond` is a guard: the parent's next step is enabled only in states where `cond` holds. The common forms are `require not threads.descendants()` for "everything I forked has ended, crashes included", and `require votes > N // 2 or not threads.children()` for a quorum with a crash fallback.
- **Ask and cancel.** `threads.children()` is the live threads this thread forked. `threads.descendants()` also includes their forks, at any depth. An optional label path picks one fork. `.cancel()` on either stops those threads at their next yield. Nothing is cancelled implicitly.
- **Slot.** An action instance keeps its `max_concurrent_actions` slot until every thread it forked has ended. That bounds concurrent instances, not threads: a spec that forks in an unbounded loop is still unbounded.
- **Crashes.** Each thread crashes on its own. A crashed branch counts as ended, a branch can be lost before its first statement, and branches run on if their parent crashes. A role crash stops every thread running that role's code.
- **MANY.** Forking in an action with `max_concurrent_actions: -1` is a model error.

## The model

### Fork

`parallel:` starts one thread per child statement, and `parallel for` starts one thread per iteration. The fork is one step: it creates every branch, moves the parent's pc past the construct, and runs no statement. After that, any thread may take the next step: the parent, any branch, or any other action. Branches interleave with each other and with the parent at every yield, as threads do today.

```python
import threads

action Publish:
    parallel for n in nodes:
        n.publish()
    require not threads.descendants()    # wait for all, crashed ones included
    done = True
```

Without the `require`, `done = True` can run while the publishes are still in flight. That is the fire-and-forget case, and it needs no extra syntax.

Inside an atomic context nothing can wait, because a false `require` disables the whole atomic step. So `parallel` there keeps its 0.x meaning: every order of whole branches, inside the one step.

### Wait

A `require` is a guard on its thread's next step. In a state where the condition is false, that step is disabled: the checker drops that interleaving, and the thread stays at its last yield. No wait or resume operation runs. In a later state where another thread has made the condition true, the same step is enabled. Since the checker explores every interleaving, this behaves like an await, and the rest of this doc says "waits" for it. If the condition never holds, the thread never makes progress, which deadlock detection or a liveness property reports.

A `require` inside a branch disables only that branch's step. The parent and the other branches run on. As in 0.x, a `require` can't be written directly as a branch of a `parallel:` block: put it under `serial:` with the statements it guards.

### Shared locals

Branches share the forking function's locals by reference, scalars included. What is shared is the variable, not the value, so `votes += 1` in a branch updates the parent's `votes`, and the parent and every sibling read the new value at their next statement. Loop variables and names bound only inside a branch are private to that branch.

Two branches writing one shared scalar race at statement granularity, as in real code: `votes += 1` is one step, while `x = votes` then `votes = x + 1` can lose an update. Use `atomic:` for a check-and-set.

If the forking function returns before its branches end, the branches keep its shared locals alive, as a closure does.

## Asking about forked threads

| Call | Where | Result |
| --- | --- | --- |
| `threads.children()` | action and function code | the live threads the current thread forked directly, at any label or none |
| `threads.descendants()` | action and function code | every live thread in the subtrees the current thread forked, at any depth, even after a thread in between has ended |
| `threads.children(label)`, `threads.descendants(label)` | action and function code | the same, only for forks made at that labeled block |
| `threads.children(of=t)`, `threads.descendants(of=t)` | anywhere, including assertions | the same, for thread handle `t` from `threads.all()` |
| `t.parent()` | on a thread handle | the thread that forked `t`, or None for an action's root thread |

Each returns the existing thread-group value, so `bool(g)`, `g.count()` and `g.cardinality()` work as they do for `threads.inside`. A thread that finished, crashed or was cancelled is no longer in the group, so "all ended" is `not threads.descendants()`.

Two concurrent runs of the same action never mix: each run's root thread has its own children.

**Labels** are optional. A single fork needs none. When a thread has several forks live at once, a block label names one, spelled as the full path that `threads.inside` takes:

```python
role Coordinator:
    action Commit:
        prepare:
            parallel for p in self.participants:
                p.Prepare(self.txn)
        audit:
            parallel for a in self.auditors:
                a.Log(self.txn)
        require not threads.children("Coordinator.Commit.prepare")   # the audit may still run
```

A fork inside a function the thread calls is a fork of the same thread, so the caller can wait on it. A label forked more than once, in a loop or by two calls, names every live branch from every pass.

**Live and crashed counts.** A group from `children()` or `descendants()` also answers `g.live_count()`, the same as `count()`, and `g.crashed_count()`: the branches in its scope that crashed. For `descendants()`, that means anywhere in the subtree. A cancelled branch doesn't count as crashed. `crashed_count()` on a `threads.inside` group is an error. The checker keeps crash counters only if the spec calls `crashed_count()` somewhere, so other specs gain no state.

**One statement.** A group can't be kept across a yield, so `g = threads.children()` followed by a later `require g` is an error. Query it fresh in each statement.

```python
# No candidate counts as leader while its own vote RPCs are still running.
always assertion NoLeaderWhileVoting:
    return all([not (t.inside("Node.RequestVotes") and t.role().mode == 'leader'
                     and threads.children(of=t))
                for t in threads.all()])
```

### Cancel

`threads.children().cancel()` and `threads.descendants().cancel()` stop each thread in the group at its next yield on its own role. An unstarted or blocked branch is removed at once. A branch in an RPC on another role stops when control returns to its own role, and the call's effects on the remote role stay. Forks made by a cancelled branch are cancelled too, recursively. Cancelling an empty group does nothing.

Only the thread that forked a group can cancel it.

## Early exit

The parent isn't waiting at the construct, so a branch has no one to hand a `break` or `return` to.

| In a branch | Meaning |
| --- | --- |
| `return`, `return v` | parse error: write the result to a shared local instead |
| `break` aimed at the `parallel for` | parse error: iterations already run as threads, and stopping them is `.cancel()` |
| `continue` aimed at the `parallel for` | ends this branch, the same as its sequential meaning |
| `continue` in a `parallel:` block | parse error: there is no loop |
| `break` / `continue` aimed at a loop outside the construct | parse error |
| any of these inside a loop or function within the branch | ordinary local control flow |

"First success wins" becomes: the branch records the result, the parent waits for it, then cancels the rest. That is what real code does.

## Crashes

With crash on yield on for the action, any thread can crash at any yield, and only that thread stops. What it already ran stays.

- **A crashed branch counts as ended.** `require not threads.descendants()` never hangs on a crash. A wait on a counter does, so write the fallback: `require votes > N // 2 or not threads.children()`. For an RPC, "every call ended" stands for "every call returned or timed out".
- **Lost branches.** A branch can crash before its first statement, which models a lost request. Every run where any subset of branches never starts is reachable.
- **A waiting parent can crash.** A parent whose next step is a false `require` can still crash at its yield, as any thread can.
- **Branches outlive a crashed parent.** A thread dying doesn't kill the threads it started, as in Java or Go. Every outcome a cascading crash would give is still reachable, because each branch can crash on its own and thread crashes commute. The action's slot stays held until the orphans end, and nobody can cancel them. With `max_concurrent_actions: 1`, a retry of the action can't overlap with them; with a larger limit, another instance can start in a free slot.
- **A role crash** stops every thread running that role's code at once, including a parent waiting there. The safe-role rule is unchanged.
- **`crash_on_yield`** stays one switch per action. It covers the parent and its branches alike. `crash_on_yield: false` turns off every branch crash, lost branches included.

A branch whose guard waits on its parent never makes progress if the parent crashes, and it holds the action's slot:

```python
decision = None
done = 0
parallel for p in participants:
    done += 1
    require decision != None        # never enabled if the parent crashed
    p.Commit(decision)
require done == len(participants) or threads.children().crashed_count() > 0
decision = "commit" if done == len(participants) else "abort"
```

That is the real behaviour, the 2PC blocking problem in miniature, so the checker keeps it. To avoid it, split into two forks so no branch waits on the parent (pattern 12), give the branch a timeout path, or set `crash_on_yield: false` on the action.

## The action slot

An action instance keeps its `max_concurrent_actions` slot until every thread it forked, at any depth, has ended or crashed. The root thread reaching the end of the action doesn't free it. So with a limit of 1, a second `Publish` can't start while the first one's publishes are in flight:

```python
---
action_options:
  Publish:
    max_concurrent_actions: 1
---

action Publish:
    parallel for n in nodes:
        n.publish()
    # Publish's body is done, but its slot stays used until every publish ends
```

This is an implicit join at the end of the action, visible only through `threads` queries and the slot. A reply to a client is a state write, such as `self.acked = True`, and still happens before the publishes finish.

- `max_actions` counts action starts, as today.
- `max_concurrent_actions` counts action instances, not threads. A fan-out of five is one instance. The default is `min(2, max_actions)`.
- The slot bounds how many instances run at once, not how many threads one instance forks. An instance that forks in a loop with no bound, and never waits, still makes the state space infinite.

### Forking in a MANY action

With `max_concurrent_actions: -1` there is no slot to hold. The action can start again while the last run's branches still run, so the number of instances with live branches has no bound, each adds more threads, and the state space never closes. MANY copies don't help, because a thread that has forked, and its branches, stay out of copy groups. So forking in a MANY action is a model error, raised at the fork, so a fork inside a called function is caught too. The workarounds:

- **A fixed limit**, such as `max_concurrent_actions: 2`, bounds the branches to that many instances' worth, as long as each instance forks a bounded number of times.
- **An outbox hand-off.** The MANY action appends to a queue and ends. A separate action with a fixed limit takes items and fans out:

  ```python
  role Primary:
      action Put:
          require len(self.outbox) < MAX_OUTBOX
          self.data[k] = v
          self.outbox.append((k, v))           # hand-off: Put is done, its slot is free
          return 'OK'

      action Drain:
          require self.outbox
          k, v = self.outbox.pop(0)
          parallel for r in self.replicas:
              r.Replicate(k, v)
  ```

- **No fork.** A `serial for`, or one message per replica through a channel, gives the same messages without threads. `Channel(blocking='fire_and_forget')` starts a thread on the receiver that doesn't count against the sender's slot.

MANY roles are fine. Each instance's actions keep their own fixed limits.

## Other cases

- **Nested forks.** `threads.children()` lists direct children only. A branch that forks and ends without waiting leaves its own branches running, so a parent that needs everything finished waits on `threads.descendants()` (see P-TRANSPOSE below).
- **An empty fork.** `parallel for` over an empty list starts nothing, and a wait passes at once.
- **Symmetry.** Branches over symmetric roles or values differ only in their loop variable, so the group hashes them as a multiset.
- **Fairness.** Branches are thread continuations, which the liveness checker already treats as strongly fair. A parent whose wait never holds is reported as a deadlock or a liveness failure, as any `require` is.

## Patterns

`import threads` is assumed throughout. A call's result is assigned to a local first, since a call can't sit inside another expression.

| # | Pattern | How |
| --- | --- | --- |
| 1 | Interleaving | `parallel:`, then a wait if anything follows |
| 2 | Gather all | fork, then `require not threads.descendants()` |
| 3 | First failure | `require` on a failure or all ended, then `.cancel()` |
| 4 | Quorum | `require` on the count or all ended, then `.cancel()` |
| 5 | Quorum, late replies count | the same `require`, no cancel |
| 6 | Pick a quorum | `oneof` over majorities, then fork and wait |
| 7 | First success | shared result, `require`, `.cancel()` |
| 8 | Timeout | timer branch, `require`, `.cancel()` |
| 9 | Fire-and-forget | fork, no wait |
| 10 | Bounded fan-out | an explicit semaphore |
| 11 | Pipeline | two `serial:` branches that wait on a buffer |
| 12 | Phases | two forks, each followed by a wait |
| 13 | Background worker | fork a loop, no wait |
| 14 | Quorum, then repair | a quorum wait, then a fork with no wait |
| 15 | Start gate | branches wait on a flag the parent sets |
| 16 | First failure cancels the rest | `crashed_count()` |

### 1. Interleaving

```python
action Both:
    parallel:
        serial:
            a += 1
            a += 1
        serial:
            b += 1
            b += 1
```

Nothing follows the fork, so nothing needs to wait. The slot keeps `Both` counted until both branches end.

### 2. Gather all

```python
func Search(query):
    results = {}
    parallel for s in shards:
        r = s.Search(query)
        results[s] = r
    require not threads.descendants()
    return merge(results)
```

### 3. All succeed, or first failure (2PC prepare)

```python
role Coordinator:
    action Commit:
        votes = {}
        parallel for p in self.participants:
            vote = p.Prepare(self.txn)
            votes[p] = vote
        require 'no' in votes.values() or not threads.children()
        threads.children().cancel()
        if len(votes) == len(self.participants) and all([v == 'yes' for v in votes.values()]):
            self.decision = 'commit'
        else:
            self.decision = 'abort'
```

The wait is the protocol's own sentence: a No, or every participant has answered or failed.

### 4. Quorum (Raft RequestVote)

```python
role Node:
    action RequestVotes:
        require self.mode == 'candidate'
        term = self.term
        votes = 1
        parallel for n in self.peers:
            granted = n.RequestVote(term, self.id)
            if granted:
                votes += 1
        require votes > N // 2 or not threads.children()
        threads.children().cancel()
        if self.mode == 'candidate' and self.term == term and votes > N // 2:
            self.mode = 'leader'
```

Raft's Figure 2 states it as two rules: "Send RequestVote RPCs to all other servers", then "If votes received from majority of servers: become leader". The fork and the `require` are those two lines.

### 5. Quorum where late replies still count (Raft AppendEntries)

```python
role Leader:
    action Replicate:
        idx = len(self.log)
        acks = 1
        parallel for f in self.followers:
            ok = False
            while not ok:
                ok = f.AppendEntries(self.term, self.log)
            self.match_index[f] = idx
            acks += 1
        require acks > N // 2 or not threads.children()
        self.commit_index = max(self.commit_index, idx)
        # no cancel: late acks keep moving match_index
```

Raft section 5.3: the leader "retries AppendEntries RPCs indefinitely (even after it has responded to the client)". The branches outlive the wait, which is the default here.

### 6. Pick a quorum, then fan out (Paxos)

The usual form is pattern 4: send to every acceptor and wait for a majority.

```python
promises = {}
parallel for a in ACCEPTORS:
    promise = a.Prepare(n)
    promises[a] = promise
require len(promises) >= MAJORITY or not threads.children()
threads.children().cancel()       # or leave them running, if late promises matter
```

That explores which majority answers first, and runs where the others get the request too. Choosing the quorum up front follows the paper's wording and checks fewer states, but in each run the acceptors outside the quorum never see the request:

```python
quorum = oneof itertools.combinations(ACCEPTORS, MAJORITY)
promises = {}
parallel for a in quorum:
    promise = a.Prepare(n)
    promises[a] = promise
require not threads.children()
```

### 7. First success wins (hedged read)

```python
func Read(key):
    result = None
    parallel for r in self.replicas[:2]:
        v = r.Get(key)
        atomic:
            if v != None and result == None:
                result = v
    require result != None or not threads.children()
    threads.children().cancel()
    return result
```

The `atomic:` makes check-and-set one step, so the first answer is the one kept.

### 8. Timeout

FizzBee has no clock, so a timeout is modeled as an event that can happen at any point: the timer branch can fire before the call starts, during it, or never before the reply. That covers every timeout duration at once.

```python
func CallWithTimeout(server, req):
    resp = None
    timed_out = False
    parallel:
        resp = server.Handle(req)
        timed_out = True                 # the timer fires
    require resp != None or timed_out
    threads.children().cancel()
    return resp
```

### 9. Fire-and-forget (async replication)

```python
role Primary:
    action Put:
        self.data[k] = v
        parallel for r in self.replicas:
            r.Replicate(k, v)
        return 'OK'          # the client sees OK; Put's slot is held until replication ends
```

If `Put` must start again before replication ends, use the outbox hand-off.

### 10. Bounded fan-out (worker pool)

```python
active = 0
parallel for job in jobs:
    atomic:
        require active < 2           # wait for a slot
        active += 1
    process(job)
    active -= 1
require not threads.descendants()
```

A worker that crashes between the increment and the decrement never gives its slot back, so the pool shrinks. That is what happens to a real semaphore held by a dead worker. If the spec shouldn't model it, set `crash_on_yield: false` on the action.

### 11. Pipeline with back-pressure

```python
func Transfer(items):
    buf = []
    done = False
    parallel:
        serial:                         # producer
            for x in items:
                require len(buf) < 2    # back-pressure
                buf.append(x)
            done = True
        serial:                         # consumer
            while buf or not done:
                require buf or done
                if buf:
                    x = buf.pop(0)
                    consume(x)
    require not threads.descendants()   # only if code after this needs the transfer finished
```

### 12. Phases (2PC prepare, then commit)

```python
parallel for p in participants:
    p.Prepare(txn)
require not threads.descendants()
parallel for p in participants:
    p.Commit(txn)
require not threads.descendants()
```

### 13. Background worker

```python
---
action_options:
  "Node.Start":
    max_concurrent_actions: 1
---

role Node:
    action Start:
        parallel:
            serial while self.running:
                self.RenewLease()
```

`Start` holds its only slot while the loop runs, so a second renewer can't start. With the default limit of 2, two renewers could run at once.

### 14. Quorum read, then repair (Dynamo)

```python
func Get(key):
    replies = {}
    parallel for r in replicas:
        v = r.Read(key)
        replies[r] = v
    require len(replies) >= R or not threads.children()
    threads.children().cancel()
    latest = newest(replies)
    parallel for r in replies:
        if replies[r] != latest:
            r.Repair(key, latest)
    return latest
```

This repairs only the stale replicas among the ones that answered, as Dynamo's read repair does. Replicas whose reads were cancelled aren't repaired; to repair every replica, wait for all reads with `require not threads.children()` before the second fork.

### 15. Start gate and finish latch (Java CountDownLatch)

The driver/worker sample from the [CountDownLatch javadoc](https://docs.oracle.com/javase/8/docs/api/java/util/concurrent/CountDownLatch.html): the driver starts N workers, which wait on a start signal; it does other work, opens the gate, then waits for all of them.

```python
started = False
parallel for i in range(N):
    require started                  # startSignal.await()
    DoWork(i)
DoSomethingElse()
started = True                       # startSignal.countDown()
DoSomethingElse()
require not threads.descendants()    # doneSignal.await(); a crashed worker doesn't hang it
```

A construct that waited for its branches at the end of the block would deadlock here: the parent would never reach the line that opens the gate.

### 16. First failure cancels the rest (Go errgroup)

An error that `Work` returns and a crashed branch are different failures, so the wait checks both:

```python
done = 0
failed = False
parallel for p in ps:
    err = Work(p)
    if err != None:
        failed = True
    else:
        done += 1
require failed or done == N or threads.children().crashed_count() > 0
threads.children().cancel()
ok = done == N
```

## Examples from the literature

Distributed-protocol papers almost always write "send to all, then wait until a count of replies", with the wait as its own line. That is a fork followed by a `require`. Raft, 2PC, Paxos and Dynamo are patterns 3 to 6 and 14 above.

### Ben-Or, crash version

[Ben-Or (1983)](https://cs.nyu.edu/~apanda/classes/sp25/papers/benor83.pdf), Protocol A, steps 1 and 2: "Send the message (1, r, x) to all the processes." Then "Wait till N − t messages of type (1, r, ...) are received."

```python
msgs = []
parallel for p in PROCS:
    m = p.Report(r, x)
    msgs.append(m)
require len(msgs) >= N - T or not threads.children()
```

No cancel: the paper sends to every process, so slow ones still receive the message.

### ABD register

[Attiya, Bar-Noy and Dolev](https://groups.csail.mit.edu/tds/papers/Attiya/TM-423.pdf): the writer sends its value to the others and finishes once a majority has acknowledged.

```python
acks = 1
parallel for s in OTHERS:
    s.Store(ts, v)
    acks += 1
require acks > N // 2 or not threads.children()
```

### CLRS multithreaded algorithms

CLRS chapter 27 ([lecture-notes copy](https://sites.cs.ucsb.edu/~gilbert/cs140/notes/parallelchapter.pdf)) writes `spawn` and `sync`, and says "every procedure executes a sync implicitly before it returns". Here a `require` is the `sync`, and there is no implicit one at a function's return.

```
P-FIB(n)
1 if n <= 1
2     return n
3 else x = spawn P-FIB(n-1)
4      y = P-FIB(n-2)
5      sync
6      return x + y
```

```python
func PFib(n):
    if n <= 1:
        return n
    x = 0
    y = 0
    parallel:
        x = PFib(n - 1)
        y = PFib(n - 2)
    require not threads.descendants()
    return x + y
```

```
MAT-VEC(A, x)
1 n = A.rows
2 let y be a new vector of length n
3 parallel for i = 1 to n
4     y[i] = 0
5 parallel for i = 1 to n
6     for j = 1 to n
7         y[i] = y[i] + a[i][j] * x[j]
8 return y
```

```python
func MatVec(A, x):
    n = len(A)
    y = [None] * n
    parallel for i in range(n):
        y[i] = 0
    require not threads.descendants()
    parallel for i in range(n):
        for j in range(n):
            y[i] = y[i] + A[i][j] * x[j]
    require not threads.descendants()
    return y
```

Without the first `require`, the checker explores a row being summed before it is zeroed. Without the second, the function returns `y` while rows are still being summed.

```
P-TRANSPOSE(A)
1 n = A.rows
2 parallel for j = 2 to n
3     parallel for i = 1 to j - 1
4         exchange a[i][j] with a[j][i]
```

```python
func Transpose(A):
    n = len(A)
    parallel for j in range(1, n):
        parallel for i in range(j):
            A[i][j], A[j][i] = A[j][i], A[i][j]
    require not threads.descendants()
```

Each outer branch forks its inner loop and ends at once. `threads.children()` here would pass while swaps are still running; `threads.descendants()` waits for every level.

## Gotchas

- **A forgotten wait doesn't fail loudly.** The parent just runs ahead, as with a missing `await`. The checker explores that, so it usually shows up as a failing assertion. During migration, a warning flags a parent that reads a shared local a branch writes with no wait in between.
- **A counter wait without the crash fallback** hangs when too many branches crash. That is by design, and sometimes the right model, so there is no warning.
- **The parent's statements between the fork and its wait** interleave with the branches. That is correct, but it costs states.
- **`children()` vs `descendants()`.** When branches fork too, `children()` passes once the direct children end, even though their forks still run.

## Implementation

1. **Fork without a join.** The non-atomic `parallel` paths in `executeBlock` and `executeForStatement` create the child threads and move the parent's pc past the construct as one step. Atomic contexts keep today's fork-per-order code.
2. **Thread records.** Each thread stores its parent, its fork label, and its ancestor list, copied from the parent at fork time, since a parent pointer breaks once a thread in between ends.
3. **Queries.** `threads.children` and `threads.descendants`, with `label` and `of=`, `t.parent()`, and `.cancel()` on their groups. Crash counters per fork label live on the forking thread: a crash increments its parent's (children) and every live ancestor's (descendants), only if the spec calls `crashed_count()`.
4. **Slot.** An instance holds its slot until every thread with its instance id has ended.
5. **Crashes.** Lost branches, and branches that outlive a crashed parent.
6. **Returned frames.** A frame whose function returned stays alive while branches reference its shared scope, and is hashed once with the group.
7. **Checks.** Parse errors for the early-exit forms above, a model error for forking in a MANY action, and the migration warning for a forgotten wait.

No grammar change is needed: labels and `parallel for` already parse, and the queries are module functions.

## Verification

The step-by-step specs in [`walkthrough/`](walkthrough/) model the checker running one action, one rule per step: branches as threads, the fork as its own step, waits on children and descendants, a require in a branch, nested forks, thread and role crashes, and the slot. A mutation script seeds plausible bugs and checks that a named property catches each. Tests still to add with the engine change: a differential test against specs rewritten with explicit actions and pc variables, unchanged baselines for specs without `parallel`, property tests for hashing groups and returned frames, and parser tests for each rejected form.

## Migration

Today's `parallel` runs whole branches in some order instead of interleaving them, so every non-atomic `parallel` changes meaning in 2.0.

| Change | What to do |
| --- | --- |
| `parallel` no longer waits | add `require not threads.descendants()` where later code reads what the branches did; the migration warning points at the spot |
| Branches interleave step by step | expect more states; regenerate baselines |
| `break`, `return` and `continue` aimed at a branch are parse errors, except `continue` in a `parallel for` | rewrite with a shared result, `require` and `.cancel()` |
| Crashes are per thread, and lost branches are new | old outcomes stay reachable; partial failures are new |
| Trace names change | regenerate saved guided traces |

## Not in 2.0

Each of these can be added later without changing the meaning of existing specs:

- A wait sugar such as `threads.join()`.
- Naming a group with a variable, `parallel ... as g:`.
- Cancelling a group from another thread.
- Finer crash control, such as branches that crash while the parent doesn't.

## References

- M. Ben-Or, "Another advantage of free choice", 1983, [Protocol A](https://cs.nyu.edu/~apanda/classes/sp25/papers/benor83.pdf).
- H. Attiya, A. Bar-Noy, D. Dolev, "Sharing memory robustly in message-passing systems", [MIT TM-423](https://groups.csail.mit.edu/tds/papers/Attiya/TM-423.pdf).
- D. Ongaro, J. Ousterhout, "In Search of an Understandable Consensus Algorithm (Extended Version)", [Figure 2 and section 5](https://www.cs.bu.edu/~jappavoo/jappavoo.github.com/451/papers/raft-extended.pdf).
- Cormen, Leiserson, Rivest, Stein, *Introduction to Algorithms*, chapter 27, Multithreaded algorithms ([lecture-notes copy](https://sites.cs.ucsb.edu/~gilbert/cs140/notes/parallelchapter.pdf)).
- Java SE, [`CountDownLatch`](https://docs.oracle.com/javase/8/docs/api/java/util/concurrent/CountDownLatch.html).
- Go, [`golang.org/x/sync/errgroup`](https://pkg.go.dev/golang.org/x/sync/errgroup).
