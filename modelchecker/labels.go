package modelchecker

// Block labels and the `threads` builtin module.
//
// A block can be named with `txn:` (one label; nest for more); it inherits the
// enclosing flow. The
// threads module answers questions about where threads are paused:
//
//	threads.inside("Server.Pass.txn", role=None)  the threads inside the block
//	threads.inside("Server.Pass", role=None)      the threads in that action or func
//	threads.at("Server.Pass.txn", role=None)      the threads about to enter it
//
// Each returns a thread group; bool(g), g.count() and g.cardinality() ask
// whether it has any threads, how many, and the same as 0/1/MANY.
//
// The answers are computed from each frame's program counter, which is
// already part of the state, so labels add no state of their own.
//
// A frame is inside a labeled block when its pc is strictly within the
// block's path: the block has been entered and its end has not been reached.
// A thread paused just before the labeled statement has a pc equal to the
// statement's path, not the block's, so it is outside. A thread that has run
// the block's last statement has moved past the block: yields drain the
// end-of-block markers, so a paused thread's pc is the statement it runs
// next.
//
// A path without a label names the whole body of the action or function,
// so inside("Server.Pass") means a Pass is in progress.
//
// A frame is at a labeled block when its next step enters it: its pc is the
// labeled statement. A thread paused in a function called from the labeled
// block's first statement is inside the block, not at it. This is how
// waiting threads are counted: a thread blocked on the label's first require
// is at it. It is false when the next step is not fixed yet: at a loop
// statement (the loop may run again), at a parallel join with branches left,
// and before an action or function starts. at needs a label: a whole action
// or function has no statement to be at.

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"
)

// labelTarget is what a query path names: an action or function, or a
// labeled block in one.
type labelTarget struct {
	fileIndex int
	role      string // "" for a top-level action or function
	scope     string // the action or function: "Role.Name" or "Name"
	label     string // "" when the path names the whole action or function
	prefix    string // a frame matches when its pc has this prefix
	exact     string // ... or equals this (the def itself, before its block)
	stmt      string // the labeled statement (block minus .Block); "" without a label
}

// labelIndex maps every valid query path ("Server.Pass", "Server.Pass.txn",
// "Global", "Global.g") to its target. A query is one map lookup.
//
// Two targets can produce the same path: a top-level action Server with a
// label Pass, and role Server's action Pass, are both "Server.Pass". Such a
// clash is an error when the spec loads if a label is involved, so specs
// without labels are never affected. A clash of two unlabeled paths (two
// actions with the same name) is kept as ambiguous and is an error only if
// a query uses that path.
type labelIndex struct {
	targets   map[string]*labelTarget
	ambiguous map[string]bool
	err       error
}

// getLabelIndex returns the run's label index. It is built on first use and
// kept on the Evaluator, which every process of a run shares (forks copy
// the pointer), so it lives exactly as long as the run.
func getLabelIndex(p *Process) *labelIndex {
	e := p.Evaluator
	if e == nil {
		return buildLabelIndex(p.Files)
	}
	e.labelsOnce.Do(func() { e.labels = buildLabelIndex(p.Files) })
	return e.labels
}

