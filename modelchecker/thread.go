package modelchecker

import (
	"encoding/json"
	ast "fizz/proto"
	"fmt"
	"reflect"

	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/golang/glog"

	"maps"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"google.golang.org/protobuf/proto"
)

var nextActionId = atomic.Int32{}

type Heap struct {
	state          starlark.StringDict
	globals        starlark.StringDict
	CachedHashCode string
	// CachedRoles are the roles the state variables refer to, collected
	// with CachedHashCode and valid while it is set.
	CachedRoles []*lib.Role
}

func NewComposedHeap(composed map[string]*Heap) *Heap {
	heap := &Heap{
		state:   make(starlark.StringDict),
		globals: make(starlark.StringDict),
	}
	for k, h := range composed {
		// copy, heap's state and globals into heap.state[k]
		d := make(starlark.StringDict)
		for name, v := range h.globals {
			// Imported modules and functions are not part of the state.
			if t := v.Type(); t == "module" || t == "function" || t == "builtin_function_or_method" {
				continue
			}
			d[name] = v
		}
		maps.Copy(d, h.state)
		s := starlarkstruct.FromStringDict(starlark.String(k), d)
		// Freezing the struct to prevent further modifications, so we don't need to deep clone
		s.Freeze()
		heap.state[k] = s
	}
	return heap
}

func (h *Heap) GetSymmetryDefs() []*lib.SymmetricValues {
	symmetryDefs := make([]*lib.SymmetricValues, 0)
	// If the value is of type *lib.SymmetricValues, then add it to the symmetryDefs list
	for _, value := range h.globals {
		if sym, ok := value.(lib.SymmetricValues); ok {
			symmetryDefs = append(symmetryDefs, &sym)
		}
		// Also handle SymmetryDomain from the new symmetry.nominal() API
		if domain, ok := value.(*lib.SymmetryDomain); ok {
			// Create a SymmetricValues containing all possible values for this domain
			values := make([]*lib.SymmetricValue, domain.Limit)
			for i := 0; i < domain.Limit; i++ {
				if domain.Kind == lib.SymmetryKindRotational {
					values[i] = lib.NewRotationalSymmetricValue(domain.Name, int64(i), domain.Limit)
				} else {
					values[i] = lib.NewSymmetricValueWithKind(domain.Name, int64(i), domain.Kind)
				}
			}
			sv := lib.NewSymmetricValues(values)
			symmetryDefs = append(symmetryDefs, sv)
		}
	}
	return symmetryDefs
}

func (h *Heap) MarshalJSON() ([]byte, error) {
	return lib.MarshalJSON(h.state)
}

func StringDictToJsonRetainType(strDict starlark.StringDict) ([]byte, error) {
	return lib.MarshalJSON(strDict)
}

func (h *Heap) ToJson() string {
	return StringDictToJsonString(h.state)
}

func StringDictToJsonString(stringDict starlark.StringDict) string {
	bytes, err := StringDictToJson(stringDict)
	if err != nil {
		panic(err)
	}
	return string(bytes)
}

func StringDictToJson(stringDict starlark.StringDict) ([]byte, error) {
	return lib.MarshalJSON(stringDict)
}

func (h *Heap) String() string {
	return h.ToJson()
}

func (h *Heap) update(k string, v starlark.Value) bool {
	if _, ok := h.state[k]; ok {
		h.state[k] = v
		return true
	}
	return false
}

func (h *Heap) GetValue(k string) starlark.Value {
	return h.state[k]
}

func (h *Heap) insert(k string, v starlark.Value) bool {
	h.state[k] = v
	return true
}

func (h *Heap) Clone(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) *Heap {
	return &Heap{state: CloneDict(h.state, refs, permutations, alt), globals: h.globals}
}

type Scope struct {
	// parent is the parent scope, or nil if this is the global scope.
	parent *Scope
	flow   ast.Flow
	// vars is the set of variables defined in this scope.
	vars starlark.StringDict
	// On parallel execution, skipstmts contains the list of statements to skip
	// as it is already executed.
	skipstmts []int

	loopVars []string
	// loopRange contains the range of values for the loop variables (probably a tuple when multiple loopVars).
	loopRange []starlark.Value

	// branchRoot marks the root scope of a parallel branch thread (see
	// parallel.go). It has vars of its own, for the branch's private names,
	// and its parent is the forking frame's scope, which lives on the
	// parent thread: the branch shares the enclosing function's locals.
	// A process clone keeps the link: see cloneMemo.
	branchRoot bool
	// shared, on a branch root, holds the locals the branch shares with the
	// enclosing function when it assigns them (Block.shared_names, set by
	// the parser). Any other local the branch assigns is private to it. It
	// comes from the AST, so it is not state.
	shared map[string]bool
	// branchFork, on a branch root, is the path of the construct that
	// forked the branch: the state codec restores shared from it.
	branchFork string
}

func (s *Scope) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"parent":    s.parent,
		"vars":      StringDictToJsonString(s.vars),
		"skipstmts": s.skipstmts,
		"loopRange": s.loopRange,
	})
}

// cloneMemo makes a process clone keep the sharing between threads: a
// parallel branch shares the scopes and vars of the frame that forked it, so
// each scope and each vars map is cloned once, and every thread that refers
// to it gets the same copy.
type cloneMemo struct {
	scopes map[*Scope]*Scope
	dicts  map[uintptr]starlark.StringDict
}

func newCloneMemo() *cloneMemo {
	return &cloneMemo{scopes: map[*Scope]*Scope{}, dicts: map[uintptr]starlark.StringDict{}}
}

// dict clones d once per memo. A nil map has no identity to keep.
func (m *cloneMemo) dict(d starlark.StringDict, refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) starlark.StringDict {
	if d == nil {
		return CloneDict(d, refs, permutations, alt)
	}
	key := reflect.ValueOf(d).Pointer()
	if c, ok := m.dicts[key]; ok {
		return c
	}
	c := CloneDict(d, refs, permutations, alt)
	m.dicts[key] = c
	return c
}

func (s *Scope) Clone(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) *Scope {
	return s.cloneWith(refs, permutations, alt, newCloneMemo())
}

func (s *Scope) cloneWith(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int, memo *cloneMemo) *Scope {
	if s == nil {
		return nil
	}
	if c, ok := memo.scopes[s]; ok {
		return c
	}
	newScope := &Scope{
		parent:     s.parent.cloneWith(refs, permutations, alt, memo),
		flow:       s.flow,
		skipstmts:  slices.Clone(s.skipstmts),
		loopVars:   slices.Clone(s.loopVars),
		branchRoot: s.branchRoot,
		shared:     s.shared,
		branchFork: s.branchFork,
	}
	if s.parent == nil || s.branchRoot {
		newScope.vars = memo.dict(s.vars, refs, permutations, alt)
	} else {
		// Child scopes share the same vars map as their parent (not a copy).
		// So we reuse the already-cloned parent's vars here.
		newScope.vars = newScope.parent.vars
	}
	if s.loopRange != nil {
		newScope.loopRange = make([]starlark.Value, len(s.loopRange))
		for i, v := range s.loopRange {
			cloned, err := deepCloneStarlarkValueWithPermutations(v, refs, permutations, alt)
			PanicOnError(err)
			newScope.loopRange[i] = cloned
		}
	}
	memo.scopes[s] = newScope
	return newScope
}

func (s *Scope) SetFlow(flow ast.Flow) {
	if flow != ast.Flow_FLOW_UNKNOWN {
		s.flow = flow
	}
}

func sortedCopy(slice []int) []int {
	sorted := make([]int, len(slice))
	copy(sorted, slice)
	sort.Ints(sorted)
	return sorted
}

func (s *Scope) Lookup(name string) (starlark.Value, bool) {
	v, ok := s.vars[name]
	if !ok && s.parent != nil {
		return s.parent.Lookup(name)
	}
	return v, ok
}

// GetAllVisibleVariables returns all variables visible in this scope.
func (s *Scope) GetAllVisibleVariables(roleRefs map[starlark.Value]starlark.Value) starlark.StringDict {
	dict := starlark.StringDict{}
	s.getAllVisibleVariablesResolveRoles(dict, roleRefs)
	return dict
}

func (s *Scope) getAllVisibleVariablesResolveRoles(dict starlark.StringDict, roleRefs map[starlark.Value]starlark.Value) {
	if s.parent != nil {
		s.parent.getAllVisibleVariablesResolveRoles(dict, roleRefs)
	}
	// TODO: Resolve roles
	CopyDict(s.vars, dict, roleRefs, nil, 0)
}

func (s *Scope) getAllVisibleVariablesToDictNoCopy(dict starlark.StringDict) {
	if s.parent != nil {
		s.parent.getAllVisibleVariablesToDictNoCopy(dict)
	}
	maps.Copy(dict, s.vars)
}

func (s *Scope) getAllVisibleVariablesToDict(dict starlark.StringDict) {
	s.getAllVisibleVariablesResolveRoles(dict, make(map[starlark.Value]starlark.Value))
}

func CloneDict(oldDict starlark.StringDict, refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) starlark.StringDict {
	return CopyDict(oldDict, nil, refs, permutations, alt)
}

// CopyDict copies values `from` to `to` overriding existing values. If the `to` is nil, creates a new dict.
func CopyDict(from starlark.StringDict, to starlark.StringDict, refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) starlark.StringDict {
	if to == nil {
		to = make(starlark.StringDict)
	}
	for k, v := range from {
		if v.Type() == "builtin_function_or_method" || v.Type() == "module" || v.Type() == "failed_module" {
			continue
		}
		newValue, err := deepCloneStarlarkValueWithPermutations(v, refs, permutations, alt)
		PanicOnError(err)
		to[k] = newValue
	}
	return to
}

