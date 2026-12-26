package modelchecker

import (
	"bytes"
	"testing"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.starlark.net/starlark"
)

const (
	ordA = int64(2305843009213693951)
	ordB = int64(3458764513820540927)
	ordC = int64(4611686018427387903)
)

func ordinal(name string, id int64) *lib.SymmetricValue {
	return lib.NewSymmetricValueWithKind(name, id, lib.SymmetryKindOrdinal)
}

func nominal(name string, id int64) *lib.SymmetricValue {
	return lib.NewSymmetricValueWithKind(name, id, lib.SymmetryKindNominal)
}

// traceStep builds one failure-path link whose heap holds state.
func traceStep(t *testing.T, name string, state starlark.StringDict) *Link {
	file, err := parseAstFromString(ActionsWithMultipleBlocks)
	require.Nil(t, err)
	p := NewProcess("", []*ast.File{file}, nil)
	p.Heap.state = state
	return &Link{Name: name, Node: &Node{Process: p}}
}

func list(values ...starlark.Value) *starlark.List { return starlark.NewList(values) }

func printTrace(path []*Link) string {
	var out bytes.Buffer
	WriteFailurePathStates(&out, path)
	return out.String()
}

// Ordinal values are stored as sparse IDs. Traces must show them as ranks
// over the whole path: stable labels across steps, in the values' order.
func TestFailureTraceOrdinalRanksAcrossPath(t *testing.T) {
	path := []*Link{
		traceStep(t, "Init", starlark.StringDict{"events": list()}),
		traceStep(t, "A", starlark.StringDict{"events": list(ordinal("ts", ordB))}),
		traceStep(t, "B", starlark.StringDict{"events": list(ordinal("ts", ordB), ordinal("ts", ordC))}),
		// ordB dropped, ordA inserted before ordC
		traceStep(t, "C", starlark.StringDict{"events": list(ordinal("ts", ordA), ordinal("ts", ordC))}),
	}
	assert.Equal(t, `------
Init
--
state: {"events":[]}
------
A
--
state: {"events":["ts1"]}
------
B
--
state: {"events":["ts1","ts2"]}
------
C
--
state: {"events":["ts0","ts2"]}
------
`, printTrace(path))
}

// Only the ordinal values themselves change. A plain string with the same
// text as an ordinal value, a nominal value of another domain, and a value
// of another domain whose text starts with an ordinal's text all print as
// they are.
func TestFailureTraceLeavesOtherValuesAlone(t *testing.T) {
	path := []*Link{traceStep(t, "S", starlark.StringDict{
		"o":         ordinal("ts", ordA),
		"plain":     starlark.String("ts2305843009213693951"),
		"nominal":   nominal("key", 7),
		"other":     ordinal("tsx", ordB),
		"lookalike": nominal("ts2", 3058430092136939510),
	})}
	got := printTrace(path)
	assert.Contains(t, got, `"o":"ts0"`)
	assert.Contains(t, got, `"other":"tsx0"`)
	assert.Contains(t, got, `"plain":"ts2305843009213693951"`, "plain strings are never rewritten")
	assert.Contains(t, got, `"nominal":"key7"`)
	assert.Contains(t, got, `"lookalike":"ts23058430092136939510"`)
}

// The state, the returns and the role fields are all printed with ranks, and
// the original state is not modified.
func TestFailureTraceRanksInReturnsAndRoleFields(t *testing.T) {
	latest := ordinal("e", ordC)
	step := traceStep(t, "Worker#0.Run", starlark.StringDict{"latest": latest})
	step.Returns = starlark.StringDict{"got": ordinal("e", ordB)}
	step.Node.Roles = []*lib.Role{{
		ID:     lib.NewModelValue("Worker", 0),
		Name:   "Worker",
		Params: lib.FromStringDict(starlark.String("params"), starlark.StringDict{}),
		Fields: lib.FromStringDict(starlark.String("fields"), starlark.StringDict{
			"epoch": ordinal("e", ordA),
			"note":  starlark.String("e2305843009213693951"),
		}),
	}}
	assert.Equal(t, `------
Worker#0.Run
--
state: {"latest":"e2"}
returns: {got: e1}
Worker#0: fields(epoch = e0, note = "e2305843009213693951")
------
`, printTrace([]*Link{step}))
	assert.Same(t, latest, step.Node.Heap.state["latest"])
	assert.Equal(t, ordC, latest.GetId())
}