func buildLabelIndex(files []*ast.File) *labelIndex {
	idx := &labelIndex{targets: map[string]*labelTarget{}, ambiguous: map[string]bool{}}
	put := func(key string, lt *labelTarget) {
		old, clash := idx.targets[key]
		if !clash {
			idx.targets[key] = lt
			return
		}
		if old.label == "" && lt.label == "" {
			idx.ambiguous[key] = true
			return
		}
		if idx.err == nil {
			idx.err = fmt.Errorf("threads: %q names more than one place: %s and %s", key, old.describe(), lt.describe())
		}
	}
	add := func(fi int, role, name, path string, block *ast.Block) {
		scope := name
		if role != "" {
			scope = role + "." + name
		}
		put(scope, &labelTarget{fileIndex: fi, role: role, scope: scope,
			prefix: path + ".", exact: path})
		if block == nil {
			return
		}
		collectBlockLabels(reflect.ValueOf(block), path+".Block", func(label, blockPath string) {
			put(scope+"."+label, &labelTarget{fileIndex: fi, role: role, scope: scope, label: label,
				prefix: blockPath + ".", stmt: strings.TrimSuffix(blockPath, ".Block")})
		})
	}
	for fi, file := range files {
		for i, a := range file.Actions {
			add(fi, "", a.Name, fmt.Sprintf("Actions[%d]", i), a.Block)
		}
		for i, f := range file.Functions {
			add(fi, "", f.Name, fmt.Sprintf("Functions[%d]", i), f.Block)
		}
		for r, role := range file.Roles {
			for i, a := range role.Actions {
				add(fi, role.Name, a.Name, fmt.Sprintf("Roles[%d].Actions[%d]", r, i), a.Block)
			}
			for i, f := range role.Functions {
				add(fi, role.Name, f.Name, fmt.Sprintf("Roles[%d].Functions[%d]", r, i), f.Block)
			}
		}
	}
	return idx
}

func (lt *labelTarget) describe() string {
	if lt.label == "" {
		return lt.scope
	}
	return fmt.Sprintf("label %s in %s", lt.label, lt.scope)
}

// collectBlockLabels walks v (an AST node) and reports every labeled Block
// with its path. It walks the Go structs with reflect, exactly as
// GetFieldByPath resolves a pc, so the paths use the same field names as
// thread pcs and any new AST node type is covered without changes here.
func collectBlockLabels(v reflect.Value, path string, visit func(label, blockPath string)) {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		if b, ok := v.Interface().(*ast.Block); ok {
			for _, l := range b.GetLabels() {
				visit(l, path)
			}
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue // protobuf bookkeeping (state, sizeCache, unknownFields)
		}
		fv := v.Field(i)
		switch {
		case fv.Kind() == reflect.Pointer:
			collectBlockLabels(fv, path+"."+f.Name, visit)
		case fv.Kind() == reflect.Slice && fv.Type().Elem().Kind() == reflect.Pointer:
			for j := 0; j < fv.Len(); j++ {
				collectBlockLabels(fv.Index(j), fmt.Sprintf("%s.%s[%d]", path, f.Name, j), visit)
			}
		}
	}
}

func (idx *labelIndex) resolve(path string) (*labelTarget, error) {
	if idx.err != nil {
		return nil, idx.err
	}
	if idx.ambiguous[path] {
		return nil, fmt.Errorf("threads: %q names more than one action or function", path)
	}
	if lt, ok := idx.targets[path]; ok {
		return lt, nil
	}
	// Not found. If the path minus its last part is an action or function,
	// say which labels it has.
	if i := strings.LastIndex(path, "."); i >= 0 {
		if scope, ok := idx.targets[path[:i]]; ok && scope.label == "" {
			var known []string
			for _, lt := range idx.targets {
				if lt.scope == scope.scope && lt.label != "" {
					known = append(known, lt.label)
				}
			}
			sort.Strings(known)
			return nil, fmt.Errorf("threads: no label %q in %s (labels: %s)", path[i+1:], scope.scope, strings.Join(known, ", "))
		}
	}
	return nil, fmt.Errorf("threads: no action, function or label %q: want [Role.]ActionOrFunc[.label]", path)
}

// frameInScope reports whether f runs in lt's file and role (and, when
// role is given, that role instance).
func (lt *labelTarget) frameInScope(f *CallFrame, role *lib.Role) bool {
	if f == nil || f.FileIndex != lt.fileIndex {
		return false
	}
	if lt.role != "" {
		if f.obj == nil || f.obj.Name != lt.role {
			return false
		}
		if role != nil && !sameRoleInstance(f.obj, role) {
			return false
		}
	}
	return true
}

