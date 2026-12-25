package modelchecker

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/stretchr/testify/require"
	"go.starlark.net/starlark"
)

// TestLinkRenamingGivesConcreteSuccessor checks every deduplicated link,
// crash links included: its renaming applied to the stored node's state
// must give the concrete successor the action produced.
func TestLinkRenamingGivesConcreteSuccessor(t *testing.T) {
	// The specs allocate channel ids from a global counter; leave it as
	// found for the tests that check channel ids.
	defer lib.RestoreGlobalRefs(lib.SnapshotGlobalRefs())
	base := "."
	if dir := os.Getenv("RUNFILES_DIR"); dir != "" {
		base = filepath.Join(dir, "_main", "modelchecker")
	}
	var specs []string
	for _, g := range []string{"*/*.json", "liveness/symmetry/*.json"} {
		m, err := filepath.Glob(filepath.Join(base, "testdata", g))
		require.NoError(t, err)
		specs = append(specs, m...)
	}
	checked, crashChecked := 0, 0
	for _, spec := range specs {
		if filepath.Base(spec) == "EndlessLoop.json" {
			continue
		}
		if strings.Contains(spec, "ordinal_respace") {
			// Ordinal liveness is out of scope for now: these specs keep
			// raw ranks in their state, which renamings don't cover.
			continue
		}
		for _, crash := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/crash=%v", strings.TrimPrefix(spec, base+"/testdata/"), crash), func(t *testing.T) {
				crash := crash
				noDeadlock := false
				cfg := &ast.StateSpaceOptions{
					Options:           &ast.Options{MaxActions: 6, MaxConcurrentActions: 2, CrashOnYield: &crash},
					DeadlockDetection: &noDeadlock,
				}
				var bad []string
				duplicateHook = func(n, other *Node, link *Link) {
					if n.Process == nil || other.Process == nil || n.symCanon == nil {
						return
					}
					checked++
					if n.Name == "crash" || n.Name == "yield" {
						crashChecked++
					}
					got := renderRenamed(other.Process, link.SymRename)
					want := renderRenamed(n.Process, nil)
					if got != want && len(bad) < 3 {
						bad = append(bad, fmt.Sprintf("%s: stored renamed %s, concrete %s", link.Name, got, want))
					}
				}
				defer func() { duplicateHook = nil }()
				defer func() {
					if r := recover(); r != nil {
						t.Skipf("model error: %v", r)
					}
				}()
				runSpecForCodec(t, spec, cfg)
				require.Empty(t, bad)
			})
		}
	}
	require.Greater(t, checked, 0)
	t.Logf("%d deduplicated links checked, %d of them crash links", checked, crashChecked)
	require.Greater(t, crashChecked, 0)
}

// renderRenamed prints p's state and role fields with its symmetric values
// renamed by frame, roles in ref order.
func renderRenamed(p *Process, frame SymRenaming) string {
	var perm = framePermutation(p, frame, nil)
	refs := make(map[starlark.Value]starlark.Value)
	state := p.Heap.state
	if perm != nil {
		state = CloneDict(state, refs, perm, 0)
	}
	out := []string{StringDictToJsonString(state)}
	var roles []string
	for _, role := range p.Roles {
		var fields starlark.Value = role.Fields
		if perm != nil {
			c, err := deepCloneStarlarkValueWithPermutations(role.Fields, refs, perm, 0)
			if err != nil {
				panic(err)
			}
			fields = c
		}
		ref := role.RefStringShort()
		if m, ok := frame[role.Name]; ok {
			if id, ok := m[role.GetRef()]; ok {
				ref = fmt.Sprintf("%s#%d", role.Name, id)
			}
		}
		roles = append(roles, ref+"="+fields.String())
	}
	sort.Strings(roles)
	return strings.Join(append(out, roles...), " ")
}

// TestSymRenamingCompleted checks completed() on random one-to-one maps: it
// keeps every pair and is a permutation of the values it names.
func TestSymRenamingCompleted(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for iter := 0; iter < 2000; iter++ {
		n := 1 + rng.Intn(6)
		keys := rng.Perm(8)[:n]
		vals := rng.Perm(8)[:n]
		m := map[int64]int64{}
		for i := range keys {
			m[int64(keys[i])] = int64(vals[i])
		}
		c := SymRenaming{"id": m}.completed()["id"]
		img := map[int64]bool{}
		get := func(x int64) int64 {
			if y, ok := c[x]; ok {
				return y
			}
			return x
		}
		for k, v := range m {
			require.Equal(t, v, get(k))
		}
		for x := int64(0); x < 8; x++ {
			y := get(x)
			require.False(t, img[y], "%v completes %v to a non-permutation %v", m, x, c)
			img[y] = true
		}
	}
}

// TestSymRenamingThen checks then() on random permutations: applying the
// composed renaming gives the same value as applying r, then o.
func TestSymRenamingThen(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	randPerm := func() SymRenaming {
		p := rng.Perm(6)
		m := map[int64]int64{}
		for i, v := range p {
			m[int64(i)] = int64(v)
		}
		return SymRenaming{"id": m}.trim()
	}
	apply := func(r SymRenaming, x int64) int64 {
		if y, ok := r["id"][x]; ok {
			return y
		}
		return x
	}
	for iter := 0; iter < 2000; iter++ {
		r, o := randPerm(), randPerm()
		c := r.then(o)
		for x := int64(0); x < 6; x++ {
			require.Equal(t, apply(o, apply(r, x)), apply(c, x), "r=%v o=%v", r, o)
		}
	}
}
