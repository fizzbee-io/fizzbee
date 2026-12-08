package modelchecker

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

func cappedThread(pcs ...string) *Thread {
	stack := NewCallStack()
	for _, pc := range pcs {
		stack.Push(&CallFrame{pc: pc, scope: &Scope{vars: starlark.StringDict{}}})
	}
	return &Thread{Stack: stack, Copies: lib.NewCardinalityCounter(1)}
}

// threads.inside and t.inside on a MANY handle are exact only because
// capped copies are merged when their whole stacks match, so every copy in
// a group is at the same pcs. This pins that property of mergeCopies: a
// change to its key that merged threads at different pcs would make a MANY
// handle answer for copies that are elsewhere.
func TestMergeCopiesGroupsOnlyIdenticalStacks(t *testing.T) {
	inBlock := "Actions[0].Block.Stmts[1].Block.Stmts[1]"
	outside := "Actions[0].Block.Stmts[2]"
	p := &Process{Threads: []*Thread{
		cappedThread(inBlock),
		cappedThread(inBlock),
		cappedThread(outside),
		cappedThread("Actions[0].Block.Stmts[1].Block.Stmts[0]", "Functions[0].Block.Stmts[0]"),
		cappedThread("Actions[0].Block.Stmts[1].Block.Stmts[0]", "Functions[0].Block.Stmts[1]"),
	}}
	p.mergeCopies()

	var groups []*Thread
	for _, th := range p.Threads {
		if th != nil {
			groups = append(groups, th)
		}
	}
	if len(groups) != 4 {
		t.Fatalf("got %d groups, want 4 (only the two identical stacks merge)", len(groups))
	}
	if !groups[0].Copies.IsMany() || groups[0].Stack.RawArray()[0].pc != inBlock {
		t.Errorf("the two threads at %s should merge into one MANY group", inBlock)
	}
	for _, g := range groups[1:] {
		if !g.Copies.IsOne() {
			t.Errorf("thread at %v merged with a thread at different pcs", g.Stack.RawArray()[0].pc)
		}
	}
}

// Every indexed label path must resolve, through the interpreter's own pc
// resolver, to a Block carrying that label.
func TestLabelPathsResolveLikePcs(t *testing.T) {
	files := []*ast.File{labelsFile()}
	idx := buildLabelIndex(files)
	n := 0
	for key, lt := range idx.targets {
		if lt.label == "" {
			continue
		}
		n++
		b, ok := GetProtoFieldByPath(files[lt.fileIndex], lt.stmt+".Block").(*ast.Block)
		if !ok || b == nil || !slices.Contains(b.GetLabels(), lt.label) {
			t.Errorf("%s: path %s does not resolve to a block labeled %q", key, lt.stmt+".Block", lt.label)
		}
	}
	if n == 0 {
		t.Fatal("no labels indexed")
	}
}

// labelsFile is a small AST: role Server with action Pass (label txn
// around two statements) and func Begin (label w), plus a top-level
// action Global (label g).
func labelsFile() *ast.File {
	py := func(code string) *ast.Statement { return &ast.Statement{PyStmt: &ast.PyStmt{Code: code}} }
	labeled := func(labels ...string) *ast.Statement {
		return &ast.Statement{Block: &ast.Block{Labels: labels, Stmts: []*ast.Statement{py("x = 1"), py("x = 2")}}}
	}
	return &ast.File{
		Roles: []*ast.Role{{
			Name: "Server",
			Actions: []*ast.Action{{Name: "Pass", Block: &ast.Block{Flow: ast.Flow_FLOW_SERIAL,
				Stmts: []*ast.Statement{py("x = 0"), labeled("txn"), py("x = 3")}}}},
			Functions: []*ast.Function{{Name: "Begin", Block: &ast.Block{Flow: ast.Flow_FLOW_SERIAL,
				Stmts: []*ast.Statement{labeled("w")}}}},
		}},
		Actions: []*ast.Action{{Name: "Global", Block: &ast.Block{Flow: ast.Flow_FLOW_SERIAL,
			Stmts: []*ast.Statement{labeled("g")}}}},
	}
}