func (lt *labelTarget) frameMatches(files []*ast.File, f *CallFrame, role *lib.Role) bool {
	if !lt.frameInScope(f, role) {
		return false
	}
	if lt.exact != "" && f.pc == lt.exact {
		return true
	}
	if f.pc == "" {
		// Parked at a parallel join, so inside joinBlock with statements
		// still to run: inside every region that contains that block.
		return f.joinBlock != "" && strings.HasPrefix(f.joinBlock+".", lt.prefix)
	}
	return strings.HasPrefix(f.pc, lt.prefix)
}

var stmtIndexSuffix = regexp.MustCompile(`^(.*)\.Stmts\[(\d+)\]$`)

// nextStmt is the statement t runs next and the frame that runs it, when
// that is fixed: the top frame's pc, when it names a statement. A paused
// thread is never parked on an end-of-block marker (yields drain them), so
// its pc is the statement it runs next, or something whose next statement
// isn't fixed yet: a loop statement (the loop may run again), a parallel
// join with branches left (pc ""), or an action or function not yet
// started. ok is false for those and when t has no frames.
func nextStmt(files []*ast.File, t *Thread) (frame *CallFrame, stmt string, ok bool) {
	frames := t.Stack.RawArray()
	if len(frames) == 0 {
		return nil, "", false
	}
	top := frames[len(frames)-1]
	if stmtIndexSuffix.MatchString(top.pc) {
		return top, top.pc, true
	}
	return nil, "", false
}

// threadAt reports whether t's next statement is lt's labeled statement.
func (lt *labelTarget) threadAt(files []*ast.File, t *Thread, role *lib.Role) bool {
	if lt.stmt == "" {
		return false
	}
	f, next, ok := nextStmt(files, t)
	return ok && next == lt.stmt && lt.frameInScope(f, role)
}

// threadMatches reports whether some frame of t matches lt.
func (lt *labelTarget) threadMatches(files []*ast.File, t *Thread, role *lib.Role) bool {
	for i, f := range t.Stack.RawArray() {
		if i == 0 && t.ForkPath != "" && !strings.HasPrefix(lt.prefix, t.ForkPath+".") {
			// A parallel branch's root frame is inside the labels within
			// its construct only: the regions around the construct count
			// the parked parent, not its branches.
			continue
		}
		if lt.frameMatches(files, f, role) {
			return true
		}
	}
	return false
}

// liveThreads are the spec's threads: assertion bodies run on a thread of
// their own in a cloned process, and that thread is left out.
func liveThreads(p *Process) []*Thread {
	out := make([]*Thread, 0, len(p.Threads))
	for _, t := range p.Threads {
		if t == nil || t.Stack == nil || t.Stack.Len() == 0 {
			continue
		}
		if strings.HasPrefix(t.Stack.RawArray()[0].pc, "Invariants[") {
			continue
		}
		out = append(out, t)
	}
	return out
}

// checkNoParkedThreads fails when a thread is parked on an end-of-block
// marker. Yields drain the markers, so a query never sees one; the answers
// above assume that (a parked frame's pc is inside blocks it has finished).
func checkNoParkedThreads(p *Process) error {
	for _, t := range liveThreads(p) {
		for _, f := range t.Stack.RawArray() {
			if strings.HasSuffix(f.pc, ".$") {
				return fmt.Errorf("threads: internal error: a thread is paused at an end-of-block marker (%s)", f.pc)
			}
		}
	}
	return nil
}

