package modelchecker

import (
	"testing"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.starlark.net/starlark"
)

// The process hash must change when any part of the state changes, and
// must not change for things that are not state (thread order, removed
// threads). Each case below changes one part; a part accidentally left out
// of the encoding shows up as an equal hash.
func TestProcessHashCoversEveryPart(t *testing.T) {
	file, err := parseAstFromString(ActionsWithMultipleBlocks)
	require.Nil(t, err)
	files := []*ast.File{file}

	build := func(change func(p *Process)) string {
		p := NewProcess("", files, nil)
		p.Heap.state = starlark.StringDict{"a": starlark.MakeInt(1)}
		p.NewThread()
		frame := p.currentThread().currentFrame()
		frame.pc = "Actions[0].Block.Stmts[0]"
		frame.vars = starlark.StringDict{"arg": starlark.MakeInt(1)}
		frame.scope = &Scope{vars: starlark.StringDict{"x": starlark.MakeInt(1)},
			flow: ast.Flow_FLOW_SERIAL, loopVars: []string{"i"}, loopRange: []starlark.Value{starlark.MakeInt(1)}}
		p.Roles = []*lib.Role{testRole("Node", 1)}
		// Roles count towards the state only while it refers to them.
		p.Heap.state["nodes"] = starlark.NewList([]starlark.Value{p.Roles[0]})
		if change != nil {
			change(p)
		}
		return p.HashCode()
	}
	base := build(nil)
	assert.Equal(t, base, build(nil), "the same state hashes the same")

	differ := map[string]func(p *Process){
		"heap value": func(p *Process) { p.Heap.state["a"] = starlark.MakeInt(2) },
		"heap name":  func(p *Process) { p.Heap.state["b"] = starlark.MakeInt(1) },
		"pc": func(p *Process) {
			p.currentThread().currentFrame().pc = "Actions[0].Block.Stmts[1]"
		},
		"scope var": func(p *Process) {
			p.currentThread().currentFrame().scope.vars["x"] = starlark.MakeInt(2)
		},
		// Function arguments live in the frame, not the scope chain.
		"function argument": func(p *Process) {
			p.currentThread().currentFrame().vars["arg"] = starlark.MakeInt(2)
		},
		"extra function argument": func(p *Process) {
			p.currentThread().currentFrame().vars["arg2"] = starlark.MakeInt(1)
		},
		"nested scope": func(p *Process) {
			f := p.currentThread().currentFrame()
			f.scope = &Scope{parent: f.scope, vars: starlark.StringDict{}}
		},
		"skipped stmts": func(p *Process) {
			p.currentThread().currentFrame().scope.skipstmts = []int{0}
		},
		"loop range value type": func(p *Process) {
			p.currentThread().currentFrame().scope.loopRange = []starlark.Value{starlark.String("1")}
		},
		"loop range length": func(p *Process) {
			p.currentThread().currentFrame().scope.loopRange = []starlark.Value{starlark.MakeInt(1), starlark.MakeInt(1)}
		},
		"loop vars":     func(p *Process) { p.currentThread().currentFrame().scope.loopVars = []string{"j"} },
		"flow":          func(p *Process) { p.currentThread().currentFrame().scope.flow = ast.Flow_FLOW_PARALLEL },
		"receiver role": func(p *Process) { p.currentThread().currentFrame().obj = p.Roles[0] },
		"extra thread":  func(p *Process) { p.NewThread() },
		"role field": func(p *Process) {
			p.Roles[0].Fields = lib.FromStringDict(starlark.String("fields"), starlark.StringDict{"n": starlark.MakeInt(9)})
		},
		"extra role": func(p *Process) {
			r := testRole("Node", 2)
			p.Roles = append(p.Roles, r)
			p.Heap.state["nodes"].(*starlark.List).Append(r)
		},
		"returns":    func(p *Process) { p.Returns = starlark.StringDict{"Read": starlark.MakeInt(1)} },
		"channel message": func(p *Process) {
			p.ChannelMessages[0] = []*ChannelMessage{{
				receiver: "Node#1", function: "Ping",
				params: starlark.StringDict{"v": starlark.MakeInt(1)},
				frame:  &CallFrame{scope: &Scope{vars: starlark.StringDict{}}},
			}}
		},
	}
	for name, change := range differ {
		assert.NotEqual(t, base, build(change), name)
	}

	// A role nothing in the state refers to (one deleted in this step)
	// still holds its id until the state between steps prunes it, so the
	// state differs by the held id, and only by that.
	deleted := func(p *Process) { p.Roles = append(p.Roles, testRole("Node", 2)) }
	assert.NotEqual(t, base, build(deleted), "held id of a deleted role")
	assert.Equal(t, base, build(func(p *Process) {
		deleted(p)
		p.Roles[1].Fields = lib.FromStringDict(starlark.String("fields"), starlark.StringDict{"n": starlark.MakeInt(9)})
		p.pruneDeadRoles()
	}), "deleted role after pruning")
	assert.Equal(t, build(deleted), build(func(p *Process) {
		deleted(p)
		p.Roles[1].Fields = lib.FromStringDict(starlark.String("fields"), starlark.StringDict{"n": starlark.MakeInt(9)})
	}), "a held role's values are not part of the state")

	// A role an action returned is part of the state, fields included,
	// even when nothing else refers to it.
	returned := func(n int64) func(p *Process) {
		return func(p *Process) {
			r := testRole("Node", 2)
			r.Fields = lib.FromStringDict(starlark.String("fields"), starlark.StringDict{"n": starlark.MakeInt64(n)})
			p.Roles = append(p.Roles, r)
			p.Returns = starlark.StringDict{"Make": r}
		}
	}
	assert.NotEqual(t, build(returned(1)), build(returned(2)), "returned role's field")
	pruned := func(p *Process) {
		returned(1)(p)
		p.pruneDeadRoles()
	}
	assert.Equal(t, build(returned(1)), build(pruned), "a returned role is not pruned")

	// A role the state reaches only through another role's fields counts;
	// so does a change to it.
	throughField := func(n int64) func(p *Process) {
		return func(p *Process) {
			r := testRole("Node", 2)
			r.Fields = lib.FromStringDict(starlark.String("fields"), starlark.StringDict{"n": starlark.MakeInt64(n)})
			p.Roles = append(p.Roles, r)
			p.Roles[0].Fields = lib.FromStringDict(starlark.String("fields"), starlark.StringDict{"peer": r})
		}
	}
	assert.NotEqual(t, build(throughField(1)), build(throughField(2)), "role reached through a field")

	// Two threads in either order are the same state (with Current following
	// the same thread), and a removed thread (a nil entry) is not part of it.
	twoThreads := func(swap bool) func(p *Process) {
		return func(p *Process) {
			p.NewThread()
			p.Threads[1].currentFrame().pc = "Actions[1]"
			if swap {
				p.Threads[0], p.Threads[1] = p.Threads[1], p.Threads[0]
				p.Current = 0
			}
		}
	}
	assert.Equal(t, build(twoThreads(false)), build(twoThreads(true)), "thread order")
	assert.Equal(t, base, build(func(p *Process) { p.Threads = append(p.Threads, nil) }), "removed thread")
}