type CallFrame struct {
	// FileIndex is the ast.FileIndex that this frame is executing.
	FileIndex int
	// pc is the program counter, pointing at the next instruction to execute.
	pc string

	// Name is the full path of the function/action being executed.
	Name string

	// scope is the lexical scope of the Current frame
	scope *Scope
	// vars is the dictionary of arguments passed to the function.
	// This should eventually replace local variables from the scope as python doesn't have block scope.
	vars starlark.StringDict

	callerAssignVarNames []string
	obj                  *lib.Role

	// joinBlock is the parallel block a frame is parked in while pc is ""
	// (a parallel join: the remaining statements run on forks). It is
	// meaningful only while pc is "", and it is part of the state hash
	// then: without it, joins in two different parallel blocks with the
	// same scopes would hash alike and be merged.
	joinBlock string
}

func (c *CallFrame) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"fileIndex": c.FileIndex,
		"pc":        c.pc,
		"name":      c.Name,
		"scope":     c.scope,
		"vars":      StringDictToJsonString(c.vars),
	})

}

func (c *CallFrame) Clone(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) (*CallFrame, error) {
	return c.cloneWith(refs, permutations, alt, newCloneMemo())
}

func (c *CallFrame) cloneWith(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int, memo *cloneMemo) (*CallFrame, error) {
	obj := c.obj
	if c.obj != nil {
		cloned, err := deepCloneStarlarkValueWithPermutations(c.obj, refs, permutations, alt)
		if err != nil {
			return nil, err
		}
		obj = cloned.(*lib.Role)
	}
	newVars := memo.dict(c.vars, refs, permutations, alt)
	newScope := c.scope.cloneWith(refs, permutations, alt, memo)
	newFrame := &CallFrame{
		FileIndex:            c.FileIndex,
		pc:                   c.pc,
		Name:                 c.Name,
		scope:                newScope,
		vars:                 newVars,
		callerAssignVarNames: c.callerAssignVarNames,
		obj:                  obj,
		joinBlock:            c.joinBlock,
	}
	return newFrame, nil
}

type CallStack struct {
	*lib.Stack[*CallFrame]
}

func NewCallStack() *CallStack {
	return &CallStack{lib.NewStack[*CallFrame]()}
}

func (s *CallStack) CloneFrames(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) []*CallFrame {
	return s.cloneFramesWith(refs, permutations, alt, newCloneMemo())
}

func (s *CallStack) cloneFramesWith(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int, memo *cloneMemo) []*CallFrame {
	frames := s.RawArray()
	cloned := make([]*CallFrame, len(frames))
	for i, frame := range frames {
		clonedFrame, err := frame.cloneWith(refs, permutations, alt, memo)
		PanicOnError(err)
		cloned[i] = clonedFrame
	}
	return cloned
}

func (s *CallStack) Clone(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) *CallStack {
	return s.cloneWith(refs, permutations, alt, newCloneMemo())
}

func (s *CallStack) cloneWith(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int, memo *cloneMemo) *CallStack {
	newStack := NewCallStack()
	for _, frame := range s.cloneFramesWith(refs, permutations, alt, memo) {
		newStack.Push(frame)
	}
	return newStack
}

// Thread represents a thread of execution.
type Thread struct {
	Id      int         `json:"id"`
	Process *Process    `json:"-"`
	Files   []*ast.File `json:"-"`
	Stack   *CallStack  `json:"stack"`

	Fairness ast.FairnessLevel `json:"fairness"`
	Aborted  bool              `json:"-"`

	// Copies, when set, makes this slot a group of identical threads of an
	// action with capped concurrency: ONE or MANY copies. nil is an
	// ordinary, single thread. See copies.go.
	Copies *lib.CardinalityCounter `json:"copies,omitempty"`

	// legacyCarry carries the 0.x enabledness of a step across a yield
	// that only 2.0 has, for the migration warning (see migration.go).
	// Not part of the state.
	legacyCarry legacyCarry
	// newOnlyYield is set during a step that ends at a yield 0.x didn't
	// have: right after a oneof choice or a pass in a serial block.
	newOnlyYield bool
	// lastStmt is the source of the last statement run, for warnings.
	lastStmt *ast.SourceInfo

	// Lineage is, for a parallel branch, the thread that forked it and that
	// thread's ancestors, root first; empty for an action's root thread.
	// The threads in it may have ended. See parallel.go.
	Lineage []forkRecord `json:"lineage,omitempty"`
	// ForkPath is the path of the parallel block or parallel for that forked
	// this branch; empty on a root thread. Labels around it don't count the
	// branch (labels.go).
	ForkPath string `json:"-"`
	// ForkDepth is the index of the frame, in the forking thread's stack,
	// whose locals this branch shares.
	ForkDepth int `json:"-"`
	// Action is the name of the action the branch's root thread runs, as
	// actionName returns it; empty on a root thread.
	Action string `json:"action,omitempty"`
	// SlotRole is, for a branch, the role whose action the run is (nil for
	// a top-level action): the run holds that role's slot.
	SlotRole *lib.Role `json:"-"`
	// BranchName names a branch in traces, such as "Send#1.n=2". Not state.
	BranchName string `json:"-"`
}

// actionName is the name of the action that started t, as set on its
// bottom frame: "Action" or "Role.Action".
func (t *Thread) actionName() string {
	if t.Action != "" {
		return t.Action
	}
	if frame, ok := t.Stack.Head(); ok && frame != nil {
		return frame.Name
	}
	return ""
}

func NewThread(Process *Process, files []*ast.File, fileIndex int, action string) *Thread {
	stack := NewCallStack()
	frame := &CallFrame{FileIndex: fileIndex, pc: action}
	t := &Thread{Id: int(nextActionId.Add(1)), Process: Process, Files: files, Stack: stack}
	t.pushFrame(frame)
	return t
}

// InsertNewScope adds a new scope to the Current stack frame and returns the newly created scope.
func (t *Thread) InsertNewScope() *Scope {
	scope := &Scope{parent: t.currentFrame().scope, vars: starlark.StringDict{}}
	t.currentFrame().scope = scope
	if scope.parent != nil {
		scope.flow = scope.parent.flow
		scope.vars = scope.parent.vars
	}
	return scope
}

// ExitScope removes the Current scope and returns the removed scope or nil if no scope was present.
func (t *Thread) ExitScope() *Scope {
	scope := t.currentFrame().scope
	if scope == nil {
		return nil
	}
	t.currentFrame().scope = scope.parent
	return scope
}

func (t *Thread) currentFrame() *CallFrame {
	frame, ok := t.Stack.Peek()
	PanicIfFalse(ok, "No frame on the stack")
	return frame
}

func (t *Thread) currentFileAst() *ast.File {
	frame := t.currentFrame()
	return t.Files[frame.FileIndex]
}

func PanicIfFalse(ok bool, msg string) {
	if !ok {
		panic(msg)
	}
}

func PanicOnError(err error) {
	if err != nil {
		panic(err)
	}
}

func (t *Thread) pushFrame(frame *CallFrame) {
	t.Stack.Push(frame)
}

func (t *Thread) popFrame() *CallFrame {
	frame, found := t.Stack.Pop()
	PanicIfFalse(found, "No frame on the stack")
	return frame
}

func (t *Thread) Clone(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) *Thread {
	return t.cloneWith(refs, permutations, alt, newCloneMemo())
}

// cloneWith is Clone as part of a process clone: memo is shared by all of
// the process's threads, so the locals that branches share stay shared.
func (t *Thread) cloneWith(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int, memo *cloneMemo) *Thread {
	var slotRole *lib.Role
	if t.SlotRole != nil {
		cloned, err := deepCloneStarlarkValueWithPermutations(t.SlotRole, refs, permutations, alt)
		PanicOnError(err)
		slotRole = cloned.(*lib.Role)
	}
	// TODO: handle symmetry in stack.Clone()
	return &Thread{Id: t.Id, Process: t.Process, Files: t.Files, Stack: t.Stack.cloneWith(refs, permutations, alt, memo), Fairness: t.Fairness, Copies: t.Copies,
		legacyCarry: t.legacyCarry, lastStmt: t.lastStmt,
		Lineage: t.Lineage, ForkPath: t.ForkPath, ForkDepth: t.ForkDepth, Action: t.Action,
		SlotRole: slotRole, BranchName: t.BranchName}
}

// ExecuteStep runs one step of an action, a thread or a message delivery
// for the explorer: Execute, then, when the step completes without a
// require failing it, marks it enabled whatever it ran (the 2.0 rule) and
// checks it against the 0.x rule for the migration warning.
func (t *Thread) ExecuteStep() ([]*Process, bool) {
	forks, yield := t.Execute()
	if len(forks) == 0 && !t.Aborted {
		t.finishLegacyStep()
		t.Process.Enable()
	}
	return forks, yield
}

// Execute runs the thread to the end of its step: a yield point, the end
// of the thread, a fork, or a require that fails.
func (t *Thread) Execute() ([]*Process, bool) {
	t.newOnlyYield = false
	return t.execute()
}