// The threads module. Its functions read the running process from the
// starlark thread (lib.ProcessKey), so one module value serves every process.
//
//	threads.inside(path, role=None)  the group of threads with a frame in the region
//	threads.at(path, role=None)      the group of threads about to enter the labeled block
//	threads.current()                a handle for the thread running this code
//	threads.all()                    handles for every thread
//	threads.of(state)                the same queries (inside, at, all) on one
//	                                 side of a transition assertion
//
// In a transition assertion the bare queries read the after state, as bare
// state variables do. threads.of(before) reads the before state: it takes the
// assertion's before or after argument, whatever it is named, and returns a
// view with inside, at and all. It is an error anywhere else, where there is
// only one state.
//
// A group answers three questions: bool(g) (is it non-empty), g.count()
// (how many threads, an int), and g.cardinality() (the same as a 0/1/MANY
// counter, which is exact even when capped threads stand for MANY copies).
// Comparing two groups is an error. Comparing a group with a bool can't be
// caught (Starlark compares values of different types as unequal without
// asking either), so write bool(threads.inside(p)) == x, not
// threads.inside(p) == x.
var threadsModule = &starlarkstruct.Module{
	Name: "threads",
	Members: starlark.StringDict{
		"inside":  starlark.NewBuiltin("threads.inside", threadsQuery),
		"at":      starlark.NewBuiltin("threads.at", threadsQuery),
		"current": starlark.NewBuiltin("threads.current", threadsCurrent),
		"all":     starlark.NewBuiltin("threads.all", threadsAll),
		"of":      starlark.NewBuiltin("threads.of", threadsOf),
		// The joins of parallel: see parallel.go.
		"children":    starlark.NewBuiltin("threads.children", threadsForked),
		"descendants": starlark.NewBuiltin("threads.descendants", threadsForked),
	},
}

func init() {
	lib.ImportableModules["threads"] = threadsModule
}

func processOf(t *starlark.Thread, name string) (*Process, error) {
	p, ok := t.Local(lib.ProcessKey).(*Process)
	if !ok || p == nil {
		return nil, fmt.Errorf("%s: not available here (no running process)", name)
	}
	return p, nil
}

// labelTargets is a query over one or more paths: a thread matches when it
// matches any of them, and is counted once.
type labelTargets []*labelTarget

func (lts labelTargets) threadMatches(files []*ast.File, t *Thread, role *lib.Role) bool {
	for _, lt := range lts {
		if lt.threadMatches(files, t, role) {
			return true
		}
	}
	return false
}

// threadAt reports whether t is at any of the labeled statements.
func (lts labelTargets) threadAt(files []*ast.File, t *Thread, role *lib.Role) bool {
	for _, lt := range lts {
		if lt.threadAt(files, t, role) {
			return true
		}
	}
	return false
}

// matches is threadAt when at is set, else threadMatches (inside).
func (lts labelTargets) matches(files []*ast.File, t *Thread, role *lib.Role, at bool) bool {
	if at {
		return lts.threadAt(files, t, role)
	}
	return lts.threadMatches(files, t, role)
}

// requireLabels rejects a path without a label for an at query: an action
// or function has no labeled statement to be at.
func (lts labelTargets) requireLabels(name string) error {
	for _, lt := range lts {
		if lt.label == "" {
			return fmt.Errorf("%s: %q names a whole action or function; at needs a labeled block, like %q", name, lt.scope, lt.scope+".label")
		}
	}
	return nil
}

// unpackPathRole reads (path, role=None) and resolves the path, which is a
// string or a list or tuple of strings.
func unpackPathRole(p *Process, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (labelTargets, *lib.Role, error) {
	var pathVal starlark.Value
	var roleVal starlark.Value = starlark.None
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &pathVal, "role?", &roleVal); err != nil {
		return nil, nil, err
	}
	var paths []string
	switch v := pathVal.(type) {
	case starlark.String:
		paths = []string{string(v)}
	case starlark.Indexable: // list or tuple
		for i := 0; i < v.Len(); i++ {
			s, ok := v.Index(i).(starlark.String)
			if !ok {
				return nil, nil, fmt.Errorf("%s: path list must hold strings, got %s", b.Name(), v.Index(i).Type())
			}
			paths = append(paths, string(s))
		}
		if len(paths) == 0 {
			return nil, nil, fmt.Errorf("%s: path list is empty", b.Name())
		}
	default:
		return nil, nil, fmt.Errorf("%s: path must be a string or a list of strings, got %s", b.Name(), pathVal.Type())
	}
	var role *lib.Role
	if roleVal != starlark.None {
		r, ok := roleVal.(*lib.Role)
		if !ok {
			return nil, nil, fmt.Errorf("%s: role must be a role instance or None, got %s", b.Name(), roleVal.Type())
		}
		role = r
	}
	idx := getLabelIndex(p)
	lts := make(labelTargets, 0, len(paths))
	for _, path := range paths {
		lt, err := idx.resolve(path)
		if err != nil {
			return nil, nil, err
		}
		if role != nil && lt.role != role.Name {
			return nil, nil, fmt.Errorf("%s: role %s is not a %s (path %q)", b.Name(), role.String(), describeScopeRole(lt.role), path)
		}
		lts = append(lts, lt)
	}
	return lts, role, nil
}

