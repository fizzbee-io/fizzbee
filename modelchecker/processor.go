// Package modelchecker implements the model checker for the FizzBuzz program.
// It is based on the Starlark interpreter for the python part of the code.
// For the interpreter to implement the model checker, we need to simulate
// parallel universe.
// Every time, there is a non-deterministic choice, we need to fork the universe
// and continue the execution in both the universes with the different choices.
// Each universe is represented by a process.
// Each process has a heap and multiple threads.
// Each thread has a stack of call frames.
// Each call frame has a program counter and scope (with nesting).
// The heap is shared across all the threads in the process.
// Duplicate detection: Two threads are same if they have the same stack of call frames
// Two processes are same if they have the same heap and same threads.
package modelchecker

import (
	ast "fizz/proto"
	"fmt"
	"log"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fizzbee-io/fizzbee/lib"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"
	"google.golang.org/protobuf/proto"
)

// DefType is a custom enum-like type
type DefType string

const (
	Function DefType = "function"
)

// When true: canonicalize symmetric values by only permuting values actually used in the state
// When false: permute all symmetric values from the definition
const canonicalizeSymmetricValues = true

const enableCaptureStackTrace = false

type Definition struct {
	DefType   DefType
	name      string
	fileIndex int
	path      string
	params    []*ast.Parameter
	roleIndex int
	roleName  string
}

type Stats struct {
	TotalActions int            `json:"totalActions"`
	Counts       map[string]int `json:"counts"`
}

// NewStats returns a new Stats object
func NewStats() *Stats {
	return &Stats{
		Counts: make(map[string]int),
	}
}

func (s *Stats) Clone() *Stats {
	stats := &Stats{
		TotalActions: s.TotalActions,
		Counts:       make(map[string]int),
	}
	for k, v := range s.Counts {
		stats.Counts[k] = v
	}
	return stats
}

func (s *Stats) Increment(action string) {
	s.TotalActions++
	s.Counts[action]++
}

// FailedModule is a placeholder for a .star file that failed to load.
// It satisfies starlark.HasAttrs so the error is deferred until the module
// is actually used (attribute access), rather than aborting at load time.
type FailedModule struct {
	name string
	err  error
}

func (m *FailedModule) String() string        { return fmt.Sprintf("<failed module %q>", m.name) }
func (m *FailedModule) Type() string          { return "failed_module" }
func (m *FailedModule) Freeze()               {}
func (m *FailedModule) Truth() starlark.Bool  { return starlark.False }
func (m *FailedModule) Hash() (uint32, error) { return 0, fmt.Errorf("unhashable: failed_module") }
func (m *FailedModule) AttrNames() []string   { return nil }
func (m *FailedModule) Attr(name string) (starlark.Value, error) {
	return nil, fmt.Errorf("cannot use %q.%s: module failed to load: %v", m.name, name, m.err)
}

func HandleModules(path string) map[string]starlark.Value {
	//module_file := path + "/sample.star"
	files, err := filepath.Glob(path + "/*.star")
	if err != nil {
		log.Fatal(err)
	}
	modules := make(map[string]starlark.Value)
	for _, file := range files {
		fmt.Println(file)
		moduleName := getFileNameWithoutExt(file)
		module, err := LoadModule(file)
		if err != nil {
			log.Printf("WARNING: failed to load module %q: %v", file, err)
			modules[moduleName] = &FailedModule{name: moduleName, err: err}
		} else {
			modules[moduleName] = &starlarkstruct.Module{Name: moduleName, Members: module}
		}
	}
	return modules
}

func getFileNameWithoutExt(filePath string) string {
	// Extract filename with extension
	fileNameWithExt := filepath.Base(filePath)

	// Get filename without extension
	return fileNameWithExt[:len(fileNameWithExt)-len(filepath.Ext(fileNameWithExt))]
}

func LoadModule(moduleFile string) (starlark.StringDict, error) {
	thread := &starlark.Thread{
		Print: func(_ *starlark.Thread, msg string) { fmt.Println(msg) },
	}
	options := &syntax.FileOptions{Set: true, GlobalReassign: true, TopLevelControl: true}
	predeclared := starlark.StringDict{}
	globals, err := starlark.ExecFileOptions(options, thread, moduleFile, nil, predeclared)
	if err != nil {
		return nil, err
	}
	return globals, nil
}

type Process struct {
	Heap             *Heap         `json:"state"`
	Threads          []*Thread     `json:"threads"`
	Current          int           `json:"current"`
	Name             string        `json:"name"`
	Files            []*ast.File   `json:"-"`
	Parent           *Process      `json:"-"`
	Evaluator        *Evaluator    `json:"-"`
	Children         []*Process    `json:"-"`
	FailedInvariants map[int][]int `json:"failedInvariants"`
	Stats            *Stats        `json:"stats"`
	// Witness indicates the successful liveness checks
	// For liveness checks, not all nodes will pass the condition, witness indicates
	// which invariants this node passed.
	Witness [][]bool `json:"witness"`
	// Atoms holds, for each formula assertion of the first file, the
	// bitmask of its atoms that hold here. Nil where invariants weren't
	// evaluated, such as steps inside an action.
	Atoms       []uint64               `json:"-"`
	Returns     starlark.StringDict    `json:"returns"`
	SymbolTable map[string]*Definition `json:"-"`
	Labels      []string               `json:"-"`
	Messages    []*ast.Message         `json:"-"`

	// Fairness is actually a property of the transition/link. But to determine whether
	// the link is fair, we need to know if the process stepped through at least one
	// fair statement. To determine that, each thread maintains the fairness level
	// of the action that started. If that thread executed a statement, that process becomes fair,
	// that in-turn makes the link fair.
	Fairness ast.FairnessLevel `json:"-"`
	// Action names the action whose thread last stepped, as "Action" or
	// "Role.Action", alongside Fairness. Liveness assertions with @assume
	// override the fairness of links by this name.
	Action string `json:"-"`

	// Enabled, during a step, says whether a statement has run that ends
	// the step at the next yield point in a serial block. When the step
	// completes without a require failing it is set, so in the graph it
	// means the transition is enabled: under the 2.0 rule only a failing
	// require, a oneof with nothing to pick or a symmetry limit disables.
	Enabled        bool `json:"-"`
	ThreadProgress bool `json:"-"`
	// oldEnabled is Enabled as FizzBee 0.x computed it, kept beside the new
	// rule only for the migration warning (see migration.go). It never
	// changes what is explored.
	oldEnabled bool

	// IsYield: true when this process is at a yield boundary. Set in
	// processNode-at-yield BEFORE calling YieldNode/YieldFork so the
	// trace-extend boundary check (ShouldScheduleNode -> IsYieldNode)
	// sees the yield label without polluting Process.Name. Process.Name
	// gets set to "yield" AFTER scheduling (restoring pre-ef25c33 order)
	// so child processes created by Fork() inherit the parent's previous
	// (action) Name instead of "yield" — see #345 follow-up to ef25c33.
	// Not propagated by Fork(): children start with IsYield=false.
	IsYield bool `json:"-"`

	Roles    []*lib.Role          `json:"roles"`
	Channels map[int]*lib.Channel `json:"channels"`

	// fizzCall is set only on clones made for predicate evaluation. It makes
	// fizz funcs callable inside expressions. Not copied by clones.
	fizzCall      lib.FizzCallFunc
	fizzCallDepth int
	// predicateSteps, when set, is the statement budget left for the
	// predicate being evaluated, shared with the clones of nested calls.
	predicateSteps *int

	// RotationalLastAllocated tracks the last allocated ID per rotational domain.
	// This is persisted across transitions so fresh() can find the next unused value.
	RotationalLastAllocated map[string]int64 `json:"-"`

	ChannelMessages map[int][]*ChannelMessage `json:"channel_messages"`

	CachedHashCode     string   `json:"-"`
	CachedThreadHashes []string `json:"-"`

	Modules          map[string]starlark.Value `json:"-"`
	EnableCheckpoint bool                      `json:"-"`
	ChoiceFairness   ast.FairnessLevel         `json:"-"`
	durabilitySpec   *DurabilitySpec
	guidedTrace      GuidedTrace

	topLevelVars []string

	// dirty: with --experimental_lazy_fork, set once a statement ran that
	// may have written to the state; a clean disabled clone is reused.
	dirty bool

	// assertionBindings holds, for each assertion instance a `for` header
	// expanded to, the values its clause names are bound to.
	assertionBindings map[string]starlark.StringDict

	// forkedNow holds the Ids of the parallel branches forked in the
	// current step: each may crash at its yield before its first statement
	// (crashCandidates). Not state.
	forkedNow []int

	// stateSides maps a transition assertion's before and after structs to
	// the process each one describes, for threads.of. It is set only on the
	// clone a transition assertion runs on.
	stateSides map[starlark.Value]*Process
}

func NewProcess(name string, files []*ast.File, parent *Process) *Process {
	var mc *Evaluator
	var symbolTable map[string]*Definition

	if parent == nil {
		mc = NewModelChecker("example")
		symbolTable = make(map[string]*Definition)

		for i, file := range files {
			for j, function := range file.Functions {
				symbolTable[function.Name] = &Definition{
					DefType:   Function,
					name:      function.Name,
					params:    function.Params,
					fileIndex: i,
					path:      fmt.Sprintf("Functions[%d]", j),
				}
			}
			for r, role := range file.Roles {
				for j, function := range role.Functions {
					symbolTable[role.Name+"."+function.Name] = &Definition{
						DefType:   Function,
						name:      function.Name,
						params:    function.Params,
						fileIndex: i,
						roleIndex: r,
						roleName:  role.Name,
						path:      fmt.Sprintf("Roles[%d].Functions[%d]", r, j),
					}
				}
			}
		}
	} else {
		mc = parent.Evaluator
		symbolTable = parent.SymbolTable
	}
	p := &Process{
		Name:        name,
		Heap:        &Heap{state: starlark.StringDict{}, globals: starlark.StringDict{}},
		Threads:     []*Thread{},
		Current:     0,
		Files:       files,
		Parent:      parent,
		Evaluator:   mc,
		Children:    []*Process{},
		Returns:     make(starlark.StringDict),
		SymbolTable: symbolTable,
		Labels:      make([]string, 0),
		Messages:    make([]*ast.Message, 0),
		Stats:       NewStats(),
	}
	p.Witness = make([][]bool, len(files))
	for i, file := range files {
		p.Witness[i] = make([]bool, len(file.Invariants))
	}
	p.Channels = make(map[int]*lib.Channel)
	p.ChannelMessages = make(map[int][]*ChannelMessage)
	return p
}

func (p *Process) MarshalJSON() ([]byte, error) {
	fields := map[string]interface{}{
		"state":            p.Heap,
		"threads":          p.GetThreads(),
		"current":          p.Current,
		"name":             p.Name,
		"failedInvariants": p.FailedInvariants,
		"stats":            p.Stats,
		"witness":          p.Witness,
		"roles":            p.Roles,
		"channels":         p.Channels,
		"channel_messages": p.ChannelMessages,
	}
	return lib.MarshalJSON(fields)
}

func (p *Process) HasFailedInvariants() bool {
	if p == nil || p.FailedInvariants == nil {
		return false
	}
	for _, invIndex := range p.FailedInvariants {
		if len(invIndex) > 0 {
			return true
		}
	}
	return false
}

// GetThreads returns the active threads
func (p *Process) GetThreads() []*Thread {
	activeThreads := make([]*Thread, 0)
	for _, thread := range p.Threads {
		if thread != nil {
			activeThreads = append(activeThreads, thread)
		}
	}
	return activeThreads
}

func (p *Process) GetThreadsCount() int {
	if p == nil {
		return 0
	}
	return len(p.GetThreads())
}

func (p *Process) IsYieldNode() bool {
	if p == nil {
		return false
	}
	if p.IsYield {
		return true
	}
	switch p.Name {
	case "yield", "crash", "init":
		return true
	default:
		return false
	}
}

func (p *Process) Fork() *Process {
	p2, _ := p.forkWithRefs()
	if stateCodecRoundTrip {
		return roundTripProcess(p2)
	}
	return p2
}

// forkWithRefs is Fork, also returning the map from p's values to the
// fork's, so that more of p can be cloned into the fork sharing them.
func (p *Process) forkWithRefs() (*Process, map[starlark.Value]starlark.Value) {
	refs := make(map[starlark.Value]starlark.Value)

	p2 := &Process{
		Name:      p.Name,
		Heap:      p.Heap.Clone(refs, nil, 0),
		Current:   p.Current,
		Parent:    p,
		Evaluator: p.Evaluator,

		durabilitySpec: p.durabilitySpec,
		guidedTrace:    p.guidedTrace,

		Children:    []*Process{},
		Files:       p.Files,
		Returns:     make(starlark.StringDict),
		SymbolTable: p.SymbolTable,
		Modules:     p.Modules,
		Labels:      make([]string, 0),
		Messages:    make([]*ast.Message, 0),
		Stats:       p.Stats.Clone(),

		assertionBindings: p.assertionBindings,

		forkedNow: p.forkedNow,
	}

	if p.Stats.TotalActions <= 1 {
		p2.topLevelVars = slices.Clone(p.topLevelVars)
	}

	p2.Witness = make([][]bool, len(p.Files))
	for i, file := range p.Files {
		p2.Witness[i] = make([]bool, len(file.Invariants))
	}

	// Children is deliberately not populated: nothing reads it, and the
	// back-reference would keep every fork (dedup'd ones included) alive
	// for as long as its parent is.
	clonedThreads := make([]*Thread, len(p.Threads))
	memo := newCloneMemo()
	for i, thread := range p.Threads {
		if thread == nil {
			continue
		}
		clonedThreads[i] = thread.cloneWith(refs, nil, 0, memo)
		clonedThreads[i].Process = p2
	}
	p2.Threads = clonedThreads
	p2.Channels = make(map[int]*lib.Channel)
	p2.ChannelMessages = make(map[int][]*ChannelMessage)
	for i, msgs := range p.ChannelMessages {
		p2.ChannelMessages[i] = make([]*ChannelMessage, len(msgs))
		for j, msg := range msgs {
			p2.ChannelMessages[i][j] = msg.Clone(refs, nil, 0)
		}
	}
	// The role list last: every root above has cloned the roles it refers to.
	p2.Roles = rolesForFork(refs, p.Roles)
	if p.RotationalLastAllocated != nil {
		p2.RotationalLastAllocated = make(map[string]int64, len(p.RotationalLastAllocated))
		for k, v := range p.RotationalLastAllocated {
			p2.RotationalLastAllocated[k] = v
		}
	}

	return p2, refs
}

func (p *Process) CloneForAssert(permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) *Process {
	refs := make(map[starlark.Value]starlark.Value)
	return p.CloneWithRefs(permutations, alt, refs)
}

func (p *Process) CloneWithRefs(permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int, refs map[starlark.Value]starlark.Value) *Process {
	p2 := &Process{
		Name:      p.Name,
		Heap:      p.Heap.Clone(refs, permutations, alt),
		Current:   p.Current,
		Parent:    p,
		Evaluator: p.Evaluator,

		durabilitySpec: p.durabilitySpec,
		guidedTrace:    p.guidedTrace,

		Children:    []*Process{},
		Files:       p.Files,
		SymbolTable: p.SymbolTable,
		Modules:     p.Modules,
		Labels:      make([]string, 0),
		Messages:    make([]*ast.Message, 0),
		Stats:       p.Stats.Clone(),

		assertionBindings: p.assertionBindings,
	}
	p2.Witness = make([][]bool, len(p.Files))
	for i, file := range p.Files {
		p2.Witness[i] = make([]bool, len(file.Invariants))
	}

	clonedThreads := make([]*Thread, len(p.Threads))
	memo := newCloneMemo()
	for i, thread := range p.Threads {
		if thread == nil {
			continue
		}
		clonedThreads[i] = thread.cloneWith(refs, permutations, alt, memo)
		clonedThreads[i].Process = p2
	}
	p2.Threads = clonedThreads
	p2.Channels = make(map[int]*lib.Channel)
	p2.ChannelMessages = make(map[int][]*ChannelMessage)
	for i, msgs := range p.ChannelMessages {
		p2.ChannelMessages[i] = make([]*ChannelMessage, len(msgs))
		for j, msg := range msgs {
			p2.ChannelMessages[i][j] = msg.Clone(refs, permutations, alt)
		}
	}
	// Copy p.Returns: they aren't part of the state, but the step that
	// produced them still reads them (Link.Returns, the failure trace,
	// ordinal respacing). Cloned after the state variables and threads so
	// that a role they share keeps its clone.
	p2.Returns = CopyDict(p.Returns, make(starlark.StringDict, len(p.Returns)), refs, nil, 0)
	// The role list last: every root above has cloned the roles it refers to.
	p2.Roles = rolesForFork(refs, p.Roles)
	return p2
}

// rolesForFork is the fork's role list: the clones of the roles the state
// refers to, plus the deleted plain roles, which stay listed (unchanged and
// shared) until the next yield so that their ids aren't reused within the
// step (pruneDeadRoles). Deleted symmetric roles are dropped: canonical
// renaming may give their ids to live roles.
func rolesForFork(refs map[starlark.Value]starlark.Value, oldList []*lib.Role) []*lib.Role {
	r := make([]*lib.Role, 0, len(oldList))
	for _, v := range oldList {
		if v == nil {
			continue
		}
		if role, ok := refs[v]; ok {
			r = append(r, role.(*lib.Role))
		} else if !v.Symmetric {
			r = append(r, v)
		}
	}
	return r
}

// MapRoleValuesInOrder returns the values of the map m.
// The values will be in an indeterminate order.
func MapRoleValuesInOrder(m map[starlark.Value]starlark.Value, oldList []*lib.Role) []*lib.Role {
	r := make([]*lib.Role, 0, len(m))
	for _, v := range oldList {
		if v != nil {
			if role, ok := m[v]; ok {
				r = append(r, role.(*lib.Role))
			}
		}
	}
	for _, role := range r {
		PanicIfFalse(role != nil, "Role should not be nil")
	}
	return r
}

// Enable marks the step enabled, and with it every unfinished ancestor
// process that forked it (a parallel branch completes its parent's step).
func (p *Process) Enable() {
	p.Enabled = true
	p.oldEnabled = true
	p.propagateEnabled()
}

func (p *Process) propagateEnabled() {
	if !p.Enabled {
		return
	}
	parent := p.Parent
	for parent != nil && parent.GetThreadsCount() != 0 && !parent.Enabled {
		parent.Enabled = true
		parent = parent.Parent

	}
}

func (p *Process) NewThread() *Thread {
	thread := NewThread(p, p.Files, 0, "")
	for i, t := range p.Threads {
		if t == nil {
			//fmt.Println("Reusing thread slot", i)
			p.Threads[i] = thread
			p.Current = i
			return thread
		}
	}
	p.Threads = append(p.Threads, thread)
	p.Current = len(p.Threads) - 1
	return thread
}

// String method for Process
func (n *Node) String() string {
	p := n.Process
	if p == nil {
		return "DUPLICATE"
	}
	buf := &strings.Builder{}
	escapedName := strings.ReplaceAll(p.Name, "\"", "\\\"")
	buf.WriteString(fmt.Sprintf("%s\n", escapedName))
	buf.WriteString(fmt.Sprintf("Actions: %d, Forks: %d\n", n.actionDepth, n.forkDepth))
	//buf.WriteString(fmt.Sprintf("Enabled: %t\n", n.Process.Enabled))
	//buf.WriteString(fmt.Sprintf("Fair: %s\n", n.Process.Fairness))

	n.appendState(p, buf)
	buf.WriteString("\n")
	if p.GetThreadsCount() > 0 {
		buf.WriteString(fmt.Sprintf("Threads: %d/%d\n", p.Current, p.GetThreadsCount()))
	} else {
		//buf.WriteString("Threads: 0\n")
	}
	str := buf.String()
	str = strings.ReplaceAll(str, lib.SymmetryPrefix, "")
	return str
}

func (n *Node) MarshalJSON() ([]byte, error) {
	return lib.MarshalJSON(n.Process)
}

func (n *Node) GetJsonString() string {
	bytes, err := lib.MarshalJSON(n.Process)
	if err != nil {
		fmt.Println("Error:", err)
		return ""
	}
	str := string(bytes)
	str = strings.ReplaceAll(str, lib.SymmetryPrefix, "")
	return str
}