const (
	passTxnMid = "Roles[0].Actions[0].Block.Stmts[1].Block.Stmts[1]"
	passBefore = "Roles[0].Actions[0].Block.Stmts[1]"
	passAfter  = "Roles[0].Actions[0].Block.Stmts[2]"
	beginWMid  = "Roles[0].Functions[0].Block.Stmts[0].Block.Stmts[1]"
)

func TestLabelIndexResolve(t *testing.T) {
	idx := buildLabelIndex([]*ast.File{labelsFile()})
	if idx.err != nil {
		t.Fatal(idx.err)
	}
	for path, wantPrefix := range map[string]string{
		"Server.Pass.txn": "Roles[0].Actions[0].Block.Stmts[1].Block.",
		"Server.Pass":     "Roles[0].Actions[0].",
		"Server.Begin.w":  "Roles[0].Functions[0].Block.Stmts[0].Block.",
		"Global.g":        "Actions[0].Block.Stmts[0].Block.",
		"Global":          "Actions[0].",
	} {
		lt, err := idx.resolve(path)
		if err != nil {
			t.Errorf("resolve(%q): %v", path, err)
			continue
		}
		if lt.prefix != wantPrefix {
			t.Errorf("resolve(%q).prefix = %q, want %q", path, lt.prefix, wantPrefix)
		}
	}
	for _, bad := range []string{"Server", "Server.Nope", "Server.Pass.nope", "Nope", "Server.Pass.txn.x", "Global.g.x"} {
		if _, err := idx.resolve(bad); err == nil {
			t.Errorf("resolve(%q) succeeded, want an error", bad)
		}
	}
}

func TestLabelIndexErrors(t *testing.T) {
	dup := labelsFile()
	dup.Roles[0].Actions[0].Block.Stmts[2] = &ast.Statement{Block: &ast.Block{Labels: []string{"txn"}}}
	if err := buildLabelIndex([]*ast.File{dup}).err; err == nil {
		t.Error("a label used twice in one action should be an error")
	}
	// A top-level action Server with a label Pass clashes with role
	// Server's action Pass: both are "Server.Pass".
	clash := labelsFile()
	clash.Actions[0].Name = "Server"
	clash.Actions[0].Block.Stmts[0].Block.Labels = []string{"Pass"}
	if err := buildLabelIndex([]*ast.File{clash}).err; err == nil {
		t.Error("a labeled path that also names a role's action should be an error")
	}
	// Without a label, a top-level action named like a role is fine.
	shared := labelsFile()
	shared.Actions[0].Name = "Server"
	shared.Actions[0].Block.Stmts[0].Block.Labels = nil
	idx := buildLabelIndex([]*ast.File{shared})
	if idx.err != nil {
		t.Errorf("a top-level action named like a role, with no clashing label: %v", idx.err)
	}
	for _, path := range []string{"Server", "Server.Pass", "Server.Pass.txn"} {
		if _, err := idx.resolve(path); err != nil {
			t.Errorf("resolve(%q): %v", path, err)
		}
	}
	// Two unlabeled actions with one name are an error only when queried.
	twice := labelsFile()
	twice.Actions = append(twice.Actions, &ast.Action{Name: "Global"})
	idx = buildLabelIndex([]*ast.File{twice})
	if idx.err != nil {
		t.Errorf("an unqueried name clash should not fail the load: %v", idx.err)
	}
	if _, err := idx.resolve("Global"); err == nil {
		t.Error("querying an ambiguous path should be an error")
	}
}

func thread(obj *lib.Role, copies *lib.CardinalityCounter, pcs ...string) *Thread {
	stack := NewCallStack()
	for _, pc := range pcs {
		stack.Push(&CallFrame{pc: pc, obj: obj, scope: &Scope{vars: starlark.StringDict{}}})
	}
	return &Thread{Stack: stack, Copies: copies}
}

func server(id int) *lib.Role {
	return &lib.Role{Name: "Server", ID: starlark.MakeInt(id)}
}

