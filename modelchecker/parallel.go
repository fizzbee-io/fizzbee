package modelchecker

// Parallel fork/join (FizzBee 2.0).
//
// Outside an atomic context, each statement of a parallel block, and each
// element of a parallel for, runs as a branch: a thread of its own, so
// branches interleave with each other and with other actions at every
// yield. The thread that reached the construct parks at the join (pc "",
// joinBlock set, Live > 0) until every branch has ended, finished or
// crashed, and then runs on from the statement after the construct, in the
// same step as its last branch; if nothing follows, it ends in that step.
//
// The semantics are specified in docs/specs/parallel/ParallelJoin.fizz and
// ParallelCrash.fizz; this file implements them:
//
//   - forkBranches creates the branch threads and parks the parent.
//   - finishThread removes a thread that ended and, for a branch, tells its
//     parent, which resumes when it was the last one (resumeFromJoin).
//   - crashThreadAt is crash on yield of one thread: its unfinished branches
//     die with it, recursively, and it counts as ended for its own parent.
//
// Ownership is a forest: a branch has one parent (ParentId), and a parent
// counts its unfinished branches (Live). A branch shares the enclosing
// function's locals: its root scope (branchRoot) has the parent frame's
// scope as its parent, and its root frame shares the parent frame's vars.
// Clones and the codec cut the chain at the branch root and relinkBranches
// joins it again, so a process clone keeps one shared scope.
//
// Inside an atomic context nothing changes: the older code in thread.go
// still runs the branches whole, one after another, in every order.

import (
	ast "fizz/proto"
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/starlark"
)

// inAtomicContext reports whether t runs inside an atomic block, action or
// function, on any of its frames: a parallel construct there keeps its
// pre-2.0 meaning.
func (t *Thread) inAtomicContext() bool {
	for _, f := range t.Stack.RawArray() {
		if defIsAtomic(t.Files[f.FileIndex], f.pc, f.joinBlock) {
			return true
		}
		for s := f.scope; s != nil; s = s.parent {
			if s.flow == ast.Flow_FLOW_ATOMIC {
				return true
			}
		}
	}
	return false
}

// defIsAtomic reports whether the action or function a frame at pc runs is
// declared atomic. The parser makes the body of `atomic action A:` the
// parallel block itself when that is its only statement, so the block's flow
// alone doesn't show that the action is atomic.
func defIsAtomic(file *ast.File, pc string, joinBlock string) bool {
	if pc == "" {
		pc = joinBlock
	}
	parts := strings.Split(pc, ".")
	if len(parts) == 0 {
		return false
	}
	path := parts[0]
	if strings.HasPrefix(path, "Roles[") && len(parts) > 1 {
		path += "." + parts[1]
	}
	switch def := GetProtoFieldByPath(file, path).(type) {
	case *ast.Action:
		return def.GetFlow() == ast.Flow_FLOW_ATOMIC
	case *ast.Function:
		return def.GetFlow() == ast.Flow_FLOW_ATOMIC
	}
	return false
}

// threadIndexById returns the slot of the thread with the given Id, or -1.
func (p *Process) threadIndexById(id int) int {
	for i, t := range p.Threads {
		if t != nil && t.Id == id {
			return i
		}
	}
	return -1
}

// threadIndex returns t's slot, or -1 when t is not in p.
func (p *Process) threadIndex(t *Thread) int {
	for i, u := range p.Threads {
		if u == t {
			return i
		}
	}
	return -1
}

// hasBranches reports whether any thread of p is a branch.
func (p *Process) hasBranches() bool {
	for _, t := range p.Threads {
		if t != nil && t.ParentId != 0 {
			return true
		}
	}
	return false
}

// branchSpec describes one branch to fork: its first pc, and for a
// parallel for, the loop variable binding private to it.
type branchSpec struct {
	pc      string
	loopVar string
	value   starlark.Value
}