func (n *Node) GetStateString() string {
	buf := &strings.Builder{}
	n.appendState(n.Process, buf)
	return buf.String()
}
func (n *Node) appendState(p *Process, buf *strings.Builder) {
	if len(p.Heap.state) > 0 {
		jsonString := p.Heap.String()
		// Escape double quotes
		escapedString := strings.ReplaceAll(jsonString, "\"", "\\\"")
		buf.WriteString("State: ")
		buf.WriteString(escapedString)
	}
	if len(p.Roles) > 0 {
		for _, role := range p.Roles {
			buf.WriteString("\\n")
			buf.WriteString(role.RefStringShort())
			if role.Copies != nil {
				buf.WriteString(" ×")
				buf.WriteString(role.Copies.String())
			}
			buf.WriteString(": ")
			fieldsStr := role.Fields.String()
			escapedFields := strings.ReplaceAll(fieldsStr, "\"", "\\\"")
			buf.WriteString(escapedFields)
		}
	}
}

// GetName returns the name
func (n *Node) GetName() string {
	p := n.Process
	if p == nil {
		return ""
	}
	return p.Name
}

func (p *Process) currentThread() *Thread {
	return p.Threads[p.Current]
}

func (p *Process) removeCurrentThread() {
	current := p.Current
	p.removeThread(current)
}

func (p *Process) removeThread(threadIndex int) {
	if len(p.Threads) == 0 {
		return
	}
	p.Threads[threadIndex] = nil
	for i, thread := range p.Threads {
		if thread != nil {
			p.Current = i
			return
		}
	}
}

// deepcopyBuiltin is shared by every environment; it holds no state.
var deepcopyBuiltin = starlark.NewBuiltin("deepcopy", DeepCopyBuiltIn)

// createSymmetryContext creates a new SymmetryContext for use during statement execution.
// The context provides a scanner function that collects all currently used symmetric values
// from the process state, enabling the symmetry module to track what values are in use.
func (p *Process) createSymmetryContext() *lib.SymmetryContext {
	scanner := func() map[string][]int64 {
		collector := NewUsedSymmetricValuesCollector()
		p.AcceptVisitor(collector)
		return collector.GetAllUsedIDs()
	}
	var ctx *lib.SymmetryContext
	if p.RotationalLastAllocated != nil {
		ctx = lib.NewSymmetryContextWithLastAllocated(scanner, p.RotationalLastAllocated)
	} else {
		ctx = lib.NewSymmetryContext(scanner)
	}
	ctx.FizzCall = p.fizzCall
	ctx.Roles = &p.Roles
	ctx.Channels = p.Channels
	ctx.Process = p
	ctx.RoleIdsInUse = p.roleIdsInUse
	return ctx
}

// fixedEnvironment returns the shared map of names asserted after the
// user's own in every environment; see Evaluator.fixedEnv. The map is built
// on the first call and cached on the Evaluator, which every process of the
// run shares; later calls only compare the modules map and return it.
func (p *Process) fixedEnvironment() starlark.StringDict {
	e := p.Evaluator
	modulesID := reflect.ValueOf(p.Modules).Pointer()
	if e.fixedEnv != nil && e.fixedEnvModules == modulesID {
		return e.fixedEnv
	}
	dict := make(starlark.StringDict, len(p.Modules)+8)
	dict["deepcopy"] = deepcopyBuiltin
	dict["resolve_role"] = lib.CreateResolveRoleBuiltInFromThread()
	maps.Copy(dict, p.Modules)
	for _, file := range p.Files {
		for _, role := range file.Roles {
			symmetric := slices.Contains(role.Modifiers, "symmetric")
			dict[role.Name] = lib.CreateRoleBuiltinFromThread(role, symmetric)
		}
	}
	dict["Channel"] = lib.CreateChannelBuiltinFromThread()
	e.fixedEnv = dict
	e.fixedEnvModules = modulesID
	return dict
}

// lookupName resolves one name as the statement environment would, with
// this precedence: the fixed names win, then
// the innermost scope outwards, the frame's arguments, self, state,
// globals, the top-level fizz funcs (when predicate calls are on) and the
// builtins.
func (p *Process) lookupName(name string) (starlark.Value, bool) {
	return p.lookupNameIn(p.fixedEnvironment(), name)
}

// lookupNameIn is lookupName with the fixed environment already fetched.
func (p *Process) lookupNameIn(fixed starlark.StringDict, name string) (starlark.Value, bool) {
	if v, ok := fixed[name]; ok {
		return v, true
	}
	// A top-level fizz func named like a fizz builtin (lib.Builtins) wins
	// over every binding of that name, as addPredicateFuncs did on the full
	// environment.
	if lib.Builtins[name] != nil {
		if b := p.fizzFuncBuiltin(name); b != nil {
			return b, true
		}
	}
	frame := p.currentThread().currentFrame()
	for s := frame.scope; s != nil; s = s.parent {
		if v, ok := s.vars[name]; ok {
			return v, true
		}
	}
	if v, ok := frame.vars[name]; ok {
		return v, true
	}
	if name == "self" && frame.obj != nil {
		return frame.obj, true
	}
	if v, ok := p.Heap.state[name]; ok {
		return v, true
	}
	if v, ok := p.Heap.globals[name]; ok {
		return v, true
	}
	if b := p.fizzFuncBuiltin(name); b != nil {
		return b, true
	}
	if v, ok := lib.Builtins[name]; ok {
		return v, true
	}
	return nil, false
}

// fizzFuncBuiltin returns the shared builtin that calls the top-level fizz
// func name, or nil when predicate calls are off or name is not one.
func (p *Process) fizzFuncBuiltin(name string) *starlark.Builtin {
	if p.fizzCall == nil {
		return nil
	}
	def, ok := p.SymbolTable[name]
	if !ok || def.DefType != Function || def.roleName != "" {
		return nil
	}
	e := p.Evaluator
	if e.fizzFuncs == nil {
		e.fizzFuncs = make(map[string]*starlark.Builtin)
	}
	b, ok := e.fizzFuncs[name]
	if !ok {
		b = lib.FizzFuncBuiltin(name)
		e.fizzFuncs[name] = b
	}
	return b
}

// envForNames builds the environment for code that references names:
// just those names, each looked up in place. Starlark needs a flat map,
// and a statement names a handful of things, so this replaces copying
// every builtin, global, state variable and local for every statement.
func (p *Process) envForNames(names []string) starlark.StringDict {
	dict := make(starlark.StringDict, len(names)+2)
	fixed := p.fixedEnvironment()
	for _, name := range names {
		if v, ok := p.lookupNameIn(fixed, name); ok {
			dict[name] = v
		}
	}
	return dict
}

// envForExpr is envForNames for a spec expression.
func (p *Process) envForExpr(expr *ast.Expr) starlark.StringDict {
	return p.envForNames(exprNames(expr.GetPyExpr()))
}

// envForPyStmt is envForNames for a spec statement.
func (p *Process) envForPyStmt(stmt *ast.PyStmt) starlark.StringDict {
	return p.envForNames(stmtNames(stmt.GetCode()))
}

// saveRotationalLastAllocated persists the LastAllocated state from a SymmetryContext back to the Process.
func (p *Process) saveRotationalLastAllocated(ctx *lib.SymmetryContext) {
	if len(ctx.LastAllocated) > 0 {
		if p.RotationalLastAllocated == nil {
			p.RotationalLastAllocated = make(map[string]int64)
		}
		for k, v := range ctx.LastAllocated {
			p.RotationalLastAllocated[k] = v
		}
	}
}

func (p *Process) updateAllVariablesInScope(dict starlark.StringDict) {
	frame := p.currentThread().currentFrame()
	for k, v := range dict {
		p.updateVariableInternal(k, v, frame)
	}
}

func (p *Process) updateVariable(key string, val starlark.Value) {
	frame := p.currentThread().currentFrame()
	p.updateVariableInternal(key, val, frame)
}

func (p *Process) updateVariableInternal(key string, val starlark.Value, frame *CallFrame) {
	if vars := p.branchAssignTarget(frame, key); vars != nil {
		vars[key] = val
		return
	}
	if p.updateScopedVariable(frame.scope, key, val) {
		// Check local variables in the scope, starting from
		// deepest to its parent. If present, update that
		// and continue
		return
	}
	if _, ok := frame.vars[key]; ok {
		frame.vars[key] = val
		return
	}
	if p.Heap.update(key, val) {
		// if no scoped variable exists, check if it is state
		// variable, then update the state variable
		return
	}
	if p.Heap.globals.Has(key) && (!p.Evaluator.importNames[key] || sameValue(p.Heap.globals[key], val)) {
		// Globals are constants. An imported name is the exception: a
		// different value assigned to it makes a local that shadows it,
		// as in Python. The statement environment writes every name back,
		// so an unchanged import is not a new local.
		return
	}
	if key == "self" {
		frame.obj = val.(*lib.Role)
		return
	}
	if val.Type() == "builtin_function_or_method" || val.Type() == "module" {
		return
	}
	// Declare the variable to the Current scope
	frame.scope.vars[key] = val

	if p.Stats.TotalActions == 0 && frame.scope.parent == nil && p.currentThread().Stack.Len() == 1 {
		p.topLevelVars = append(p.topLevelVars, key)
	}
}

