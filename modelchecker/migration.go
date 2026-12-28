package modelchecker

import (
	"fmt"
	"os"
	"sync"
)

// Migration warnings for FizzBee 2.0.
//
// Under the 2.0 rule a step is disabled only by a failing require, a oneof
// with nothing to pick, or a symmetry limit. FizzBee 0.x also disabled a step
// in which no simple statement ran, so an action guarded by `if cond:` or
// `if not cond: return` was disabled when cond was false; in 2.0 it runs as a
// step that changes nothing. To point users at such guards, each step also
// computes the 0.x flag (Process.oldEnabled, with Process.ThreadProgress as
// 0.x had it) and warns once per action when a step completes that 0.x would
// have dropped.
//
// 2.0 also ends a step right after a oneof choice or a pass in a serial
// block, where 0.x went on in the same step. At such a yield the 0.x step isn't over, so
// instead of checking the flag there, the thread carries it into its next
// step (Thread.legacyCarry). The reverse also happens: after pass, 0.x ended
// its step at the next false if, require or loop exit, where 2.0 goes on; there the
// 0.x step starts afresh (legacyBoundary).
//
// The carry is not part of the state: two states that differ only in it are
// one state, so a warning that only one of the paths would give can be
// missed. The warning is a hint and never changes a state count or verdict.
// specs/semantics/enabledness/Enabledness.fizz models this bookkeeping.

// legacyCarry says where the 0.x step stands when a thread resumes.
type legacyCarry uint8

const (
	// carryNone: 0.x would also have ended its step at this yield.
	carryNone legacyCarry = iota
	// carryPending: 0.x would still be in the step, and nothing in it has
	// enabled it yet.
	carryPending
	// carryEnabled: 0.x would still be in the step, already enabled.
	carryEnabled
)

// choiceDoneSuffix marks the pc of a oneof choice's fork in a serial block:
// the choice is made, and its end of statement, which yields, runs next.
const choiceDoneSuffix = ".chosen"

var migrationWarnings = struct {
	sync.Mutex
	disabled bool
	seen     map[string]bool
}{seen: map[string]bool{}}

// SetMigrationWarnings turns the 2.0 migration warnings on or off. They are
// on by default; --no-migration-warnings turns them off.
func SetMigrationWarnings(on bool) {
	migrationWarnings.Lock()
	defer migrationWarnings.Unlock()
	migrationWarnings.disabled = !on
}

// ResetMigrationWarnings forgets which actions have warned (for tests).
func ResetMigrationWarnings() {
	migrationWarnings.Lock()
	defer migrationWarnings.Unlock()
	migrationWarnings.seen = map[string]bool{}
}

func warnMigrationOnce(key string, msg string) {
	migrationWarnings.Lock()
	defer migrationWarnings.Unlock()
	if migrationWarnings.disabled || migrationWarnings.seen[key] {
		return
	}
	migrationWarnings.seen[key] = true
	fmt.Fprintln(os.Stderr, msg)
}

// legacyBoundary is called where 0.x would have yielded and 2.0 doesn't:
// at the end of a false if, a require, or a loop whose body ran no simple
// statement, in a serial block after pass ran in the 0.x step. The 0.x step ended there enabled, and a new one starts.
func (t *Thread) legacyBoundary() {
	t.Process.oldEnabled = false
	t.Process.ThreadProgress = true
	t.legacyCarry = carryNone
}

// finishLegacyStep runs when a step completes without a require failing it,
// before the step is marked enabled. It either carries the 0.x flag over a
// 2.0-only yield or checks it, and warns.
func (t *Thread) finishLegacyStep() {
	finished := t.Stack.Len() == 0
	if t.newOnlyYield && !finished {
		if t.Process.oldEnabled || t.legacyCarry == carryEnabled {
			t.legacyCarry = carryEnabled
		} else {
			t.legacyCarry = carryPending
		}
		return
	}
	carry := t.legacyCarry
	t.legacyCarry = carryNone
	// 0.x kept a choice that was the action's last statement enabled.
	oldEnabled := t.Process.oldEnabled || (t.newOnlyYield && finished)
	if carry == carryEnabled || oldEnabled {
		return
	}
	if t.Process.ThreadProgress && carry != carryPending {
		return
	}
	action := t.Process.Action
	if action == "" {
		action = "(unknown action)"
	}
	where := ""
	if t.lastStmt != nil && t.lastStmt.GetStart() != nil {
		file := t.lastStmt.GetFileName()
		if file == "" && len(t.Process.Files) == 1 {
			file = t.Process.Files[0].GetSourceInfo().GetFileName()
		}
		where = fmt.Sprintf(" (%s:%d)", file, t.lastStmt.GetStart().GetLine())
	}
	warnMigrationOnce(action, fmt.Sprintf(
		"Migration warning: in action %s%s, a step ran that FizzBee 0.x treated as disabled, "+
			"because no statement other than if, for, while, require or return ran in it. "+
			"In 2.0 only a failing require (or a oneof with nothing to pick) disables, so the step now runs "+
			"and may change nothing. If this was a guard, write it as require. "+
			"(Shown once per action; --no-migration-warnings turns these off.)", action, where))
}