func TestFailureTraceWithoutOrdinals(t *testing.T) {
	path := []*Link{traceStep(t, "S", starlark.StringDict{"k": nominal("key", 3), "s": starlark.String("x")})}
	assert.Equal(t, "------\nS\n--\nstate: {\"k\":\"key3\",\"s\":\"x\"}\n------\n", printTrace(path))
}

// Symmetric values compare by domain name and ID, not kind. A nominal value
// whose ID equals a rank must not merge with a ranked ordinal value of the
// same domain name, so a domain name shared across kinds keeps its raw IDs.
func TestFailureTraceDomainNameSharedAcrossKinds(t *testing.T) {
	set := starlark.NewSet(2)
	require.NoError(t, set.Insert(ordinal("ts", ordA)))
	require.NoError(t, set.Insert(nominal("ts", 0)))
	path := []*Link{traceStep(t, "S", starlark.StringDict{
		"both":  set,
		"other": ordinal("e", ordB),
	})}
	got := printTrace(path)
	assert.Contains(t, got, `"both":["ts0","ts2305843009213693951"]`, "both values, raw IDs")
	assert.Contains(t, got, `"other":"e0"`, "other ordinal domains are still ranked")
	assert.Equal(t, 2, set.Len(), "the original set is unchanged")
}

// Nil links are skipped rather than dereferenced.
func TestFailureTraceSkipsNilLinks(t *testing.T) {
	path := []*Link{nil, {Name: "no-node"}, traceStep(t, "S", starlark.StringDict{"o": ordinal("ts", ordA)})}
	assert.Equal(t, "------\nS\n--\nstate: {\"o\":\"ts0\"}\n------\n", printTrace(path))
}

// A link into a deduplicated state carries the renaming from the stored
// state to the one the action produced. The trace follows the renamings,
// composed along the path, so a self loop that swaps two nominal ids
// prints as the run it stands for, labels included.
func TestFailureTraceFollowsLinkRenamings(t *testing.T) {
	stored := starlark.StringDict{"holder": nominal("id", 0), "ids": list(nominal("id", 0), nominal("id", 1))}
	swap := SymRenaming{"id": {0: 1, 1: 0}}
	pass := func(name string) *Link {
		l := traceStep(t, name, stored)
		l.SymRename = swap
		return l
	}
	path := []*Link{traceStep(t, "Init", stored), pass("Pass:to=id1"), pass("Pass:to=id1"), pass("Pass:to=id1")}
	assert.Equal(t, `------
Init
--
state: {"holder":"id0","ids":["id0","id1"]}
------
Pass:to=id1
--
state: {"holder":"id1","ids":["id1","id0"]}
------
Pass:to=id0
--
state: {"holder":"id0","ids":["id0","id1"]}
------
Pass:to=id1
--
state: {"holder":"id1","ids":["id1","id0"]}
------
`, printTrace(path))
}