// forkBranches parks t at the join of the construct at forkPath and adds
// one branch thread per spec. The branches take their first step at a
// later scheduling point. The step that forks ends here.
func (t *Thread) forkBranches(forkPath string, specs []branchSpec) {
	p := t.Process
	if t.Copies != nil {
		panic(p.NewModelError(t.CurrentPcSourceInfo(),
			"parallel is not supported in an action whose max_concurrent_actions is MANY (-1) in FizzBee 2.0. "+
				"Give the action a fixed max_concurrent_actions.", nil))
	}
	frame := t.currentFrame()
	rootAction := t.actionName()
	for _, spec := range specs {
		scope := &Scope{parent: frame.scope, flow: ast.Flow_FLOW_PARALLEL, vars: starlark.StringDict{}, branchRoot: true}
		if spec.loopVar != "" {
			scope.vars[spec.loopVar] = spec.value
		}
		bframe := &CallFrame{
			FileIndex: frame.FileIndex,
			pc:        spec.pc,
			Name:      frame.Name,
			scope:     scope,
			vars:      frame.vars,
			obj:       frame.obj,
		}
		branch := &Thread{
			Id:       int(nextActionId.Add(1)),
			Process:  p,
			Files:    t.Files,
			Stack:    NewCallStack(),
			Fairness: t.Fairness,
			ParentId: t.Id,
			Action:   rootAction,
			ForkPath: forkPath,
		}
		branch.pushFrame(bframe)
		p.addThreadSlot(branch)
	}
	t.Live = len(specs)
	frame.pc = ""
	frame.joinBlock = forkPath
	p.Enable()
}

// addThreadSlot puts t in the first free slot, or a new one, without
// changing Current.
func (p *Process) addThreadSlot(t *Thread) {
	for i, u := range p.Threads {
		if u == nil {
			p.Threads[i] = t
			return
		}
	}
	p.Threads = append(p.Threads, t)
}

// endBranch ends the branch t after its root statement finished: its frame
// is popped and the thread is removed, resuming the parent if t was its last
// live branch.
func (t *Thread) endBranch() {
	for t.Stack.Len() > 0 {
		t.popFrame()
	}
	t.Process.finishThread(t)
}

// finishThread removes t, whose stack is done, from p. For a branch, the
// parent counts it as ended and resumes if it was the last live one.
// Calling it for a thread already removed does nothing.
func (p *Process) finishThread(t *Thread) {
	i := p.threadIndex(t)
	if i < 0 {
		return
	}
	p.removeThread(i)
	p.branchEnded(t)
}

// branchEnded tells t's parent, if any, that t ended (finished or crashed).
// The last branch to end resumes the parent, which runs on to its next
// statement in this same step, or ends.
func (p *Process) branchEnded(t *Thread) {
	if t.ParentId == 0 {
		return
	}
	pi := p.threadIndexById(t.ParentId)
	if pi < 0 {
		// The parent is being torn down.
		return
	}
	parent := p.Threads[pi]
	parent.Live--
	if parent.Live > 0 {
		return
	}
	parent.resumeFromJoin()
}

// resumeFromJoin moves a parent whose branches have all ended past its
// construct, and runs it up to its next statement: it may end there, fork
// again, or finish its function and return to its caller.
func (t *Thread) resumeFromJoin() {
	p := t.Process
	saved := p.Current
	p.Current = p.threadIndex(t)
	frame := t.currentFrame()
	jb := frame.joinBlock
	frame.joinBlock = ""
	var forks []*Process
	if strings.HasSuffix(jb, ".ForStmt") {
		frame.pc = jb
		frame.scope.loopRange = nil
		forks, _ = t.executeForStatement()
	} else {
		frame.pc = EndOfBlock(jb + ".Stmts[0]")
	}
	p.PanicIfFalse(len(forks) == 0, nil, "internal error: a parallel join forked the process when it resumed")
	forks = t.drainEndOfBlocks(nil)
	p.PanicIfFalse(len(forks) == 0, nil, "internal error: a parallel join forked the process when it resumed")
	if t.Stack.Len() == 0 {
		p.finishThread(t)
	}
	if i := p.threadIndex(t); i >= 0 {
		// The parent continues: it is the thread that stepped.
		p.Current = i
	} else if saved >= 0 && saved < len(p.Threads) && p.Threads[saved] != nil {
		p.Current = saved
	}
}

// subtree returns the slots of t's branches, recursively, deepest last.
func (p *Process) subtree(t *Thread) []int {
	var out []int
	ids := []int{t.Id}
	for len(ids) > 0 {
		id := ids[0]
		ids = ids[1:]
		for i, u := range p.Threads {
			if u != nil && u.ParentId == id {
				out = append(out, i)
				ids = append(ids, u.Id)
			}
		}
	}
	return out
}