// sameValue reports whether b is a's value written back unchanged:
// identical for comparable Go types, otherwise (tuples) equal.
// Imported values are frozen and FizzBee has no binding identity or
// local-variable introspection, so an equal value cannot be told apart from
// the import. Revisit this if such introspection is ever added.
func sameValue(a, b starlark.Value) bool {
	if a == nil || b == nil {
		return a == b
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb {
		return false
	}
	if ta.Comparable() {
		return a == b
	}
	eq, err := starlark.Equal(a, b)
	return err == nil && eq
}

// branchAssignTarget returns where an assignment to key goes when frame
// runs in a parallel branch: the scope that already has it, else the branch
// root's own vars for a name the branch does not share (see
// parser/parallel_scope.py), else, for a shared name no scope has yet (a
// nonlocal assigned first in a branch), the vars of the outermost scope
// outside the branches. It returns nil outside a branch, and for a name
// that is not a local (parameters in frame.vars, state, globals, self), so
// the usual rules apply.
func (p *Process) branchAssignTarget(frame *CallFrame, key string) starlark.StringDict {
	var top *Scope
	inBranch := false
	for s := frame.scope; s != nil; s = s.parent {
		if _, ok := s.vars[key]; ok {
			if !inBranch && !s.branchRoot {
				return nil
			}
			return s.vars
		}
		if s.branchRoot {
			inBranch = true
			if !s.shared[key] {
				if p.isOuterName(frame, key) {
					return nil
				}
				return s.vars
			}
		}
		top = s
	}
	if !inBranch || p.isOuterName(frame, key) {
		return nil
	}
	return top.vars
}

// isOuterName reports whether key names something other than a local of
// the scope chain: a parameter or frame variable, state, a global, or self.
func (p *Process) isOuterName(frame *CallFrame, key string) bool {
	if key == "self" {
		return true
	}
	if _, ok := frame.vars[key]; ok {
		return true
	}
	if _, ok := p.Heap.state[key]; ok {
		return true
	}
	return p.Heap.globals.Has(key)
}

func (p *Process) updateScopedVariable(scope *Scope, key string, val starlark.Value) bool {
	if scope == nil {
		return false
	}
	if _, ok := scope.vars[key]; ok {
		scope.vars[key] = val
		return true
	}
	return p.updateScopedVariable(scope.parent, key, val)
}

func (p *Process) NewModelError(sourceInfo *ast.SourceInfo, msg string, nestedError error) *ModelError {
	return NewModelError(sourceInfo, msg, p, nestedError)
}

func (p *Process) PanicOnError(sourceInfo *ast.SourceInfo, msg string, nestedError error) {
	if nestedError != nil {
		msg += p.Evaluator.unimportedModuleHint(nestedError)
		panic(p.NewModelError(sourceInfo, msg, nestedError))
	}
}

var undefinedNameRe = regexp.MustCompile(`undefined: ([A-Za-z_][A-Za-z0-9_]*)`)

// unimportedModuleHint explains an undefined name that is a .star file
// next to the spec: a spec with import statements no longer loads those
// automatically.
func (e *Evaluator) unimportedModuleHint(err error) string {
	if e == nil || len(e.unimportedModules) == 0 {
		return ""
	}
	m := undefinedNameRe.FindStringSubmatch(err.Error())
	if m == nil || !e.unimportedModules[m[1]] {
		return ""
	}
	return fmt.Sprintf(" (%s.star is no longer loaded automatically because this spec uses import statements; add 'import %s')", m[1], m[1])
}

func (p *Process) PanicIfFalse(ok bool, sourceInfo *ast.SourceInfo, msg string) {
	if !ok {
		panic(p.NewModelError(sourceInfo, msg, nil))
	}
}

func (p *Process) RecordCall(callerFrame *CallFrame, receiverFrame *CallFrame, params []*ast.Parameter, flow ast.Flow) {
	if (callerFrame.obj == nil && receiverFrame.obj == nil) || callerFrame.obj == receiverFrame.obj {
		return
	}
	msg := &ast.Message{
		Name: receiverFrame.Name,
	}
	if callerFrame.obj != nil {
		msg.Sender = callerFrame.obj.RefStringShort()
	}
	if receiverFrame.obj != nil {
		msg.Receivers = []string{receiverFrame.obj.RefStringShort()}
	}
	// In declaration order: ranging over vars would differ from run to run.
	for _, param := range params {
		str := strings.ReplaceAll(receiverFrame.vars[param.Name].String(), lib.SymmetryPrefix, "")
		msg.Values = append(msg.Values, &ast.NameValue{Name: param.Name, Value: str})
	}
	if flow != ast.Flow_FLOW_ATOMIC {
		msg.Lossy = true
	}
	p.Messages = append(p.Messages, msg)
}

func (p *Process) RecordReturn(callerFrame *CallFrame, receiverFrame *CallFrame, val starlark.Value, flow ast.Flow) {
	if (callerFrame.obj == nil && receiverFrame.obj == nil) || callerFrame.obj == receiverFrame.obj {
		return
	}
	msg := &ast.Message{
		Name:     receiverFrame.Name,
		IsReturn: true,
	}

	if callerFrame.obj != nil {
		msg.Sender = callerFrame.obj.RefStringShort()
	}
	if receiverFrame.obj != nil {
		msg.Receivers = []string{receiverFrame.obj.RefStringShort()}
	}
	if val != nil {
		str := strings.ReplaceAll(val.String(), lib.SymmetryPrefix, "")
		msg.Values = append(msg.Values, &ast.NameValue{Value: str})
	}
	if flow != ast.Flow_FLOW_ATOMIC {
		msg.Lossy = true
	}
	p.Messages = append(p.Messages, msg)
}

type Node struct {
	*Process `json:"process"`

	Inbound  []*Link `json:"-"`
	Outbound []*Link `json:"-"`

	// The number of actions started until this node
	// Note: This is the shorted path to this node from the root as we do BFS.
	actionDepth int

	// The number of forks until this node from the root. This will be >= actionDepth
	// If every action is atomic, then this will be equal to actionDepth
	// Every non-determinism includes a fork, so this will be greater than actionDepth
	// Note: This is the shorted path to this node from the root as we do BFS.
	forkDepth  int
	stacktrace string

	DuplicateOf *Node

	// transient marks a mid-action step that --experimental_collapse_steps
	// kept out of the graph: it is neither a yield point nor a fair choice,
	// so its successors link directly from the nearest kept ancestor.
	transient bool

	// yieldForks: in the experimental processed-queue mode, when a node
	// reaches yield, its forks list (from thread.Execute) is saved here so
	// startProcessedQueue can replay YieldNode/YieldFork later when the
	// yield-point is popped and expanded. Nil for OLD-mode nodes.
	yieldForks []*Process `json:"-"`

	// preYieldName: the Name this node had before processNode relabelled
	// it "yield". The deferred YieldNode/YieldFork restores it while
	// forking, so children inherit the action name as in the default
	// path (see Process.IsYield).
	preYieldName string

	// pathTail: in experimental no-graph mode, a lightweight linked-list
	// node holding the action / link name that produced this node, plus a
	// pointer to its parent's pathTail. Used for reconstructing a failure
	// trace without keeping ancestor Process objects alive. Nil otherwise.
	// Siblings share the parent's pathTail pointer.
	pathTail *pathNode `json:"-"`

	// lazy: with --experimental_lazy_fork, the action this node will run,
	// set until the node is dequeued and materializeLazy forks the parent.
	lazy *lazyAction `json:"-"`

	// symCanon maps this node's symmetric values to the canonical values of
	// the permutation that gave its canonical hash (prefix -> id -> id).
	// Set by findVisitedSymmetricState when symmetry reduction is on.
	symCanon SymRenaming
}

// pathNode is a single entry in the no-graph mode's action-name chain. It
// references its parent pathNode only — never a Process or full Node — so
// the chain does not pin any Process state in memory.
type pathNode struct {
	name   string
	parent *pathNode
}

// collectPath walks a pathTail back to the root and returns the action-name
// sequence in forward order (from Init to the node).
func collectPath(tail *pathNode) []string {
	depth := 0
	for p := tail; p != nil; p = p.parent {
		depth++
	}
	out := make([]string, depth)
	i := depth - 1
	for p := tail; p != nil; p = p.parent {
		out[i] = p.name
		i--
	}
	return out
}

// PathNames returns the action-name chain leading to this node in no-graph
// mode (empty in other modes). Used by the failure reporter to print a
// reproducible trace without requiring the in-memory state graph.
func (n *Node) PathNames() []string {
	if n == nil {
		return nil
	}
	return collectPath(n.pathTail)
}

type Link struct {
	Node           *Node
	Type           string
	Name           string
	Labels         []string
	Fairness       ast.FairnessLevel
	ChoiceFairness ast.FairnessLevel
	// Action is the action this step belongs to ("Action" or "Role.Action"),
	// for every step of its thread, like Fairness. Empty when no statement ran.
	Action string
	// Owner is the role instance whose action this link starts, nil for a
	// top-level action. Liveness reads it to tie fairness to the instance.
	Owner            *RoleOwner
	Messages         []*ast.Message
	ReqId            int
	ThreadsMap       map[int]int
	FailedInvariants map[int][]int
	// Returns holds the action's return value (if any) for this transition.
	// Return values aren't part of the state (Process.Returns is left out of
	// the hash, the JSON state and the dot state label), so this is where
	// consumers (graph, MBT, explorer) read them.
	Returns starlark.StringDict

	// Weight is this link's share of its source node's fan-out at the time
	// the fork was made (1/number of forks), or 0 when not recorded. A
	// collapsed link carries the product along the collapsed path, so the
	// exported graph keeps the original branching probabilities.
	Weight float64
	// Choices are the names of the collapsed steps this link stands for,
	// in order, when --experimental_collapse_steps removed their nodes.
	Choices []string

	// Born and Died are the plain role instances that became reachable on
	// this link and that stopped being reachable on it, recorded only when
	// the processor tracks role lifetimes (see role_lifetimes.go). A born
	// instance is its object in the link's end state. A died instance is
	// its frozen snapshot: its values at the end of the link, which include
	// the changes the deleting step made. Facts about one path belong on
	// the link: two links that delete an instance with different last
	// values can reach the same stored state.
	Born []*lib.Role
	Died []*lib.Role

	// SymRename maps the symmetric values of Node, the stored representative
	// this link was deduplicated to, to the values of the concrete successor
	// the action actually produced. On the values the stored state holds it
	// is exact for every symmetry kind (nominal, ordinal, interval,
	// rotational) and for symmetric role refs; elsewhere it is completed
	// arbitrarily to a permutation, so that renamings compose along a path.
	// It says nothing about values neither state holds: an ordinal or
	// interval shift is not a permutation of the domain. Nil when the two
	// states are the same. Every operation that joins links must compose it
	// (foldLink, mergeCollapsedLink). Not serialized yet.
	SymRename SymRenaming `json:"-"`
}

// linkWeight is a link's weight for probability purposes: an unrecorded
// weight counts as 1.
func linkWeight(l *Link) float64 {
	if l.Weight > 0 {
		return l.Weight
	}
	return 1
}

// RoleOwner identifies a role instance by its role name and id.
type RoleOwner struct {
	Name      string
	Ref       int64
	Symmetric bool
}

// roleOwnerOf returns the owner for an action or step of role, nil for none.
func roleOwnerOf(role *lib.Role) *RoleOwner {
	if role == nil {
		return nil
	}
	return &RoleOwner{Name: role.Name, Ref: role.GetRef(), Symmetric: role.Symmetric}
}

func (l *Link) IsCrashLink() bool {
	return isCrashLinkName(l.Name)
}

// IsFaultLink reports whether l is a step of a fair<fault> action,
// including the steps after its first yield. Like a crash, a fault can
// happen only finitely often: its steps may be in a liveness
// counterexample's prefix but never in its loop.
//
// This relies on every link a thread takes carrying the fairness of the
// action that started the thread (Thread.Fairness, copied to the link via
// Process.Fairness), whatever the step runs: a function, a call on another
// role, a nested or parallel block, or a choice. Example 10-09 checks this.
// Whether a fault's continuation must still be taken is a separate
// question, answered by fairnessLinkName, which treats every thread switch
// as strongly fair.
func (l *Link) IsFaultLink() bool {
	return l.Fairness == ast.FairnessLevel_FAIRNESS_LEVEL_FAULT
}

// isFairLevel reports whether f is a weak or strong fairness, the levels
// that create a fairness obligation.
func isFairLevel(f ast.FairnessLevel) bool {
	return f == ast.FairnessLevel_FAIRNESS_LEVEL_WEAK || f == ast.FairnessLevel_FAIRNESS_LEVEL_STRONG
}

func isCrashLinkName(linkName string) bool {
	return linkName == "crash" || strings.HasPrefix(linkName, "crash-role")
}
func (l *Link) HasFailedInvariants() bool {
	if l == nil || l.FailedInvariants == nil {
		return false
	}
	for _, invIndex := range l.FailedInvariants {
		if len(invIndex) > 0 {
			return true
		}
	}
	return false
}
func NewNode(process *Process) *Node {
	return &Node{
		Process:     process,
		Inbound:     make([]*Link, 0, 10),
		Outbound:    make([]*Link, 0, 10),
		actionDepth: 0,
		forkDepth:   0,
		stacktrace:  captureStackTrace(),
	}
}

func (n *Node) Duplicate(other *Node, yield bool) {
	if yield && !n.Enabled {
		return
	}
	if n.Name != "crash" && other.Name == "crash" {
		if yield {
			other.Name = "yield"
		} else {
			other.Name = n.Name
		}
	}
	parent := n.Inbound[0].Node
	other.Inbound = append(other.Inbound, n.Inbound[0])
	newOutLink := &Link{
		Node:           other,
		Type:           n.Inbound[0].Type,
		Name:           n.Inbound[0].Name,
		Labels:         n.Inbound[0].Labels,
		Fairness:       n.Inbound[0].Fairness,
		ChoiceFairness: n.Inbound[0].ChoiceFairness,
		Action:         n.Inbound[0].Action,
		Owner:          n.Inbound[0].Owner,
		Messages:       n.Inbound[0].Messages,
		ReqId:          n.Inbound[0].ReqId,
		Returns:        n.Inbound[0].Returns,
		Weight:         n.Inbound[0].Weight,
		Choices:        n.Inbound[0].Choices,
		Born:           n.Inbound[0].Born,
		Died:           n.Inbound[0].Died,
	}
	parent.Outbound = append(parent.Outbound, newOutLink)

	newOutLink.ThreadsMap = n.CreateNewToOldThreadIndexMap(other)
	if n.symCanon != nil || other.symCanon != nil {
		// stored --other.symCanon--> canonical --inverse(n.symCanon)--> concrete
		newOutLink.SymRename = other.symCanon.then(n.symCanon.inverse()).completed()
	}

	if duplicateHook != nil {
		duplicateHook(n, other, newOutLink)
	}
	n.Process = nil
	n.Inbound = nil
	n.Outbound = nil
	n.DuplicateOf = other
}

// duplicateHook, set by tests, sees each deduplicated successor n before
// its process is dropped, with the stored node and the new link. It is
// global: a test that sets it must not run in parallel with other tests.
var duplicateHook func(n, other *Node, link *Link)

func (n *Node) CreateNewToOldThreadIndexMap(other *Node) map[int]int {
	// Create a threads map to map the thread index of the original node to the thread index of the new node
	// based on the node.Process.CachedThreadHashCode order
	// Ensure CachedThreadHashes are populated before building the index map
	n.HashCode()
	other.HashCode()
	threadsMap := make(map[int]int)
	oldThreadHashToIndex := make(map[string][]int)
	for i, hash := range n.Process.CachedThreadHashes {
		oldThreadHashToIndex[hash] = append(oldThreadHashToIndex[hash], i)
	}
	for i, hash := range other.Process.CachedThreadHashes {
		if hash == "" {
			continue
		}

		if _, ok := oldThreadHashToIndex[hash]; !ok {
			continue
		}
		threadsMap[i] = oldThreadHashToIndex[hash][0]
		oldThreadHashToIndex[hash] = oldThreadHashToIndex[hash][1:]
	}
	return threadsMap
}

func (n *Node) Attach() {
	if len(n.Inbound) == 0 {
		return
	}
	parent := n.Inbound[0].Node
	if parent == nil {
		// no_graph mode releases the parent (breakParentRef), so there is
		// no graph to attach to. The failure report uses the inbound link
		// and pathTail instead.
		return
	}
	newOutLink := &Link{
		Node:           n,
		Type:           n.Inbound[0].Type,
		Name:           n.Inbound[0].Name,
		Labels:         n.Inbound[0].Labels,
		Fairness:       n.Inbound[0].Fairness,
		ChoiceFairness: n.Inbound[0].ChoiceFairness,
		Action:         n.Inbound[0].Action,
		Owner:          n.Inbound[0].Owner,
		Messages:       n.Inbound[0].Messages,
		ReqId:          n.Inbound[0].ReqId,
		Returns:        n.Inbound[0].Returns,
		Weight:         n.Inbound[0].Weight,
		Choices:        n.Inbound[0].Choices,
		Born:           n.Inbound[0].Born,
		Died:           n.Inbound[0].Died,

		FailedInvariants: n.Inbound[0].FailedInvariants,
	}
	parent.Outbound = append(parent.Outbound, newOutLink)
}

func (n *Node) ForkForAction(process *Process, role *lib.Role, action *ast.Action) *Node {
	if process == nil {
		process = n.Process
	}
	actionName := action.Name
	if role != nil {
		actionName = role.RefStringShort() + "." + actionName
	}
	// Creates a new node, that can potentially be a child node. There is a chance, after executing
	// this node will lead to a duplicate state. To avoid adding and then replacing later, we will
	// create the node and add it to the queue, but do not add the outbound link from the parent node.
	// If the node leads to duplicate state, it will eventually call Duplicate(), else Attach()
	// that will add to the appropriate outbound link to the parent node.
	forkNode := &Node{
		Process:     process.Fork(),
		Inbound:     make([]*Link, 0, 10),
		Outbound:    make([]*Link, 0, 10),
		actionDepth: n.actionDepth + 1,
		forkDepth:   n.forkDepth + 1,
		stacktrace:  captureStackTrace(),
	}
	forkNode.Process.Name = actionName
	forkNode.Inbound = append(forkNode.Inbound, &Link{Node: n, Type: "action", Name: actionName, Owner: roleOwnerOf(role)})
	forkNode.Process.Stats.Increment(actionName)
	return forkNode
}

func (n *Node) ForkForAlternatePaths(process *Process, name string) *Node {

	forkNode := &Node{
		Process:     process,
		Inbound:     make([]*Link, 0, 10),
		Outbound:    make([]*Link, 0, 10),
		actionDepth: n.actionDepth,
		forkDepth:   n.forkDepth + 1,
		stacktrace:  captureStackTrace(),
	}

	forkNode.Inbound = append(forkNode.Inbound, &Link{Node: n, Name: name, ChoiceFairness: process.ChoiceFairness, ReqId: n.Current})
	return forkNode
}

// isKeptNodeName reports whether a node with this name is always stored
// under --experimental_collapse_steps: init and crash nodes are observation
// nodes for liveness, like yield points.
func isKeptNodeName(name string) bool {
	return name == "init" || name == "yield" || name == "crash"
}

// isFairChoiceForks reports whether forks are the options of a fair `any`
// choice. The node that produced them must stay in the graph, since
// liveness observes the enabledness of its options there (isFairChoiceNode).
func isFairChoiceForks(forks []*Process) bool {
	if len(forks) == 0 || !strings.HasPrefix(forks[0].Name, "Any:") {
		return false
	}
	f := forks[0].ChoiceFairness
	return f != ast.FairnessLevel_FAIRNESS_LEVEL_UNKNOWN && f != ast.FairnessLevel_FAIRNESS_LEVEL_UNFAIR
}

// mergeCollapsedLink joins the inbound link of a collapsed step (top, which
// already reaches back to the nearest kept ancestor) with the link from that
// step to its successor (cur). The result reads as the single step that the
// kept ancestor took: name, type, fairness and request id come from the top
// link, while labels, messages, returns and failed invariants accumulate.
func mergeCollapsedLink(top *Link, cur *Link) *Link {
	merged := &Link{
		Node:           top.Node,
		Type:           top.Type,
		Name:           top.Name,
		Fairness:       top.Fairness,
		ChoiceFairness: top.ChoiceFairness,
		Action:         top.Action,
		Owner:          top.Owner,
		ReqId:          top.ReqId,
		Weight:         linkWeight(top) * linkWeight(cur),
		// A collapsed step is never stored, so neither link has been
		// deduplicated yet and both renamings are nil; compose them anyway
		// so the merged link keeps the invariant if that changes.
		SymRename: cur.SymRename.then(top.SymRename),
	}
	merged.Choices = make([]string, 0, len(top.Choices)+1)
	merged.Choices = append(merged.Choices, top.Choices...)
	merged.Choices = append(merged.Choices, cur.Name)
	if len(top.Labels)+len(cur.Labels) > 0 {
		merged.Labels = make([]string, 0, len(top.Labels)+len(cur.Labels))
		merged.Labels = append(merged.Labels, top.Labels...)
		merged.Labels = append(merged.Labels, cur.Labels...)
	}
	if len(top.Messages)+len(cur.Messages) > 0 {
		merged.Messages = make([]*ast.Message, 0, len(top.Messages)+len(cur.Messages))
		merged.Messages = append(merged.Messages, top.Messages...)
		merged.Messages = append(merged.Messages, cur.Messages...)
	}
	if len(top.Returns)+len(cur.Returns) > 0 {
		merged.Returns = make(starlark.StringDict, len(top.Returns)+len(cur.Returns))
		maps.Copy(merged.Returns, top.Returns)
		maps.Copy(merged.Returns, cur.Returns)
	}
	if len(top.FailedInvariants)+len(cur.FailedInvariants) > 0 {
		merged.FailedInvariants = make(map[int][]int, len(top.FailedInvariants)+len(cur.FailedInvariants))
		maps.Copy(merged.FailedInvariants, top.FailedInvariants)
		maps.Copy(merged.FailedInvariants, cur.FailedInvariants)
	}
	return merged
}

type Processor struct {
	Init               *Node
	Files              []*ast.File
	queue              lib.LinearCollection[*Node]
	visited            map[string]*Node
	config             *ast.StateSpaceOptions
	stopped            bool
	dirPath            string
	intermediateStates lib.LinearCollection[*Node]
	simulation         bool
	random             rand.Rand
	Seed               int64
	durabilitySpec     *DurabilitySpec
	isTest             bool
	hashes             JoinHashes
	guidedTrace        *GuidedTrace

	// recordRoleLifetimes records the role instances born and died on each
	// link (Link.Born, Link.Died). Off unless something reads them.
	recordRoleLifetimes bool

	// manyOptionsChecked is set once checkManyRoleOptions has passed.
	manyOptionsChecked atomic.Bool
	// manyRolesChecked holds the role names whose action_options
	// checkManyRoleOptions has checked.
	manyRolesChecked sync.Map
	// Lazy action forks (see lazyfork.go).
	lazyForks          bool
	scratch            *Process // clean clone of scratchParent, free for reuse
	scratchCandidate   *Process // the clone materialized last
	scratchParent      *Process
	scratchThread      int
	scratchPrevCurrent int
	lazyForked         int
	lazyReused         int
	preinitHookContent string
	visitedMapTracking int // 0=default, 1=enabled, 2=disabled

	// experimentalProcessedQueue: when true, p.queue holds processed
	// (yield-point) nodes rather than unprocessed action-starts. See
	// startProcessedQueue for the loop that drives this mode. Off by default.
	experimentalProcessedQueue bool

	// experimentalNoGraph: when true (and experimentalProcessedQueue must
	// also be true), the model checker skips dedup, skips Outbound link
	// tracking, drops heavy Process fields (Heap/Threads/Roles/Channels)
	// from yield-points after their expansion completes, and detects
	// deadlocks at expansion time rather than post-traversal. Liveness
	// checks are NOT supported in this mode — main.go rejects specs that
	// declare any eventually/always-eventually/eventually-always invariants
	// at startup. The failure path (parent pointer chain via Inbound[0])
	// remains intact so a failure trace can be reconstructed on demand.
	experimentalNoGraph bool

	// experimentalCollapseSteps: when true, mid-action steps that are
	// neither yield points nor fair `any` choices are not stored in the
	// graph or the visited set. Once an action's internal steps have been
	// explored to the next yield point, that yield point links directly
	// from the previous one, carrying the action link's name and fairness.
	// Liveness reads fairness only on links out of yield/init/crash and
	// fair-choice nodes, so those are kept as nodes. Internal steps are
	// deduplicated per expansion in stepVisited (reset in expandToYield),
	// not across the run. Off by default; only the default BFS path
	// (Start) honours it; see collapseActive.
	experimentalCollapseSteps bool
	collapseActive            bool
	// stepVisited dedups mid-action steps (neither yield points nor
	// init/crash) reached from one yield point only. It is cleared for
	// each yield point popped from the processed queue (drainAndFlush),
	// or each action-start popped from the default queue (Start).
	// Sharing a step across expansions would hand it a single parent
	// chain, so transition assertions would compare the yield points
	// after it only against the yield point that reached it first.
	// Collapsed (transient) steps are kept here too.
	stepVisited map[string]*Node
	// stepNodes counts every mid-action step ever stored, across all
	// expansions. It is cumulative: clearing stepVisited does not lower it,
	// since the steps stay in the graph (in no-graph mode it counts the
	// entries that visited held before steps moved to stepVisited). A state
	// stored again for another yield point counts again. Collapsed
	// (transient) steps are not stored, so they are not counted.
	stepNodes int

	// disableSymmetryReduction: when true, visited-set dedup uses only the
	// plain state hash — no symmetry permutations, so no canonical renaming
	// of symmetric values/roles in stored states. Larger state space, but
	// every persisted state stays concrete, which MBT graph replay requires.
	disableSymmetryReduction bool

	// pendingActionStarts: NEW-mode buffer used by enqueueScheduled to
	// collect action-starts that would have gone to p.queue in OLD mode.
	// Drained by startProcessedQueue while expanding a popped yield-point.
	pendingActionStarts []*Node

	// expandedYieldPoints: NEW-mode buffer populated by publishYieldPoint
	// each time processNode reaches a fresh yield-point. Flushed into
	// p.queue after a yield-point's expansion completes.
	expandedYieldPoints []*Node

	// peakQueueLen: maximum observed length of p.queue during the run.
	// Tracks the design's specific target metric (peak processing-queue
	// memory). Reported in the run summary.
	peakQueueLen int

	// peakPendingActionStarts: maximum observed length of pendingActionStarts
	// in NEW mode. Always 0 in OLD mode. Reported in the run summary.
	peakPendingActionStarts int

	// earlyDeadlock: in NEW mode with deadlock_detection enabled, set to
	// the first yield-point whose expansion produced zero successors
	// (and is not at the actionDepth bound). startProcessedQueue aborts
	// the run when this is set; main.go reports it as a deadlock.
	// nil otherwise.
	earlyDeadlock *Node

	// dedupHitsInExpansion: incremented every time processNode short-
	// circuits on a findVisitedSymmetric dedup hit. Reset at the start of
	// each Phase-2 yp expansion in startProcessedQueue. Used by the
	// early-deadlock check: a yp whose expansion ALSO produced no new
	// yps in p.queue AND had zero dedup hits genuinely has no live
	// successors. (A dedup hit means the action-start reached a previously
	// visited state — a live transition that wouldn't grow the queue.)
	dedupHitsInExpansion int

	// uniqueYieldCount: incremented each time publishYieldPoint records a
	// NEW yield-point (after dedup, so duplicates do not double-count).
	// Used by no-graph mode to report "Unique states" without the in-memory
	// graph traversal (markovchain's yieldsCount).
	uniqueYieldCount int

	// existsWitness accumulates the per-invariant Witness flags across every
	// state whose invariants were evaluated (an OR over all states). An
	// `exists` assertion needs only a single witness EVER, so this run-level
	// accumulation makes exists checkable without the retained state graph:
	// the basis for exists support in no_graph mode (states are discarded
	// after expansion) and for coverage warnings in simulation mode.
	// Indexed [fileIndex][invariantIndex]; lazily sized on first use.
	existsWitness [][]bool

	// usesSymmetry caches specUsesSymmetry's answer once it is true; nil
	// or false means ask again.
	usesSymmetry *bool
	// incrementalLiveness: when true, Start checks liveness on the closed
	// part of the graph each time the visited count doubles, and stops at
	// the first violation. See liveness_incremental.go. Off by default.
	incrementalLiveness bool
	// pendingActions counts, per node, the actions it scheduled that are
	// still queued. A node with a count is open.
	pendingActions             map[*Node]int
	nextIncrementalCheck       int
	incrementalEvery           int             // tests: check after each node popped once this many more are visited, instead of doubling
	partialCheckHook           func(*sccGraph) // tests: replaces the partial check
	incrementalFailurePath     []*Link
	incrementalFailedInvariant *InvariantPosition
	incrementalErr             error
}

// accumulateExistsWitness ORs a just-checked process's Witness flags into
// the run-level accumulator. Call after every CheckInvariants* evaluation.
func (p *Processor) accumulateExistsWitness(process *Process) {
	if process == nil || process.Witness == nil {
		return
	}
	if p.existsWitness == nil {
		p.existsWitness = make([][]bool, len(process.Witness))
		for i, w := range process.Witness {
			p.existsWitness[i] = make([]bool, len(w))
		}
	}
	for i, w := range process.Witness {
		for j, v := range w {
			if v {
				p.existsWitness[i][j] = true
			}
		}
	}
}

// UnsatisfiedExists returns the positions of `exists` assertions for which
// no witness state was ever seen during the run. Complements
// CheckSimpleExistsWitness for modes without a retained graph. The result
// is meaningful only after exploration completes; for exhaustive modes an
// entry here proves unreachability, for simulation it indicates the runs
// never covered a witness.
func (p *Processor) UnsatisfiedExists() []*InvariantPosition {
	unsatisfied := make([]*InvariantPosition, 0)
	for i, file := range p.Files {
		for j, invariant := range file.Invariants {
			if invariant.Block == nil || !slices.Contains(invariant.TemporalOperators, "exists") {
				continue
			}
			if p.existsWitness == nil || i >= len(p.existsWitness) || j >= len(p.existsWitness[i]) || !p.existsWitness[i][j] {
				unsatisfied = append(unsatisfied, NewInvariantPosition(i, j))
			}
		}
	}
	return unsatisfied
}

// GetEarlyDeadlock returns the first deadlocked yield-point detected during
// the run, or nil if none was found / detection is disabled / not in NEW
// mode. A non-nil result means the model checker aborted exploration on
// finding the deadlock rather than running to queue-exhaustion.
func (p *Processor) GetEarlyDeadlock() *Node {
	return p.earlyDeadlock
}

// SetExperimentalProcessedQueue switches the processor to the experimental
// queue-of-processed-nodes path. Must be called before Start.
func (p *Processor) SetExperimentalProcessedQueue(v bool) {
	p.experimentalProcessedQueue = v
}

// SetExperimentalNoGraph enables the no-graph memory mode. Must be called
// before Start. Caller is responsible for also enabling
// experimentalProcessedQueue and for refusing specs with liveness assertions.
func (p *Processor) SetExperimentalNoGraph(v bool) {
	p.experimentalNoGraph = v
}

// SetExperimentalCollapseSteps enables collapsing of unfair mid-action
// steps into direct yield-to-yield links. Must be called before Start.
func (p *Processor) SetExperimentalCollapseSteps(v bool) {
	p.experimentalCollapseSteps = v
}

// SetDisableSymmetryReduction turns off symmetry-permutation dedup so every
// persisted state stays concrete. Must be called before Start. Intended for
// generating MBT-replayable graphs from specs that use symmetric roles or
// symmetry.nominal values.
func (p *Processor) SetDisableSymmetryReduction(v bool) {
	p.disableSymmetryReduction = v
}

// SetExperimentalLazyFork enables lazy action forks: the clone of a yield
// state for an action is made when the action start is dequeued, and a
// clone left clean by a disabled action is reused for the next action.
func (p *Processor) SetExperimentalLazyFork(v bool) {
	p.lazyForks = v
	lazyForksEnabled = v
}

// breakParentRef releases a freshly-forked child's back-reference to its
// parent Node so the parent can be GC'd once it leaves the queue. The
// Inbound link's metadata (Name, etc.) is preserved; only the .Node pointer
// is nilled out. No-op outside no_graph mode.
func (p *Processor) breakParentRef(child *Node) {
	if !p.experimentalNoGraph {
		return
	}
	if len(child.Inbound) > 0 {
		child.Inbound[0].Node = nil
	}
}

// extendPath adds an action-name entry to the child's pathTail in no_graph
// mode, sharing the parent's chain prefix via pointer. Must be called BEFORE
// breakParentRef so parent.pathTail is still reachable from child.
// No-op outside no_graph mode. Call only for true action transitions
// (scheduleAction); thread-continuation / channel-message / intermediate
// forks inherit the parent's pathTail unchanged.
func (p *Processor) extendPath(parent *Node, child *Node, name string) {
	if !p.experimentalNoGraph {
		return
	}
	if parent != nil {
		child.pathTail = &pathNode{name: name, parent: parent.pathTail}
	} else {
		child.pathTail = &pathNode{name: name}
	}
}

// inheritPath copies the parent's pathTail to the child without extending
// it. Used for forks that aren't action transitions (thread continuations,
// channel messages, intermediate non-yield forks, crash variants).
func (p *Processor) inheritPath(parent *Node, child *Node) {
	if !p.experimentalNoGraph {
		return
	}
	if parent != nil {
		child.pathTail = parent.pathTail
	}
}

// publishYieldPoint records yp as a freshly-discovered yield-point. In OLD
// mode it immediately schedules yp's successor action-starts via
// YieldNode/YieldFork. In NEW (experimentalProcessedQueue) mode the
// scheduling is deferred — the forks are saved on yp and the node is
// appended to expandedYieldPoints; startProcessedQueue replays the
// scheduling when yp is popped from p.queue.
func (p *Processor) publishYieldPoint(yp *Node, forks []*Process) {
	// Only called for NEW (not dedup-skipped) yield-points — processNode
	// short-circuits before reaching the publish step on dedup hits.
	p.uniqueYieldCount++
	if p.experimentalNoGraph {
		// The parent (often the cloned process at a oneof step) is not
		// read again once this yield point's transition checks have run;
		// holding it would keep a full state alive per queued yield point.
		yp.Process.Parent = nil
	}
	if p.experimentalProcessedQueue {
		yp.yieldForks = forks
		yp.preYieldName = yp.Name
		p.expandedYieldPoints = append(p.expandedYieldPoints, yp)
		return
	}
	if len(forks) > 0 {
		for _, fork := range forks {
			p.YieldFork(yp, fork)
		}
	} else {
		p.YieldNode(yp)
	}
}

// GetUniqueYieldCount returns the number of distinct yield-points discovered
// during the run. Equivalent to markovchain's yieldsCount but maintained
// incrementally so it's available even in no-graph mode where the post-run
// graph traversal is skipped.
func (p *Processor) GetUniqueYieldCount() int {
	return p.uniqueYieldCount
}

// enqueueScheduled is the routing point for action-start nodes that the
// scheduling code paths (scheduleAction, YieldNode's thread/channel forks,
// scheduleChannelMessages) used to add directly to p.queue. In OLD mode it
// is a thin wrapper around addToProcessingQueue. In NEW mode the node is
// buffered in pendingActionStarts so startProcessedQueue can drain it
// during the expansion of the owning yield-point.
func (p *Processor) enqueueScheduled(node *Node) {
	if p.experimentalProcessedQueue {
		p.pendingActionStarts = append(p.pendingActionStarts, node)
		if l := len(p.pendingActionStarts); l > p.peakPendingActionStarts {
			p.peakPendingActionStarts = l
		}
		return
	}
	p.trackScheduled(node)
	p.addToProcessingQueue(node)
}

// addToProcessingQueue adds a node to the main processing queue and tracks
// the peak length for memory-comparison reporting. All adds to p.queue (in
// either mode) should go through this helper so peak tracking is accurate.
func (p *Processor) addToProcessingQueue(node *Node) {
	p.queue.Add(node)
	if l := p.queue.Len(); l > p.peakQueueLen {
		p.peakQueueLen = l
	}
}

func NewProcessor(files []*ast.File, options *ast.StateSpaceOptions, simulation bool, seed int64, dirPath string, strategy string, test bool, hashes JoinHashes, trace *GuidedTrace, preinitHookContent string) *Processor {
	return NewProcessorWithVisitedTracking(files, options, simulation, seed, dirPath, strategy, test, hashes, trace, preinitHookContent, 0)
}

func NewProcessorWithVisitedTracking(files []*ast.File, options *ast.StateSpaceOptions, simulation bool, seed int64, dirPath string, strategy string, test bool, hashes JoinHashes, trace *GuidedTrace, preinitHookContent string, visitedMapTracking int) *Processor {

	var collection lib.LinearCollection[*Node]
	var intermediateStates lib.LinearCollection[*Node]
	if seed == 0 {
		seed = time.Now().UnixMicro()
	}
	random := *rand.New(rand.NewSource(seed))
	if simulation {
		collection = lib.NewRandomQueue[*Node](random)
		intermediateStates = lib.NewRandomQueue[*Node](random)
	} else if strategy == "dfs" {
		collection = lib.NewStack[*Node]()
		intermediateStates = lib.NewQueue[*Node]()
	} else if strategy == "random" {
		collection = lib.NewRandomQueue[*Node](random)
		intermediateStates = lib.NewRandomQueue[*Node](random)
	} else {
		collection = lib.NewQueue[*Node]()
		intermediateStates = lib.NewQueue[*Node]()
	}
	lib.ResetSymmetryUsed()
	durabilitySpec := &DurabilitySpec{RoleDurabilitySpec: make(map[string]RoleDurabilitySpec)}
	mc := NewModelChecker("example")
	for _, file := range files {
		for _, role := range file.Roles {
			durabilitySpec.AddDurabilitySpec(mc, role)
		}
	}

	return &Processor{
		Files:       files,
		queue:       collection,
		visited:     make(map[string]*Node),
		stepVisited: make(map[string]*Node),
		config:      proto.Clone(options).(*ast.StateSpaceOptions),
		dirPath:     dirPath,

		durabilitySpec: durabilitySpec,

		intermediateStates: intermediateStates,
		simulation:         simulation,
		random:             random,
		Seed:               seed,

		isTest: test,
		hashes: hashes,

		guidedTrace:        trace,
		preinitHookContent: preinitHookContent,

		visitedMapTracking: visitedMapTracking,

		// The role assertion tracker reads births and deaths from links.
		recordRoleLifetimes: !simulation && len(files) > 0 && HasRoleFormulaAssertions(files[0]),
	}
}

// GetVisitedNodesCount returns the number of nodes stored so far: the states
// in the visited set plus every mid-action step ever stored (stepNodes).
func (p *Processor) GetVisitedNodesCount() int {
	return len(p.visited) + p.stepNodes
}

func (p *Processor) InitializeNode() (*Node, *Node, error) {
	if len(p.Files[0].Actions) == 0 {
		return nil, nil, fmt.Errorf("No actions defined: add an action Init and other actions")
	}
	process := NewProcess("init", p.Files, nil)
	process.durabilitySpec = p.durabilitySpec
	if p.guidedTrace == nil {
		process.guidedTrace = GuidedTrace{}
	} else {
		process.guidedTrace = *p.guidedTrace
	}

	imports, err := ResolveImports(p.Files[0], p.dirPath)
	if err != nil {
		return nil, nil, err
	}
	process.Evaluator.importNames = make(map[string]bool, len(imports))
	for name := range imports {
		process.Evaluator.importNames[name] = true
	}
	imports.Freeze()
	process.Heap.globals = imports

	// A spec with import statements names its modules explicitly, so the
	// directory's .star files are no longer loaded as modules.
	modules := make(map[string]starlark.Value)
	if p.dirPath != "" && len(p.Files[0].GetImports()) == 0 {
		modules = HandleModules(p.dirPath)
	} else if p.dirPath != "" {
		process.Evaluator.unimportedModules = unimportedModules(p.dirPath, imports)
	}
	process.Modules = modules
	p.Init = NewNode(process)

	if len(p.Files[0].Stmts) > 0 {
		if err := processPreInit(p.Init, p.Files[0].Stmts, p.preinitHookContent); err != nil {
			return p.Init, nil, err
		}
	}
	bindings, err := ExpandAssertionHeaders(p.Files[0], process.Heap.globals, process.Evaluator)
	if err != nil {
		return nil, nil, err
	}
	process.assertionBindings = bindings
	for i, file := range process.Files {
		process.Witness[i] = make([]bool, len(file.Invariants))
	}

	if p.Files[0].Actions[0].Name != "Init" {
		globals, err := process.Evaluator.ExecInit(p.Files[0].States)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error in executing init: ", p.Files[0].States, err)
			panic(err)
		}
		process.Enable()
		process.Heap.state = globals
		failed := CheckInvariantsWithProber(process, p.makeProber(process))
		p.accumulateExistsWitness(process)
		if len(failed[0]) > 0 {
			p.Init.Process.FailedInvariants = failed
			if !p.config.ContinuePathOnInvariantFailures {
				return p.Init, p.Init, nil
			}
		}
		process.NewThread()
	} else {
		// This is init node
		action := p.Files[0].Actions[0]

		thread := p.Init.Process.NewThread()
		thread.currentFrame().pc = fmt.Sprintf("Actions[%d]", 0)
		thread.currentFrame().Name = action.Name
		p.Init.Name = action.Name
	}
	return p.Init, nil, nil
}