func (t *Thread) execute() ([]*Process, bool) {
	var forks []*Process
	yield := false
	hasNonEndOfBlockStmts := false
	if t.Copies != nil && t.Copies.IsMany() {
		return t.splitCopies(), false
	}
	initialThreads := t.Process.GetThreadsCount()
	t.Process.forkedNow = nil
	defer t.Process.propagateEnabled()
	for t.Stack.Len() > 0 {
		for t.atEndOfBlock() {
			forks, yield = t.executeEndOfBlock()
			if yield {
				// A oneof fork made at the end of a block starts parked at
				// the marker, so its first Execute only finishes blocks.
				// It continues the step that forked it: keep it enabled
				// if that step was. Yields drain markers, so a step the
				// processor starts never begins at one.
				if !hasNonEndOfBlockStmts && t.Process.GetThreadsCount() < initialThreads && t.Process.Parent != nil && t.Process.Parent.Enabled {
					t.Process.Fairness = t.Fairness
					t.Process.Action = t.actionName()
					t.Process.Enable()
				}
				return t.drainEndOfBlocks(forks), yield
			}
			if len(forks) > 0 {
				return forks, yield
			}
		}
		hasNonEndOfBlockStmts = true
		frame := t.currentFrame()
		if strings.HasSuffix(frame.pc, choiceDoneSuffix) {
			// A oneof choice's fork in a serial block: the choice is a
			// statement of its own, so like an assignment it ends the step.
			// Enabled here only decides the yield; oldEnabled keeps the
			// 0.x value, where a choice didn't enable.
			frame.pc = strings.TrimSuffix(frame.pc, choiceDoneSuffix)
			t.Process.Fairness = t.Fairness
			t.Process.Action = t.actionName()
			t.Process.Enabled = true
			t.newOnlyYield = true
			forks, yield = t.executeEndOfStatement()
			if len(forks) > 0 {
				break
			}
			if yield {
				if t.Stack.Len() == 0 {
					t.Process.removeCurrentThread()
					return forks, true
				}
				return t.drainEndOfBlocks(forks), true
			}
			continue
		}
		protobuf := GetProtoFieldByPath(t.currentFileAst(), frame.pc)

		switch msg := protobuf.(type) {
		case *ast.Action:
			if r := frame.obj; r != nil && r.Copies != nil && r.Copies.IsMany() {
				// A member of a MANY role group acts: split it off first.
				return t.splitRoleForAction(r), false
			}
			t.Fairness = msg.GetFairness().GetLevel()
			t.Process.Fairness = t.Fairness
			t.Process.Action = t.actionName()
			t.executeAction()
		case *ast.Invariant:
			t.executeInvariant()
		case *ast.Block:
			forks = t.executeBlock()
		case *ast.Statement:
			if msg.Label == "checkpoint" && t.Process.EnableCheckpoint {
				// Checkpoint is enabled if there was already no checkpoint
				// before or fork or yield before this.
				t.Process.dirty = true
				fork := t.Process.Fork()
				fork.Name = fmt.Sprintf("checkpoint")
				return []*Process{fork}, false
			}
			t.Process.EnableCheckpoint = true
			forks, yield = t.executeStatement()
		case *ast.ForStmt:
			forks, yield = t.executeForStatement()
		case *ast.WhileStmt:
			forks, yield = t.executeWhileStatement()
		default:
			panic(fmt.Sprintf("Unknown protobuf type: %T, value %v at path %s", protobuf, protobuf, frame.pc))
		}
		if t.Aborted {
			return nil, false
		}
		if len(forks) > 0 {
			break
		}
		if yield {
			if t.Stack.Len() == 0 {
				t.Process.finishThread(t)
				return forks, true
			}
			return t.drainEndOfBlocks(forks), true
		}
	}
	return forks, yield
}

// forkContinuation forks the process for a oneof choice or a oneof
// block's statement, made in the middle of a step. The fork's path
// includes what ran before it in this step, so it starts as enabled as the
// process it forks from; a fresh fork has Enabled false. Without this, a
// branch that enabled nothing after the fork was dropped as disabled even
// after earlier writes in the step, and one parked at an end-of-block
// marker skipped the yield there. Forking adds no enabledness of its own,
// so a choice that only feeds a false guard leaves an otherwise idle step
// disabled.
func (t *Thread) forkContinuation() *Process {
	fork := t.Process.Fork()
	fork.Enabled = t.Process.Enabled
	fork.oldEnabled = t.Process.oldEnabled
	return fork
}

// forkParallelBranch forks a branch of a parallel block or parallel for.
// The branch goes on with this step, so it keeps the 0.x flag for the
// migration warning. Enabled starts afresh: in a parallel block a branch
// yields at its end only if a statement ran in it.
func (t *Thread) forkParallelBranch() *Process {
	fork := t.Process.Fork()
	fork.oldEnabled = t.Process.oldEnabled
	return fork
}

// atEndOfBlock reports whether the thread is parked on an end-of-block
// marker (".Block.$") or at a parallel join (pc ""), rather than at a
// statement it will run next.
func (t *Thread) atEndOfBlock() bool {
	pc := t.currentFrame().pc
	return pc == "" || strings.HasSuffix(pc, ".Block.$")
}

// drainEndOfBlocks runs the end-of-block markers and finished frames left
// after a yield, so a paused thread's pc names the statement it runs next,
// and a thread that finished its last statement is removed in the same step.
// Without this, the next step of the thread would only drain the markers and
// add a state and transition that change nothing. The yields the markers
// would report are part of the yield that ended this step. Draining stops at
// a fork (a function return or block end that lands in a parallel scope),
// and the forks are returned.
func (t *Thread) drainEndOfBlocks(forks []*Process) []*Process {
	if len(forks) > 0 {
		// The step ended at a parallel join; the forks run the remaining
		// statements and this thread is parked with pc "".
		return forks
	}
	for t.Stack.Len() > 0 && t.atEndOfBlock() {
		if t.atImplicitAssignedReturn() {
			// x = f() where f falls off its end: the assignment of None is
			// a step of its own, as it is after an explicit return, so it
			// is left for the next step instead of joining this one.
			return forks
		}
		moreForks, _ := t.executeEndOfBlock()
		if len(moreForks) > 0 {
			return moreForks
		}
	}
	return forks
}

// atImplicitAssignedReturn reports whether the current frame is a func
// whose body just ended without a return statement, called as x = f().
func (t *Thread) atImplicitAssignedReturn() bool {
	frame := t.currentFrame()
	if frame == nil || frame.scope == nil || frame.scope.parent != nil || len(frame.callerAssignVarNames) == 0 {
		return false
	}
	pathComp := strings.Split(frame.pc, ".")
	path := pathComp[0]
	protobuf := GetProtoFieldByPath(t.currentFileAst(), path)
	if _, ok := protobuf.(*ast.Role); ok && len(pathComp) > 1 {
		protobuf = GetProtoFieldByPath(t.currentFileAst(), path+"."+pathComp[1])
	}
	_, ok := protobuf.(*ast.Function)
	return ok
}

func (t *Thread) executeAction() {
	t.currentFrame().pc = t.currentFrame().pc + ".Block"
}

func (t *Thread) executeInvariant() {
	t.currentFrame().pc = t.currentFrame().pc + ".Block"
}

func (t *Thread) executeBlock() []*Process {
	newScope := t.InsertNewScope()
	protobuf := GetProtoFieldByPath(t.currentFileAst(), t.currentPc())
	b := convertToBlock(protobuf)
	newScope.SetFlow(b.Flow)
	if newScope.parent == nil && newScope.flow == ast.Flow_FLOW_UNKNOWN {
		// The body of a function with no flow modifier runs serially. A
		// call to one from atomic code is an error (see the CallStmt case
		// in executeStatement), so this is only reached from other callers.
		newScope.flow = ast.Flow_FLOW_SERIAL
	}
	switch newScope.flow {
	case ast.Flow_FLOW_ATOMIC:
		t.currentFrame().pc = t.currentPc() + ".Stmts[0]"
		return nil
	case ast.Flow_FLOW_SERIAL:
		t.currentFrame().pc = t.currentPc() + ".Stmts[0]"
		return nil
	case ast.Flow_FLOW_ONEOF:
		forks := make([]*Process, len(b.Stmts))
		for i := range b.Stmts {
			forks[i] = t.forkContinuation()
			forks[i].Name = fmt.Sprintf("Stmt:%d", i)
			forks[i].currentThread().currentFrame().pc = fmt.Sprintf("%s.Stmts[%d]", t.currentPc(), i)
		}
		return forks
	case ast.Flow_FLOW_PARALLEL:
		if !t.inAtomicContext() {
			if b.Flow == ast.Flow_FLOW_UNKNOWN && newScope.parent != nil && newScope.parent.flow == ast.Flow_FLOW_PARALLEL {
				// A block that took parallel from its enclosing block, such
				// as a branch's if body or a parallel for body, without a
				// modifier of its own.
				t.Process.PanicIfFalse(len(b.Stmts) <= 1, b.GetSourceInfo(),
					"a block with more than one statement inside parallel must state its modifier: "+
						"serial:, atomic:, oneof: or parallel:")
				newScope.flow = ast.Flow_FLOW_SERIAL
				t.currentFrame().pc = t.currentPc() + ".Stmts[0]"
				return nil
			}
			specs := make([]branchSpec, len(b.Stmts))
			for i := range b.Stmts {
				specs[i] = branchSpec{pc: fmt.Sprintf("%s.Stmts[%d]", t.currentPc(), i), name: fmt.Sprint(i)}
			}
			t.forkBranches(t.currentPc(), specs)
			// The fork runs no statement: the thread moves past the block,
			// and its end ends the step.
			t.currentFrame().pc = EndOfBlock(t.currentPc() + ".Stmts[0]")
			return nil
		}
		forks := make([]*Process, len(b.Stmts))
		for i := range b.Stmts {
			forks[i] = t.forkParallelBranch()
			forks[i].Name = fmt.Sprintf("Stmt:%d", i)
			forks[i].currentThread().currentFrame().pc = fmt.Sprintf("%s.Stmts[%d]", t.currentPc(), i)
			forks[i].currentThread().currentFrame().scope.skipstmts = append(forks[i].currentThread().currentFrame().scope.skipstmts, i)
		}
		return forks
	default:
		panic("Unknown flow type")
	}

	return nil
}