func TestTallyCardinalityAndRoleFilter(t *testing.T) {
	files := []*ast.File{labelsFile()}
	s0, s1 := server(0), server(1)
	many := lib.NewCardinalityCounter(2)
	one := lib.NewCardinalityCounter(1)
	cases := []struct {
		name     string
		threads  []*Thread
		role     *lib.Role
		wantN    int
		wantMany int
		wantCard string
	}{
		{"none", []*Thread{thread(s0, nil, passBefore), thread(s0, nil, passAfter)}, nil, 0, 0, "0"},
		{"one concrete", []*Thread{thread(s0, nil, passTxnMid), thread(s1, nil, passBefore)}, nil, 1, 0, "1"},
		{"two concrete", []*Thread{thread(s0, nil, passTxnMid), thread(s1, nil, passTxnMid)}, nil, 2, 0, "MANY"},
		{"one MANY entry", []*Thread{thread(s0, many, passTxnMid)}, nil, 1, 1, "MANY"},
		{"two ONE entries", []*Thread{thread(s0, one, passTxnMid), thread(s0, one, passTxnMid+".Block.Stmts[0]")}, nil, 2, 0, "MANY"},
		{"concrete plus MANY", []*Thread{thread(s0, nil, passTxnMid), thread(s1, many, passTxnMid)}, nil, 2, 1, "MANY"},
		{"role filter first", []*Thread{thread(s0, nil, passTxnMid), thread(s1, many, passTxnMid)}, s0, 1, 0, "1"},
		{"role filter excludes all", []*Thread{thread(s1, nil, passTxnMid)}, s0, 0, 0, "0"},
	}
	lt, err := buildLabelIndex(files).resolve("Server.Pass.txn")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		p := &Process{Files: files, Threads: c.threads}
		n, m, card := labelTargets{lt}.tally(p, c.role, false)
		if n != c.wantN || m != c.wantMany || card.String() != c.wantCard {
			t.Errorf("%s: got n=%d many=%d card=%s, want n=%d many=%d card=%s", c.name, n, m, card, c.wantN, c.wantMany, c.wantCard)
		}
	}

	// A list of paths is a union: a thread inside both the action and its
	// txn label is counted once.
	whole, err := buildLabelIndex(files).resolve("Server.Pass")
	if err != nil {
		t.Fatal(err)
	}
	p := &Process{Files: files, Threads: []*Thread{thread(s0, nil, passTxnMid), thread(s1, nil, passBefore)}}
	if n, _, card := (labelTargets{lt, whole}).tally(p, nil, false); n != 2 || card.String() != "MANY" {
		t.Errorf("union: got n=%d card=%s, want n=2 card=MANY", n, card)
	}
	p = &Process{Files: files, Threads: []*Thread{thread(s0, nil, passTxnMid)}}
	if n, _, card := (labelTargets{lt, whole}).tally(p, nil, false); n != 1 || card.String() != "1" {
		t.Errorf("union of overlapping paths: got n=%d card=%s, want n=1 card=1", n, card)
	}
}

// One thread whose Server#0 Pass frame is inside txn and which has called
// into another Server's Begin, inside w. The same-thread conjunction with
// two role instances holds for that thread only.
func TestSameThreadAcrossRoleInstances(t *testing.T) {
	files := []*ast.File{labelsFile()}
	s0, s1 := server(0), server(1)
	stack := NewCallStack()
	stack.Push(&CallFrame{pc: passTxnMid, obj: s0, scope: &Scope{vars: starlark.StringDict{}}})
	stack.Push(&CallFrame{pc: beginWMid, obj: s1, scope: &Scope{vars: starlark.StringDict{}}})
	both := &Thread{Stack: stack}
	onlyPass := thread(s0, nil, passTxnMid)
	onlyBegin := thread(s1, nil, beginWMid)

	idx := buildLabelIndex(files)
	txn, _ := idx.resolve("Server.Pass.txn")
	w, _ := idx.resolve("Server.Begin.w")
	check := func(th *Thread, want bool) {
		got := txn.threadMatches(files, th, s0) && w.threadMatches(files, th, s1)
		if got != want {
			t.Errorf("thread %v: same-thread conjunction = %v, want %v", th.Stack.RawArray()[0].pc, got, want)
		}
	}
	check(both, true)
	check(onlyPass, false)
	check(onlyBegin, false)
	// Swapped instances: Server#1 has no Pass frame, Server#0 no Begin frame.
	if txn.threadMatches(files, both, s1) || w.threadMatches(files, both, s0) {
		t.Error("role filter must match the frame's own self, not any frame of the thread")
	}
}