// Start the model checker
func (p *Processor) Start() (init *Node, failedNode *Node, err error) {
	if err := checkLabels(p.Files); err != nil {
		return nil, nil, err
	}
	if p.simulation {
		return p.StartSimulation()
	}
	if p.experimentalProcessedQueue {
		return p.startProcessedQueue()
	}
	if p.Init != nil {
		panic("processor already started")
	}
	// Guided traces match link names step by step, and refinement checks
	// read every stored node, so collapsing is limited to plain BFS runs.
	p.collapseActive = p.experimentalCollapseSteps && p.guidedTrace == nil && len(p.Files[0].Refinements) == 0
	startTime := time.Now()
	init, failedNode, err = p.InitializeNode()
	if err != nil || failedNode != nil {
		return init, failedNode, err
	}

	p.addToProcessingQueue(p.Init)
	prevCount := 0
	for p.queue.Len() != 0 && !p.stopped {
		node, found := p.queue.Remove()
		if !found {
			panic("queue should not be empty")
		}

		scheduledBy := p.scheduledBy(node)
		if node.actionDepth > int(p.config.Options.MaxActions) {
			// Add a node to indicate why this node was not processed
			p.trackDone(scheduledBy)
			continue
		}

		// The queue holds action-starts here, not yield points, so each
		// popped entry gets its own set of mid-action steps.
		clear(p.stepVisited)
		invariantFailure, symmetryFound, crashFailedNode, finalNode := p.expandToYield(node, startTime, &prevCount)
		p.trackDone(scheduledBy)

		if crashFailedNode != nil && failedNode == nil {
			failedNode = crashFailedNode
		}

		if symmetryFound {
			continue
		}

		if invariantFailure && failedNode == nil {
			failedNode = finalNode
		}
		if invariantFailure && !p.config.ContinueOnInvariantFailures {
			break
		}
		if failedNode == nil && p.maybeCheckLivenessIncrementally() {
			break
		}
		//if node.Process != nil && *p.config.Options.CrashOnYield && node.Enabled {
		//	failedCrashNode := p.crashProcess(node)
		//	if failedCrashNode != nil && failedNode == nil {
		//		failedNode = failedCrashNode
		//	}
		//	if failedCrashNode != nil && !p.config.ContinueOnInvariantFailures {
		//		break
		//	}
		//}
	}
	if p.isTest {
		fmt.Printf("Nodes: %d, queued: %d\n", p.GetVisitedNodesCount(), p.queue.Len())
	} else {
		fmt.Printf("Nodes: %d, queued: %d, elapsed: %s\n", p.GetVisitedNodesCount(), p.queue.Len(), time.Since(startTime))
	}
	p.printPeakSummary()
	p.printLazySummary()

	return p.Init, failedNode, err
}

// expandToYield drains a node through its non-yield (mid-action) successors
// until reaching yield points. Yield-point successors are scheduled onto
// p.queue inside processNode (via YieldNode/YieldFork). Mid-action successors
// are drained from p.intermediateStates and processed inline.
//
// Behavior is identical to the inline loop it replaces in Start; the
// extraction exists so the planned experimental queue-of-processed-nodes
// path can share it.
//
// Returns:
//   - invariantFailure: result of the final processNode call.
//   - symmetryFound: result of the final processNode call.
//   - crashFailedNode: the FIRST crash-injected node that failed an invariant
//     during this expansion (or nil). Caller decides whether to record it.
//   - finalNode: the node that processNode was called on in the last iteration
//     (may differ from the input when intermediateStates produced extra
//     non-yield successors).
//
// prevCount is mutated in-place to track the last logged visited count.
func (p *Processor) expandToYield(node *Node, startTime time.Time, prevCount *int) (
	invariantFailure bool, symmetryFound bool, crashFailedNode *Node, finalNode *Node) {
	finalNode = node
	for {
		if n := p.GetVisitedNodesCount(); n%20000 == 0 && n != *prevCount {
			if p.isTest {
				fmt.Printf("Nodes: %d, queued: %d\n", n, p.queue.Len())
			} else {
				fmt.Printf("Nodes: %d, queued: %d, elapsed: %s\n", n, p.queue.Len(), time.Since(startTime))
			}
			*prevCount = n
		}
		invariantFailure, symmetryFound = p.processNode(finalNode)

		// no_graph mode disables crash simulation: crashRole/crashThread
		// rely on visited/Attach/Inbound to register the crash variant in
		// the graph, none of which work when the graph is dropped. A
		// warning is printed at startup; revisit in a follow-up if
		// crash-resilience simulation is needed in no_graph mode.
		if finalNode.Process != nil && p.config.Options.GetCrashOnYield() && finalNode.Enabled && (finalNode.Name == "yield" || finalNode.Name == "crash") && !p.experimentalNoGraph {
			crashed := p.crashProcess(finalNode)
			if crashed != nil && crashFailedNode == nil {
				crashFailedNode = crashed
			}
			if crashed != nil && !p.config.ContinueOnInvariantFailures {
				break
			}
		}
		if p.intermediateStates.Len() == 0 {
			break
		}
		finalNode, _ = p.intermediateStates.Remove()
	}
	return
}

// startProcessedQueue is the experimental BFS variant where p.queue holds
// PROCESSED yield-point nodes rather than UNPROCESSED action-starts.
//
// Compared to Start:
//
//   - Init is processed first; its yield-point is enqueued (not its action
//     successors). publishYieldPoint, in NEW mode, captures the yield-point
//     into p.expandedYieldPoints rather than calling YieldNode/YieldFork.
//
//   - Each main-loop iteration pops a yield-point yp, then expands it by
//     replaying the YieldNode (or per-fork YieldFork) call that was deferred
//     at publish time. Those calls schedule action-starts via
//     enqueueScheduled — in NEW mode that buffers into pendingActionStarts.
//
//   - pendingActionStarts is drained inline. Each expandToYield call may
//     reveal one or more new yield-points (via publishYieldPoint), which
//     accumulate in expandedYieldPoints and are flushed into p.queue at the
//     end of each yp's expansion. Duplicates are filtered before they enter
//     the queue (processNode short-circuits on findVisitedSymmetric hits, so
//     publishYieldPoint is never called for them).
//
// The dedup-before-enqueue is the source of the expected memory savings:
// p.queue size is bounded by distinct yield-points, not by
// (yield-point × outgoing actions).
func (p *Processor) startProcessedQueue() (init *Node, failedNode *Node, err error) {
	if p.Init != nil {
		panic("processor already started")
	}
	// No-graph mode stores no links, so collapsing only keeps mid-action
	// steps out of the permanent visited set (see processNode).
	p.collapseActive = p.experimentalCollapseSteps && p.experimentalNoGraph && p.guidedTrace == nil && len(p.Files[0].Refinements) == 0
	startTime := time.Now()
	init, failedNode, err = p.InitializeNode()
	if err != nil || failedNode != nil {
		return init, failedNode, err
	}

	prevCount := 0

	// Phase 1: process Init. The "normal" path is that Init is an action
	// whose body yields, so publishYieldPoint appends Init's yield-point to
	// expandedYieldPoints. The "no Init action" path (processInit, used for
	// specs whose first action isn't named Init) instead schedules each
	// top-level action-start directly via enqueueScheduled, populating
	// pendingActionStarts WITHOUT producing a yield-point. drainAndFlush
	// covers both: it drains any pendingActionStarts (handling the
	// processInit case) and then flushes whatever yield-points were
	// discovered into the queue.
	invariantFailure, _, crashFailedNode, finalNode := p.expandToYield(p.Init, startTime, &prevCount)
	if crashFailedNode != nil && failedNode == nil {
		failedNode = crashFailedNode
	}
	if invariantFailure {
		if failedNode == nil {
			failedNode = finalNode
		}
		if !p.config.ContinueOnInvariantFailures {
			p.printRunSummary(startTime)
			return p.Init, failedNode, err
		}
	}
	var earlyReturn bool
	earlyReturn, failedNode = p.drainAndFlush(startTime, &prevCount, failedNode)
	if earlyReturn {
		p.printRunSummary(startTime)
		return p.Init, failedNode, err
	}

	// Phase 2: drain the processed-queue. Each iteration replays yp's
	// deferred YieldNode/YieldFork to schedule its successor action-starts,
	// then drainAndFlush processes them through to their yield-points and
	// pushes those into the queue.
	for p.queue.Len() != 0 && !p.stopped {
		yp, found := p.queue.Remove()
		if !found {
			panic("queue should not be empty")
		}
		if yp.actionDepth > int(p.config.Options.MaxActions) {
			continue
		}

		// Replay the deferred YieldNode/YieldFork to schedule yp's
		// successor action-starts into pendingActionStarts.
		yieldName := yp.Name
		yp.Name = yp.preYieldName
		if len(yp.yieldForks) > 0 {
			for _, fork := range yp.yieldForks {
				p.YieldFork(yp, fork)
			}
		} else {
			p.YieldNode(yp)
		}
		yp.Name = yieldName
		// yieldForks no longer needed; release for GC.
		yp.yieldForks = nil
		yp.preYieldName = ""

		// Snapshot signals before expansion so we can tell after
		// drainAndFlush whether yp produced any live successors:
		//   1. queue length grew — new yield-points were enqueued.
		//   2. dedupHitsInExpansion grew — action-starts reached
		//      already-visited canonical states (no queue growth but a
		//      real transition out of yp).
		// Both must be zero to flag yp as a deadlock.
		queueLenBefore := p.queue.Len()
		p.dedupHitsInExpansion = 0

		earlyReturn, failedNode = p.drainAndFlush(startTime, &prevCount, failedNode)
		if earlyReturn {
			p.printRunSummary(startTime)
			return p.Init, failedNode, err
		}

		// Early deadlock detection: no new yield-points enqueued AND no
		// dedup hits from yp's expansion AND not at the actionDepth bound.
		// The OLD path detects this post-run by walking the graph
		// (markovchain.go); here we have the signal at hand and fast-fail.
		// In no_graph mode this is the ONLY deadlock-detection mechanism
		// available (no graph to traverse).
		if p.config.GetDeadlockDetection() &&
			p.queue.Len() == queueLenBefore &&
			p.dedupHitsInExpansion == 0 &&
			yp.actionDepth < int(p.config.Options.MaxActions) {
			if p.earlyDeadlock == nil {
				p.earlyDeadlock = yp
			}
			p.printRunSummary(startTime)
			return p.Init, failedNode, err
		}

		// In no-graph mode, yp is no longer referenced by the queue and its
		// expansion's outputs have been enqueued (with parent back-refs
		// broken). Strip the heavy fields and break the Process.Parent
		// chain so yp + its ancestor Process objects become GC-eligible.
		if p.experimentalNoGraph && yp.Process != nil {
			yp.Process.Heap = nil
			yp.Process.Threads = nil
			yp.Process.Roles = nil
			yp.Process.Channels = nil
			yp.Process.ChannelMessages = nil
			yp.Process.Parent = nil
			yp.Process.Children = nil
			yp.Inbound = nil
		}
	}

	p.printRunSummary(startTime)
	return p.Init, failedNode, err
}

