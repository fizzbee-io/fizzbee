package modelchecker

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/modelchecker/liveness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSccLivenessMatchesCycleFinder runs both liveness checkers on the
// explored graphs of example specs. They must agree, and every
// counterexample either reports must satisfy the fairness definition.
func TestSccLivenessMatchesCycleFinder(t *testing.T) {
	base := ".."
	if dir := os.Getenv("RUNFILES_DIR"); dir != "" {
		base = filepath.Join(dir, "_main")
	}
	for _, spec := range []string{
		"examples/tutorials/03-multiple-serial-counters/Counter.json",
		"examples/tutorials/16-elements-counter-parallel/Counter.json",
		"examples/tutorials/24-while-stmt-atomic/FairCoin.json",
		"examples/tutorials/26-unfair-coin-toss-while/FairCoin.json",
		"examples/tutorials/27-unfair-coin-toss-while-noreset/FairCoin.json",
		"examples/tutorials/28-unfair-coin-toss-while-return/FairCoin.json",
		"examples/tutorials/30-unfair-coin-toss-method/FairCoin.json",
		"examples/tutorials/31-fair-die-from-coin-toss-method/FairDie.json",
		"examples/tutorials/34-simple-hour-clock/HourClock.json",
		"examples/tutorials/37-unfair-coin-toss-labels/FairCoin.json",
		"examples/tutorials/40-simple-hour-clock-init-action/HourClock.json",
		"examples/comparisons/ewd426-token-ring/TokenRing.json",
		"examples/comparisons/gossa-v1/gossa.json",
		// A weak action enabled everywhere, skipped by a loop through
		// another action's fair choice point.
		"modelchecker/testdata/liveness/WeakAcrossChoice.json",
	} {
		t.Run(spec, func(t *testing.T) {
			file, err := readAstFromFile(filepath.Join(base, spec))
			require.Nil(t, err)
			stateConfig := &ast.StateSpaceOptions{Options: &ast.Options{MaxActions: 100}}
			if yaml := filepath.Join(base, filepath.Dir(spec), "fizz.yaml"); fileExists(yaml) {
				stateConfig, err = ReadOptionsFromYaml(yaml)
				require.Nil(t, err)
			}
			p := NewProcessor([]*ast.File{file}, stateConfig, false, 0, "", "", false, nil, nil, "")
			root, _, err := p.Start()
			require.Nil(t, err)
			nodes, _, _, _ := GetAllNodes(root, stateConfig.GetOptions().GetMaxActions())

			oldPath, oldInv := CheckStrictLiveness(root, nodes)
			newPath, newInv, err := CheckStrictLivenessScc(root, nodes)
			require.Nil(t, err)
			assert.Equal(t, oldInv, newInv)

			s := newSccGraph(root, nodes)
			for name, path := range map[string][]*Link{"cycle finder": oldPath, "scc": newPath} {
				if path == nil {
					continue
				}
				l, err := s.toLasso(path)
				require.Nil(t, err, name)
				// Rebuilding a loop the cycle finder accepted must keep it fair
				// by the cycle finder's own check, which shadow mode relies on.
				if name == "cycle finder" && !l.Stutter {
					fair, _ := isFairCycle(s.cycleFinderLoop(l), false)
					assert.True(t, fair, "rebuilt cycle finder loop")
				}
				if oldInv != nil && newInv != nil && *oldInv == *newInv {
					inv := root.Process.Files[newInv.FileIndex].Invariants[newInv.InvariantIndex]
					_, eventuallyAlways := livenessOperators(inv)
					s.configure(strictLivenessPredicate(nodes, newInv.FileIndex, newInv.InvariantIndex, eventuallyAlways), eventuallyAlways)
					assert.Nil(t, liveness.ValidateLasso(s.g, l), name)
				}
			}
		})
	}
}