// A thread handle can't be part of the state: cloning one, alone or inside
// a list held in a local, fails with errThreadHandleKept instead of the
// generic unsupported-type error.
func TestThreadHandleCannotBeCloned(t *testing.T) {
	h := &threadHandle{}
	for _, v := range []starlark.Value{h, starlark.NewList([]starlark.Value{h})} {
		_, err := deepCloneStarlarkValueWithPermutations(v, map[starlark.Value]starlark.Value{}, nil, 0)
		if !errors.Is(err, errThreadHandleKept) {
			t.Errorf("clone of %s: got %v, want errThreadHandleKept", v.Type(), err)
		}
	}
}

// Assertions, transition assertions included, run on a clone with
// predicate calls enabled; there is no current thread there.
func TestThreadsCurrentFailsInAssertions(t *testing.T) {
	p := &Process{Files: []*ast.File{labelsFile()}, Current: 0,
		Threads: []*Thread{thread(nil, nil, "Actions[0].Block.Stmts[0].Block.Stmts[0]")}}
	p.enablePredicateCalls()
	th := &starlark.Thread{}
	th.SetLocal(lib.ProcessKey, p)
	_, err := starlark.Call(th, threadsModule.Members["current"], nil, nil)
	if err == nil || !strings.Contains(err.Error(), "no current thread in an assertion") {
		t.Errorf("threads.current() in an assertion: got %v", err)
	}
}

// The index lives on the run's Evaluator: processes of one run (forks)
// share it, and another run builds its own.
func TestLabelIndexIsPerRun(t *testing.T) {
	files := []*ast.File{labelsFile()}
	p := NewProcess("run1", files, nil)
	fork := p.Fork()
	if getLabelIndex(p) != getLabelIndex(fork) {
		t.Error("a fork should share its run's label index")
	}
	other := NewProcess("run2", files, nil)
	if getLabelIndex(other) == getLabelIndex(p) {
		t.Error("a separate run should build its own label index")
	}
}