// drainAndFlush drains pendingActionStarts (running expandToYield on each)
// and then flushes any resulting yield-points into p.queue. Used by
// startProcessedQueue from both Phase 1 (post-Init, covers processInit's
// no-yield-published case) and Phase 2 (after each popped yield-point's
// deferred scheduling has populated pendingActionStarts).
//
// Returns earlyReturn=true when an invariant failure with
// !ContinueOnInvariantFailures requires the caller to abort the main loop.
// newFailedNode is the (possibly updated) failedNode the caller should
// propagate.
func (p *Processor) drainAndFlush(startTime time.Time, prevCount *int, failedNode *Node) (earlyReturn bool, newFailedNode *Node) {
	newFailedNode = failedNode
	// All pending action-starts come from one yield point, so its
	// action-starts share one set of mid-action steps (see stepVisited).
	clear(p.stepVisited)
	for len(p.pendingActionStarts) > 0 {
		as := p.pendingActionStarts[0]
		// Nil out so the backing array doesn't keep the popped *Node
		// reachable after the slice header advances — matters in no_graph
		// mode where the action-start would otherwise stay alive only
		// because of this slot.
		p.pendingActionStarts[0] = nil
		p.pendingActionStarts = p.pendingActionStarts[1:]

		if as.actionDepth > int(p.config.Options.MaxActions) {
			continue
		}

		invariantFailure, symmetryFound, crashFailedNode, finalNode := p.expandToYield(as, startTime, prevCount)
		if crashFailedNode != nil && newFailedNode == nil {
			newFailedNode = crashFailedNode
		}
		if symmetryFound {
			continue
		}
		if invariantFailure && newFailedNode == nil {
			newFailedNode = finalNode
		}
		if invariantFailure && !p.config.ContinueOnInvariantFailures {
			return true, newFailedNode
		}
	}
	p.flushExpandedYieldPoints()
	return false, newFailedNode
}

// flushExpandedYieldPoints moves freshly-discovered yield-points from the
// per-expansion buffer into the main processed queue and resets the buffer.
func (p *Processor) flushExpandedYieldPoints() {
	for i, yp := range p.expandedYieldPoints {
		p.addToProcessingQueue(yp)
		// Nil out so the backing array doesn't retain references after
		// re-slicing — important in no_graph mode where yps would
		// otherwise stay alive only because of this buffer.
		p.expandedYieldPoints[i] = nil
	}
	p.expandedYieldPoints = p.expandedYieldPoints[:0]
}

// printRunSummary emits the same per-run summary line that Start emits at
// completion. Extracted so startProcessedQueue can share it.
func (p *Processor) printRunSummary(startTime time.Time) {
	if p.isTest {
		fmt.Printf("Nodes: %d, queued: %d\n", p.GetVisitedNodesCount(), p.queue.Len())
	} else {
		fmt.Printf("Nodes: %d, queued: %d, elapsed: %s\n", p.GetVisitedNodesCount(), p.queue.Len(), time.Since(startTime))
	}
	p.printPeakSummary()
	p.printLazySummary()
}

func (p *Processor) printLazySummary() {
	if !p.lazyForks {
		return
	}
	fmt.Printf("Lazy forks: %d cloned, %d reused\n", p.lazyForked, p.lazyReused)
}

// printPeakSummary reports the peak processing-queue length observed during
// the run, plus (in NEW mode) the peak pendingActionStarts buffer length.
// These are the design's target memory metrics — comparing peak queue length
// across OLD vs NEW runs shows the dedup-before-enqueue savings.
func (p *Processor) printPeakSummary() {
	// Only print under the experimental queue mode — the metric is meaningful
	// for comparing old vs new dedup behavior. Printing in the default path
	// causes baseline drift for every reference spec.
	if !p.experimentalProcessedQueue {
		return
	}
	fmt.Printf("Peak (new): queue=%d pendingActionStarts=%d\n",
		p.peakQueueLen, p.peakPendingActionStarts)
}

// makeProber wraps probeNextStates in a lazily-evaluated, memoized closure.
// The probe runs only if some assertion actually calls next_states(), and at
// most once per checked state even when multiple assertions call it.
func (p *Processor) makeProber(process *Process) NextStatesProber {
	var cache []*NextTransition
	done := false
	return func() []*NextTransition {
		if !done {
			cache = p.probeNextStates(process)
			done = true
		}
		return cache
	}
}

// NextTransition is one successor yield-state discovered by probeNextStates,
// exposed to assertions via the next_states() builtin.
type NextTransition struct {
	// Name is the flat transition label: the action name ("Reset"), the
	// role-qualified action name ("Customer#0.PlaceOrder"), a thread
	// continuation ("thread-0"), or a channel delivery
	// ("channel-0-message-1").
	Name string
	// Kind is "action", "thread", or "channel".
	Kind string
	// Role is the role instance label ("Customer#0") for role actions,
	// "" otherwise.
	Role string
	// RoleId is the role's identity value (what specs see as __id__) for
	// role actions, nil otherwise. Unlike Role objects — which compare by
	// pointer and therefore never match across clones — this compares by
	// value, so assertions can write `n.role_id == c.__id__`.
	RoleId starlark.Value
	// Action is the bare action name ("PlaceOrder") for kind "action",
	// "" otherwise.
	Action string
	// State is the successor process at its first yield point. It is a
	// throwaway clone: safe for assertions to inspect, never attached to
	// the graph or the exploration queue.
	State *Process
}

// probeNextStates computes every yield-successor of the given process for
// the next_states() assertion builtin. It deliberately IGNORES exploration
// bounds — MaxActions depth, MaxConcurrentActions, and per-action caps —
// because enabledness is a property of the state, not of the exploration
// schedule (TLA+ ENABLED semantics). Without this, assertions like "every
// trash item is restorable" would false-fail at the depth frontier and at
// states where in-flight non-atomic actions exhaust the concurrency cap.
//
// Everything created here is discarded: probe forks are never attached,
// never enter p.queue/p.visited, and are not invariant-checked (which also
// prevents recursion — a probed state must not re-probe). lib-level
// allocation counters (role refs, channel ids) are snapshotted and restored
// so the discarded execution doesn't shift ref numbering for subsequent
// real exploration.
//
// Crash variants are intentionally excluded: a crash is not a witness that
// an action is possible.
func (p *Processor) probeNextStates(process *Process) []*NextTransition {
	snapshot := lib.SnapshotGlobalRefs()
	defer lib.RestoreGlobalRefs(snapshot)

	// Temp wrapper node; ForkForAction/ForkForAlternatePaths only read it.
	base := &Node{Process: process}

	type probeStart struct {
		node   *Node
		name   string
		kind   string
		role   string
		roleId starlark.Value
		action string
	}
	starts := make([]*probeStart, 0)

	// 1. Continuations of in-flight threads (non-atomic actions mid-way).
	for i, thread := range process.Threads {
		if thread == nil || thread.currentPc() == "" {
			continue
		}
		name := fmt.Sprintf("thread-%d", i)
		nn := base.ForkForAlternatePaths(thread.Process.Fork(), name)
		nn.Current = i
		nn.ThreadProgress = true
		starts = append(starts, &probeStart{node: nn, name: name, kind: "thread"})
	}

	// 2. Pending channel message deliveries (mirrors scheduleChannelMessages).
	for i, msgs := range process.ChannelMessages {
		for j := range msgs {
			linkName := fmt.Sprintf("channel-%d-message-%d", i, j)
			nn := base.ForkForAlternatePaths(process.Fork(), linkName)
			newMsg := nn.ChannelMessages[i][j]
			nn.ChannelMessages[i] = append(nn.ChannelMessages[i][:j], nn.ChannelMessages[i][j+1:]...)
			thread := nn.Process.NewThread()
			thread.Stack.Pop()
			thread.Stack.Push(newMsg.Frame())
			starts = append(starts, &probeStart{node: nn, name: linkName, kind: "channel"})
		}
	}

	// 3. Fresh global actions (mirrors scheduleAction, minus the cap checks).
	for i, action := range p.Files[0].Actions {
		if action.Name == "Init" {
			continue
		}
		nn := base.ForkForAction(nil, nil, action)
		thread := nn.Process.NewThread()
		frame := thread.currentFrame()
		frame.pc = fmt.Sprintf("Actions[%d]", i)
		frame.Name = action.Name
		starts = append(starts, &probeStart{node: nn, name: action.Name, kind: "action", action: action.Name})
	}

	// 4. Fresh role actions for every live role instance.
	if len(process.Roles) > 0 {
		roleMap := make(map[string]int)
		for i, role := range p.Files[0].Roles {
			roleMap[role.Name] = i
		}
		for _, role := range process.Roles {
			if role == nil {
				continue
			}
			roleIndex, ok := roleMap[role.Name]
			if !ok {
				continue
			}
			roleAst := p.Files[0].Roles[roleIndex]
			for i, action := range roleAst.Actions {
				if action.Name == "Init" {
					continue
				}
				nn := base.ForkForAction(nil, role, action)
				thread := nn.Process.NewThread()
				frame := thread.currentFrame()
				for _, r := range nn.Roles {
					if r != nil && r.RefStringShort() == role.RefStringShort() {
						frame.obj = r
						break
					}
				}
				if frame.obj == nil {
					// Role no longer reachable in this state (mirrors the
					// same filter in scheduleAction).
					continue
				}
				frame.pc = fmt.Sprintf("Roles[%d].Actions[%d]", roleIndex, i)
				frame.Name = role.Name + "." + action.Name
				starts = append(starts, &probeStart{
					node:   nn,
					name:   role.RefStringShort() + "." + action.Name,
					kind:   "action",
					role:   role.RefStringShort(),
					roleId: role.GetId(),
					action: action.Name,
				})
			}
		}
	}

	// Execute each start to its first yield, following every intermediate
	// fork (oneof/for splits). Local dedup only — nothing touches p.visited.
	// Ordering matters: dedup AFTER Execute (mirroring processNode). Choice
	// forks share the parent's state until they execute their choice binding,
	// so deduping at push time would collapse sibling oneof branches.
	results := make([]*NextTransition, 0)
	seenYield := make(map[string]bool)
	for _, start := range starts {
		seenIntermediate := make(map[string]bool)
		stack := []*Node{start.node}
		for len(stack) > 0 {
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]

			n.CachedHashCode = ""
			forks, yield := n.currentThread().ExecuteStep()
			if len(forks) == 0 && !n.Enabled && !n.ThreadProgress {
				// Disabled path: a require failed (or an empty oneof).
				continue
			}
			if n.ThreadProgress {
				n.Enable()
			}
			h := n.HashCode()
			if seenIntermediate[h] {
				continue
			}
			seenIntermediate[h] = true
			if !yield {
				for _, fork := range forks {
					stack = append(stack, n.ForkForAlternatePaths(fork, fork.Name))
				}
				continue
			}
			// MANY role groups are left unmerged, as the step produced
			// them: like transition assertions, next_states() sees the
			// raw after-state.
			// Key on (transition name, state hash): two different actions
			// reaching the same state are distinct transitions, and name
			// filtering in assertions must see both.
			key := start.name + "|" + h
			if seenYield[key] {
				continue
			}
			seenYield[key] = true
			results = append(results, &NextTransition{
				Name:   start.name,
				Kind:   start.kind,
				Role:   start.role,
				RoleId: start.roleId,
				Action: start.action,
				State:  n.Process,
			})
		}
	}
	return results
}

func (p *Processor) StartSimulation() (init *Node, failedNode *Node, err error) {
	if p.Init != nil {
		panic("processor already started")
	}
	init, failedNode, err = p.InitializeNode()
	if err != nil || failedNode != nil {
		return init, failedNode, err
	}
	livenessEnabled := false
	livenessNode := failedNode
	if p.config.GetLiveness() == "" || p.config.GetLiveness() == "strict" {
		for _, file := range p.Files {
			for _, invariant := range file.Invariants {
				if invariant.Eventually || slices.Contains(invariant.TemporalOperators, "eventually") {
					livenessEnabled = true
					break
				}
			}
		}
	}
	maxActions := p.config.Options.MaxActions
	crashOnYield := p.config.Options.CrashOnYield
	randMaxActions := maxActions
	//fmt.Println("Options", p.config.Options)
	if livenessEnabled {
		randMaxActions = p.random.Int63n(maxActions)
		p.config.Options.MaxActions = randMaxActions
		defer func() {
			p.config.Options.MaxActions = maxActions
			p.config.Options.CrashOnYield = crashOnYield
		}()
	}

	//fmt.Println("MaxActions:", p.config.Options.MaxActions, "Seed:", p.Seed)

	p.queue.Add(p.Init)
	liveness := false
	for p.queue.Len() != 0 && !p.stopped {
		node, found := p.queue.Remove()
		if !found {
			panic("queue should not be empty")
		}

		if livenessEnabled && !liveness && node.actionDepth > int(p.config.Options.MaxActions-1) {
			//fmt.Println("Max actions reached, switching to liveness", p.config.Options.MaxActions)
			liveness = true
			p.config.Options.MaxActions = 2 * maxActions
			*p.config.Options.CrashOnYield = false
		} else if (liveness || !livenessEnabled) && node.actionDepth > int(p.config.Options.MaxActions) {
			//fmt.Println("Max actions reached", p.config.Options.MaxActions)
			continue
		}
		if liveness && node.actionDepth > 0 && node.actionDepth > int(randMaxActions) {
			if !isFairLevel(node.currentThread().Fairness) {
				livenessNode = node
				continue
			}
		}

		invariantFailure := false
		symmetryFound := false
		prevLen := p.queue.Len()

		// Handle visited map tracking based on configuration
		shouldClearVisited := false
		if p.visitedMapTracking == 2 { // Disabled - always clear
			shouldClearVisited = true
		} else if p.visitedMapTracking == 1 { // Enabled - never clear
			shouldClearVisited = false
		} else { // Default - use liveness logic
			if livenessEnabled && (!liveness || node.actionDepth <= int(maxActions)) {
				shouldClearVisited = true
			}
		}

		if shouldClearVisited {
			p.visited = make(map[string]*Node)
		}
		clear(p.stepVisited)
		for {
			inCrashPath := false
			if len(node.Inbound) > 0 {
				if node.Inbound[0].Node.Name == "crash" {
					if liveness && node.actionDepth > int(randMaxActions) {
						var nonCrashNode *Node
						for p.queue.Len() != 0 {
							nonCrashNode, _ = p.queue.Remove()
							if nonCrashNode.Inbound[0].Node.Name == "crash" {
								continue
							}
							break
						}
						if nonCrashNode != nil {
							node = nonCrashNode
							continue
						} else {
							break
						}

					}
					inCrashPath = true
				}
			}
			invariantFailure, symmetryFound = p.processNode(node)
			if invariantFailure {
				break
			}

			if node.Process != nil && (node.Name == "yield" || node.Name == "crash") && p.simulation && (!inCrashPath || node.Enabled) {
				p.intermediateStates.ClearAll()
				break
			}
			if !inCrashPath {
				if p.intermediateStates.Len() == 0 {
					break
				}
				node, _ = p.intermediateStates.Remove()
			} else {
				hasAnotherCrashAction := false
				var anotherCrashNode *Node
				for p.queue.Len() != 0 {
					anotherCrashNode, _ = p.queue.Remove()
					if anotherCrashNode.Inbound[0].Node.Name == "crash" {
						hasAnotherCrashAction = true
						break
					}
				}

				if !hasAnotherCrashAction {
					prevLen = 0
					break
				} else {
					node = anotherCrashNode
					prevLen = p.queue.Len()
				}
			}

		}
		p.intermediateStates.ClearAll()

		if symmetryFound {
			continue
		}
		if invariantFailure && failedNode == nil {
			failedNode = node
		}
		if invariantFailure {
			break
		}
		if node.Process == nil && liveness {
			failedInvPos, failed, ok := p.checkLiveness(node.DuplicateOf)
			if !ok {
				failedNode = failed
				failedNode.FailedInvariants = make(map[int][]int)
				failedNode.FailedInvariants[failedInvPos.FileIndex] = []int{failedInvPos.InvariantIndex}
				break
			}

		}
		if p.simulation && node.Process != nil && node.Name == "yield" && node.Enabled {
			p.queue.Clear(prevLen)
		}

		if node.Process != nil && !node.Process.Enabled && prevLen == 0 && len(node.Inbound[0].Node.Outbound) == 0 {
			if !liveness && p.config.GetDeadlockDetection() {
				failedNode = node.Inbound[0].Node
				break
			} else if liveness && p.config.GetDeadlockDetection() {
				// The if condition shouldn't have been required, but there is a small edge case not handled so far.
				// This condition will prevent stuttering errors if deadlock detection is disabled.
				// Ideally, when checking liveness with deadlock detection disabled, we must try non-fair actions,
				// to distinquishe between stuttering and deadlock.

				// During liveness check since we are skipping non-fair nodes, we may end up with no next steps
				// if this state matches all the required predicates, then it is a valid state. Otherwise, mark it as
				// stutter state.
				livenessNode = node
			}

		}
	}
	if liveness && livenessNode != nil {
		for i, file := range p.Files {
			for j, invariant := range file.Invariants {
				hasEventually := slices.Contains(invariant.TemporalOperators, "eventually") || invariant.Eventually
				if hasEventually {
					if !livenessNode.Inbound[0].Node.Process.Witness[i][j] {
						failedNode = livenessNode.Inbound[0].Node
						failedNode.FailedInvariants = map[int][]int{i: {j}}
						break
					}

				}
			}

		}
	}
	return p.Init, failedNode, err
}

// processPreInit runs the top-level statements. A failing statement panics
// with a *ModelError deep inside the thread; it is recovered here and
// returned so the caller reports it instead of dying with a Go stack trace.
func processPreInit(init *Node, stmts []*ast.Statement, preinitHookContent string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			modelErr, ok := r.(*ModelError)
			if !ok {
				panic(r)
			}
			err = modelErr
		}
	}()
	thread := init.NewThread()
	thread.currentFrame().pc = fmt.Sprintf("Stmts[%d]", 0)
	thread.currentFrame().Name = "toplevel"

	thread.InsertNewScope()
	thread.currentFrame().scope.flow = ast.Flow_FLOW_ATOMIC
	for _, stmt := range stmts {
		forks, yield := thread.executeStatement()
		if yield || len(forks) > 0 {
			panic("Not supported: No non-determinism at top level in stmt" + stmt.String())
		}
	}
	vars := thread.currentFrame().scope.GetAllVisibleVariables(make(map[starlark.Value]starlark.Value))
	// The imported names come first; a top-level variable may not reuse one.
	globals := maps.Clone(init.Process.Heap.globals)
	for name, _ := range vars {
		if slices.Contains(init.Process.topLevelVars, name) {
			if init.Process.Evaluator.importNames[name] {
				return &ImportError{File: init.Process.Files[0].GetSourceInfo().GetFileName(), Msg: fmt.Sprintf("top-level variable %q has the same name as an import; rename one of them", name)}
			}
			globals[name] = vars[name]
		}
	}

	// Execute preinit hook if provided
	if preinitHookContent != "" {
		// Create a PyStmt from the hook content
		pyStmt := &ast.PyStmt{
			Code: preinitHookContent,
			SourceInfo: &ast.SourceInfo{
				FileName: "<preinit-hook>",
			},
		}

		// Build a temporary dict with builtins and modules so the hook
		// can use record(), enum(), symmetry.nominal(), etc.
		hookGlobals := starlark.StringDict{}
		maps.Copy(hookGlobals, globals)
		maps.Copy(hookGlobals, lib.Builtins)
		maps.Copy(hookGlobals, init.Process.Modules)
		// Imports shadow builtins, as everywhere else.
		for name := range init.Process.Evaluator.importNames {
			hookGlobals[name] = globals[name]
		}

		_, err := init.Process.Evaluator.ExecPyStmt("<preinit-hook>", pyStmt, hookGlobals)
		if err != nil {
			panic(fmt.Sprintf("Error executing preinit hook: %v", err))
		}

		// Copy back only top-level vars (may have been overridden by the hook)
		for _, name := range init.Process.topLevelVars {
			if v, ok := hookGlobals[name]; ok {
				globals[name] = v
			}
		}
	}

	globals.Freeze()
	init.Process.Heap.globals = globals
	init.removeCurrentThread()
	return nil
}

