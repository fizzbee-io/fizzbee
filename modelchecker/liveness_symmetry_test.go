package modelchecker

import (
	"os"
	"path/filepath"
	"testing"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// TestSymmetricLivenessVerdicts checks liveness specs whose loops go through
// renamed links: symmetric roles and nominal values under symmetry
// reduction, and threads that dedup lists in another order, with or
// without it. The verdict must be the unreduced run's, with or without
// reduction, and the old check (FIZZ_SYM_LIVENESS=off) must get the
// specs marked wrongOff wrong, so the test shows the renamings matter.
func TestSymmetricLivenessVerdicts(t *testing.T) {
	defer lib.RestoreGlobalRefs(lib.SnapshotGlobalRefs())
	base := "."
	if dir := os.Getenv("RUNFILES_DIR"); dir != "" {
		base = filepath.Join(dir, "_main", "modelchecker")
	}
	threadSpec := map[string]bool{"ThreadReorder": true, "ThreadReorderCapped": true, "RoleThreadReorder": true}
	for _, tc := range []struct {
		spec     string
		fails    bool
		wrongOff bool // the old check gets it wrong under reduction
	}{
		// The token passes between instances: no one instance is enabled
		// throughout, so the loop that never finishes is fair.
		{"AssumeToken", true, true},
		{"FormulaToken", true, true},
		{"RoleToken", true, true},
		{"SerialToken", true, true},
		{"NominalChoice", true, true},
		{"NominalMovingTarget", true, true},
		{"NominalRoleMix", true, true},
		{"RoleAnyWeak", true, true},
		{"RoleAnyStrong", false, false},
		{"SwapChoice", true, false},
		// Thread switches are fair per run: both runs write infinitely often.
		{"ThreadReorder", false, true},
		{"ThreadReorderCapped", false, true},
		{"RoleThreadReorder", false, true}, // the same, as role assertions
		{"SymThreads", false, false},
	} {
		for _, reduce := range []bool{true, false} {
			for _, off := range []bool{false, true} {
				name := tc.spec
				if !reduce {
					name += "/no-symmetry-reduction"
				}
				if off {
					name += "/off"
				}
				t.Run(name, func(t *testing.T) {
					if off {
						t.Setenv("FIZZ_SYM_LIVENESS", "off")
					}
					f, err := readAstFromFile(filepath.Join(base, "testdata", "liveness", "symmetry", tc.spec+".json"))
					require.NoError(t, err)
					noDeadlock := false
					// The command line defaults.
					cfg := &ast.StateSpaceOptions{Options: &ast.Options{MaxActions: 100, MaxConcurrentActions: 2}, DeadlockDetection: &noDeadlock}
					if f.GetFrontMatter().GetYaml() != "" {
						fm, err := ReadOptionsFromYamlString(f.GetFrontMatter().GetYaml())
						require.NoError(t, err)
						proto.Merge(cfg, fm)
					}
					p := NewProcessor([]*ast.File{f}, cfg, false, 0, "", "", false, nil, nil, "")
					p.SetDisableSymmetryReduction(!reduce)
					root, _, err := p.Start()
					require.NoError(t, err)
					nodes, _, _, _ := GetAllNodes(root, 100)
					_, inv, err := CheckStrictLivenessScc(root, nodes)
					require.NoError(t, err)
					if inv == nil {
						_, inv, err = CheckFormulaAssertions(root, nodes, false)
						require.NoError(t, err)
					}
					if inv == nil {
						_, inv, err = CheckRoleAssertions(root, nodes)
						require.NoError(t, err)
					}
					want := tc.fails
					// The old check is wrong on these with reduction, and on
					// the thread specs without it too, since dedup still
					// reorders threads.
					if off && tc.wrongOff && (reduce || threadSpec[tc.spec]) {
						want = !want
					}
					require.Equal(t, want, inv != nil, "fails")
				})
			}
		}
	}
}