// renameLabel renames role refs and nominal values in the label formats
// the checker emits, and leaves other words and numbers alone.
func TestRenameLabel(t *testing.T) {
	frame := SymRenaming{"id": {0: 1, 1: 0}, "Worker": {0: 2, 2: 0}}
	for label, want := range map[string]string{
		"Worker#0.Work":            "Worker#2.Work",
		"Worker#1.Work":            "Worker#1.Work",
		"Any:v=id1":                "Any:v=id0",
		"Any:v=(id0, Worker#2)":    "Any:v=(id1, Worker#0)",
		"Any:copies left=3":        "Any:copies left=3",
		"Server#0.Handle":          "Server#0.Handle",
		"Any:x=idx1":               "Any:x=idx1",
		"crash":                    "crash",
		"Any:Worker left=2":        "Any:Worker left=2",
		"Worker#0.Send(id0, id12)": "Worker#2.Send(id1, id12)",
	} {
		assert.Equal(t, want, renameLabel(label, frame), label)
	}
	assert.Equal(t, "Worker#0.Work", renameLabel("Worker#0.Work", nil))
}

// Folding a step into its choice composes their renamings, and the
// choice's label moves into the frame of the state the step left.
func TestFoldComposesRenamings(t *testing.T) {
	stored := starlark.StringDict{"holder": nominal("id", 0)}
	step := traceStep(t, "Pass", stored)
	step.SymRename = SymRenaming{"id": {0: 1, 1: 0}}
	choice := traceStep(t, "Any:v=id1", stored)
	folded := FoldChoiceStepsLines([]*Link{traceStep(t, "Init", stored), step, choice})
	require.Len(t, folded, 2)
	assert.Contains(t, folded[1].Name, "v=id0")
	assert.Equal(t, SymRenaming{"id": {0: 1, 1: 0}}, folded[1].SymRename)

	choice.SymRename = SymRenaming{"id": {0: 1, 1: 0}}
	folded = FoldChoiceStepsLines([]*Link{traceStep(t, "Init", stored), step, choice})
	assert.Nil(t, folded[1].SymRename, "two swaps compose to the identity")
}

// A trace prints each link's own returns, not the stored state's: returns
// aren't part of the state, so links into one stored state can return
// different values. They are in the frame of the state the link leaves.
func TestFailureTracePrintsLinkReturns(t *testing.T) {
	stored := starlark.StringDict{"holder": nominal("id", 0)}
	swap := SymRenaming{"id": {0: 1, 1: 0}}
	pass := func() *Link {
		l := traceStep(t, "Pass", stored)
		// The stored state keeps whatever the first path to it returned.
		l.Node.Process.Returns = starlark.StringDict{"Pass": nominal("id", 0)}
		l.Returns = starlark.StringDict{"Pass": nominal("id", 1)}
		l.SymRename = swap
		return l
	}
	out := printTrace([]*Link{traceStep(t, "Init", stored), pass(), pass()})
	assert.Equal(t, `------
Init
--
state: {"holder":"id0"}
------
Pass
--
state: {"holder":"id1"}
returns: {Pass: id1}
------
Pass
--
state: {"holder":"id0"}
returns: {Pass: id0}
------
`, out)
}

// Two different renamings in a row: a 3-cycle, then a swap. Composing them
// in the wrong order gives a different state, which a swap composed with
// itself can't show.
func TestFailureTraceComposesDistinctRenamings(t *testing.T) {
	stored := starlark.StringDict{"a": nominal("id", 0), "b": nominal("id", 1)}
	step := func(name string, r SymRenaming) *Link {
		l := traceStep(t, name, stored)
		l.SymRename = r
		return l
	}
	// The first link's run holds id1, id2 where the stored state holds
	// id0, id1. The second link's renaming is in the stored frame, so the
	// run's values come from applying it first, then the 3-cycle: a gets
	// 0 -> 1 -> 2, b gets 1 -> 0 -> 1.
	path := []*Link{
		traceStep(t, "Init", stored),
		step("Rotate", SymRenaming{"id": {0: 1, 1: 2, 2: 0}}),
		step("Swap", SymRenaming{"id": {0: 1, 1: 0}}),
	}
	assert.Equal(t, `------
Init
--
state: {"a":"id0","b":"id1"}
------
Rotate
--
state: {"a":"id1","b":"id2"}
------
Swap
--
state: {"a":"id2","b":"id1"}
------
`, printTrace(path))
}