func (t *Thread) executeStatement() ([]*Process, bool) {
	currentFrame := t.currentFrame()
	protobuf := GetProtoFieldByPath(t.currentFileAst(), currentFrame.pc)
	stmt := convertToStatement(protobuf)
	t.Process.countPredicateStep(stmt)
	t.lastStmt = statementSource(stmt)
	if stmt.Label != "" {
		t.Process.Labels = append(t.Process.Labels, currentFrame.Name+"."+stmt.Label)
	}
	t.Process.Fairness = t.Fairness
	t.Process.Action = t.actionName()
	if lazyForksEnabled {
		t.noteStatement(stmt)
	}
	oldRolesCount := len(t.Process.Roles)
	if stmt.PyStmt != nil {
		if stmt.PyStmt.GetCode() == "pass" {
			// pass is an ordinary statement: in a serial block it ends the
			// step. (0.x didn't yield here; the warning carries its flag.)
			t.Process.Enable()
			if t.currentFrame().scope.flow == ast.Flow_FLOW_SERIAL {
				t.newOnlyYield = true
			}
			return t.executeEndOfStatement()
		}
		vars := t.Process.envForPyStmt(stmt.PyStmt)
		symCtx := t.Process.createSymmetryContext()
		_, err := t.Process.Evaluator.ExecPyStmtWithContext(t.getFileName(), stmt.PyStmt, vars, symCtx)
		t.Process.saveRotationalLastAllocated(symCtx)
		if err != nil {
			if lib.IsDisableTransitionError(err) {
				// Disable the transition similar to RequireStmt
				t.Process.Enabled = false
				t.Process.ThreadProgress = false
				t.Aborted = true
				return nil, false
			}
			t.Process.PanicOnError(stmt.PyStmt.GetSourceInfo(), fmt.Sprintf("Error executing statement: %s", stmt.PyStmt.GetCode()), err)
		}
		t.Process.updateAllVariablesInScope(vars)
		t.Process.Enable()
	} else if stmt.Block != nil {
		currentFrame.pc = currentFrame.pc + ".Block"
		forks := t.executeBlock()
		return forks, false
	} else if stmt.IfStmt != nil {
		// For IfStmt, the condition expression is evaluated atomically.
		// So there is no yield in between an if condition evaluation and elif
		// or if/elif/else and the first statement of the block.
		for i, branch := range stmt.IfStmt.Branches {
			conditionExpr := branch.GetConditionExpr()
			vars := t.Process.envForExpr(conditionExpr)
			symCtx := t.Process.createSymmetryContext()
			cond, err := t.Process.Evaluator.EvalExprWithContext(t.getFileName(), conditionExpr, vars, symCtx)
			t.Process.saveRotationalLastAllocated(symCtx)
			if err != nil {
				if lib.IsDisableTransitionError(err) {
					// e.g. `if domain.fresh() != None:` exhausting its limit —
					// disable the whole transition. Note: control does NOT
					// fall through to elif/else; the action is simply not
					// taken from this state.
					glog.V(2).Infof("transition disabled at if-condition: %s (cond=%q)", err, branch.Condition)
					t.Process.Enabled = false
					t.Process.ThreadProgress = false
					t.Aborted = true
					return nil, false
				}
				t.Process.PanicOnError(conditionExpr.GetSourceInfo(), fmt.Sprintf("Error checking condition: %s", branch.Condition), err)
			}
			t.Process.updateAllVariablesInScope(vars)
			if cond.Truth() {
				currentFrame.pc = fmt.Sprintf("%s.IfStmt.Branches[%d].Block", currentFrame.pc, i)
				return nil, false
			}
		}

		//t.currentFrame().pc = t.currentFrame().pc + ".Block"
		//forks := t.executeBlock()
		//return forks, false
	} else if stmt.AnyStmt != nil {
		t.Process.ThreadProgress = false
		//if stmt.AnyStmt.Flow != ast.Flow_FLOW_ATOMIC && t.currentFrame().scope.flow != ast.Flow_FLOW_ATOMIC {
		//	// TODO: Is this actually needed?
		//	panic("Only atomic flow is supported for any statements")
		//}
		if len(stmt.AnyStmt.LoopVars) != 1 {
			t.Process.PanicIfFalse(false, stmt.AnyStmt.GetSourceInfo(), fmt.Sprintf("Exactly one loop variable expected. Got %d in %s", len(stmt.AnyStmt.LoopVars), stmt.AnyStmt.LoopVars))
		}
		vars := t.Process.envForExpr(stmt.AnyStmt.IterExpr)
		symCtx := t.Process.createSymmetryContext()
		val, err := t.Process.Evaluator.EvalExprWithContext(t.getFileName(), stmt.AnyStmt.IterExpr, vars, symCtx)
		t.Process.saveRotationalLastAllocated(symCtx)
		// TODO: This source info should be for the pyExpr not the anyStmt
		t.Process.PanicOnError(stmt.AnyStmt.GetSourceInfo(), fmt.Sprintf("Error evaluating expr: %s", stmt.AnyStmt.PyExpr), err)
		t.Process.updateAllVariablesInScope(vars)
		//PanicOnError(err)
		if pop, ok := val.(*lib.Population); ok {
			// oneof picks one member; a group splits when picked.
			val = starlark.NewList(pop.Elems())
		}
		rangeVal, ok := val.(starlark.Iterable)
		t.Process.PanicIfFalse(ok, stmt.AnyStmt.IterExpr.GetSourceInfo(), fmt.Sprintf("Loop expression %s must be iterable, got %s", stmt.AnyStmt.PyExpr, val.Type()))

		iter := rangeVal.Iterate()
		defer iter.Done()

		if stmt.AnyStmt.Block != nil {
			scope := t.InsertNewScope()
			if stmt.AnyStmt.Flow != ast.Flow_FLOW_UNKNOWN {
				scope.flow = stmt.AnyStmt.Flow
			} else {
				scope.flow = currentFrame.scope.flow
			}
		}

		target := stmt.AnyStmt.LoopVars[0]
		isNameTarget := isNameTarget(stmt.AnyStmt)
		filterInParent := t.canFilterOneofInParent(stmt.AnyStmt, isNameTarget)

		forks := make([]*Process, 0)
		var x starlark.Value
		for iter.Next(&x) {
			//fmt.Printf("anyVariable: x: %s\n", x.String())
			if filterInParent && !t.Process.evalOneofCondition(t.getFileName(), stmt.AnyStmt, stmt.AnyStmt.ChoiceVar, x) {
				continue
			}
			fork := t.forkContinuation()
			fork.Name = fmt.Sprintf("Any:%s=%s", stmt.AnyStmt.LoopVars[0], x.String())
			fork.ChoiceFairness = stmt.AnyStmt.Fairness.GetLevel()
			if r, ok := x.(*lib.Role); ok {
				for _, role := range fork.Roles {
					if r.RefString() == role.RefString() {
						x = role
						break
					}
				}
			}
			candidates := []*Process{fork}
			picks := []starlark.Value{x}
			if r, ok := x.(*lib.Role); ok && r.Copies != nil && r.Copies.IsMany() {
				// oneof picks one member of a MANY group: split it off, and
				// the choice is that member.
				splitForks, members := splitPickedRole(fork, r)
				candidates = splitForks
				picks = make([]starlark.Value, len(members))
				for i, m := range members {
					picks[i] = m
				}
			}
			for ci, fork := range candidates {
				x := picks[ci]
				if stmt.AnyStmt.Block == nil {
					if isNameTarget {
						fork.updateVariable(target, x)
					} else {
						// A target like self.x, r.x or d[k]: run it as an
						// ordinary assignment so the field or element is set,
						// instead of binding a local literally named "self.x".
						err := fork.assignChoiceToTarget(t.getFileName(), stmt.AnyStmt, x)
						if err != nil && lib.IsDisableTransitionError(err) {
							continue
						}
						fork.PanicOnError(stmt.AnyStmt.GetSourceInfo(), fmt.Sprintf("Error assigning to %s", target), err)
					}
				} else {
					t.Process.PanicIfFalse(isNameTarget, stmt.AnyStmt.GetSourceInfo(),
						fmt.Sprintf("oneof loop variable must be a plain name, got %s", target))
					fork.currentThread().currentFrame().scope.vars[target] = x
				}

				if stmt.AnyStmt.Condition != "" && !filterInParent {
					// Checked after the assignment, in the candidate's own fork,
					// so its effects and what it reads stay per candidate.
					if !fork.evalOneofCondition(t.getFileName(), stmt.AnyStmt, "", x) {
						continue
					}
				}

				if stmt.AnyStmt.Block != nil {
					fork.currentThread().currentFrame().pc = fmt.Sprintf("%s.AnyStmt.Block", currentFrame.pc)
				} else if currentFrame.scope.flow == ast.Flow_FLOW_SERIAL {
					// In a serial block the choice ends the step: the fork
					// runs the choice's end of statement first.
					fork.currentThread().currentFrame().pc = currentFrame.pc + choiceDoneSuffix
				} else {
					fork.currentThread().currentFrame().pc = t.FindNextProgramCounter()
				}
				forks = append(forks, fork)
			}
		}
		if len(forks) > 0 {
			if stmt.AnyStmt.Block == nil {
				t.Process.Enable()
				// This is required to ensure this step doesn't get deduplicated with the previous yield point
				t.currentFrame().pc = t.currentFrame().pc + ".any"
			}
			return forks, false
		} else if stmt.AnyStmt.Block != nil {
			t.ExitScope()
		} else {
			t.Process.Enabled = false
			t.Process.ThreadProgress = false
			t.Aborted = true
			return nil, false
		}

		//scope.vars[stmt.AnyStmt.LoopVars[0]] = val
		//t.currentFrame().pc = fmt.Sprintf("%s.AnyStmt.Block", t.currentPc())
	} else if stmt.ForStmt != nil {
		if stmt.ForStmt.Flow == ast.Flow_FLOW_ONEOF {
			panic("Oneof flow is not supported for any statements")
		}
		if len(stmt.ForStmt.LoopVars) != 1 {
			t.Process.PanicIfFalse(false, stmt.AnyStmt.GetSourceInfo(), fmt.Sprintf("Loop variables must be exactly one. TODO: Support multiple loop variables. Got %d in %s", len(stmt.ForStmt.LoopVars), stmt.ForStmt.LoopVars))
		}
		vars := t.Process.envForExpr(stmt.ForStmt.IterExpr)
		symCtx := t.Process.createSymmetryContext()
		val, err := t.Process.Evaluator.EvalExprWithContext(t.getFileName(), stmt.ForStmt.IterExpr, vars, symCtx)
		t.Process.saveRotationalLastAllocated(symCtx)
		// TODO: This source info should be for the pyExpr not the forStmt
		t.Process.PanicOnError(stmt.ForStmt.GetSourceInfo(), fmt.Sprintf("Error evaluating expr: %s", stmt.ForStmt.PyExpr), err)

		rangeVal, ok := val.(starlark.Iterable)
		t.Process.PanicIfFalse(ok, stmt.ForStmt.IterExpr.GetSourceInfo(), fmt.Sprintf("Loop expression %s must be iterable, got %s", stmt.ForStmt.PyExpr, val.Type()))
		iter := rangeVal.Iterate()
		defer iter.Done()

		scope := t.InsertNewScope()
		scope.SetFlow(stmt.ForStmt.Flow)
		scope.loopVars = stmt.ForStmt.LoopVars
		var x starlark.Value
		for iter.Next(&x) {
			scope.loopRange = append(scope.loopRange, x)
		}
		currentFrame.pc = currentFrame.pc + ".ForStmt"
		return nil, false
	} else if stmt.WhileStmt != nil {
		scope := t.InsertNewScope()
		scope.SetFlow(stmt.WhileStmt.Flow)
		currentFrame.pc = fmt.Sprintf("%s.WhileStmt", currentFrame.pc)
		return nil, false
	} else if stmt.BreakStmt != nil {
		t.checkLoopExitStaysInBranch(stmt.BreakStmt.GetSourceInfo(), "break")
		for !(strings.HasSuffix(currentFrame.pc, ".ForStmt") || strings.HasSuffix(currentFrame.pc, ".WhileStmt")) {
			currentFrame.pc = RemoveLastBlock(currentFrame.pc)
			currentFrame.scope = currentFrame.scope.parent
		}
		currentFrame.scope = currentFrame.scope.parent
		currentFrame.pc = RemoveLastLoop(currentFrame.pc)
		return t.executeEndOfLoop()

	} else if stmt.ContinueStmt != nil {
		t.checkLoopExitStaysInBranch(stmt.ContinueStmt.GetSourceInfo(), "continue")
		for {
			currentFrame.pc = RemoveLastBlock(currentFrame.pc)
			if strings.HasSuffix(currentFrame.pc, ".ForStmt") || strings.HasSuffix(currentFrame.pc, ".WhileStmt") {
				break
			}
			currentFrame.scope = currentFrame.scope.parent
		}
		currentFrame.pc = currentFrame.pc + ".Block.$"
		return nil, false
	} else if stmt.RequireStmt != nil {
		if currentFrame.scope.flow == ast.Flow_FLOW_PARALLEL && !t.isBranch() {
			// Inside atomic, parallel statements are unordered, so there is no defined point
			// at which a require as a direct parallel statement would be
			// checked - it could be scheduled before, between, or after the
			// other statements' effects.
			panic(t.Process.NewModelError(stmt.RequireStmt.GetSourceInfo(),
				"require cannot be a direct statement of a parallel block. "+
					"Move it above the parallel block to guard the whole action, "+
					"or wrap it with its dependent statements in an atomic/serial block to guard that branch.", nil))
		}
		t.Process.ThreadProgress = false
		vars := t.Process.envForExpr(stmt.RequireStmt.GetConditionExpr())
		symCtx := t.Process.createSymmetryContext()
		cond, err := t.Process.Evaluator.EvalExprWithContext(t.getFileName(), stmt.RequireStmt.GetConditionExpr(), vars, symCtx)
		t.Process.saveRotationalLastAllocated(symCtx)
		//PanicOnError(err)
		t.Process.PanicOnError(stmt.RequireStmt.GetSourceInfo(), fmt.Sprintf("Error checking condition: %s", stmt.RequireStmt.Condition), err)
		t.Process.updateAllVariablesInScope(vars)
		if !cond.Truth() {
			t.Process.Enabled = false
			t.Process.ThreadProgress = false
			t.Aborted = true
			return nil, false
		}
	} else if stmt.ReturnStmt != nil {
		var val starlark.Value = starlark.None
		vars := starlark.StringDict{}
		if stmt.ReturnStmt.PyExpr != "" {
			vars = t.Process.envForExpr(stmt.ReturnStmt.GetExpr())
			symCtx := t.Process.createSymmetryContext()
			v, err := t.Process.Evaluator.EvalExprWithContext(t.getFileName(), stmt.ReturnStmt.GetExpr(), vars, symCtx)
			t.Process.PanicOnError(stmt.ReturnStmt.GetSourceInfo(), fmt.Sprintf("Error evaluating expr: %s", stmt.ReturnStmt.PyExpr), err)
			//PanicOnError(err)
			val = v
		}
		pathComp := strings.Split(currentFrame.pc, ".")
		actionPath := pathComp[0]
		fileAst := t.currentFileAst()
		action := GetProtoFieldByPath(fileAst, actionPath)
		if t.isBranch() && t.Stack.Len() == 1 {
			panic(t.Process.NewModelError(stmt.ReturnStmt.GetSourceInfo(),
				"return cannot leave a parallel branch in FizzBee 2.0. "+
					"Set a variable and test it after the parallel block, or move the return into a function the branch calls.", nil))
		}
		t.checkFrameReturnKeepsNoBranch(stmt.ReturnStmt.GetSourceInfo())
		oldFrame := t.popFrame()
		if t.Stack.Len() == 0 {
			//t.Process.removeCurrentThread()
			if val != starlark.None {
				if action1, ok := action.(*ast.Action); ok {
					t.Process.Returns[convertToAction(action1).Name] = val
					t.Process.Enable()
				} else if invariant, ok := action.(*ast.Invariant); ok {
					t.Process.Returns[convertToInvariant(invariant).Name] = val
				} else if function, ok := action.(*ast.Function); ok {
					t.Process.Returns[convertToFunction(function).Name] = val
				} else if _, ok := action.(*ast.Role); ok {
					actionPath = pathComp[0] + "." + pathComp[1]
					if function, ok := GetProtoFieldByPath(fileAst, actionPath).(*ast.Function); ok {
						// A role func run on its own, by a predicate call.
						t.Process.Returns[convertToFunction(function).Name] = val
						return nil, true
					}
					if inv, ok := GetProtoFieldByPath(fileAst, actionPath).(*ast.Invariant); ok {
						// A role assertion, evaluated on one instance.
						t.Process.Returns[inv.Name] = val
						return nil, true
					}
					action1 = GetProtoFieldByPath(fileAst, actionPath).(*ast.Action)
					t.Process.Returns[oldFrame.obj.RefStringShort()+"."+convertToAction(action1).Name] = val
					t.Process.Enable()
				} else {
					panic(fmt.Sprintf("Unknown protobuf type: %T, value %v at path %s", action, action, currentFrame.pc))
				}

			}
			return nil, true
		} else {
			if len(oldFrame.callerAssignVarNames) > 1 {
				panic("Multiple return values not supported yet")
			}
			returnedVars := starlark.StringDict{}
			for _, name := range oldFrame.callerAssignVarNames {
				returnedVars[name] = val
				t.Process.Enable()
			}
			t.Process.updateAllVariablesInScope(returnedVars)

			parentScope := oldFrame.scope
			if oldFrame.scope.flow != ast.Flow_FLOW_ATOMIC {

				for parentScope != nil && parentScope.flow == ast.Flow_FLOW_ONEOF {
					parentScope = parentScope.parent
				}
			}
			flow := ast.Flow_FLOW_ATOMIC
			if parentScope != nil {
				flow = parentScope.flow
			}
			t.Process.RecordReturn(t.currentFrame(), oldFrame, val, flow)
			return t.executeEndOfStatement()
		}
		return nil, false
	} else if stmt.CallStmt != nil {

		frame := currentFrame
		parentScope := frame.scope
		if frame.scope.flow != ast.Flow_FLOW_ATOMIC {

			for parentScope != nil && parentScope.flow == ast.Flow_FLOW_ONEOF {
				parentScope = parentScope.parent
			}
		}
		receiver, stub, def := t.getDefinition(stmt)
		if def == nil {
			t.Process.dirty = true
			// Handle builtin functions. A slightly better way is to use the exact code from the input file
			// and execute. For now, we will generate the code. This will mess up with error messages later
			// TODO: Use the exact code from the input file, otherwise the error line numbers and message might be slightly wrong
			code := strings.Builder{}
			if len(stmt.CallStmt.Vars) > 0 {
				code.WriteString(strings.Join(stmt.CallStmt.Vars, ", "))
				code.WriteString(" = ")
			}
			if stmt.CallStmt.Receiver != "" {
				code.WriteString(stmt.CallStmt.Receiver)
				code.WriteString(".")
			}
			code.WriteString(stmt.CallStmt.Name)
			code.WriteString("(")

			for _, arg := range stmt.CallStmt.Args {
				if arg.Name != "" {
					code.WriteString(arg.Name)
					code.WriteString("=")
				}
				code.WriteString(arg.PyExpr)
				code.WriteString(", ")
			}
			code.WriteString(")")
			pyEquivStmt := &ast.PyStmt{Code: code.String(), SourceInfo: stmt.CallStmt.GetSourceInfo()}
			vars := t.Process.envForPyStmt(pyEquivStmt)
			symCtx := t.Process.createSymmetryContext()
			_, err := t.Process.Evaluator.ExecPyStmtWithContext(t.getFileName(), pyEquivStmt, vars, symCtx)
			t.Process.saveRotationalLastAllocated(symCtx)
			if err != nil {
				if lib.IsDisableTransitionError(err) {
					t.Process.Enabled = false
					t.Process.ThreadProgress = false
					t.Aborted = true
					return nil, false
				}
				t.Process.PanicOnError(stmt.CallStmt.GetSourceInfo(), fmt.Sprintf("Error executing statement: %s", pyEquivStmt.GetCode()), err)
			}
			t.Process.updateAllVariablesInScope(vars)
			t.Process.Enable()
		} else {
			// Handle function calls
			newFrame := &CallFrame{FileIndex: def.fileIndex, pc: def.path + ".Block", Name: stmt.CallStmt.Name}
			newFrame.vars = starlark.StringDict{}
			hasNamedArgs := false
			for i, arg := range stmt.CallStmt.Args {
				vars := t.Process.envForExpr(arg.Expr)
				symCtx := t.Process.createSymmetryContext()
				val, err := t.Process.Evaluator.EvalExprWithContext(t.getFileName(), arg.Expr, vars, symCtx)
				t.Process.saveRotationalLastAllocated(symCtx)
				if err != nil {
					if lib.IsDisableTransitionError(err) {
						// e.g. `domain.fresh()` exhausting its limit when used
						// directly as a call argument — disable the transition
						// instead of panicking.
						glog.V(2).Infof("transition disabled at call-arg expr: %s (expr=%q)", err, arg.PyExpr)
						t.Process.Enabled = false
						t.Process.ThreadProgress = false
						t.Aborted = true
						return nil, false
					}
					// TODO: This source info should be for the pyExpr not the callStmt
					t.Process.PanicOnError(arg.Expr.GetSourceInfo(), fmt.Sprintf("Error evaluating expr: %s", arg.PyExpr), err)
				}
				t.Process.updateAllVariablesInScope(vars)
				if !hasNamedArgs && arg.Name == "" {
					if i >= len(def.params) {
						panic(t.Process.NewModelError(stmt.CallStmt.GetSourceInfo(), fmt.Sprintf("Too many arguments for %s", stmt.CallStmt.Name), nil))
					}
					newFrame.vars[def.params[i].Name] = val
				} else if arg.Name != "" {
					newFrame.vars[arg.Name] = val
					hasNamedArgs = true
				} else {
					panic("Named arguments must come after positional arguments")
				}
			}
			for _, param := range def.params {
				// handle default values
				if _, ok := newFrame.vars[param.Name]; !ok {
					if param.DefaultPyExpr != "" {
						vars := t.Process.envForExpr(param.DefaultExpr)
						symCtx := t.Process.createSymmetryContext()
						val, err := t.Process.Evaluator.EvalExprWithContext(t.getFileName(), param.DefaultExpr, vars, symCtx)
						t.Process.saveRotationalLastAllocated(symCtx)
						if err != nil {
							if lib.IsDisableTransitionError(err) {
								// Default parameter expression couldn't be evaluated
								// (e.g. domain.fresh() exhausted) — disable the transition.
								glog.V(2).Infof("transition disabled at default-param expr: %s (expr=%q)", err, param.DefaultPyExpr)
								t.Process.Enabled = false
								t.Process.ThreadProgress = false
								t.Aborted = true
								return nil, false
							}
							t.Process.PanicOnError(param.GetDefaultExpr().GetSourceInfo(), fmt.Sprintf("Error evaluating expr: %s", param.DefaultPyExpr), err)
						}
						t.Process.updateAllVariablesInScope(vars)
						newFrame.vars[param.Name] = val
					} else {
						panic(fmt.Sprintf("Missing argument %s", param.Name))
					}
				}
			}
			//fmt.Println("CallStmt: ", stmt.CallStmt.Name, newFrame.vars)
			if stmt.CallStmt.Receiver != "" {
				newFrame.obj = receiver
			}
			newFrame.callerAssignVarNames = stmt.CallStmt.Vars
			t.Process.Labels = append(t.Process.Labels, newFrame.Name+".call")
			t.Process.RecordCall(frame, newFrame, def.params, parentScope.flow)

			if stub == nil /*|| (stub.Channel.IsSynchronous() && stub.Channel.IsOrdered())*/ {
				// TODO: Handle args
				// A direct call from atomic code must name the callee's flow:
				// an unmarked func would run serially and expose its half-done
				// state inside the atomic step. A message over a channel runs
				// later in the receiver's own thread, so it is not checked.
				if parentScope.flow == ast.Flow_FLOW_ATOMIC {
					t.checkCalleeHasFlow(stmt.CallStmt, def)
				}
				t.pushFrame(newFrame)
				return nil, false
			} else {
				t.Process.addChannelMessage(stub.Channel, receiver.RefStringShort(), newFrame, newFrame.Name, newFrame.vars)
				t.Process.Enable()
				return t.executeEndOfStatement()
			}
			return nil, false
		}

	} else {
		panic(fmt.Sprintf("Unknown statement type: %v at path %s", stmt, t.currentPc()))
	}

	if len(t.Process.Roles) > oldRolesCount {
		// One statement can create several roles (a list of Role() calls, a
		// comprehension). Push an Init frame per role, last created first, so
		// the Init actions run in creation order; executeEndOfBlock chains from
		// one Init frame to the next before resuming this statement.
		pushed := false
		newRoles := t.Process.Roles[oldRolesCount:]
		for i := len(newRoles) - 1; i >= 0; i-- {
			fileIndex, nextPc := findRoleInitAction(t.Process, newRoles[i])
			if nextPc == "" {
				continue
			}
			newFrame := &CallFrame{FileIndex: fileIndex, pc: nextPc, Name: "Init"}
			newFrame.vars = starlark.StringDict{}
			newFrame.obj = newRoles[i]
			t.pushFrame(newFrame)
			pushed = true
		}
		if pushed {
			return nil, false
		}
	}
	if stmt.IfStmt != nil || stmt.RequireStmt != nil {
		return t.executeEndOfControlStatement()
	}
	return t.executeEndOfStatement()
}