func fileExists(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

func TestUnfollowedSymmetricChoices(t *testing.T) {
	fair := &ast.Fairness{Level: ast.FairnessLevel_FAIRNESS_LEVEL_STRONG}
	choice := &ast.Statement{AnyStmt: &ast.AnyStmt{Fairness: fair,
		SourceInfo: &ast.SourceInfo{Start: &ast.Position{Line: 7}}}}
	file := &ast.File{
		Actions: []*ast.Action{{Name: "Step", Block: &ast.Block{Stmts: []*ast.Statement{choice}}}},
	}
	live := []*ast.Invariant{{Name: "Done", Always: true, Eventually: true}}
	domain := func(kind string) []*ast.Statement {
		return []*ast.Statement{{CallStmt: &ast.CallStmt{Name: kind, Vars: []string{"IDS"}}}}
	}
	for _, tc := range []struct {
		kind    string
		live    bool
		choices []string
		kinds   []string
	}{
		{"ordinal", true, []string{"line 7"}, []string{"ordinal"}},
		{"interval", true, []string{"line 7"}, []string{"interval"}},
		{"rotational", true, []string{"line 7"}, []string{"rotational"}},
		{"ordinal", false, nil, nil},
		// The check follows nominal renamings.
		{"nominal", true, nil, nil},
	} {
		file.Invariants = nil
		if tc.live {
			file.Invariants = live
		}
		file.Stmts = domain(tc.kind)
		choices, kinds := UnfollowedSymmetricChoices(file)
		assert.Equal(t, tc.choices, choices, "%s live=%v", tc.kind, tc.live)
		assert.Equal(t, tc.kinds, kinds, "%s live=%v", tc.kind, tc.live)
	}
}

// Every fairness identity a role instance owns gets that instance as its
// owner: a role's fair action, a fair choice inside it, and a thread switch
// of its parallel block. The names are only this test's oracle; the
// adapter reads owners from the links and frames.
func TestSccGraphOwners(t *testing.T) {
	base := ".."
	if dir := os.Getenv("RUNFILES_DIR"); dir != "" {
		base = filepath.Join(dir, "_main")
	}
	s := ownedSccGraph(t, filepath.Join(base, "modelchecker/testdata/liveness/RoleOwners.json"), true)

	kinds := map[string]bool{}
	owners := map[int]bool{}
	for a, key := range s.actionKeys {
		f := s.g.Actions[a]
		if f != liveness.Weak && f != liveness.Strong {
			continue
		}
		name := key[:strings.LastIndexByte(key, '#')]
		owned := strings.HasPrefix(name, "Worker#") || strings.Contains(name, "|Worker#")
		if !owned {
			assert.Equal(t, -1, s.g.Owner[a], "action %q", key)
			continue
		}
		assert.GreaterOrEqual(t, s.g.Owner[a], 0, "action %q has no owner", key)
		owners[s.g.Owner[a]] = true
		switch {
		case strings.HasPrefix(name, "Any:"):
			kinds["choice"] = true
		case strings.HasPrefix(name, "thread-"):
			kinds["thread"] = true
		default:
			kinds["action"] = true
		}
	}
	assert.Equal(t, map[string]bool{"action": true, "choice": true, "thread": true}, kinds)
	assert.Len(t, owners, 2, "one owner per worker")
}

// A role's fair<fault> action whose continuation yields, calls into another
// role's serial function and runs a parallel section. Every step of it is
// crash-class and owned by no one; the strong identity that keeps a started
// fault going belongs to the role whose frame runs it: Server in Glitch's
// own body and parallel section, Store inside Store.Bump.
func TestSccGraphFaultOwners(t *testing.T) {
	base := ".."
	if dir := os.Getenv("RUNFILES_DIR"); dir != "" {
		base = filepath.Join(dir, "_main")
	}
	s := ownedSccGraph(t, filepath.Join(base, "modelchecker/testdata/liveness/RoleFaultOwners.json"), false)

	ownerOfRole := map[string]int{}
	where := map[string]bool{}
	for a, key := range s.actionKeys {
		name := key[:strings.LastIndexByte(key, '#')]
		if s.g.Actions[a] != liveness.Strong {
			assert.Equal(t, -1, s.g.Owner[a], "crash-class step %q", key)
			continue
		}
		require.True(t, strings.HasPrefix(name, "thread-"), "continuation %q", key)
		role := name[strings.LastIndexByte(name, '|')+1:]
		o := s.g.Owner[a]
		require.GreaterOrEqual(t, o, 0, "continuation %q has no owner", key)
		if prev, ok := ownerOfRole[role]; ok {
			assert.Equal(t, prev, o, "continuation %q", key)
		}
		ownerOfRole[role] = o
		switch {
		case strings.Contains(name, "Functions[0]"):
			assert.Equal(t, "Store#0", role, key)
			where["nested call"] = true
		case strings.Contains(name, "Block.Stmts[2].Block"):
			assert.Equal(t, "Server#0", role, key)
			where["parallel"] = true
		default:
			assert.Equal(t, "Server#0", role, key)
			where["body"] = true
		}
	}
	assert.Equal(t, map[string]bool{"body": true, "nested call": true, "parallel": true}, where)
	assert.NotEqual(t, ownerOfRole["Server#0"], ownerOfRole["Store#0"])
}

// ownedSccGraph explores the spec in file and builds its liveness graph.
// Wherever an owned action is enabled, its owner must be alive: the frame
// running a continuation keeps its role reachable.
func ownedSccGraph(t *testing.T, file string, crashOnYield bool) *sccGraph {
	t.Helper()
	f, err := readAstFromFile(file)
	require.Nil(t, err)
	stateConfig := &ast.StateSpaceOptions{Options: &ast.Options{MaxActions: 100, MaxConcurrentActions: 2, CrashOnYield: &crashOnYield}}
	p := NewProcessor([]*ast.File{f}, stateConfig, false, 0, "", "", false, nil, nil, "")
	root, _, err := p.Start()
	require.Nil(t, err)
	nodes, _, _, _ := GetAllNodes(root, stateConfig.GetOptions().GetMaxActions())
	s := newSccGraph(root, nodes)
	require.NotNil(t, s.g.Owner)
	for n, enabled := range s.g.Enabled {
		for _, a := range enabled {
			if o := s.g.Owner[a]; o >= 0 {
				assert.Contains(t, s.g.Alive[n], o, "owner of %q is dead at node %d, where it is enabled", s.actionKeys[a], n)
			}
		}
	}
	return s
}