func (p *Processor) processNode(node *Node) (bool, bool) {
	if node.lazy != nil && !p.materializeLazy(node) {
		return false, false
	}
	if node.Process.currentThread().currentPc() == "" && node.Name == "init" {
		if node.Process.Files[0].Actions[0].Name != "Init" {
			return p.processInit(node), false
		}

	}
	node.CachedHashCode = ""
	forks, yield := node.currentThread().ExecuteStep()
	if len(forks) == 0 && !node.Enabled && !node.ThreadProgress {
		p.offerScratch(node.Process)
		return false, false
	}
	// Transition assertions see the after-state as the step produced it,
	// before MANY role groups are merged: a check never depends on which
	// interchangeable group a merge kept. Forks inside an atomic step are
	// not transitions of their own.
	var failedTransitions map[int][]int
	if yield {
		node.Process.mergeCopies()
		if node.actionDepth > 0 {
			failedTransitions = CheckTransitionInvariants(node.Process)
		}
		p.normalizeRoleGroups(node.Process)
	}
	if node.ThreadProgress {
		node.Enable()
	}
	// Respace ordinal IDs before the state is stored, so repeated midpoint
	// allocation into one gap never runs out of room. This runs before the
	// returns are copied to the inbound link, so the link and the state
	// agree on IDs. Skipped when symmetry reduction is disabled, since those
	// states must keep concrete identities.
	if !p.disableSymmetryReduction && node.Process.respaceOrdinalIDs() {
		node.CachedHashCode = ""
	}
	transient := false
	collapsedParent := false
	if p.collapseActive && len(node.Inbound) > 0 {
		transient = !yield && !isKeptNodeName(node.Name) && !isFairChoiceForks(forks)
		if parent := node.Inbound[0].Node; parent != nil && parent.transient {
			// The parent was a collapsed step: link this node from the
			// nearest kept ancestor instead, as the action's single step.
			node.Inbound[0] = mergeCollapsedLink(parent.Inbound[0], node.Inbound[0])
			collapsedParent = true
		}
	}
	// Add the labels from the process to the inbound links
	// This must be done even for duplicate nodes
	// The labels for the outbound links are added when the node is merged/attached
	if len(node.Inbound) > 0 {
		node.Inbound[0].Labels = append(node.Inbound[0].Labels, node.Process.Labels...)
		node.Inbound[0].Fairness = node.Process.Fairness
		node.Inbound[0].Action = node.Process.Action

		node.Inbound[0].Messages = append(node.Inbound[0].Messages, node.Process.Messages...)

		if len(node.Process.Returns) > 0 {
			returns := make(starlark.StringDict, len(node.Process.Returns))
			for k, v := range node.Process.Returns {
				returns[k] = v
			}
			node.Inbound[0].Returns = returns
		}
	}
	if !transient {
		// Against the link's start, which is the nearest kept ancestor when
		// steps were collapsed, so an instance created and deleted within
		// collapsed steps is neither born nor died. Before the pruning
		// below, which drops the deleted roles this needs from the list.
		p.recordLifetimes(node)
	}

	// If the node is already visited, merge the nodes and return
	// In this case, we are skipping checking invariants as well.
	// Reevaluate if this is the right thing to do. Invariants are checked only
	// if they are in yield point, but yield point is not part of the hash code.
	// So, we might miss some invariants. However, since the yield points are
	// determined by the statement, and we include program counter in the hash code,
	// this may not be an issue.
	if node.actionDepth > 0 {
		// The transition assertions ran above, before the merge.
		if len(failedTransitions[0]) > 0 {
			node.Inbound[0].FailedInvariants = failedTransitions
			if !p.config.ContinuePathOnInvariantFailures {
				if yield {
					node.Name = "yield"
				}
				node.Attach()
				p.intermediateStates.ClearAll()
				return true, false
			}
		}
		if len(node.Process.Files[0].Refinements) > 0 {
			result := CheckRefinement(node.Process, p.Files[0].Refinements[0], p.hashes)
			if !result {
				p.intermediateStates.ClearAll()
				return true, false
			}
		}
	}
	if collapsedParent {
		// Process.Parent was needed up to here: Execute read Parent.Enabled
		// and propagated Enabled up the chain, and the transition
		// invariants compared against an ancestor's heap. Re-point it past
		// the collapsed steps so they can be freed once this expansion
		// ends. propagateEnabled behaves the same: a step is only Enabled
		// after its ancestors were, so the walk stops at the same place.
		node.Process.Parent = node.Inbound[0].Node.Process
	}

	if node.actionDepth > 0 {
		passed, _ := CheckSymmetryConstraints(node.Process)
		if !passed {
			// Symmetry constraint violated (e.g., interval divergence exceeded).
			// Prune this path silently — this is not a verification failure.
			return false, true
		}
	}

	// Mid-action steps are deduplicated only within this expansion (see
	// stepVisited); yield points, init and crash nodes across the run.
	step := !yield && !isKeptNodeName(node.Name)
	if !step {
		// A state between steps: deleted roles leave the role list here,
		// and their ids become free for the next step.
		node.Process.pruneDeadRoles()
	}
	other, found, canonicalHash := p.findVisitedSymmetric(node, step)
	if p.experimentalNoGraph {
		// No-graph mode: visited stores hashes only (values are nil). Skip
		// Attach (no graph edges) and skip the Enabled-vs-existing logic
		// that would otherwise re-promote a not-yet-enabled visited entry —
		// in no_graph mode we don't keep the existing Node to compare.
		// stepVisited keeps the nodes, so steps compare Enabled as in
		// graph mode below.
		if found && (!step || other.Enabled || !node.Enabled) {
			// Pure dedup hit; the current node won't be retained either.
			// Still a live successor for early deadlock detection.
			if !transient {
				p.dedupHitsInExpansion++
			}
			return false, false
		}
		if step {
			if !found && !transient {
				p.stepNodes++
			}
			p.stepVisited[canonicalHash] = node
			node.transient = transient
		} else {
			p.visited[canonicalHash] = nil
		}
	} else if transient {
		// Collapsed step: not attached to the graph. Dedup only against
		// the steps of this expansion.
		if found && (other.Enabled || !node.Enabled) {
			return false, false
		}
		p.stepVisited[canonicalHash] = node
		node.transient = true
	} else if found && (other.Enabled || !node.Enabled) {
		// TODO: Enabled should be a property of the link/transition, not the node.
		// We will keep the enabled state in the node, during execution but have to be
		// copied to the link/transition when attaching/merging similar to Fairness.
		if yield && other.Name == "crash" {
			if p.shouldThreadCrash(other) {
				p.crashThread(other)
			}
		}
		node.Duplicate(other, yield)
		// Count this as a "live successor" signal for the early
		// deadlock detector in startProcessedQueue Phase 2. A dedup
		// hit means an action-start reached a previously visited
		// canonical state — a real transition out of the current yp,
		// even though no new entry is added to p.queue.
		p.dedupHitsInExpansion++
		return false, false
	} else {
		node.Attach()
		if step {
			if !found {
				p.stepNodes++
			}
			p.stepVisited[canonicalHash] = node
		} else {
			p.visited[canonicalHash] = node
		}
	}
	var failedInvariants map[int][]int
	if yield {
		failedInvariants = CheckInvariantsWithProber(node.Process, p.makeProber(node.Process))
		p.accumulateExistsWitness(node.Process)
	}
	if len(failedInvariants[0]) > 0 {
		//panic(fmt.Sprintf("Invariant failed: %v", failedInvariants))
		node.Process.FailedInvariants = failedInvariants
		if !p.config.ContinuePathOnInvariantFailures {
			node.Name = "yield"
			p.intermediateStates.ClearAll()
			return true, false
		}
	}
	if !yield {
		for _, fork := range forks {
			newNode := node.ForkForAlternatePaths(fork, fork.Name)
			newNode.Inbound[0].Weight = 1.0 / float64(len(forks))
			if p.ShouldScheduleNode(newNode) {
				// Intermediate forks carry choice information in fork.Name:
				// "Stmt:N" / "Any:var=value" / "For:value" / "checkpoint".
				// These need to be in the trace so guided-trace replay can
				// re-make the same nondeterministic choices.
				p.extendPath(node, newNode, fork.Name)
				p.breakParentRef(newNode)
				p.intermediateStates.Add(newNode)
			}
		}
		return false, false
	}

	if yield {
		// Mark this node as a yield BEFORE scheduling so the trace-extend
		// yield-aware boundary check in ShouldScheduleNode (which reads
		// parent.Process.IsYieldNode()) sees the right answer. We set the
		// IsYield flag rather than overwriting Name here because Name gets
		// inherited via Process.Fork() into the children scheduled below;
		// pre-ef25c33 children inherited the previous (action) Name, and
		// downstream code (notably markovchain's yieldsCount) relies on
		// only true yield-points carrying Name == "yield". Name is set
		// AFTER scheduling, restoring pre-ef25c33 ordering for the Name
		// label while keeping ef25c33's trace-extend fix via IsYield.
		node.Process.IsYield = true

		// In OLD mode this immediately schedules successor action-starts. In
		// NEW (experimentalProcessedQueue) mode it instead saves the forks
		// onto the node and queues the yield-point itself for later
		// expansion by startProcessedQueue.
		p.publishYieldPoint(node, forks)

		node.Name = "yield"

		if p.shouldThreadCrash(node) && !p.experimentalNoGraph {
			p.crashThread(node)
		}

		return false, false
	}
	return false, false
}

func (p *Processor) crashProcess(node *Node) *Node {
	// For each thread, iterate over the stack frames from the deepest to the top.
	// find all the roles that present in the nested layers of the stack frames, but not at the top in each thread.
	safeRolesList := make([]*lib.Role, 0)
	for _, thread := range node.GetThreads() {
		frames := thread.Stack.RawArray()
		if len(frames) <= 1 {
			continue
		}
		topFrame := frames[len(frames)-1]
		for _, frame := range frames[0 : len(frames)-1] {
			role := frame.obj
			if role == nil || role == topFrame.obj {
				continue
			}
			safeRolesList = append(safeRolesList, role)
		}
	}
	roleMap := make(map[string]int)
	for i, role := range p.Files[0].Roles {
		roleMap[role.Name] = i
	}
	failedNode := p.crashRoles(node, slices.Clone(safeRolesList))
	if failedNode != nil {
		return failedNode
	}
	//for _, role := range node.Roles {
	//	if !slices.Contains(safeRolesList, role) {
	//		failedNode := p.crashRoles(node, role, slices.Clone(safeRolesList))
	//		if failedNode != nil {
	//			return failedNode
	//		}
	//	}
	//}
	return nil
}

func (p *Processor) crashRoles(node *Node, safeRolesList []*lib.Role) *Node {
	var failedNode *Node
	var crashNode *Node
	for _, role := range node.Roles {
		// node may be a crash fork whose roles are copies of the ones in
		// safeRolesList, so match by instance, not by pointer.
		isSafe := slices.ContainsFunc(safeRolesList, func(safe *lib.Role) bool {
			return sameRoleInstance(safe, role)
		})
		if !isSafe {
			crashNode, failedNode = p.crashRole(node, role)
			if failedNode != nil {
				return failedNode
			}
			if crashNode == nil {
				continue
			}
			failedNode = p.crashRoles(crashNode, slices.Clone(append(safeRolesList, role)))
			if failedNode != nil {
				return failedNode
			}
		}
	}
	return failedNode
}

// sameRoleInstance reports whether a and b are the same role instance,
// possibly copies of it in different processes.
func sameRoleInstance(a, b *lib.Role) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Name != b.Name {
		return false
	}
	eq, err := starlark.Equal(a.ID, b.ID)
	return err == nil && eq
}

// recordLifetimes records on node's inbound link the role instances born
// and died on it (Link.Born, Link.Died), when recordRoleLifetimes is set.
// Every link the graph keeps must go through it: the role assertion
// tracker reads lifetimes only from links.
func (p *Processor) recordLifetimes(node *Node) {
	if !p.recordRoleLifetimes || len(node.Inbound) == 0 {
		return
	}
	if parent := node.Inbound[0].Node; parent != nil && parent.Process != nil {
		node.Inbound[0].Born, node.Inbound[0].Died = roleLifetimes(parent.Process, node.Process)
	}
}

func (p *Processor) crashRole(node *Node, role *lib.Role) (*Node, *Node) {
	if role == nil || !p.durabilitySpec.HasDurabilitySpec(role.Name) {
		return nil, nil
	}
	node.Process.PanicIfFalse(role.Copies == nil || !role.Copies.IsMany(), nil,
		fmt.Sprintf("Crashing one member of the MANY role group %s is not supported yet", role.RefStringShort()))
	crashFork := node.Process.Fork()
	crashFork.Name = "crash"
	crashFork.Labels = append(crashFork.Labels, fmt.Sprintf("crash-%s", role.RefString()))
	crashNode := node.ForkForAlternatePaths(crashFork, fmt.Sprintf("crash-%s", role.RefString()))
	if !p.ShouldScheduleNode(crashNode) {
		return nil, nil
	}
	for i, thread := range crashNode.Threads {
		// Only the crashed instance's threads die. crashNode is a fork, so
		// its frames hold the fork's copies of the roles: compare by type
		// and ID, not by pointer, and not by type alone (which would also
		// kill the threads of every other instance of the role).
		if thread == nil || !sameRoleInstance(thread.currentFrame().obj, role) {
			continue
		}
		crashNode.removeThread(i)
	}
	// Reset ephemeral variables
	p.ResetEphemeralVariables(crashNode, role)
	p.normalizeRoleGroups(crashNode.Process)
	crashNode.Enable()
	// Lifetimes before the pruning, which drops the deleted roles they need.
	p.recordLifetimes(crashNode)
	// A crash state is a state between steps: deleted roles leave the role
	// list, and their ids become free, as in processNode.
	crashNode.Process.pruneDeadRoles()

	failedInvariants := CheckInvariantsWithProber(crashFork, p.makeProber(crashFork))
	p.accumulateExistsWitness(crashFork)
	if len(failedInvariants[0]) > 0 {
		crashNode.Process.FailedInvariants = failedInvariants
		if !p.config.ContinuePathOnInvariantFailures {
			return crashNode, crashNode
		}
	}
	if node.Process.Enabled {
		crashNode.Enable()
	}
	other, ok, canonicalHash := p.findVisitedSymmetric(crashNode, false)
	if ok {
		crashNode.Duplicate(other, true)
		return nil, nil
	}
	crashNode.Attach()
	p.visited[canonicalHash] = crashNode

	// Crash variants have no forks (single deterministic crash continuation),
	// so pass nil. In NEW mode the crash yield-point is queued like any
	// other; in OLD mode YieldNode runs immediately.
	p.publishYieldPoint(crashNode, nil)
	return crashNode, nil
}

func (p *Processor) crashThread(node *Node) {
	if t := node.Process.currentThread(); t.Copies != nil && t.Copies.IsMany() {
		// One copy of a MANY group crashes: the copies left are ONE or
		// MANY, so the crash has two outcomes, as a split does.
		for _, left := range []*lib.CardinalityCounter{lib.NewCardinalityCounter(1), lib.NewCardinalityCounter(2)} {
			crashFork := node.Process.Fork()
			crashFork.Threads[crashFork.Current].Copies = left
			crashFork.CachedHashCode = ""
			p.attachCrashFork(node, crashFork)
		}
		return
	}
	if !node.Process.hasBranches() {
		crashFork := node.Process.Fork()
		crashFork.removeCurrentThread()
		p.attachCrashFork(node, crashFork)
		return
	}
	// With parallel branches, a crash stops one thread. Besides the
	// current thread, each branch forked in this step can crash before its
	// first statement (parallel.go, specs/semantics/parallel/walkthrough/
	// 06-thread-crash.fizz).
	victims := []int{node.Process.Current}
	for _, i := range node.Process.crashCandidates() {
		if i != node.Process.Current {
			victims = append(victims, i)
		}
	}
	for _, i := range victims {
		crashFork := node.Process.Fork()
		crashFork.crashThreadAt(i)
		p.attachCrashFork(node, crashFork)
	}
}

// normalizeRoleGroups merges interchangeable MANY role group instances
// and checks the references to groups, at every state that is stored: a
// yield or a crash.
func (p *Processor) normalizeRoleGroups(proc *Process) {
	if !proc.hasRoleGroups() {
		return
	}
	// Each split mints a fresh role ID; only canonical renaming makes
	// equal groups reached by different paths the same state. Without it
	// the state space never closes.
	proc.PanicIfFalse(!p.disableSymmetryReduction || p.simulation, nil,
		"cardinality.many needs symmetry reduction: without it every split creates a new role ID and the state space is unbounded. Remove --no-symmetry-reduction, or use a fixed number of roles.")
	// A member with an action in flight stays apart from its group, so with
	// no limit on concurrent actions the number of members has no bound.
	if where := p.uncappedConcurrencySetting(); where != "" {
		proc.PanicIfFalse(false, nil, fmt.Sprintf("cardinality.many cannot be used with max_concurrent_actions: -1 (set in %s): "+
			"each member with an action in flight is kept apart from its group, so the state space has no bound. "+
			"Set a fixed max_concurrent_actions, or use a fixed number of roles.", where))
	}
	p.checkManyRoleOptions(proc)
	proc.mergeRoleGroups()
	proc.checkGroupReferences()
}

// attachCrashFork adds crashFork, a copy of node's process with the
// crashed thread gone, as node's crash successor.
func (p *Processor) attachCrashFork(node *Node, crashFork *Process) {
	crashFork.Name = "crash"
	// The crashed thread no longer holds its role: it may merge now.
	p.normalizeRoleGroups(crashFork)
	crashNode := node.ForkForAlternatePaths(crashFork, "crash")
	if !p.ShouldScheduleNode(crashNode) {
		return
	}
	// A crashed thread drops its locals, so roles only they held die here.
	// Lifetimes before the pruning, which drops the deleted roles they need.
	p.recordLifetimes(crashNode)
	// A crash state is a state between steps: the roles that only the
	// crashed thread held leave the role list, and their ids become free,
	// as in processNode.
	crashFork.pruneDeadRoles()
	// TODO: We could just copy the failed invariants from the parent
	// instead of checking again
	CheckInvariantsWithProber(crashFork, p.makeProber(crashFork))
	p.accumulateExistsWitness(crashFork)
	if node.Process.Enabled {
		crashNode.Enable()
	}
	other, ok, canonicalHash := p.findVisitedSymmetric(crashNode, false)
	if ok {
		crashNode.Duplicate(other, true)
		return
	}
	crashNode.Attach()
	p.visited[canonicalHash] = crashNode
	p.publishYieldPoint(crashNode, nil)
	if crashFork.hasBranches() {
		// Another branch forked in this step can crash at the same yield,
		// before its first statement.
		for _, i := range crashFork.crashCandidates() {
			next := crashFork.Fork()
			next.crashThreadAt(i)
			p.attachCrashFork(crashNode, next)
		}
	}
}

// getSymmetryTranslationsWithPerm returns p's hash under each symmetry
// permutation, and the renaming of the permutation with the smallest hash,
// the one minHashCode picks (the first of equal hashes).
func (p *Process) getSymmetryTranslationsWithPerm() ([]string, SymRenaming) {
	p2, refs, permMap, count := getSymmetryPermutations(p)
	p2.RotationalLastAllocated = p.RotationalLastAllocated
	hashes := make([]string, count)
	best := 0
	for i := 0; i < count; i++ {
		hashes[i] = p2.symmetricHashWithoutClone(refs, permMap, i)
		if hashes[i] < hashes[best] {
			best = i
		}
	}
	perm := SymRenaming{}
	if count > 0 {
		for symVal, images := range permMap {
			prefix := symVal.GetPrefix()
			if perm[prefix] == nil {
				perm[prefix] = map[int64]int64{}
			}
			perm[prefix][symVal.GetId()] = images[best].GetId()
		}
	}
	return hashes, perm
}

func (p *Process) minHashCode(hashes []string) string {
	if len(hashes) == 0 {
		return p.HashCode()
	}
	canonical := hashes[0]
	for _, h := range hashes[1:] {
		if h < canonical {
			canonical = h
		}
	}
	return canonical
}

// findVisitedSymmetric looks up a node in the visited map by trying all symmetry
// permutation hashes. Returns the matching node and true if found, nil and false otherwise.
//
// Mid-action steps (step true) are looked up in stepVisited, everything else
// in visited.
func (p *Processor) findVisitedSymmetric(node *Node, step bool) (*Node, bool, string) {
	visited := p.visited
	if step {
		visited = p.stepVisited
	}
	other, ok, hash := p.findVisitedSymmetricState(node, visited)
	if p.guidedTrace == nil {
		return other, ok, hash
	}
	// In trace mode, a state reached at two positions in the trace is two
	// search nodes: thread continuations are not named in the trace, so
	// interleavings of non-atomic actions can reach one state at different
	// trace positions. Key visited by state and trace position.
	hash = fmt.Sprintf("%s#trace%d", hash, node.guidedTrace.GetCurrentIndex())
	other, ok = visited[hash]
	return other, ok, hash
}