// sameRoleInstance compares role instances by name and ID value, not by
// pointer: forks and assertion clones hold copies of the roles.
func TestSameRoleInstance(t *testing.T) {
	model := func(name string, id int64) *lib.Role {
		return &lib.Role{Name: name, ID: lib.NewModelValue(name, id)}
	}
	sym := func(name string, id int64) *lib.Role {
		return &lib.Role{Name: name, ID: lib.NewSymmetricValue(name, id), Symmetric: true}
	}
	cases := []struct {
		name string
		a, b *lib.Role
		want bool
	}{
		{"same model ID, separate objects", model("Server", 0), model("Server", 0), true},
		{"different model IDs", model("Server", 0), model("Server", 1), false},
		{"same symmetric ID, separate objects", sym("Server", 0), sym("Server", 0), true},
		{"different symmetric IDs", sym("Server", 0), sym("Server", 1), false},
		{"same int ID, separate objects", server(0), server(0), true},
		{"different names, equal IDs", &lib.Role{Name: "Server", ID: starlark.MakeInt(0)}, &lib.Role{Name: "Client", ID: starlark.MakeInt(0)}, false},
		{"both nil", nil, nil, true},
		{"one nil", server(0), nil, false},
		{"other nil", nil, server(0), false},
	}
	for _, c := range cases {
		if got := sameRoleInstance(c.a, c.b); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// atFile is one serial action A:
//
//	0: x = 0
//	1: pre:    serial: x = 1; x = 2
//	2: gate:   atomic: x = 3
//	3: oneof:  x = 4 | x = 5
//	4: for ...: x = 6
//	5: serial: serial: x = 7     (the action's last statement)
func atFile() *ast.File {
	py := func(code string) *ast.Statement { return &ast.Statement{PyStmt: &ast.PyStmt{Code: code}} }
	block := func(flow ast.Flow, labels []string, stmts ...*ast.Statement) *ast.Statement {
		return &ast.Statement{Block: &ast.Block{Flow: flow, Labels: labels, Stmts: stmts}}
	}
	return &ast.File{Actions: []*ast.Action{{Name: "A", Block: &ast.Block{Flow: ast.Flow_FLOW_SERIAL, Stmts: []*ast.Statement{
		py("x = 0"),
		block(ast.Flow_FLOW_SERIAL, []string{"pre"}, py("x = 1"), py("x = 2")),
		block(ast.Flow_FLOW_ATOMIC, []string{"gate"}, py("x = 3")),
		block(ast.Flow_FLOW_ONEOF, nil, py("x = 4"), py("x = 5")),
		{ForStmt: &ast.ForStmt{Flow: ast.Flow_FLOW_SERIAL, Block: &ast.Block{Flow: ast.Flow_FLOW_SERIAL, Stmts: []*ast.Statement{py("x = 6")}}}},
		block(ast.Flow_FLOW_SERIAL, nil, block(ast.Flow_FLOW_SERIAL, nil, py("x = 7"))),
	}}}}}
}

func TestThreadAt(t *testing.T) {
	files := []*ast.File{atFile()}
	idx := buildLabelIndex(files)
	gate, err := idx.resolve("A.gate")
	if err != nil {
		t.Fatal(err)
	}
	const a = "Actions[0].Block"
	cases := []struct {
		pc   string
		want bool
	}{
		{a + ".Stmts[2]", true},                 // the next statement is the label
		{a + ".Stmts[1].Block.Stmts[1]", false}, // inside pre, one step to go
		{a + ".Stmts[2].Block.Stmts[0]", false}, // inside gate
		{a + ".Stmts[3]", false},                // past gate
	}
	for _, c := range cases {
		if got := gate.threadAt(files, thread(nil, nil, c.pc), nil); got != c.want {
			t.Errorf("threadAt(%q) = %v, want %v", c.pc, got, c.want)
		}
	}
	// A frame of another file is never at the label.
	other := thread(nil, nil, a+".Stmts[2]")
	other.Stack.RawArray()[0].FileIndex = 1
	if gate.threadAt(files, other, nil) {
		t.Error("a frame of another file matched")
	}
	// at needs a label: a whole action has no statement to be at.
	whole, err := idx.resolve("A")
	if err != nil {
		t.Fatal(err)
	}
	if err := (labelTargets{whole}).requireLabels("threads.at"); err == nil || !strings.Contains(err.Error(), "labeled block") {
		t.Errorf("requireLabels on a whole action: got %v, want a labeled-block error", err)
	}
	if err := (labelTargets{gate, whole}).requireLabels("threads.at"); err == nil {
		t.Error("requireLabels should reject a list that has a whole action")
	}
	if err := (labelTargets{gate}).requireLabels("threads.at"); err != nil {
		t.Errorf("requireLabels on a label: %v", err)
	}
}

// A group from threads.inside or threads.at: bool, count() (an error for
// MANY), cardinality(), no comparison, and no storing across a clone.
func TestThreadGroup(t *testing.T) {
	files := []*ast.File{labelsFile()}
	s0, s1 := server(0), server(1)
	query := func(threads []*Thread, fn string, path string) (*threadGroup, error) {
		p := NewProcess("run", files, nil)
		p.Threads = threads
		th := &starlark.Thread{}
		th.SetLocal(lib.ProcessKey, p)
		v, err := starlark.Call(th, threadsModule.Members[fn], starlark.Tuple{starlark.String(path)}, nil)
		if err != nil {
			return nil, err
		}
		return v.(*threadGroup), nil
	}
	call := func(g *threadGroup, method string) (starlark.Value, error) {
		m, _ := g.Attr(method)
		return starlark.Call(&starlark.Thread{}, m, nil, nil)
	}

	empty, err := query([]*Thread{thread(s0, nil, passBefore)}, "inside", "Server.Pass.txn")
	if err != nil {
		t.Fatal(err)
	}
	if empty.Truth() {
		t.Error("an empty group should be falsy")
	}
	if n, err := call(empty, "count"); err != nil || n != starlark.MakeInt(0) {
		t.Errorf("empty count: got %v, %v", n, err)
	}

	two, err := query([]*Thread{thread(s0, nil, passTxnMid), thread(s1, nil, passTxnMid)}, "inside", "Server.Pass.txn")
	if err != nil {
		t.Fatal(err)
	}
	if !two.Truth() {
		t.Error("a non-empty group should be truthy")
	}
	if n, err := call(two, "count"); err != nil || n != starlark.MakeInt(2) {
		t.Errorf("count: got %v, %v", n, err)
	}
	if c, err := call(two, "cardinality"); err != nil || c.String() != "MANY" {
		t.Errorf("cardinality: got %v, %v", c, err)
	}

	// A capped entry standing for MANY copies: bool and cardinality are
	// exact, count is unknown.
	many, err := query([]*Thread{thread(s0, lib.NewCardinalityCounter(2), passTxnMid)}, "inside", "Server.Pass.txn")
	if err != nil {
		t.Fatal(err)
	}
	if !many.Truth() {
		t.Error("a MANY group should be truthy")
	}
	if _, err := call(many, "count"); err == nil || !strings.Contains(err.Error(), "cardinality()") {
		t.Errorf("count of a MANY group: got %v, want an error pointing at cardinality()", err)
	}
	if c, _ := call(many, "cardinality"); c.String() != "MANY" {
		t.Errorf("cardinality of a MANY group: got %v", c)
	}

	// at selects the thread before the label, not the one inside.
	at, err := query([]*Thread{thread(s0, nil, passBefore), thread(s1, nil, passTxnMid)}, "at", "Server.Pass.txn")
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := call(at, "count"); n != starlark.MakeInt(1) {
		t.Errorf("at count: got %v, want 1", n)
	}
	if _, err := query(nil, "at", "Server.Pass"); err == nil || !strings.Contains(err.Error(), "labeled block") {
		t.Errorf("at on a whole action: got %v", err)
	}

	// Two groups can't be compared, even a group with itself.
	if _, err := starlark.Equal(two, two); err == nil {
		t.Error("comparing two groups should be an error")
	}
	// Nor stored: the clone at a yield rejects a group, also inside a list.
	for _, v := range []starlark.Value{two, starlark.NewList([]starlark.Value{two})} {
		_, err := deepCloneStarlarkValueWithPermutations(v, map[starlark.Value]starlark.Value{}, nil, 0)
		if !errors.Is(err, errThreadGroupKept) {
			t.Errorf("clone of %s: got %v, want errThreadGroupKept", v.Type(), err)
		}
	}
}

// A group held in a state variable, directly or nested in a container, or
// in a thread's local scope, stops Process.Fork with errThreadGroupKept: the
// same path the model checker takes at a yield or a oneof branch.
func TestThreadGroupKeptStopsFork(t *testing.T) {
	g := &threadGroup{query: "threads.inside(\"A\")", card: lib.NewCardinalityCounter(0)}
	nested := starlark.NewDict(1)
	if err := nested.SetKey(starlark.String("k"), starlark.NewList([]starlark.Value{g})); err != nil {
		t.Fatal(err)
	}
	forkErr := func(setup func(p *Process)) (err error) {
		p := NewProcess("run", []*ast.File{labelsFile()}, nil)
		setup(p)
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(error); ok {
					err = e
				} else {
					err = fmt.Errorf("%v", r)
				}
			}
		}()
		p.Fork()
		return nil
	}
	cases := map[string]func(p *Process){
		"state":  func(p *Process) { p.Heap.state = starlark.StringDict{"g": g} },
		"nested": func(p *Process) { p.Heap.state = starlark.StringDict{"d": nested} },
		"local": func(p *Process) {
			p.Threads = []*Thread{thread(nil, nil, "Actions[0].Block.Stmts[0]")}
			p.Threads[0].Process = p
			p.Threads[0].Stack.RawArray()[0].scope = &Scope{vars: starlark.StringDict{"g": g}}
		},
	}
	for name, setup := range cases {
		err := forkErr(setup)
		if err == nil || !strings.Contains(err.Error(), errThreadGroupKept.Error()) {
			t.Errorf("%s: Fork with a kept group: got %v, want errThreadGroupKept", name, err)
		}
	}
}