func (t *Thread) getFileName() string {
	if len(t.Process.Files) != 1 {
		panic("Only single file execution is supported")
	}
	return t.Process.Files[0].GetSourceInfo().GetFileName()
}

// checkCalleeHasFlow stops the model with an error when atomic code calls a
// func with no flow modifier. Run serially, the func would yield inside the
// atomic step; run atomically, the same func would step differently under
// atomic and serial callers. So the spec must say which it means.
func (t *Thread) checkCalleeHasFlow(call *ast.CallStmt, def *Definition) {
	function, ok := GetProtoFieldByPath(t.Files[def.fileIndex], def.path).(*ast.Function)
	if !ok || function.Flow != ast.Flow_FLOW_UNKNOWN {
		return
	}
	if t.inAssertion() {
		// An assertion is evaluated in one step and never interleaves with
		// actions, so an unmarked func it calls can't expose a half-done
		// state; expression calls in assertions aren't checked either.
		return
	}
	name := function.Name
	panic(t.Process.NewModelError(call.GetSourceInfo(), fmt.Sprintf(
		"atomic code calls %s, which has no flow modifier. Mark it `atomic func %s` to run it in one step, or `serial func %s` to yield after each statement.",
		name, name, name), nil))
}

// inAssertion reports whether the thread evaluates an assertion (a
// top-level one or a role's) rather than running an action.
func (t *Thread) inAssertion() bool {
	root, ok := t.Stack.Head()
	if !ok || root == nil {
		return false
	}
	pathComp := strings.Split(root.pc, ".")
	fileAst := t.Files[root.FileIndex]
	switch GetProtoFieldByPath(fileAst, pathComp[0]).(type) {
	case *ast.Invariant:
		return true
	case *ast.Role:
		if len(pathComp) > 1 {
			_, ok := GetProtoFieldByPath(fileAst, pathComp[0]+"."+pathComp[1]).(*ast.Invariant)
			return ok
		}
	}
	return false
}