// A frame parked at a parallel join (pc "") hashes its join block, so joins
// in two different parallel blocks stay apart. Any other frame ignores
// joinBlock: it is meaningful only while pc is "".
func TestParallelJoinHashIncludesJoinBlock(t *testing.T) {
	frame := func(pc, joinBlock string) *CallFrame {
		return &CallFrame{pc: pc, joinBlock: joinBlock, scope: &Scope{vars: starlark.StringDict{}}}
	}
	assert.NotEqual(t,
		frame("", "Actions[0].Block.Stmts[0].Block").HashCode(),
		frame("", "Actions[0].Block.Stmts[1].Block").HashCode(),
		"joins in different parallel blocks must hash apart")
	assert.Equal(t,
		frame("Actions[0].Block.Stmts[0]", "A").HashCode(),
		frame("Actions[0].Block.Stmts[0]", "B").HashCode(),
		"joinBlock must not affect a frame that is not at a join")
	assert.Equal(t,
		frame("Actions[0].Block.Stmts[0]", "").HashCode(),
		frame("Actions[0].Block.Stmts[0]", "A").HashCode(),
		"a stale joinBlock must not affect a frame that is not at a join")

	cloned, err := frame("", "Actions[0].Block.Stmts[1].Block").Clone(map[starlark.Value]starlark.Value{}, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, "Actions[0].Block.Stmts[1].Block", cloned.joinBlock, "Clone must keep joinBlock")
}

// An id an action returned reserves its number, like any stored id, even
// when nothing reaches its role: the allocator sees it through the model
// value, not a role. With returns excluded from the state it doesn't.
func TestReturnedIdReservesItsNumber(t *testing.T) {
	p := NewProcess("", nil, nil)
	p.Returns = starlark.StringDict{"Make": lib.NewModelValue("Worker", 0)}
	assert.Equal(t, map[int64]bool{0: true}, p.roleIdsInUse("Worker"))
	assert.Empty(t, p.roleIdsInUse("Other"))

	excludeReturnsFromState = true
	defer func() { excludeReturnsFromState = false }()
	assert.Empty(t, p.roleIdsInUse("Worker"), "returns aren't state in this mode")
}

// Every walk over the state agrees on what it holds: the symmetry visitor
// sees a value only a pending message's frame holds, and a returned value
// only while returns are part of the state.
func TestAcceptVisitorUsesStateRoots(t *testing.T) {
	used := func(p *Process) map[int64]bool {
		c := NewUsedSymmetricValuesCollector()
		p.AcceptVisitor(c)
		return c.usedValues["node"]
	}
	p := NewProcess("", nil, nil)
	p.ChannelMessages[0] = []*ChannelMessage{{
		receiver: "Other#0", function: "Ping",
		params: starlark.StringDict{},
		frame:  &CallFrame{vars: starlark.StringDict{"n": lib.NewSymmetricValue("node", 1)}, scope: &Scope{vars: starlark.StringDict{}}},
	}}
	p.Returns = starlark.StringDict{"Make": lib.NewSymmetricValue("node", 2)}
	assert.Equal(t, map[int64]bool{1: true, 2: true}, used(p))

	excludeReturnsFromState = true
	defer func() { excludeReturnsFromState = false }()
	assert.Equal(t, map[int64]bool{1: true}, used(p), "returns aren't state in this mode")
}
