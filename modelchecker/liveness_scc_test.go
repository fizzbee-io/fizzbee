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

func TestSymmetricFairActions(t *testing.T) {
	fair := &ast.Fairness{Level: ast.FairnessLevel_FAIRNESS_LEVEL_WEAK}
	file := &ast.File{
		Roles: []*ast.Role{
			{Name: "Worker", Modifiers: []string{"symmetric"}, Actions: []*ast.Action{
				{Name: "Init", Fairness: fair},
				{Name: "Work", Fairness: fair},
				{Name: "Idle"},
			}},
			{Name: "Leader", Actions: []*ast.Action{{Name: "Elect", Fairness: fair}}},
		},
	}
	assert.Empty(t, SymmetricFairActions(file), "no liveness assertion")
	file.Invariants = []*ast.Invariant{{Name: "Done", Always: true, Eventually: true}}
	assert.Equal(t, []string{"Worker.Work"}, SymmetricFairActions(file))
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
	file, err := readAstFromFile(filepath.Join(base, "modelchecker/testdata/liveness/RoleOwners.json"))
	require.Nil(t, err)
	stateConfig := &ast.StateSpaceOptions{Options: &ast.Options{MaxActions: 100, MaxConcurrentActions: 2}}
	p := NewProcessor([]*ast.File{file}, stateConfig, false, 0, "", "", false, nil, nil, "")
	root, _, err := p.Start()
	require.Nil(t, err)
	nodes, _, _, _ := GetAllNodes(root, stateConfig.GetOptions().GetMaxActions())
	s := newSccGraph(root, nodes)
	require.NotNil(t, s.g.Owner)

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