// crashThreadAt is crash on yield of the thread in slot i: its unfinished
// branches die with it, recursively, wherever they run (one mid-RPC dies
// with its call), and it counts as ended for its own parent, which resumes
// if it was the last live branch. No effect is rolled back.
func (p *Process) crashThreadAt(i int) {
	t := p.Threads[i]
	for _, j := range p.subtree(t) {
		p.Threads[j] = nil
	}
	t.Live = 0
	p.removeThread(i)
	p.branchEnded(t)
}

// crashCandidates are the threads that may crash at this yield besides the
// current thread: in the action instance whose thread stepped (its root
// thread and every branch below it), each parent parked at a join and each
// branch that hasn't taken its first step. A parked parent takes no steps,
// so it can crash at every yield of its instance; a branch that hasn't
// started can be lost before its first statement at any of them too.
func (p *Process) crashCandidates() []int {
	if p.stepRoot == 0 {
		return nil
	}
	ri := p.threadIndexById(p.stepRoot)
	if ri < 0 {
		return nil
	}
	tree := append([]int{ri}, p.subtree(p.Threads[ri])...)
	var out []int
	for _, i := range tree {
		if i == p.Current {
			continue
		}
		t := p.Threads[i]
		if t.Live > 0 || t.branchNotStarted() {
			out = append(out, i)
		}
	}
	sort.Ints(out)
	return out
}

// branchNotStarted reports whether t is a parallel branch that hasn't taken
// its first step: its only frame is still at the statement (or for a
// parallel for, the body) it was forked at.
func (t *Thread) branchNotStarted() bool {
	if t.ParentId == 0 || t.Stack.Len() != 1 {
		return false
	}
	pc := t.currentPc()
	if strings.HasSuffix(t.ForkPath, ".ForStmt") {
		return pc == t.ForkPath+".Block"
	}
	return stmtIndexSuffix.MatchString(pc) && strings.HasPrefix(pc, t.ForkPath+".Stmts[") && !strings.Contains(pc[len(t.ForkPath)+1:], ".")
}

// rootId is the Id of the root thread of t's instance.
func (p *Process) rootId(t *Thread) int {
	for t.ParentId != 0 {
		i := p.threadIndexById(t.ParentId)
		if i < 0 {
			break
		}
		t = p.Threads[i]
	}
	return t.Id
}

// relinkBranches joins each branch's root scope and vars to its parent's
// current frame, after a clone or decode cut them apart.
func (p *Process) relinkBranches() {
	for _, t := range p.Threads {
		if t == nil || t.ParentId == 0 || t.Stack.Len() == 0 {
			continue
		}
		pi := p.threadIndexById(t.ParentId)
		p.PanicIfFalse(pi >= 0, nil, fmt.Sprintf("internal error: parallel branch %d has no parent thread %d", t.Id, t.ParentId))
		pf := p.Threads[pi].currentFrame()
		root := t.Stack.RawArray()[0]
		root.vars = pf.vars
		s := root.scope
		for s != nil && !s.branchRoot {
			s = s.parent
		}
		p.PanicIfFalse(s != nil, nil, fmt.Sprintf("internal error: parallel branch %d has no branch root scope", t.Id))
		s.parent = pf.scope
	}
}

// checkLoopExitStaysInBranch fails when a break or continue in a parallel
// branch's own frame targets a loop outside the branch: the parallel for
// that forked it, or a loop around the construct. Both are reserved in
// FizzBee 2.0, for a later early-exit semantics.
func (t *Thread) checkLoopExitStaysInBranch(src *ast.SourceInfo, what string) {
	if t.ParentId == 0 || t.Stack.Len() != 1 {
		return
	}
	pc := t.currentPc()
	for pc != "" && !(strings.HasSuffix(pc, ".ForStmt") || strings.HasSuffix(pc, ".WhileStmt")) {
		next := RemoveLastBlock(pc)
		if next == pc {
			break
		}
		pc = next
	}
	if strings.HasPrefix(pc, t.ForkPath+".") {
		return
	}
	panic(t.Process.NewModelError(src, fmt.Sprintf(
		"%s cannot leave a parallel branch in FizzBee 2.0: its loop is outside the branch. "+
			"Set a variable and test it in the branch, or after the parallel block.", what), nil))
}