func (t *Thread) getDefinition(stmt *ast.Statement) (*lib.Role, *lib.RoleStub, *Definition) {
	if stmt.CallStmt.Receiver != "" {
		if receiver, ok := t.Process.lookupName(stmt.CallStmt.Receiver); ok {
			if receiver.Type() == "RoleStub" {
				stub := receiver.(*lib.RoleStub)
				role := stub.Role
				return role, stub, t.Process.SymbolTable[role.Name+"."+stmt.CallStmt.Name]
			} else if receiver.Type() == "role" {
				role := receiver.(*lib.Role)
				return role, nil, t.Process.SymbolTable[role.Name+"."+stmt.CallStmt.Name]
			} else {
				return nil, nil, nil
			}
		}
		panic(fmt.Sprintf("Receiver %s not found in vars", stmt.CallStmt.Receiver))
	}
	return nil, nil, t.Process.SymbolTable[stmt.CallStmt.Name]
}

// roleMethodsFromSpec runs a role's top-level statements over a copy of
// the globals and returns the functions they define: the role's methods.
// On error it also returns the statement that failed.
func roleMethodsFromSpec(evaluator *Evaluator, file *ast.File, r *ast.Role, globals starlark.StringDict) (map[string]*starlark.Function, *ast.Statement, error) {
	global := maps.Clone(globals)
	for _, stmt := range r.Stmts {
		if _, err := evaluator.ExecPyStmt(file.GetSourceInfo().GetFileName(), stmt.PyStmt, global); err != nil {
			return nil, stmt, err
		}
	}
	methods := make(map[string]*starlark.Function)
	for k, v := range global {
		if v.Type() != "function" || globals[k] == v {
			// original global did not change
			continue
		}
		methods[k] = v.(*starlark.Function)
	}
	return methods, nil, nil
}

func findRoleInitAction(process *Process, role *lib.Role) (int, string) {
	for i, file := range process.Files {
		for j, r := range file.Roles {
			if r.Name == role.Name {
				methods, stmt, err := roleMethodsFromSpec(process.Evaluator, file, r, process.Heap.globals)
				if err != nil {
					process.PanicOnError(stmt.GetSourceInfo(), fmt.Sprintf("Error executing statement: %s", stmt.PyStmt.GetCode()), err)
				}
				for k, v := range methods {
					err := role.AddMethod(k, v)
					process.PanicOnError(nil, fmt.Sprintf("Error adding method %s to role %s", k, role.Name), err)
				}
				for k, action := range r.Actions {
					if action.Name == "Init" {
						nextPath := fmt.Sprintf("Roles[%d].Actions[%d].Block", j, k)
						return i, nextPath
					}

				}
			}
		}
	}
	return -1, ""
}

