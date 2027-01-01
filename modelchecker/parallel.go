package modelchecker

// Parallel fork (FizzBee 2.0): detach by default.
//
// Outside an atomic context, each statement of a parallel block, and each
// element of a parallel for, runs as a branch: a thread of its own, so
// branches interleave with each other, with the thread that forked them and
// with every other action at each yield. The fork is a step of its own: it
// creates every branch at its first statement, moves the forking thread past
// the construct, and runs no statement. The forking thread then runs on;
// nothing waits for the branches unless the spec says so, with
// require not threads.children() or require not threads.descendants().
//
// The semantics are specified, step by step, in
// specs/semantics/parallel/walkthrough/ (01- to 08-); this file implements
// them:
//
//   - forkBranches creates the branch threads (steps 1, 2a and 2b).
//   - children and descendants answer the joins (steps 3 and 5).
//   - crashThreadAt is crash on yield of one thread: only that thread stops,
//     and its branches run on (step 6). A branch can crash before its first
//     statement, at the yield of the step that forked it (crashCandidates).
//   - instanceId groups the threads of one action run, which holds its
//     max_concurrent_actions slot until every one of them has ended (step 8).
//
// Each branch records its lineage: the thread that forked it and that
// thread's ancestors, root first, each with the frame it was forked from. A
// branch outlives the thread that forked it, so joins and the slot go by
// lineage, not by live parents.
//
// A branch shares the forking frame's locals: its root scope (branchRoot)
// has the forking frame's scope as its parent, and its root frame shares
// the forking frame's vars. A process clone clones each scope and vars map
// once (cloneMemo), so the sharing survives clones.
//
// Inside an atomic context nothing changes: the older code in thread.go
// still runs the branches whole, one after another, in every order.