func threadsQuery(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	p, err := processOf(t, b.Name())
	if err != nil {
		return nil, err
	}
	return queryOn(p, b, args, kwargs, b.Name() == "threads.at")
}

// queryOn runs an inside or at query on the process p.
func queryOn(p *Process, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple, at bool) (starlark.Value, error) {
	lt, role, err := unpackPathRole(p, b, args, kwargs)
	if err != nil {
		return nil, err
	}
	if at {
		if err := lt.requireLabels(b.Name()); err != nil {
			return nil, err
		}
	}
	if err := checkNoParkedThreads(p); err != nil {
		return nil, err
	}
	n, many, card := lt.tally(p, role, at)
	query := b.Name() + "(...)"
	if len(args) > 0 {
		query = fmt.Sprintf("%s(%s)", b.Name(), args.Index(0).String())
	}
	return &threadGroup{query: query, n: n, many: many, card: card}, nil
}

// threadGroup is the result of threads.inside or threads.at: the threads
// that matched, kept only as counts. Like a thread handle it is valid only
// within the code that made it, and the clone at a yield or a oneof branch
// rejects it (errThreadGroupKept): a stored group would describe a state
// that has since moved on.
type threadGroup struct {
	query string                  // the call that made it, for messages
	n     int                     // matching thread entries
	many  int                     // of them, entries standing for MANY copies
	card  *lib.CardinalityCounter // the exact 0/1/MANY size
}

var (
	_ starlark.HasAttrs   = (*threadGroup)(nil)
	_ starlark.Comparable = (*threadGroup)(nil)
)

var errThreadGroupKept = fmt.Errorf("threads: a thread group (from threads.inside or threads.at) " +
	"is still held in a variable at a yield or a oneof branch, where the state is copied; " +
	"groups can't be stored. Use one within a single statement, for example " +
	"threads.inside(path).count(), or store the count")

func (g *threadGroup) String() string {
	return fmt.Sprintf("<thread group %s: %s>", g.query, g.card)
}
func (g *threadGroup) Type() string         { return "thread_group" }
func (g *threadGroup) Freeze()              {}
func (g *threadGroup) Truth() starlark.Bool { return g.n > 0 }
func (g *threadGroup) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable: thread groups can't be stored")
}

// CompareSameType rejects comparing two groups. Identity, the default,
// would make threads.inside(p) == threads.inside(p) false.
func (g *threadGroup) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	return false, fmt.Errorf("thread groups can't be compared; compare their .count() or .cardinality(), or use bool(group)")
}

func (g *threadGroup) AttrNames() []string { return []string{"cardinality", "count"} }

func (g *threadGroup) Attr(name string) (starlark.Value, error) {
	switch name {
	case "count":
		return starlark.NewBuiltin("thread_group.count", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
				return nil, err
			}
			if g.many > 0 {
				return nil, fmt.Errorf("%s.count(): %d matching thread group(s) stand for MANY capped copies, so the exact count is unknown; use .cardinality() instead", g.query, g.many)
			}
			return starlark.MakeInt(g.n), nil
		}), nil
	case "cardinality":
		return starlark.NewBuiltin("thread_group.cardinality", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
				return nil, err
			}
			return g.card, nil
		}), nil
	}
	return nil, nil
}