func (t *Thread) executeForStatement() ([]*Process, bool) {
	currentFrame := t.currentFrame()
	if len(currentFrame.scope.loopRange) == 0 {
		currentFrame.scope = currentFrame.scope.parent
		currentFrame.pc = RemoveLastForStmt(t.currentPc())
		return t.executeEndOfLoop()
	}
	scope := currentFrame.scope
	currentFrame.pc = fmt.Sprintf("%s.Block", t.currentPc())

	// only atomic flow is supported for now.
	if scope.flow == ast.Flow_FLOW_ATOMIC || scope.flow == ast.Flow_FLOW_SERIAL {
		scope.vars[scope.loopVars[0]] = scope.loopRange[0]
		scope.loopRange = scope.loopRange[1:]
		return nil, false
	}
	if !t.inAtomicContext() {
		specs := make([]branchSpec, len(scope.loopRange))
		for i, x := range scope.loopRange {
			specs[i] = branchSpec{pc: currentFrame.pc, loopVar: scope.loopVars[0], value: x}
		}
		scope.loopRange = nil
		currentFrame.pc = RemoveLastBlock(currentFrame.pc)
		t.forkBranches(currentFrame.pc, specs)
		return nil, false
	}
	forks := make([]*Process, 0)
	for i, x := range scope.loopRange {
		// TODO(jp): This is a hack. We should not be forking for each iteration,
		// instead, create a new thread for each iteration.
		// That is because, even though, for the correctness analysis, the Current formulation is fine,
		// if we eventually want to reason about performance, this formulation is not sufficient.
		// That is, in the Current formulation, a loop on n elements means, there are n! permutations in which,
		// they can be executed sequentially. That is, if each iteration takes 1 second, then it would imply, the total
		// time will take n seconds. But we need a way to capture they are actually happening in parallel, so they
		// should take only 1 second. Technically max time taken for each iteration.
		// This is a subtle difference, but it will be important in the future for performance analysis. After all,
		// if anyone uses parallel flow, it is to speed up.
		fork := t.forkParallelBranch()
		if r, ok := x.(*lib.Role); ok {
			for _, role := range fork.Roles {
				if r.RefString() == role.RefString() {
					x = role
					break
				}
			}
		}
		fork.currentThread().currentFrame().scope.vars[scope.loopVars[0]] = x
		fork.Name = fmt.Sprintf("For:%s", x.String())
		newSlice := removeElement(scope.loopRange, i)
		fork.currentThread().currentFrame().scope.loopRange = newSlice

		forks = append(forks, fork)
	}
	return forks, false
}

func (t *Thread) executeWhileStatement() ([]*Process, bool) {
	protobuf := GetProtoFieldByPath(t.currentFileAst(), t.currentPc())
	stmt := convertToWhileStmt(protobuf)

	if stmt.Flow == ast.Flow_FLOW_PARALLEL || stmt.Flow == ast.Flow_FLOW_ONEOF {
		panic("Only atomic/serial flow is supported for while statements")
	}
	vars := t.Process.envForExpr(stmt.GetIterExpr())
	symCtx := t.Process.createSymmetryContext()
	cond, err := t.Process.Evaluator.EvalExprWithContext(t.getFileName(), stmt.GetIterExpr(), vars, symCtx)
	t.Process.saveRotationalLastAllocated(symCtx)
	t.Process.PanicOnError(stmt.GetIterExpr().GetSourceInfo(), fmt.Sprintf("Error evaluating expr: %s", stmt.PyExpr), err)
	//PanicOnError(err)
	t.Process.updateAllVariablesInScope(vars)
	if cond.Truth() {
		t.currentFrame().pc = fmt.Sprintf("%s.Block", t.currentPc())
		return nil, false
	}
	t.currentFrame().scope = t.currentFrame().scope.parent
	t.currentFrame().pc = RemoveLastWhileStmt(t.currentPc())
	return t.executeEndOfLoop()
}

func removeElement[T any](slice []T, index int) []T {
	if index < 0 || index >= len(slice) {
		// Index out of bounds
		return slice
	}
	newSlice := make([]T, 0, len(slice)-1)
	newSlice = append(newSlice, slice[:index]...)
	// Create a new slice with the element at the specified index removed
	return append(newSlice, slice[index+1:]...)
}

// executeEndOfControlStatement ends an if whose branches were all false, or
// a require. Neither ends a step in a serial block: the condition it read
// runs with the statement after it. (0.x yielded here when pass had run
// earlier in its step.) A loop's exit and a break still yield when the
// loop's atomic body ran statements, as the end of an atomic block does.
func (t *Thread) executeEndOfControlStatement() ([]*Process, bool) {
	if t.currentFrame().scope.flow != ast.Flow_FLOW_SERIAL {
		return t.executeEndOfStatement()
	}
	// 0.x yielded here if its step had enabled (after pass).
	oldYield := t.Process.oldEnabled || t.legacyCarry == carryEnabled
	forks, yield := t.executeEndOfStatement()
	if len(forks) == 0 {
		if oldYield {
			t.legacyBoundary()
		}
		yield = false
	}
	return forks, yield
}

// executeEndOfLoop ends a loop, at its exit or at a break. It yields, as
// any statement does, when a simple statement ran in the step. If it
// doesn't yield in a serial block but 0.x would have (pass ran earlier in
// the 0.x step), the 0.x step ends here, as at a false if.
func (t *Thread) executeEndOfLoop() ([]*Process, bool) {
	serial := t.currentFrame().scope.flow == ast.Flow_FLOW_SERIAL
	oldYield := t.Process.oldEnabled || t.legacyCarry == carryEnabled
	forks, yield := t.executeEndOfStatement()
	if serial && len(forks) == 0 && !yield && oldYield {
		t.legacyBoundary()
	}
	return forks, yield
}

// statementSource is the source of a statement, from the statement or the
// part of it that carries one.
func statementSource(stmt *ast.Statement) *ast.SourceInfo {
	if si := stmt.GetSourceInfo(); si != nil {
		return si
	}
	switch {
	case stmt.PyStmt != nil:
		return stmt.PyStmt.GetSourceInfo()
	case stmt.IfStmt != nil:
		return stmt.IfStmt.GetSourceInfo()
	case stmt.RequireStmt != nil:
		return stmt.RequireStmt.GetSourceInfo()
	case stmt.ReturnStmt != nil:
		return stmt.ReturnStmt.GetSourceInfo()
	case stmt.ForStmt != nil:
		return stmt.ForStmt.GetSourceInfo()
	case stmt.WhileStmt != nil:
		return stmt.WhileStmt.GetSourceInfo()
	case stmt.AnyStmt != nil:
		return stmt.AnyStmt.GetSourceInfo()
	case stmt.CallStmt != nil:
		return stmt.CallStmt.GetSourceInfo()
	}
	return nil
}

func (t *Thread) executeEndOfStatement() ([]*Process, bool) {
	enabled := t.Process.Enabled
	currentFrame := t.currentFrame()
	switch currentFrame.scope.flow {
	case ast.Flow_FLOW_ATOMIC:
		currentFrame.pc = t.FindNextProgramCounter()
		return nil, false
	case ast.Flow_FLOW_SERIAL:
		currentFrame.pc = t.FindNextProgramCounter()
		return nil, enabled
	case ast.Flow_FLOW_ONEOF:
		currentFrame.pc = EndOfBlock(t.currentPc())
		return nil, false
	case ast.Flow_FLOW_PARALLEL:
		if currentFrame.scope.branchRoot {
			// The branch's root statement finished: the branch ends.
			t.endBranch()
			return nil, true
		}
		// if currentPc ends with .ForStmt do not execute end of statement.
		if strings.HasSuffix(t.currentPc(), ".ForStmt") {
			return nil, enabled
		}
		blockPath := ParentBlockPath(t.currentPc())
		if blockPath == "" {
			//return nil, t.executeEndOfBlock()
		}
		protobuf := GetProtoFieldByPath(t.currentFileAst(), blockPath)
		b := convertToBlock(protobuf)
		skipstmts := currentFrame.scope.skipstmts
		if len(skipstmts) == len(b.Stmts) {
			currentFrame.pc = EndOfBlock(t.currentPc())
			return nil, false
		}
		forks := make([]*Process, 0, len(b.Stmts)-len(skipstmts))
		for i := range b.Stmts {
			if ContainsInt(skipstmts, i) {
				continue
			}
			fork := t.Process.Fork()
			if !enabled {
				// No yield here: the branches go on with this step.
				fork.oldEnabled = t.Process.oldEnabled
			}
			fork.Name = fmt.Sprintf("Stmt:%d", i)
			fork.currentThread().currentFrame().pc = fmt.Sprintf("%s.Stmts[%d]", blockPath, i)
			fork.currentThread().currentFrame().scope.skipstmts = append(fork.currentThread().currentFrame().scope.skipstmts, i)
			forks = append(forks, fork)
		}
		currentFrame.pc = ""
		currentFrame.joinBlock = blockPath
		return forks, enabled
	default:
		panic(fmt.Sprintf("Unknown flow type at %s", t.currentPc()))
	}
}

