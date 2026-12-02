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
// statement's path, not the block's, so it is outside. A thread paused
// after the block's last statement can be parked at the block's end marker
// (pc ending in .Block.$); that is outside too.
//
// A path without a label names the whole body of the action or function,
// so inside("Server.Pass") means a Pass is in progress.
//
// A frame is at a labeled block when its next step enters it: its pc is the
// labeled statement, or an end-of-block marker that drains straight to it
// (the statement before the label was itself a block, which ended), or,
// when the statement before the label is a call, the callee parked at the
// end of its body (it returns next, and the caller goes on to the label). A
// thread paused in a function called from the labeled block's first
// statement is inside the block, not at it. This is
// how waiting threads are counted: a thread blocked on the label's first
// require is at it. It is false when the next step is not fixed yet: after a
// loop body (the loop may run again), at a parallel join with branches
// left, and before an action or function starts. at needs a label: a whole
// action or function has no statement to be at.

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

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
	block     string // the block whose end means the frame is no longer inside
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
			prefix: path + ".", exact: path, block: path + ".Block"})
		if block == nil {
			return
		}
		collectBlockLabels(reflect.ValueOf(block), path+".Block", func(label, blockPath string) {
			put(scope+"."+label, &labelTarget{fileIndex: fi, role: role, scope: scope, label: label,
				prefix: blockPath + ".", block: blockPath, stmt: strings.TrimSuffix(blockPath, ".Block")})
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
	if !strings.HasPrefix(f.pc, lt.prefix) {
		return false
	}
	return !pastEnd(files[f.FileIndex], f, lt.block)
}

// effectiveFlow is the flow a block runs with: its own, or for a block with
// no flow word (FLOW_UNKNOWN), the flow of the nearest enclosing block that
// has one, as Scope.SetFlow does at run time.
func effectiveFlow(file *ast.File, path string, b *ast.Block) ast.Flow {
	for b.GetFlow() == ast.Flow_FLOW_UNKNOWN {
		i := strings.LastIndex(path, ".Block.")
		if i < 0 {
			return ast.Flow_FLOW_UNKNOWN
		}
		path = path[:i+len(".Block")]
		parent, ok := GetProtoFieldByPath(file, path).(*ast.Block)
		if !ok || parent == nil {
			return ast.Flow_FLOW_UNKNOWN
		}
		b = parent
	}
	return b.GetFlow()
}

var stmtIndexSuffix = regexp.MustCompile(`^(.*)\.Stmts\[(\d+)\]$`)

// pastEnd reports whether a frame paused at pc has already run the last
// statement of the block at root. A thread can pause with its pc on an
// end-of-block marker (`<block>.$`), for example right after an atomic
// block that was the last statement of its parent. Such a pc is past the
// end of root when draining the markers, which runs no spec code, would
// leave root. A loop body's end is not past the end: the loop may run again.
// A parallel block ends when all its statements have run, which the
// block's scope records (skipstmts); if that scope can't be identified,
// the block counts as not past the end.
func pastEnd(file *ast.File, f *CallFrame, root string) bool {
	pc := f.pc
	for strings.HasSuffix(pc, ".$") {
		block := strings.TrimSuffix(pc, ".$")
		if block == root {
			return true
		}
		if !strings.HasSuffix(block, ".Block") {
			return false
		}
		container := strings.TrimSuffix(block, ".Block")
		// The statement whose end this block's end implies.
		var stmt string
		switch {
		case stmtIndexSuffix.MatchString(container):
			stmt = container
		case strings.HasSuffix(container, ".ForStmt"), strings.HasSuffix(container, ".WhileStmt"):
			return false
		default:
			// IfStmt.Branches[i], AnyStmt and the like end their statement.
			i := strings.LastIndex(container, ".Stmts[")
			if i < 0 {
				return false
			}
			j := strings.Index(container[i+1:], ".")
			if j < 0 {
				return false
			}
			stmt = container[:i+1+j]
		}
		m := stmtIndexSuffix.FindStringSubmatch(stmt)
		if m == nil {
			return false
		}
		parent, _ := GetProtoFieldByPath(file, m[1]).(*ast.Block)
		if parent == nil {
			return false
		}
		k, _ := strconv.Atoi(m[2])
		switch effectiveFlow(file, m[1], parent) {
		case ast.Flow_FLOW_PARALLEL:
			s := scopeOfBlock(f, m[1])
			if s == nil || len(s.skipstmts) < len(parent.GetStmts()) {
				return false
			}
		case ast.Flow_FLOW_ONEOF:
			// One statement runs, then the block ends.
		default:
			if k < len(parent.GetStmts())-1 {
				return false
			}
		}
		pc = m[1] + ".$"
	}
	return false
}

// scopeOfBlock returns the scope of the block at blockPath, an enclosing
// block of a frame paused at an end-of-block marker. Each entered block
// has one scope, so the scope chain lines up with the .Block segments of
// the pc. Loops and any statements add scopes of their own; when the
// counts differ, it returns nil rather than guess.
func scopeOfBlock(f *CallFrame, blockPath string) *Scope {
	depth := 0
	for s := f.scope; s != nil; s = s.parent {
		depth++
	}
	if depth != strings.Count(f.pc, ".Block.") {
		return nil
	}
	s := f.scope
	for up := depth - strings.Count(blockPath+".", ".Block."); up > 0 && s != nil; up-- {
		s = s.parent
	}
	return s
}

// resumePc is the statement a frame paused at an end-of-block marker runs
// next, found by draining the markers as the interpreter would. ok is false
// when that is unknown: a loop body's end (the loop may go round again) or
// a parallel block with statements left. done reports that the marker
// drains to the end of the action or function body instead, so the frame
// finishes and its caller (if any) goes on.
func resumePc(file *ast.File, f *CallFrame) (next string, ok, done bool) {
	if !strings.HasSuffix(f.pc, ".$") {
		return "", false, false
	}
	stmt, ok, done := blockEndStmt(strings.TrimSuffix(f.pc, ".$"))
	if !ok {
		return "", false, done
	}
	return resumeAfter(file, f, stmt)
}

// blockEndStmt is the statement that ends when block ends: the block's own
// statement, or for an if branch and the like, the statement holding it.
// It is not ok for a loop body (the loop decides what runs next) and done
// for the body of an action or function.
func blockEndStmt(block string) (stmt string, ok, done bool) {
	if !strings.HasSuffix(block, ".Block") {
		return "", false, false
	}
	container := strings.TrimSuffix(block, ".Block")
	i := strings.LastIndex(container, ".Stmts[")
	switch {
	case i < 0:
		return "", false, true // Actions[0], Roles[0].Functions[1], ...
	case stmtIndexSuffix.MatchString(container):
		return container, true, false
	case strings.HasSuffix(container, ".ForStmt"), strings.HasSuffix(container, ".WhileStmt"):
		return "", false, false
	}
	// IfStmt.Branches[i], AnyStmt and the like end their statement.
	j := strings.Index(container[i+1:], ".")
	if j < 0 {
		return "", false, false
	}
	return container[:i+1+j], true, false
}

// resumeAfter is the statement f runs once stmt (a ...Stmts[k] path) has
// finished, with the same ok and done as resumePc.
func resumeAfter(file *ast.File, f *CallFrame, stmt string) (next string, ok, done bool) {
	for {
		m := stmtIndexSuffix.FindStringSubmatch(stmt)
		if m == nil {
			return "", false, false
		}
		parent, _ := GetProtoFieldByPath(file, m[1]).(*ast.Block)
		if parent == nil {
			return "", false, false
		}
		k, _ := strconv.Atoi(m[2])
		switch effectiveFlow(file, m[1], parent) {
		case ast.Flow_FLOW_PARALLEL:
			s := scopeOfBlock(f, m[1])
			if s == nil || len(s.skipstmts) < len(parent.GetStmts()) {
				return "", false, false
			}
		case ast.Flow_FLOW_ONEOF:
			// One statement runs, then the block ends.
		default:
			if k < len(parent.GetStmts())-1 {
				return fmt.Sprintf("%s.Stmts[%d]", m[1], k+1), true, false
			}
		}
		if stmt, ok, done = blockEndStmt(m[1]); !ok {
			return "", false, done
		}
	}
}

// nextStmt is the statement t runs next and the frame that runs it, when
// that is fixed. The top frame decides, as it runs next: its pc when that
// names a statement, else where its end-of-block marker drains to. When the
// top frame is parked at the end of a function body, the function returns
// and its caller goes on after the call, so the caller decides, and so on
// down the stack. ok is false when the next step isn't fixed (see
// resumePc) or t has no frames.
func nextStmt(files []*ast.File, t *Thread) (frame *CallFrame, stmt string, ok bool) {
	frames := t.Stack.RawArray()
	if len(frames) == 0 {
		return nil, "", false
	}
	top := frames[len(frames)-1]
	if stmtIndexSuffix.MatchString(top.pc) {
		return top, top.pc, true
	}
	next, ok, done := resumePc(files[top.FileIndex], top)
	if ok {
		return top, next, true
	}
	for i := len(frames) - 1; i > 0 && done; i-- {
		// frames[i] returns. The caller paused on the call, which must be a
		// whole statement: a call inside an if condition or a loop header
		// leads where its result says, which isn't fixed yet.
		caller := frames[i-1]
		if !stmtIndexSuffix.MatchString(caller.pc) {
			return nil, "", false
		}
		next, ok, done = resumeAfter(files[caller.FileIndex], caller, caller.pc)
		if ok {
			return caller, next, true
		}
	}
	return nil, "", false
}

// checkNextStmt (FIZZ_CHECK_NEXT_STMT=1) makes every thread step verify
// that the statement nextStmt predicted is the one the interpreter runs, a
// differential test of threads.at against execution. nextStmtChecks counts
// the predictions verified.
var (
	checkNextStmt  = os.Getenv("FIZZ_CHECK_NEXT_STMT") != ""
	nextStmtChecks atomic.Int64
)

// NextStmtChecks reports how many next-statement predictions were verified,
// and whether FIZZ_CHECK_NEXT_STMT is on.
func NextStmtChecks() (int64, bool) { return nextStmtChecks.Load(), checkNextStmt }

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
	for _, f := range t.Stack.RawArray() {
		if lt.frameMatches(files, f, role) {
			return true
		}
	}
	return false
}