// tally counts the threads matching lt (after the role filter): n entries,
// many of them standing for MANY capped copies, and the exact cardinality.
func (lt labelTargets) tally(p *Process, role *lib.Role, at bool) (n, many int, card *lib.CardinalityCounter) {
	card = lib.NewCardinalityCounter(0)
	for _, th := range liveThreads(p) {
		if !lt.matches(p.Files, th, role, at) {
			continue
		}
		n++
		if th.Copies != nil {
			card = card.Plus(th.Copies)
			if th.Copies.IsMany() {
				many++
			}
		} else {
			card = card.Inc()
		}
	}
	return n, many, card
}

func threadsCurrent(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	p, err := processOf(t, b.Name())
	if err != nil {
		return nil, err
	}
	// Assertions run at yielded states, where no thread is running.
	if p.fizzCall != nil {
		return nil, fmt.Errorf("threads.current: there is no current thread in an assertion; use threads.all()")
	}
	if p.Current < 0 || p.Current >= len(p.Threads) {
		return nil, fmt.Errorf("threads.current: no thread is running")
	}
	th := p.currentThread()
	if th == nil || th.Stack == nil || th.Stack.Len() == 0 {
		return nil, fmt.Errorf("threads.current: no thread is running")
	}
	return &threadHandle{p: p, t: th}, nil
}

// threadsForked is threads.children() and threads.descendants(): the live
// threads the current thread forked with parallel, directly or at any depth.
// They are how a thread waits for its branches, as in
// require not threads.descendants(). A branch that ended or crashed is no
// longer in the group. There is no current thread in an assertion.
func threadsForked(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	p, err := processOf(t, b.Name())
	if err != nil {
		return nil, err
	}
	if p.fizzCall != nil {
		return nil, fmt.Errorf("%s: there is no current thread in an assertion", b.Name())
	}
	if p.Current < 0 || p.Current >= len(p.Threads) {
		return nil, fmt.Errorf("%s: no thread is running", b.Name())
	}
	th := p.currentThread()
	if th == nil || th.Stack == nil || th.Stack.Len() == 0 {
		return nil, fmt.Errorf("%s: no thread is running", b.Name())
	}
	var forked []*Thread
	if b.Name() == "threads.children" {
		forked = p.children(th)
	} else {
		forked = p.descendants(th)
	}
	return &threadGroup{query: b.Name() + "()", n: len(forked), card: lib.NewCardinalityCounter(int64(len(forked)))}, nil
}

func threadsAll(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	p, err := processOf(t, b.Name())
	if err != nil {
		return nil, err
	}
	return allOn(p), nil
}

// allOn returns handles for every live thread of p.
func allOn(p *Process) starlark.Value {
	threads := liveThreads(p)
	out := make([]starlark.Value, len(threads))
	for i, th := range threads {
		out[i] = &threadHandle{p: p, t: th}
	}
	return starlark.NewList(out)
}

func threadsOf(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var state starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &state); err != nil {
		return nil, err
	}
	p, err := processOf(t, b.Name())
	if err != nil {
		return nil, err
	}
	if p.stateSides == nil {
		return nil, fmt.Errorf("threads.of: only in a transition assertion, which has a before and an after state; elsewhere use threads.inside, threads.at and threads.all")
	}
	side, ok := p.stateSides[state]
	if !ok {
		return nil, fmt.Errorf("threads.of: pass the transition assertion's before or after argument, got %s", state.Type())
	}
	name := "threads.of(...)"
	if s, ok := state.(*starlarkstruct.Struct); ok {
		name = fmt.Sprintf("threads.of(%s)", s.Constructor())
	}
	return &threadsView{p: side, name: name}, nil
}