// threads.of(side): each side reads its own process; it is an error outside
// a transition assertion or with any value but the before/after argument;
// and a view can't be stored across a clone.
func TestThreadsOf(t *testing.T) {
	files := []*ast.File{labelsFile()}
	s0 := server(0)
	before := NewProcess("before", files, nil)
	before.Threads = []*Thread{thread(s0, nil, passBefore)}
	after := NewProcess("after", files, nil)
	after.Threads = []*Thread{thread(s0, nil, passTxnMid)}
	// The real arguments are structs, as CheckTransitionAssertion builds them.
	// beforeArg and afterArg have the same fields, so they are equal as
	// Starlark values: threads.of must tell them apart by identity.
	fields := starlark.StringDict{"x": starlark.MakeInt(1)}
	beforeArg := starlarkstruct.FromStringDict(starlark.String("state"), fields)
	afterArg := starlarkstruct.FromStringDict(starlark.String("state"), fields)
	lookalike := starlarkstruct.FromStringDict(starlark.String("state"), fields)
	if eq, err := starlark.Equal(beforeArg, lookalike); err != nil || !eq {
		t.Fatalf("test setup: want equal structs, got %v, %v", eq, err)
	}
	after.stateSides = map[starlark.Value]*Process{beforeArg: before, afterArg: after}
	th := &starlark.Thread{}
	th.SetLocal(lib.ProcessKey, after)
	of := func(side starlark.Value) (starlark.Value, error) {
		return starlark.Call(th, threadsModule.Members["of"], starlark.Tuple{side}, nil)
	}
	ask := func(view starlark.Value, fn string) bool {
		m, err := view.(*threadsView).Attr(fn)
		if err != nil || m == nil {
			t.Fatalf("view.%s: %v", fn, err)
		}
		g, err := starlark.Call(th, m, starlark.Tuple{starlark.String("Server.Pass.txn")}, nil)
		if err != nil {
			t.Fatalf("view.%s: %v", fn, err)
		}
		return bool(g.Truth())
	}

	bv, err := of(beforeArg)
	if err != nil {
		t.Fatal(err)
	}
	av, err := of(afterArg)
	if err != nil {
		t.Fatal(err)
	}
	if ask(bv, "inside") || !ask(bv, "at") {
		t.Error("before: want at txn, not inside")
	}
	if !ask(av, "inside") || ask(av, "at") {
		t.Error("after: want inside txn, not at")
	}

	if _, err := of(starlark.MakeInt(1)); err == nil || !strings.Contains(err.Error(), "before or after argument") {
		t.Errorf("of(1): got %v", err)
	}
	// A struct equal to an argument but not the argument itself is rejected.
	if _, err := of(lookalike); err == nil || !strings.Contains(err.Error(), "before or after argument") {
		t.Errorf("of(an equal but distinct struct): got %v", err)
	}
	after.stateSides = nil
	if _, err := of(beforeArg); err == nil || !strings.Contains(err.Error(), "only in a transition assertion") {
		t.Errorf("of outside a transition assertion: got %v", err)
	}

	for _, v := range []starlark.Value{bv, starlark.NewList([]starlark.Value{bv})} {
		_, err := deepCloneStarlarkValueWithPermutations(v, map[starlark.Value]starlark.Value{}, nil, 0)
		if !errors.Is(err, errThreadsViewKept) {
			t.Errorf("clone of %s: got %v, want errThreadsViewKept", v.Type(), err)
		}
	}
}