func (p *Processor) findVisitedSymmetricState(node *Node, visited map[string]*Node) (*Node, bool, string) {
	// Skip symmetry reduction in simulation mode (we only check one path
	// anyway) or when explicitly disabled. Disabling keeps every persisted
	// state concrete — no canonical renaming of symmetric values/roles —
	// which is required for consumers that replay the graph against a real
	// system (MBT): links reference concrete identities, and a canonically
	// renamed destination state would not match them. Exact-duplicate
	// states still dedup via the plain hash.
	if p.simulation || p.disableSymmetryReduction {
		hash := node.HashCode()
		other, ok := visited[hash]
		return other, ok, hash
	}
	if !p.specUsesSymmetry(node.Process) {
		// Nothing to permute: the one translation getSymmetryTranslationsWithPerm
		// would produce is the state's own hash with roles in canonical
		// order. Compute that directly instead of cloning the state.
		hash := node.canonicalHashWithoutSymmetry()
		other, ok := visited[hash]
		return other, ok, hash
	}
	hashes, perm := node.getSymmetryTranslationsWithPerm()
	node.symCanon = perm
	minHash := node.minHashCode(hashes)
	other, ok := visited[minHash]
	return other, ok, minHash
}

// specUsesSymmetry reports whether the run can hold a symmetric value at
// all. Every symmetric value originates from one of three places: a role
// declared symmetric, the symmetric_values builtin, or a symmetry domain
// constructor; clones, arithmetic and canonicalization only derive new
// values from existing ones. The first is visible in the AST; the other two
// set lib.SymmetryUsed when they run, wherever that happens (top level,
// preinit hook, or inside an action), so this needs no scan of the state.
// A true answer is cached; a false one is re-checked against the flag each
// time, since an action run later may still create the first value. When
// false, findVisitedSymmetric skips the clone-and-permute path, which is
// only an optimization: a missed symmetry costs states, never a verdict.
func (p *Processor) specUsesSymmetry(process *Process) bool {
	if p.usesSymmetry != nil && *p.usesSymmetry {
		return true
	}
	uses := lib.SymmetryUsed()
	if !uses {
		for _, file := range p.Files {
			for _, role := range file.Roles {
				if slices.Contains(role.Modifiers, "symmetric") {
					uses = true
				}
			}
		}
	}
	p.usesSymmetry = &uses
	return uses
}

// canonicalHashWithoutSymmetry is the hash getSymmetryTranslationsWithPerm yields
// for a state with no symmetric values: HashCode with the roles sorted by
// name and ref (step 5 of symmetricHashWithoutClone), computed on the
// state itself. The role order is restored afterwards.
//
// Invariant on return: CachedHashCode holds the canonical hash, the key
// this state has in the visited map, and CachedThreadHashes holds the
// per-thread hashes, which do not depend on role order. HashCode therefore
// keeps returning the canonical value for the rest of the node's life.
// Nothing downstream needs the unsorted-order hash: Node.Duplicate only
// reads CachedThreadHashes, and findVisitedSymmetric clears the cache
// before hashing. Restoring the old value instead would force a full
// rehash on every dedup hit, which is most edges.
func (p *Process) canonicalHashWithoutSymmetry() string {
	origRoles := make([]*lib.Role, len(p.Roles))
	copy(origRoles, p.Roles)
	sort.Slice(p.Roles, func(i, j int) bool {
		if p.Roles[i].Name != p.Roles[j].Name {
			return p.Roles[i].Name < p.Roles[j].Name
		}
		return p.Roles[i].GetRef() < p.Roles[j].GetRef()
	})
	p.CachedHashCode = ""
	hash := p.HashCode()
	copy(p.Roles, origRoles)
	return hash
}

func (p *Process) symmetricHash(permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) string {
	refs := make(map[starlark.Value]starlark.Value)
	p2 := p.CloneWithRefs(permutations, alt, refs)
	return p2.HashCode()
}
func (p *Process) symmetricHashWithoutClone(refs map[starlark.Value]starlark.Value, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) string {

	// 1. Build refMappings (Prefix -> OldID -> NewID)
	// This helps us apply the permutation to all instances of SymmetricValue/Role,
	// not just the ones found as keys in the permutations map.
	refMappings := make(map[string]map[int64]int64)
	for symVal, perm := range permutations {
		prefix := symVal.GetPrefix()
		if refMappings[prefix] == nil {
			refMappings[prefix] = make(map[int64]int64)
		}
		oldRef := symVal.GetId()
		newRef := perm[alt].GetId()
		refMappings[prefix][oldRef] = newRef
	}

	// 1b. Move each rotational domain's last-allocated id with its values.
	// This reads the ids of the values, so it comes before they change.
	origLastAllocated := p.RotationalLastAllocated
	p.RotationalLastAllocated = rotateLastAllocated(origLastAllocated, permutations, alt)

	// 2. Iterate refs to find ALL SymmetricValue and Role pointers, and mutate them if they have a mapping.
	// We track original values to restore them later.
	origSymVals := make(map[*lib.SymmetricValue]int64)

	// Helper to mutate SymmetricValue
	mutateSymValue := func(sv *lib.SymmetricValue) {
		if mapping, ok := refMappings[sv.GetPrefix()]; ok {
			if newId, found := mapping[sv.GetId()]; found {
				if _, recorded := origSymVals[sv]; !recorded {
					origSymVals[sv] = sv.GetId()
					sv.SetId(newId)
				}
			}
		}
	}

	// Iterate over all values in refs (which contains all reachable objects from the clone)
	for _, val := range refs {
		if sv, ok := val.(*lib.SymmetricValue); ok {
			mutateSymValue(sv)
		}
	}

	// 3. (Removed explicit Role mutation loop as Roles now hold the same SymmetricValue pointers)

	// 3b. Repair Starlark Dicts
	// Since we mutated SymmetricValues in-place, any Starlark Dicts using them as keys
	// are now corrupted (keys in wrong hash buckets). We must re-insert entries.
	var dictsToRepair []*starlark.Dict
	for _, val := range refs {
		if d, ok := val.(*starlark.Dict); ok {
			dictsToRepair = append(dictsToRepair, d)
		}
	}
	repairDicts := func() {
		for _, d := range dictsToRepair {
			items := d.Items()
			d.Clear()
			for _, item := range items {
				d.SetKey(item[0], item[1])
			}
		}
	}
	repairDicts()

	// 4. Update ChannelMessage receivers (String update)
	// We construct a replacement map for strings "Name#OldID" -> "Name#NewID"
	replacements := make(map[string]string)
	for prefix, mapping := range refMappings {
		for oldRef, newRef := range mapping {
			// Role.RefStringShort is "Name#Ref"
			oldStr := fmt.Sprintf("%s#%d", prefix, oldRef)
			newStr := fmt.Sprintf("%s#%d", prefix, newRef)
			replacements[oldStr] = newStr
		}
	}

	origReceivers := make(map[*ChannelMessage]string)
	for _, msgs := range p.ChannelMessages {
		for _, msg := range msgs {
			if newReceiver, ok := replacements[msg.receiver]; ok {
				origReceivers[msg] = msg.receiver
				msg.receiver = newReceiver
			}
		}
	}

	// 5. Sort p.Roles to ensure canonical order
	// This is necessary because p.Roles is a slice and its order affects the state representation.
	// We sort by Name then Ref.
	origRoles := make([]*lib.Role, len(p.Roles))
	copy(origRoles, p.Roles)
	sort.Slice(p.Roles, func(i, j int) bool {
		if p.Roles[i].Name != p.Roles[j].Name {
			return p.Roles[i].Name < p.Roles[j].Name
		}
		return p.Roles[i].GetRef() < p.Roles[j].GetRef()
	})

	// 6. Compute Hash
	p.CachedHashCode = ""
	p.CachedThreadHashes = nil
	p.Heap.CachedHashCode = ""
	hash1 := p.HashCode()

	// 7. Restore Everything
	copy(p.Roles, origRoles)
	p.RotationalLastAllocated = origLastAllocated
	for msg, oldReceiver := range origReceivers {
		msg.receiver = oldReceiver
	}
	for sv, oldId := range origSymVals {
		sv.SetId(oldId)
	}
	// No need to restore explicit Role refs

	// Repair Dicts again to restore original state validity
	repairDicts()

	return hash1

}