// liveThreads are the spec's threads: assertion bodies run on a thread of
// their own in a cloned process, and that thread is left out. So is a
// thread that has run its action's last statement and is parked at the
// action's end marker: it is finished, and is removed when drained.
func liveThreads(p *Process) []*Thread {
	out := make([]*Thread, 0, len(p.Threads))
	for _, t := range p.Threads {
		if t == nil || t.Stack == nil || t.Stack.Len() == 0 {
			continue
		}
		bottom := t.Stack.RawArray()[0]
		if strings.HasPrefix(bottom.pc, "Invariants[") {
			continue
		}
		if t.Stack.Len() == 1 {
			if i := strings.Index(bottom.pc, ".Block"); i >= 0 &&
				pastEnd(p.Files[bottom.FileIndex], bottom, bottom.pc[:i+len(".Block")]) {
				continue
			}
		}
		out = append(out, t)
	}
	return out
}

// The threads module. Its functions read the running process from the
// starlark thread (lib.ProcessKey), so one module value serves every process.
//
//	threads.inside(path, role=None)  the group of threads with a frame in the region
//	threads.at(path, role=None)      the group of threads about to enter the labeled block
//	threads.current()                a handle for the thread running this code
//	threads.all()                    handles for every thread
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
	lt, role, err := unpackPathRole(p, b, args, kwargs)
	if err != nil {
		return nil, err
	}
	at := b.Name() == "threads.at"
	if at {
		if err := lt.requireLabels(b.Name()); err != nil {
			return nil, err
		}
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

func threadsAll(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	p, err := processOf(t, b.Name())
	if err != nil {
		return nil, err
	}
	threads := liveThreads(p)
	out := make([]starlark.Value, len(threads))
	for i, th := range threads {
		out[i] = &threadHandle{p: p, t: th}
	}
	return starlark.NewList(out), nil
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