// threadsView is threads.of(state): the inside, at and all queries bound to
// one side of a transition assertion. Like groups and handles it is valid
// only within the code that made it; the clone at a yield or a oneof branch
// rejects it (errThreadsViewKept).
type threadsView struct {
	p    *Process
	name string // threads.of(before), for messages
}

var _ starlark.HasAttrs = (*threadsView)(nil)

var errThreadsViewKept = fmt.Errorf("threads: a threads.of(...) view is still held in a variable " +
	"at a yield or a oneof branch, where the state is copied; views can't be stored")

func (v *threadsView) String() string       { return "<" + v.name + ">" }
func (v *threadsView) Type() string         { return "threads_view" }
func (v *threadsView) Freeze()              {}
func (v *threadsView) Truth() starlark.Bool { return true }
func (v *threadsView) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable: threads views can't be stored")
}
func (v *threadsView) AttrNames() []string { return []string{"all", "at", "inside"} }

func (v *threadsView) Attr(name string) (starlark.Value, error) {
	switch name {
	case "inside", "at":
		at := name == "at"
		return starlark.NewBuiltin(v.name+"."+name, func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			return queryOn(v.p, b, args, kwargs, at)
		}), nil
	case "all":
		return starlark.NewBuiltin(v.name+".all", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
				return nil, err
			}
			return allOn(v.p), nil
		}), nil
	}
	return nil, nil
}

// threadHandle is a thread seen from spec code. It is valid only while the
// code that obtained it runs. It is not a value the state can hold: the
// clone at a yield or at a branch (oneof) rejects it with
// errThreadHandleKept rather than copying a pointer into the old process.
type threadHandle struct {
	p *Process
	t *Thread
}

var _ starlark.HasAttrs = (*threadHandle)(nil)

var errThreadHandleKept = fmt.Errorf("threads: a thread handle (from threads.current() or threads.all()) " +
	"is still held in a variable at a yield or a oneof branch, where the state is copied; " +
	"handles can't be stored. Use one within a single statement, for example " +
	"threads.current().inside(path) or not all([not t.inside(path) for t in threads.all()])")

func (h *threadHandle) String() string {
	return fmt.Sprintf("<thread %s>", h.t.actionName())
}
func (h *threadHandle) Type() string         { return "thread" }
func (h *threadHandle) Freeze()              {}
func (h *threadHandle) Truth() starlark.Bool { return true }
func (h *threadHandle) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable: thread handles can't be stored")
}
func (h *threadHandle) AttrNames() []string { return []string{"at", "copies", "inside"} }

func (h *threadHandle) Attr(name string) (starlark.Value, error) {
	switch name {
	case "inside":
		return starlark.NewBuiltin("thread.inside", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			lt, role, err := unpackPathRole(h.p, b, args, kwargs)
			if err != nil {
				return nil, err
			}
			return starlark.Bool(lt.threadMatches(h.p.Files, h.t, role)), nil
		}), nil
	case "at":
		return starlark.NewBuiltin("thread.at", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			lt, role, err := unpackPathRole(h.p, b, args, kwargs)
			if err != nil {
				return nil, err
			}
			if err := lt.requireLabels(b.Name()); err != nil {
				return nil, err
			}
			return starlark.Bool(lt.threadAt(h.p.Files, h.t, role)), nil
		}), nil
	case "copies":
		// ONE for an ordinary thread; ONE or MANY for a capped group.
		if h.t.Copies != nil {
			return h.t.Copies, nil
		}
		return lib.NewCardinalityCounter(1), nil
	}
	return nil, nil
}

func describeScopeRole(role string) string {
	if role == "" {
		return "role (the path names a top-level action or function)"
	}
	return role
}

// checkLabels reports label errors found when the spec is loaded: a label
// used twice in one action or function, or a labeled path that also names
// something else.
func checkLabels(files []*ast.File) error {
	return buildLabelIndex(files).err
}