// rotateLastAllocated returns last, the id fresh() last gave out in each
// rotational domain, as permutation alt sees it. fresh() gives out the next
// free id after that one, so the id has to turn with the domain's values
// for two states that are rotations of each other to hash alike. A domain
// that never allocated counts from the id before 0. A domain with no value
// left is left out: all its rotations are the same state.
func rotateLastAllocated(last map[string]int64, permutations map[*lib.SymmetricValue][]*lib.SymmetricValue, alt int) map[string]int64 {
	type pair struct{ from, to int64 }
	pairs := make(map[string][]pair)
	limits := make(map[string]int64)
	for symVal, perm := range permutations {
		if symVal.Kind == lib.SymmetryKindRotational && symVal.Limit > 0 {
			pairs[symVal.GetPrefix()] = append(pairs[symVal.GetPrefix()], pair{symVal.GetId(), perm[alt].GetId()})
			limits[symVal.GetPrefix()] = int64(symVal.Limit)
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	rotated := make(map[string]int64, len(pairs))
	for name, ps := range pairs {
		limit := limits[name]
		mod := func(n int64) int64 { return (n%limit + limit) % limit }
		id, ok := last[name]
		if !ok {
			if int64(len(ps)) == limit {
				// Every id is in use without one ever being allocated: a
				// materialized domain, where fresh() can never give one out.
				continue
			}
			id = limit - 1
		}
		// A rotation adds the same shift to every value. Otherwise alt is a
		// reflection, which maps v to c - v for one c.
		shift := mod(ps[0].to - ps[0].from)
		reflected := false
		for _, p := range ps {
			if mod(p.to-p.from) != shift {
				reflected = true
				break
			}
		}
		if reflected {
			rotated[name] = mod(ps[0].to + ps[0].from - id)
		} else {
			rotated[name] = mod(id + shift)
		}
	}
	return rotated
}

func (p *Process) GetSymmetryRoles() []*lib.SymmetricValues {
	m := make(map[string][]*lib.SymmetricValue)
	for _, role := range p.Roles {
		if role != nil && role.IsSymmetric() {
			sv, ok := role.GetId().(*lib.SymmetricValue)
			if ok {
				m[role.Name] = append(m[role.Name], sv)
			}
		}
	}
	roleSymValues := make([]*lib.SymmetricValues, 0, len(m))
	for _, values := range m {
		roleSymValues = append(roleSymValues, lib.NewSymmetricValues(values))
	}
	return roleSymValues
}

func (p *Process) addChannelMessage(channel *lib.Channel, roleShortRef string, frame *CallFrame, name string, vars starlark.StringDict) {
	newMsg := &ChannelMessage{
		receiver: roleShortRef,
		frame:    frame,
		function: name,
		params:   vars,
	}
	if msgs, ok := p.ChannelMessages[channel.Id]; ok {
		msgs = append(msgs, newMsg)
		p.ChannelMessages[channel.Id] = msgs
	} else {
		p.ChannelMessages[channel.Id] = []*ChannelMessage{newMsg}
	}
}

func getSymmetryPermutations(process *Process) (*Process, map[starlark.Value]starlark.Value, map[*lib.SymmetricValue][]*lib.SymmetricValue, int) {
	var values [][]*lib.SymmetricValue
	var usedValues [][]*lib.SymmetricValue

	// Static mappings for ordinal (rank squash) and interval (zero-shift).
	// These have a single canonical form, so they're appended to each permutation.
	type staticMapping struct {
		used      []*lib.SymmetricValue
		canonical []*lib.SymmetricValue
	}
	var postProcessingMappings []staticMapping
	// rotationalExtraMappings holds additional shift alternatives for tied pivots/reflections.
	// Each entry is a list of extra staticMappings for one domain with alternatives.
	var rotationalExtraMappings [][]staticMapping
	// extraMappingForPost maps postProcessingMappings index to the rotationalExtraMappings index.
	extraMappingForPost := make(map[int]int)
	var p2 *Process
	var refs map[starlark.Value]starlark.Value
	if canonicalizeSymmetricValues {
		// Collect symmetric values using clone-based approach (single clone to get actual pointers)
		// This replaces both getUsedSymmetricValues() (StateVisitor) and GetSymmetryRoles()
		var allUsedValues [][]*lib.SymmetricValue
		p2, refs, allUsedValues = process.getUsedSymmetricValuesFromClone()

		// Build domain map from globals for accessing Reflection flag
		domainMap := make(map[string]*lib.SymmetryDomain)
		for _, val := range process.Heap.globals {
			if domain, ok := val.(*lib.SymmetryDomain); ok {
				domainMap[domain.Name] = domain
			}
		}

		// Segregate by symmetry kind:
		// - Nominal: permute all N! orderings to find canonical hash
		// - Ordinal: static identity mapping (rank squash to 0..N-1)
		// - Interval: static zero-shift mapping (translate so min becomes 0)
		for _, used := range allUsedValues {
			if len(used) == 0 {
				continue
			}
			kind := used[0].GetKind()
			prefix := used[0].GetPrefix()
			canonical := make([]*lib.SymmetricValue, len(used))
			for j := 0; j < len(used); j++ {
				canonical[j] = lib.NewSymmetricValueWithKind(prefix, int64(j), kind)
			}

			if kind == lib.SymmetryKindOrdinal {
				domain := domainMap[prefix]
				if domain != nil && domain.Reflection {
					// Ordinal with reflection: forward (0..N-1) and reverse (N-1..0)
					usedIDs := make([]int64, len(used))
					for j, v := range used {
						usedIDs[j] = v.GetId()
					}
					fwd, rev, tied := lib.GetOrdinalReflectionCandidates(usedIDs, domain.Limit)
					_ = fwd // forward is same as canonical (0..N-1)
					postProcessingMappings = append(postProcessingMappings, staticMapping{used: used, canonical: canonical})
					if tied {
						// Add reverse mapping as extra alternative
						revCanonical := make([]*lib.SymmetricValue, len(used))
						for j := range used {
							revCanonical[j] = lib.NewSymmetricValueWithKind(prefix, rev[j], kind)
						}
						extraMappings := []staticMapping{{used: used, canonical: revCanonical}}
						extraMappingForPost[len(postProcessingMappings)-1] = len(rotationalExtraMappings)
						rotationalExtraMappings = append(rotationalExtraMappings, extraMappings)
					}
				} else {
					postProcessingMappings = append(postProcessingMappings, staticMapping{used: used, canonical: canonical})
				}
			} else if kind == lib.SymmetryKindInterval {
				// Interval symmetry: zero-shift (translate so min becomes 0).
				// This preserves distances between values, unlike permutation.
				minID := used[0].GetId() // used is sorted, so first element is min
				domain := domainMap[prefix]
				if domain != nil && domain.Reflection {
					usedIDs := make([]int64, len(used))
					for j, v := range used {
						usedIDs[j] = v.GetId()
					}
					fwd, rev, tied := lib.GetIntervalReflectionCandidates(usedIDs)
					if rev != nil && fwd == nil {
						// Reverse wins
						revCanonical := make([]*lib.SymmetricValue, len(used))
						for j := range used {
							revCanonical[j] = lib.NewSymmetricValueWithKind(prefix, rev[j], kind)
						}
						postProcessingMappings = append(postProcessingMappings, staticMapping{used: used, canonical: revCanonical})
					} else if fwd != nil && !tied {
						// Forward wins
						shifted := make([]*lib.SymmetricValue, len(used))
						for j := range used {
							shifted[j] = lib.NewSymmetricValueWithKind(prefix, fwd[j], kind)
						}
						postProcessingMappings = append(postProcessingMappings, staticMapping{used: used, canonical: shifted})
					} else {
						// Tied: forward as base, reverse as extra
						shifted := make([]*lib.SymmetricValue, len(used))
						for j := range used {
							shifted[j] = lib.NewSymmetricValueWithKind(prefix, fwd[j], kind)
						}
						postProcessingMappings = append(postProcessingMappings, staticMapping{used: used, canonical: shifted})
						revCanonical := make([]*lib.SymmetricValue, len(used))
						for j := range used {
							revCanonical[j] = lib.NewSymmetricValueWithKind(prefix, rev[j], kind)
						}
						extraMappingForPost[len(postProcessingMappings)-1] = len(rotationalExtraMappings)
						rotationalExtraMappings = append(rotationalExtraMappings, []staticMapping{{used: used, canonical: revCanonical}})
					}
				} else {
					shifted := make([]*lib.SymmetricValue, len(used))
					for j := 0; j < len(used); j++ {
						shifted[j] = lib.NewSymmetricValueWithKind(prefix, used[j].GetId()-minID, kind)
					}
					postProcessingMappings = append(postProcessingMappings, staticMapping{used: used, canonical: shifted})
				}
			} else if kind == lib.SymmetryKindRotational {
				// Rotational symmetry: find canonical rotation(s)
				limit := used[0].Limit
				usedIDs := make([]int64, len(used))
				for j, v := range used {
					usedIDs[j] = v.GetId()
				}
				lim := int64(limit)

				domain := domainMap[prefix]
				if domain != nil && domain.Reflection {
					// Rotational with reflection
					candidates := lib.GetCanonicalRotationsWithReflection(usedIDs, limit)
					// First candidate is the base mapping
					first := candidates[0]
					shifted := make([]*lib.SymmetricValue, len(used))
					for j, v := range used {
						val := v.GetId()
						if first.Reflected {
							val = (lim - val) % lim
						}
						shifted[j] = lib.NewRotationalSymmetricValue(prefix, ((val+first.Shift)%lim+lim)%lim, limit)
					}
					postProcessingMappings = append(postProcessingMappings, staticMapping{used: used, canonical: shifted})

					if len(candidates) > 1 {
						extraMappings := make([]staticMapping, 0, len(candidates)-1)
						for _, c := range candidates[1:] {
							sh := make([]*lib.SymmetricValue, len(used))
							for j, v := range used {
								val := v.GetId()
								if c.Reflected {
									val = (lim - val) % lim
								}
								sh[j] = lib.NewRotationalSymmetricValue(prefix, ((val+c.Shift)%lim+lim)%lim, limit)
							}
							extraMappings = append(extraMappings, staticMapping{used: used, canonical: sh})
						}
						extraMappingForPost[len(postProcessingMappings)-1] = len(rotationalExtraMappings)
						rotationalExtraMappings = append(rotationalExtraMappings, extraMappings)
					}
				} else {
					shifts := lib.GetCanonicalRotations(usedIDs, limit)
					// Single canonical rotation — static mapping
					shift := shifts[0]
					shifted := make([]*lib.SymmetricValue, len(used))
					for j, v := range used {
						shifted[j] = lib.NewRotationalSymmetricValue(prefix, ((v.GetId()+shift)%lim+lim)%lim, limit)
					}
					postProcessingMappings = append(postProcessingMappings, staticMapping{used: used, canonical: shifted})

					// If multiple tied pivots, add extra alternatives
					if len(shifts) > 1 {

						extraMappings := make([]staticMapping, 0, len(shifts)-1)
						for _, s := range shifts[1:] {
							sh := make([]*lib.SymmetricValue, len(used))
							for j, v := range used {
								sh[j] = lib.NewRotationalSymmetricValue(prefix, ((v.GetId()+s)%lim+lim)%lim, limit)
							}
							extraMappings = append(extraMappings, staticMapping{used: used, canonical: sh})
						}
						extraMappingForPost[len(postProcessingMappings)-1] = len(rotationalExtraMappings)
						rotationalExtraMappings = append(rotationalExtraMappings, extraMappings)
					}
				}
			} else {
				values = append(values, canonical)
				usedValues = append(usedValues, used)
			}
		}
	} else {
		// Use all symmetric values from the definition
		defs := process.Heap.GetSymmetryDefs()

		for _, def := range defs {
			v := make([]*lib.SymmetricValue, def.Len())
			for j := 0; j < def.Len(); j++ {
				v[j] = def.Index(j)
			}
			slices.SortFunc(v, lib.CompareStringer[*lib.SymmetricValue])

			// If canonicalization is disabled, we treat everything as nominal (full permutation)
			// to be safe, or we could potentially return identity for ordinal.
			// Current behavior matches existing logic: everything effectively permutes.
			values = append(values, v)
			usedValues = append(usedValues, v)
		}
	}

	// Note: Symmetric roles are now included via getUsedSymmetricValuesFromClone()
	// which extracts them from refs during the preliminary clone.
	// No need for separate GetSymmetryRoles() call.

	// Generate all permutations
	permutations := lib.GenerateAllPermutations(values)
	v := make([][]*lib.SymmetricValue, len(permutations))
	for i, permutation := range permutations {
		v[i] = slices.Concat(permutation...)
	}

	// Build permutation map - usedValues already contains actual pointers from clone
	permMap := make(map[*lib.SymmetricValue][]*lib.SymmetricValue)
	actualKeys := make([]*lib.SymmetricValue, 0)
	for _, used := range usedValues {
		actualKeys = append(actualKeys, used...)
	}

	// Compute the total number of rotational alternatives (cross product of tied pivots)
	rotationalMultiplier := 1
	for _, extras := range rotationalExtraMappings {
		rotationalMultiplier *= (1 + len(extras)) // 1 for base + len(extras) for additional shifts
	}

	totalCount := len(v) * rotationalMultiplier
	if totalCount == 0 && len(postProcessingMappings) > 0 {
		// No nominal permutations but we have static mappings
		totalCount = rotationalMultiplier
	}

	if rotationalMultiplier <= 1 {
		// No rotational ties — simple path
		for idx := 0; idx < len(v); idx++ {
			symVals := v[idx]
			for j, symVal := range symVals {
				if j < len(actualKeys) {
					permMap[actualKeys[j]] = append(permMap[actualKeys[j]], symVal)
				}
			}
			for _, mapping := range postProcessingMappings {
				for k, usedVal := range mapping.used {
					if k < len(mapping.canonical) {
						permMap[usedVal] = append(permMap[usedVal], mapping.canonical[k])
					}
				}
			}
		}
	} else {
		// Rotational ties: replicate permutations for each combination of rotational shifts.
		// Build all rotational shift combinations.
		type rotChoice struct {
			used      []*lib.SymmetricValue
			canonical []*lib.SymmetricValue
		}
		// For each domain with ties, collect all shift options (base + extras)
		var rotOptions [][]rotChoice
		for idx, mapping := range postProcessingMappings {
			if extraIdx, ok := extraMappingForPost[idx]; ok {
				opts := []rotChoice{{used: mapping.used, canonical: mapping.canonical}}
				for _, extra := range rotationalExtraMappings[extraIdx] {
					opts = append(opts, rotChoice{used: extra.used, canonical: extra.canonical})
				}
				rotOptions = append(rotOptions, opts)
			}
		}

		// Generate all combinations of rotational choices
		rotCombinations := [][]rotChoice{{}}
		for _, opts := range rotOptions {
			var newCombos [][]rotChoice
			for _, combo := range rotCombinations {
				for _, opt := range opts {
					newCombo := make([]rotChoice, len(combo)+1)
					copy(newCombo, combo)
					newCombo[len(combo)] = opt
					newCombos = append(newCombos, newCombo)
				}
			}
			rotCombinations = newCombos
		}

		basePerms := len(v)
		if basePerms == 0 {
			basePerms = 1
		}

		for _, combo := range rotCombinations {
			for idx := 0; idx < len(v); idx++ {
				symVals := v[idx]
				for j, symVal := range symVals {
					if j < len(actualKeys) {
						permMap[actualKeys[j]] = append(permMap[actualKeys[j]], symVal)
					}
				}
				// Append static mappings that don't have extra alternatives
				for mi, mapping := range postProcessingMappings {
					if _, hasExtras := extraMappingForPost[mi]; hasExtras {
						continue
					}
					for k, usedVal := range mapping.used {
						if k < len(mapping.canonical) {
							permMap[usedVal] = append(permMap[usedVal], mapping.canonical[k])
						}
					}
				}
				// Append alternative mappings from this combination
				for _, rc := range combo {
					for k, usedVal := range rc.used {
						if k < len(rc.canonical) {
							permMap[usedVal] = append(permMap[usedVal], rc.canonical[k])
						}
					}
				}
			}
			if len(v) == 0 {
				// Only static mappings, no nominal permutations
				for mi, mapping := range postProcessingMappings {
					if _, hasExtras := extraMappingForPost[mi]; hasExtras {
						continue
					}
					for k, usedVal := range mapping.used {
						if k < len(mapping.canonical) {
							permMap[usedVal] = append(permMap[usedVal], mapping.canonical[k])
						}
					}
				}
				for _, rc := range combo {
					for k, usedVal := range rc.used {
						if k < len(rc.canonical) {
							permMap[usedVal] = append(permMap[usedVal], rc.canonical[k])
						}
					}
				}
			}
		}
	}

	finalCount := totalCount
	if finalCount == 0 {
		finalCount = len(v)
	}
	return p2, refs, permMap, finalCount
}

func (p *Processor) processInit(node *Node) bool {
	node.Process.removeCurrentThread()
	// This is init node, generate a fork for each action in the file
	for i, action := range p.Files[0].Actions {
		newNode := node.ForkForAction(nil, nil, action)
		//newNode.Process.removeCurrentThread()
		thread := newNode.Process.NewThread()
		//thread := newNode.currentThread()
		thread.currentFrame().pc = fmt.Sprintf("Actions[%d]", i)
		thread.currentFrame().Name = action.Name
		if p.ShouldScheduleNode(newNode) {
			p.extendPath(node, newNode, action.Name)
			p.breakParentRef(newNode)
			p.enqueueScheduled(newNode)
		}
	}
	return false
}

func (p *Processor) YieldNode(node *Node) {

	for i, thread := range node.Threads {
		if thread == nil || thread.currentPc() == "" {
			continue
		}
		name := fmt.Sprintf("thread-%d", i)
		newNode := node.ForkForAlternatePaths(thread.Process.Fork(), name)
		newNode.Current = i
		newNode.Inbound[len(newNode.Inbound)-1].ReqId = i
		newNode.ThreadProgress = true
		if p.ShouldScheduleNode(newNode) {
			p.inheritPath(node, newNode)
			p.breakParentRef(newNode)
			p.enqueueScheduled(newNode)
		}
	}
	p.scheduleChannelMessages(node)
	if node.actionDepth >= int(p.config.Options.MaxActions) ||
		(p.config.Options.MaxConcurrentActions > 0 && node.ordinaryThreadsCount() >= int(p.config.Options.MaxConcurrentActions)) {
		return
	}

	for i, action := range p.Files[0].Actions {
		p.scheduleAction(node, nil, nil, 0, action, i)
	}
	if len(node.Roles) > 0 {
		p.scheduleRoleActions(node, nil)
	}

}

func (p *Processor) scheduleRoleActions(node *Node, process *Process) {
	roleMap := make(map[string]int)
	for i, role := range p.Files[0].Roles {
		roleMap[role.Name] = i
	}
	for _, role := range node.Roles {
		if role == nil {
			continue
		}
		if _, ok := roleMap[role.Name]; !ok {
			panic("Role not found: " + role.Name)
		}
		index := roleMap[role.Name]
		roleAst := p.Files[0].Roles[index]
		for i, action := range roleAst.Actions {
			p.scheduleAction(node, process, role, index, action, i)
		}
	}
}

func (p *Processor) YieldFork(node *Node, process *Process) {
	for i, thread := range process.Threads {
		if thread == nil || thread.currentPc() == "" {
			continue
		}
		name := fmt.Sprintf("thread-%d", i)
		newNode := node.ForkForAlternatePaths(thread.Process.Fork(), name)
		newNode.Current = i
		newNode.Inbound[len(newNode.Inbound)-1].ReqId = i
		newNode.ThreadProgress = true
		if p.ShouldScheduleNode(newNode) {
			p.inheritPath(node, newNode)
			p.breakParentRef(newNode)
			p.enqueueScheduled(newNode)
		}
	}
	p.scheduleChannelMessages(node)
	if node.actionDepth >= int(p.config.Options.MaxActions) ||
		(p.config.Options.MaxConcurrentActions > 0 && process.ordinaryThreadsCount() >= int(p.config.Options.MaxConcurrentActions)) {

		return
	}
	for i, action := range p.Files[0].Actions {
		p.scheduleAction(node, process, nil, 0, action, i)
	}

	if len(node.Roles) > 0 {
		p.scheduleRoleActions(node, process)
	}
}

func (p *Processor) scheduleChannelMessages(node *Node) {
	for i, msgs := range node.ChannelMessages {
		for j, _ := range msgs {
			linkName := fmt.Sprintf("channel-%d-message-%d", i, j)
			newNode := node.ForkForAlternatePaths(node.Process.Fork(), linkName)
			newMsg := newNode.ChannelMessages[i][j]
			newNode.ChannelMessages[i] = append(newNode.ChannelMessages[i][:j], newNode.ChannelMessages[i][j+1:]...)
			thread := newNode.Process.NewThread()
			newNode.Inbound[0].ReqId = newNode.Process.Current
			thread.Stack.Pop()

			frame := newMsg.Frame()

			thread.Stack.Push(frame)
			if p.ShouldScheduleNode(newNode) {
				// Channel-message links are matched against the trace
				// during replay (unlike thread-X which are auto-scheduled),
				// so they must be in the trace.
				p.extendPath(node, newNode, linkName)
				p.breakParentRef(newNode)
				p.enqueueScheduled(newNode)
			}

			// TODO(jp): Handle the case where the messages get dropped
			// It could be done here at the time of processing the message
			// or at the time of sending the message itself.
		}
	}
}

func (p *Processor) scheduleAction(node *Node, process *Process, role *lib.Role, roleIndex int,
	action *ast.Action, actionIndex int) {
	statProcess := process
	if process == nil {
		statProcess = node.Process
	}
	if action.Name == "Init" {
		return
	}

	if p.ExceedsActionCountLimits(action, statProcess, role) {
		return
	}

	if p.lazyForks {
		if role != nil {
			found := false
			for _, r := range statProcess.Roles {
				if r != nil && r.RefStringShort() == role.RefStringShort() {
					found = true
					break
				}
			}
			if !found {
				return
			}
		}
		p.enqueueScheduled(node.newLazyActionNode(statProcess, role, roleIndex, action, actionIndex))
		return
	}

	newNode := node.ForkForAction(process, role, action)
	thread := newNode.Process.NewThread()
	//newNode.Process.Current = len(newNode.Process.Threads) - 1
	newNode.Inbound[0].ReqId = newNode.Process.Current
	newNode.Process.Fairness = action.Fairness.GetLevel()
	thread.Fairness = action.Fairness.GetLevel()

	frame := thread.currentFrame()
	if role != nil {
		for _, r := range newNode.Roles {
			if r != nil && r.RefStringShort() == role.RefStringShort() {
				frame.obj = r
				break
			}
		}
		if frame.obj == nil {
			// This happens when a node is removed from the heap. But we cannot remove the node from
			// the old node's `roles` list. So, we filter it out here.
			return
		}
		frame.pc = fmt.Sprintf("Roles[%d].Actions[%d]", roleIndex, actionIndex)
		frame.Name = role.Name + "." + action.Name
	} else {
		frame.pc = fmt.Sprintf("Actions[%d]", actionIndex)
		frame.Name = action.Name
	}
	newNode.Process.Action = frame.Name
	if p.cappedCopies(action.Name, role) {
		thread.Copies = lib.NewCardinalityCounter(1)
	}

	if p.ShouldScheduleNode(newNode) {
		// In no_graph mode, extend the lightweight action-name chain before
		// breakParentRef nils the back-reference.
		actionLabel := action.Name
		if role != nil {
			actionLabel = role.RefStringShort() + "." + action.Name
		}
		p.extendPath(node, newNode, actionLabel)
		p.breakParentRef(newNode)
		p.enqueueScheduled(newNode)
	}
}

func (p *Processor) ExceedsActionCountLimits(action *ast.Action, statProcess *Process, role *lib.Role) bool {
	actionName := action.Name
	if role != nil {
		actionName = role.RefStringShort() + "." + actionName
	}
	concurrentStats := make(map[string]int)

	// An action run holds its slot until every thread it forked has
	// ended, even after its root thread has: count each run once, by its
	// root thread's Id (specs/semantics/parallel/walkthrough/08-action-slot.fizz).
	counted := make(map[int]bool)
	for _, thread := range statProcess.GetThreads() {
		if counted[thread.instanceId()] {
			continue
		}
		counted[thread.instanceId()] = true
		name := thread.actionName()
		obj := thread.slotRole()
		concurrentStats[name]++
		nameParts := strings.Split(name, ".")
		if len(nameParts) > 1 && obj != nil {
			concurrentStats[nameParts[0]+"#."+nameParts[1]]++
			concurrentStats[obj.RefStringShort()+"."+nameParts[1]]++
		}
	}
	//fmt.Println("Concurrent stats", concurrentStats, actionName, concurrentStats[actionName], p.config.ActionOptions[actionName])
	if p.config.ActionOptions[actionName] != nil &&
		int(p.config.ActionOptions[actionName].MaxActions) > 0 && statProcess.Stats.Counts[actionName] >= int(p.config.ActionOptions[actionName].MaxActions) {
		return true
	}
	if p.config.ActionOptions[actionName] != nil &&
		int(p.config.ActionOptions[actionName].GetMaxConcurrentActions()) > 0 && concurrentStats[actionName] >= int(p.config.ActionOptions[actionName].GetMaxConcurrentActions()) {
		return true
	}
	if role == nil {
		return false
	}
	if p.config.ActionOptions[role.Name+"#."+action.Name] != nil {
		perRoleActionLimit := p.config.ActionOptions[role.Name+"#."+action.Name].MaxActions
		perRoleActionConcurrency := p.config.ActionOptions[role.Name+"#."+action.Name].GetMaxConcurrentActions()
		//fmt.Println("Per role action limit", role.Name + "#." + action.Name, perRoleActionLimit)
		if int(perRoleActionLimit) > 0 && statProcess.Stats.Counts[actionName] >= int(perRoleActionLimit) {
			return true
		}
		if int(perRoleActionConcurrency) > 0 && concurrentStats[actionName] >= int(perRoleActionConcurrency) {
			return true
		}
	}
	actionName = role.Name + "." + action.Name
	if p.config.ActionOptions[actionName] == nil {
		return false
	}
	actionCount := 0
	for k, count := range statProcess.Stats.Counts {

		if strings.HasPrefix(k, role.Name+"#") && strings.HasSuffix(k, "."+action.Name) {
			actionCount += count
		}
	}
	if p.config.ActionOptions[actionName] != nil &&
		int(p.config.ActionOptions[actionName].MaxActions) > 0 &&
		actionCount >= int(p.config.ActionOptions[actionName].MaxActions) {
		//fmt.Println("Exceeds action count limit", actionName, actionCount, role.RefStringShort(), action.Name)
		return true
	}
	if p.config.ActionOptions[actionName] != nil &&
		int(p.config.ActionOptions[actionName].GetMaxConcurrentActions()) > 0 &&
		concurrentStats[actionName] >= int(p.config.ActionOptions[actionName].GetMaxConcurrentActions()) {
		//fmt.Println("Exceeds concurrent action count limit", actionName, concurrentStats[actionName])
		return true
	}

	return false
}

func (p *Processor) Stop() {
	p.stopped = true
}

func (p *Processor) Stopped() bool {
	return p.stopped
}

func (p *Processor) checkLiveness(node *Node) (*InvariantPosition, *Node, bool) {
	// Iterate over all files and their invariants
	for i, file := range p.Files {
		for j, invariant := range file.Invariants {
			// Check if the invariant contains the "eventually" operator
			hasEventually := slices.Contains(invariant.TemporalOperators, "eventually") || invariant.Eventually
			if !hasEventually {
				// Skip if the invariant does not involve liveness
				continue
			}

			// Determine if the invariant is "eventually always" or "always eventually"
			eventuallyAlways := false
			alwaysEventually := false

			// Handle block-based or operator-based invariants
			if invariant.Block == nil {
				if invariant.Always && invariant.Eventually {
					alwaysEventually = true
				} else if invariant.Eventually && invariant.GetNested().GetAlways() {
					eventuallyAlways = true
				}
			} else {
				// Check the order of temporal operators to identify liveness type
				if slices.Contains(invariant.TemporalOperators, "eventually") &&
					invariant.TemporalOperators[0] == "eventually" && invariant.TemporalOperators[1] == "always" {
					eventuallyAlways = true
				} else if slices.Contains(invariant.TemporalOperators, "eventually") &&
					invariant.TemporalOperators[0] == "always" && invariant.TemporalOperators[1] == "eventually" {
					alwaysEventually = true
				}
			}

			// Check Witness for "eventually always" or "always eventually"
			if eventuallyAlways {
				// Check if invariant eventually holds and remains true forever after some point
				if failedNode, ok := p.checkEventuallyAlways(i, j, node); !ok {
					return NewInvariantPosition(i, j), failedNode, false
				}
			} else if alwaysEventually {
				// Check if the invariant holds infinitely often
				if failedNode, ok := p.checkAlwaysEventually(i, j, node); !ok {
					return NewInvariantPosition(i, j), failedNode, false
				}
			}
		}
	}

	// If no invariant failed, return success
	return nil, nil, true
}

// Helper to check "eventually always" (<>[]) property
func (p *Processor) checkEventuallyAlways(fileIndex, invariantIndex int, node *Node) (*Node, bool) {
	// Iterate through the outbound links of the cycle
	currentNode := node
	visited := make(map[*Node]bool)
	for {
		if visited[currentNode] {
			break
		}
		visited[currentNode] = true
		// Check if the invariant becomes permanently true at some point
		if !currentNode.Process.Witness[fileIndex][invariantIndex] {
			// If the invariant is false at this node, the "eventually always" condition fails
			return currentNode, false
		}

		// Move to the next node in the cycle
		if len(currentNode.Outbound) == 0 {
			break
		}
		nextNode := currentNode.Outbound[0].Node
		// Break if we detect a cycle back to the initial node
		if nextNode == node {
			break
		}
		currentNode = nextNode
	}

	// If we completed the cycle and the invariant was true throughout, return success
	return nil, true
}

// Helper to check "always eventually" ([]<>) property
func (p *Processor) checkAlwaysEventually(fileIndex, invariantIndex int, node *Node) (*Node, bool) {
	// Iterate through the outbound links of the cycle
	currentNode := node
	visited := make(map[*Node]bool)
	for {
		if visited[currentNode] {
			// If we revisit a node, we can stop checking
			break
		}
		visited[currentNode] = true
		// Check if the invariant is true at least once in this cycle (eventually reappears)
		if currentNode.Process.Witness[fileIndex][invariantIndex] {
			// The invariant was true at some point, so "always eventually" holds
			return nil, true
		}

		// Move to the next node in the cycle
		if len(currentNode.Outbound) == 0 {
			break
		}
		nextNode := currentNode.Outbound[0].Node
		// Break if we detect a cycle back to the initial node
		if nextNode == node {
			break
		}
		currentNode = nextNode
	}

	// If the invariant was never true in the cycle, it fails
	return currentNode, false
}

func (p *Processor) ResetEphemeralVariables(node *Node, oldRole *lib.Role) {
	var role *lib.Role
	for _, r := range node.Roles {
		if r.RefStringShort() == oldRole.RefStringShort() {
			role = r
			break
		}
	}
	if role == nil {
		return
	}
	for _, fieldName := range role.InitValues.AttrNames() {
		attr, _ := role.InitValues.Attr(fieldName)
		role.Fields.SetField(fieldName, attr)
	}
}

func (p *Processor) shouldThreadCrash(node *Node) bool {
	if node.Process.GetThreadsCount() == 0 || node.Process.Current == -1 || !p.config.Options.GetCrashOnYield() {
		return false
	}
	frameName := node.Process.currentThread().Stack.RawArray()[0].Name

	if p.config.ActionOptions[frameName] != nil && p.config.ActionOptions[frameName].CrashOnYield != nil && !p.config.ActionOptions[frameName].GetCrashOnYield() {
		return false
	}
	return true
}

func captureStackTrace() string {
	if !enableCaptureStackTrace {
		return ""
	}
	const depth = 32
	var pcs [depth]uintptr
	n := runtime.Callers(2, pcs[:])
	if n == 0 {
		return "Unable to capture stack trace"
	}

	var sb strings.Builder
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		fmt.Fprintf(&sb, "- %s:%d %s\n", frame.File, frame.Line, frame.Function)
		if !more {
			break
		}
	}

	return sb.String()
}