import (
	ast "fizz/proto"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/fizzbee-io/fizzbee/lib"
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

// forkRecord is one ancestor in a branch's lineage: the thread's Id, the
// construct that forked that thread (empty for an action's root thread), and
// the frame of its own parent it was forked from.
type forkRecord struct {
	Id        int    `json:"id"`
	ForkPath  string `json:"fork,omitempty"`
	ForkDepth int    `json:"depth,omitempty"`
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

// isBranch reports whether t was forked by a parallel construct.
func (t *Thread) isBranch() bool {
	return t != nil && len(t.Lineage) > 0
}

// hasBranches reports whether any thread of p is a branch.
func (p *Process) hasBranches() bool {
	for _, t := range p.Threads {
		if t.isBranch() {
			return true
		}
	}
	return false
}

// instanceId is the Id of the root thread of the action run t belongs to,
// whether or not that thread is still running.
func (t *Thread) instanceId() int {
	if len(t.Lineage) > 0 {
		return t.Lineage[0].Id
	}
	return t.Id
}

// parentId is the Id of the thread that forked t, or 0 for a root thread.
func (t *Thread) parentId() int {
	if len(t.Lineage) == 0 {
		return 0
	}
	return t.Lineage[len(t.Lineage)-1].Id
}

// descendsFrom reports whether t was forked by the thread with Id id, or by
// one of that thread's branches, at any depth.
func (t *Thread) descendsFrom(id int) bool {
	for _, a := range t.Lineage {
		if a.Id == id {
			return true
		}
	}
	return false
}

// branchSpec describes one branch to fork: its first pc, its part of the
// branch's name in traces, and for a parallel for, the loop variable binding
// private to it.
type branchSpec struct {
	pc      string
	name    string
	loopVar string
	value   starlark.Value
}

// forkBranches adds one branch thread per spec for the construct at
// forkPath. The branches take their first step at a later scheduling point;
// the caller moves t past the construct, which ends the step.
func (t *Thread) forkBranches(forkPath string, specs []branchSpec) {
	p := t.Process
	if t.Copies != nil {
		panic(p.NewModelError(t.CurrentPcSourceInfo(),
			"parallel is not supported in an action whose max_concurrent_actions is MANY (-1) in FizzBee 2.0, "+
				"since its threads would grow without bound. Give the action a fixed max_concurrent_actions, "+
				"or hand the work to another action through a queue.", nil))
	}
	frame := t.currentFrame()
	rootAction := t.actionName()
	slotRole := t.slotRole()
	lineage := append(slices.Clone(t.Lineage), forkRecord{Id: t.Id, ForkPath: t.ForkPath, ForkDepth: t.ForkDepth})
	shared := sharedNamesAt(t.currentFileAst(), forkPath)
	prefix := t.BranchName
	if prefix == "" {
		prefix = rootAction + "#"
	} else {
		prefix += "."
	}
	for _, spec := range specs {
		scope := &Scope{parent: frame.scope, flow: ast.Flow_FLOW_PARALLEL, vars: starlark.StringDict{}, branchRoot: true, shared: shared, branchFork: forkPath}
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
			Id:         int(nextActionId.Add(1)),
			Process:    p,
			Files:      t.Files,
			Stack:      NewCallStack(),
			Fairness:   t.Fairness,
			Lineage:    lineage,
			ForkPath:   forkPath,
			ForkDepth:  t.Stack.Len() - 1,
			Action:     rootAction,
			SlotRole:   slotRole,
			BranchName: prefix + spec.name,
		}
		branch.pushFrame(bframe)
		p.addThreadSlot(branch)
		p.forkedNow = append(p.forkedNow, branch.Id)
	}
	p.Enable()
}

// slotRole is the role whose action t's run is, for max_concurrent_actions
// per role: the root frame's receiver, or nil for a top-level action.
func (t *Thread) slotRole() *lib.Role {
	if t.isBranch() {
		return t.SlotRole
	}
	if frame, ok := t.Stack.Head(); ok && frame != nil {
		return frame.obj
	}
	return nil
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
// is popped and the thread is removed. Nothing else changes: the thread that
// forked it learns of it only through threads.children and
// threads.descendants.
func (t *Thread) endBranch() {
	for t.Stack.Len() > 0 {
		t.popFrame()
	}
	t.Process.finishThread(t)
}

// finishThread removes t, whose stack is done, from p. Calling it for a
// thread already removed does nothing.
func (p *Process) finishThread(t *Thread) {
	if i := p.threadIndex(t); i >= 0 {
		p.removeThread(i)
	}
}

// crashThreadAt is crash on yield of the thread in slot i. Only that thread
// stops: its branches run on, and no effect is rolled back. It counts as
// ended for every join and for its action's slot.
func (p *Process) crashThreadAt(i int) {
	p.removeThread(i)
}

// crashCandidates are the threads that may crash at this yield besides the
// thread that stepped: the branches forked in the step that just ran, before
// their first statement. This is how a lost branch is modelled: it never
// runs. A branch that has taken a step crashes at the yields of its own
// steps, as any thread does.
func (p *Process) crashCandidates() []int {
	var out []int
	for _, id := range p.forkedNow {
		i := p.threadIndexById(id)
		if i < 0 {
			continue
		}
		out = append(out, i)
	}
	sort.Ints(out)
	return out
}

// children returns the live threads that t forked directly.
func (p *Process) children(t *Thread) []*Thread {
	var out []*Thread
	for _, u := range p.Threads {
		if u != nil && u.parentId() == t.Id {
			out = append(out, u)
		}
	}
	return out
}

// descendants returns the live threads that t forked, or that its branches
// forked, at any depth, even after the threads in between have ended.
func (p *Process) descendants(t *Thread) []*Thread {
	var out []*Thread
	for _, u := range p.Threads {
		if u != nil && u.descendsFrom(t.Id) {
			out = append(out, u)
		}
	}
	return out
}

// checkFrameReturnKeepsNoBranch fails when a function returns while a
// running branch still shares its locals: one forked from this frame, or
// forked from such a branch. Keeping a returned frame alive for its
// branches is planned (the design's "returned frames"); until then it is
// an error, so no spec runs with a half-kept frame.
func (t *Thread) checkFrameReturnKeepsNoBranch(src *ast.SourceInfo) {
	depth := t.Stack.Len() - 1
	if depth == 0 {
		// The action's own frame: the thread ends, and its branches keep
		// its locals, which nothing else can reach any more.
		return
	}
	for _, u := range t.Process.Threads {
		if u == nil || u == t {
			continue
		}
		for k, a := range u.Lineage {
			forkDepth := u.ForkDepth
			if k+1 < len(u.Lineage) {
				forkDepth = u.Lineage[k+1].ForkDepth
			}
			if a.Id == t.Id && forkDepth == depth {
				panic(t.Process.NewModelError(src, fmt.Sprintf(
					"function %s returns while a parallel branch it forked is still running (%s). "+
						"This is not supported yet: wait for the branches before the function returns, "+
						"with require not threads.descendants(), or fork them in the action itself.",
					t.currentFrame().Name, u.BranchName), nil))
			}
		}
	}
}

// sharedNamesAt returns the shared_names the parser recorded for the
// parallel construct at forkPath: a parallel block, or a parallel for
// (whose body block holds them).
func sharedNamesAt(file *ast.File, forkPath string) map[string]bool {
	path := forkPath
	if strings.HasSuffix(path, ".ForStmt") {
		path += ".Block"
	}
	shared := map[string]bool{}
	if b, ok := GetProtoFieldByPath(file, path).(*ast.Block); ok && b != nil {
		for _, n := range b.SharedNames {
			shared[n] = true
		}
	}
	return shared
}

// checkLoopExitStaysInBranch fails when a break or continue in a parallel
// branch's own frame targets a loop outside the branch: the parallel for
// that forked it, or a loop around the construct. Both are reserved in
// FizzBee 2.0, for a later early-exit semantics.
func (t *Thread) checkLoopExitStaysInBranch(src *ast.SourceInfo, what string) {
	if !t.isBranch() || t.Stack.Len() != 1 {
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

// branchLabel names the parallel branch in thread slot i for a trace, as
// the action, then each level of branches from the outermost: the index of
// the branch's statement in a parallel block, or the loop variable's value
// in a parallel for. For example "Both#1" or "Send#n=2". It returns "" for
// a thread that is not a branch.
func (p *Process) branchLabel(i int) string {
	if i < 0 || i >= len(p.Threads) || !p.Threads[i].isBranch() {
		return ""
	}
	return p.Threads[i].BranchName
}