// executeEndOfBlock walks up finished blocks/frames. It returns the forks
// produced while advancing (a function return or inner block end that lands
// in a parallel scope forks the remaining parallel statements) and whether
// the thread yields. Callers must propagate the forks to the processor.
func (t *Thread) executeEndOfBlock() ([]*Process, bool) {
	frame := t.currentFrame()
	if frame == nil {
		return nil, false
	}
	for {

		oldScope := frame.scope
		frame.scope = frame.scope.parent
		if frame.scope == nil {
			//t.popFrame()
			pathComp := strings.Split(frame.pc, ".")
			actionPath := pathComp[0]
			protobuf := GetProtoFieldByPath(t.currentFileAst(), actionPath)

			if action, ok := protobuf.(*ast.Action); ok {
				if action.Name == "Init" {
					// Init's top-level locals become the state variables
					// as they are, not copies: a value Init also stored
					// elsewhere (r.items = xs) stays one value, as it does
					// when a later action shares it. Init's scope is
					// discarded here, so nothing else holds the originals.
					variables := starlark.StringDict{}
					oldScope.getAllVisibleVariablesToDictNoCopy(variables)
					for s, value := range variables {
						if t.Process.Evaluator.importNames[s] && slices.Contains(t.Process.topLevelVars, s) {
							panic(t.Process.NewModelError(action.GetSourceInfo(), fmt.Sprintf("state variable %q has the same name as an import; rename one of them", s), nil))
						}
						if !t.Process.Heap.globals.Has(s) && slices.Contains(t.Process.topLevelVars, s) {
							t.Process.Heap.insert(s, value)
						}
					}
				}
			}
			isRole := false
			if _, ok := protobuf.(*ast.Role); ok {
				actionPath = pathComp[0] + "." + pathComp[1]
				protobuf = GetProtoFieldByPath(t.currentFileAst(), actionPath)
				isRole = true
			}
			t.checkFrameReturnKeepsNoBranch(t.CurrentPcSourceInfo())
			oldFrame := t.popFrame()

			if t.Stack.Len() == 0 {
				t.Process.finishThread(t)
				return nil, true
			} else {
				frame = t.currentFrame()
				// if protobuf is of type Function then it is a function call.
				isFunction := false
				isInitAction := false
				if _, ok := protobuf.(*ast.Function); ok {
					isFunction = true
				}
				if action, ok := protobuf.(*ast.Action); ok {
					if action.Name == "Init" {
						isInitAction = true
					}
				}
				if isFunction || (isRole && isInitAction) {
					if len(oldFrame.callerAssignVarNames) > 1 {
						panic("Multiple return values not supported yet")
					}
					if isRole && isInitAction {
						t.CopyInitValuesForEphemeralFields(oldFrame)
						if frame.scope == nil {
							// A frame that has not entered its block yet is the
							// Init of another role created by the same statement.
							return nil, false
						}
					}

					returnedVars := starlark.StringDict{}
					for _, name := range oldFrame.callerAssignVarNames {
						returnedVars[name] = starlark.None
						t.Process.Enable()
					}
					t.Process.updateAllVariablesInScope(returnedVars)
					t.Process.RecordReturn(t.currentFrame(), oldFrame, starlark.None, oldScope.flow)
					return t.executeEndOfStatement()
				}

			}
		}
		frame.pc = RemoveLastBlock(t.currentPc())
		forks, yield := t.executeEndOfStatement()
		if len(forks) > 0 || yield {
			return forks, yield
		}

		if t.currentPc() != "" {
			break
		}
	}
	if frame.scope.flow == ast.Flow_FLOW_SERIAL ||
		frame.scope.flow == ast.Flow_FLOW_PARALLEL {
		// Only yield if there was at least one executable statement
		return nil, t.Process.Enabled
	}
	return nil, false
}

func (t *Thread) CopyInitValuesForEphemeralFields(oldFrame *CallFrame) {
	fields := oldFrame.obj.Fields
	fieldsCloned, err := deepCloneStarlarkValue(fields, nil)
	if err != nil {
		panic(err)
	}
	fieldsClonedStruct := fieldsCloned.(*lib.Struct)
	for _, fieldName := range fieldsClonedStruct.AttrNames() {
		isDurable := t.Process.durabilitySpec.IsFieldDurable(oldFrame.obj.Name, fieldName)
		if isDurable {
			continue
		} else {
			attr, err := fieldsClonedStruct.Attr(fieldName)
			if err == nil {
				oldFrame.obj.SetInitValue(fieldName, attr)
			}
		}
	}
}

func ContainsInt(skipstmts []int, i int) bool {
	for _, s := range skipstmts {
		if s == i {
			return true
		}
	}
	return false
}

func (t *Thread) currentPc() string {
	return t.currentFrame().pc
}

type CodeSnippet interface {
	GetSourceInfo() *ast.SourceInfo
}

func (t *Thread) CurrentPcSourceInfo() *ast.SourceInfo {
	// A thread parked at a parallel join has no program counter (pc == ""):
	// the remaining parallel statements live on forked processes, not this
	// frame. There is no statement to point at, so return empty source info.
	if t.currentPc() == "" {
		return &ast.SourceInfo{}
	}
	protoMsg := GetProtoFieldByPath(t.currentFileAst(), t.currentPc())
	if protoMsg == nil {
		return &ast.SourceInfo{}
	}
	snippet := protoMsg.(CodeSnippet)
	info := snippet.GetSourceInfo()
	return info
}

func (t *Thread) FindNextProgramCounter() string {
	frame := t.currentFrame()
	protobuf := GetProtoFieldByPath(t.currentFileAst(), frame.pc)
	switch protobuf.(type) {
	case *ast.Action:
		return frame.pc + ".Block"
	case *ast.Block:
		convertToBlock(protobuf)
		return frame.pc + ".Stmts[0]"
	case *ast.Statement:
		path := GetNextFieldPath(t.currentFileAst(), frame.pc)
		return path
	case *ast.AnyStmt:
		path := GetNextFieldPath(t.currentFileAst(), frame.pc)
		frame.scope = frame.scope.parent
		return path
	case *ast.ForStmt:
		// ForStmt is in the same instruction counter, only the iteration variable changes.
		return frame.pc
	case *ast.WhileStmt:
		return frame.pc
	case *ast.Branch:
		path := GetNextFieldPath(t.currentFileAst(), frame.pc)
		return path
	}
	return ""
}

func convertToAction(message proto.Message) *ast.Action {
	return message.(*ast.Action)
}

func convertToInvariant(message proto.Message) *ast.Invariant {
	return message.(*ast.Invariant)
}
func convertToFunction(message proto.Message) *ast.Function {
	return message.(*ast.Function)
}

func convertToBlock(message proto.Message) *ast.Block {
	return message.(*ast.Block)
}

func convertToStatement(message proto.Message) *ast.Statement {
	return message.(*ast.Statement)
}

func convertToWhileStmt(message proto.Message) *ast.WhileStmt {
	return message.(*ast.WhileStmt)
}

// isNameTarget reports whether a oneof assigns to a bare variable name, as
// opposed to an attribute or index target such as self.x or d[k]. The parser
// classifies the target; an AST from an older parser has no kind and is
// treated as a name, which is how such ASTs were always run.
func isNameTarget(anyStmt *ast.AnyStmt) bool {
	kind := anyStmt.GetTargetKind()
	return kind == ast.AnyTargetKind_ANY_TARGET_KIND_NAME || kind == ast.AnyTargetKind_ANY_TARGET_KIND_UNKNOWN
}

// canFilterOneofInParent reports whether the `if` condition of a oneof can be
// checked before forking, once per candidate in the parent, with the same
// result as checking it in each candidate's fork after the assignment:
//
//   - The parser bound the candidate to a name (ChoiceVar): the target itself
//     for a name target, or a synthetic name it substituted for an attribute
//     or index target.
//   - The condition is pure (see isPureExpr): no method calls and no calls
//     other than pure builtins, so evaluating it for one candidate can't
//     change the state the next candidate's fork starts from.
//   - For an attribute or index target, every other value the condition reads
//     is immutable. A mutable value (a role, list, dict, ...) could be or
//     reach the object the assignment changes, as `me.z` does after
//     `me = self` for target self.z, and would see the old value in the
//     parent.
//
// Otherwise the condition runs in each fork after the assignment.
func (t *Thread) canFilterOneofInParent(anyStmt *ast.AnyStmt, isNameTarget bool) bool {
	if anyStmt.Condition == "" || anyStmt.ChoiceVar == "" {
		return false
	}
	if !t.isPureExpr(anyStmt.ConditionExpr) {
		return false
	}
	if isNameTarget {
		return true
	}
	for name, v := range t.Process.envForExpr(anyStmt.ConditionExpr) {
		if name != anyStmt.ChoiceVar && !isDeeplyImmutable(v) {
			return false
		}
	}
	return true
}

// isDeeplyImmutable reports whether v can't be changed through any reference
// to it: a scalar, a string, a builtin function, or a tuple of those.
func isDeeplyImmutable(v starlark.Value) bool {
	switch v := v.(type) {
	case starlark.NoneType, starlark.Bool, starlark.Int, starlark.Float, starlark.String, starlark.Bytes, *starlark.Builtin:
		return true
	case starlark.Tuple:
		for _, e := range v {
			if !isDeeplyImmutable(e) {
				return false
			}
		}
		return true
	}
	return false
}

// evalOneofCondition evaluates the `if` condition of a oneof for candidate x.
// With choiceVar set, x is bound to that name for the evaluation only, and
// the name is not written back to the process. With choiceVar empty, the
// condition reads the candidate through the target, which must already hold
// it.
func (p *Process) evalOneofCondition(filename string, anyStmt *ast.AnyStmt, choiceVar string, x starlark.Value) bool {
	vars := p.envForExpr(anyStmt.ConditionExpr)
	if choiceVar != "" {
		vars[choiceVar] = x
	}
	symCtx := p.createSymmetryContext()
	cond, err := p.Evaluator.EvalExprWithContext(filename, anyStmt.ConditionExpr, vars, symCtx)
	p.saveRotationalLastAllocated(symCtx)
	// TODO: This source info should be for the condition not the anyStmt
	p.PanicOnError(anyStmt.GetSourceInfo(), fmt.Sprintf("Error checking condition: %s", anyStmt.Condition), err)
	if choiceVar != "" {
		delete(vars, choiceVar)
	}
	p.updateAllVariablesInScope(vars)
	return bool(cond.Truth())
}

// oneofChoiceVar holds the chosen value while a non-identifier oneof target
// is assigned. Not a valid spec identifier prefix, so it cannot collide.
const oneofChoiceVar = "__fizz_oneof_choice__"

// assignChoiceToTarget executes `<target> = <val>` for a oneof whose target is
// not a plain name (self.x, r.x, d[k], ...), with Python assignment semantics.
func (p *Process) assignChoiceToTarget(filename string, anyStmt *ast.AnyStmt, val starlark.Value) error {
	pyStmt := &ast.PyStmt{
		SourceInfo: anyStmt.GetSourceInfo(),
		Code:       anyStmt.LoopVars[0] + " = " + oneofChoiceVar,
	}
	vars := p.envForPyStmt(pyStmt)
	vars[oneofChoiceVar] = val
	symCtx := p.createSymmetryContext()
	_, err := p.Evaluator.ExecPyStmtWithContext(filename, pyStmt, vars, symCtx)
	p.saveRotationalLastAllocated(symCtx)
	delete(vars, oneofChoiceVar)
	if err != nil {
		return err
	}
	p.updateAllVariablesInScope(vars)
	return nil
}
