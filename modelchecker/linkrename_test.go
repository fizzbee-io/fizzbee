package modelchecker

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.starlark.net/starlark"
	"google.golang.org/protobuf/proto"
)

// TestLinkRenamingGivesConcreteSuccessor checks every deduplicated link,
// crash links included: the stored node's process with its symmetric
// values renamed by the link's renaming must hash the same as the concrete
// successor the action produced. The hash is the dedup hash, so it covers
// everything that decides a duplicate: state, role fields and refs,
// threads and their frames, and channel messages. Returns aren't in it:
// they live on the link, in the concrete successor's values, and
// TestFailureTracePrintsLinkReturns covers how a trace prints them.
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
	// Specs that stop with a model error under this test's options, and
	// the error each must stop with. Any other panic fails the test, in
	// these specs too.
	expectedErrors := map[string]string{
		// These check that a model error is reported.
		"predicate_calls/AllocThenFail.json": "division by zero",
		"predicate_calls/DivByZero.json":     "division by zero",
		"predicate_calls/Oneof.json":         "a fizz func called in an expression must be deterministic",
		"predicate_calls/Require.json":       "a fizz func called in an expression can't disable a transition",
		// With two concurrent actions, two threads holding the same ordinal
		// segment across a yield both insert into it, and the second insert
		// stops. Public main does the same; their own test runs one action
		// at a time.
		"ordinal_respace/HeldSegment.json":  "already exists",
		"ordinal_respace/ResolvedMemo.json": "already exists",
	}
	checked, renamed, crashChecked, runs, errored := 0, 0, 0, 0, 0
	threadChecked, threadRenamed := 0, 0
	for _, spec := range specs {
		name, err := filepath.Rel(filepath.Join(base, "testdata"), spec)
		require.NoError(t, err)
		if filepath.Base(spec) == "EndlessLoop.json" {
			continue
		}
		for _, crash := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/crash=%v", name, crash), func(t *testing.T) {
				crash := crash
				noDeadlock := false
				cfg := &ast.StateSpaceOptions{
					Options:           &ast.Options{MaxActions: 6, MaxConcurrentActions: 2, CrashOnYield: &crash},
					DeadlockDetection: &noDeadlock,
				}
				var bad []string
				duplicateHook = func(n, other *Node, link *Link) {
					if n.Process == nil || other.Process == nil {
						return
					}
					checked++
					if link.SymRename != nil {
						renamed++
					}
					if n.Name == "crash" || n.Name == "yield" {
						crashChecked++
					}
					stored, storedThreads := renamedHashes(other.Process, link.SymRename)
					concrete, concreteThreads := renamedHashes(n.Process, nil)
					if stored != concrete && len(bad) < 3 {
						bad = append(bad, fmt.Sprintf("%s: stored %s renamed by %v, concrete %s",
							link.Name, renderRenamed(other.Process, link.SymRename), link.SymRename, renderRenamed(n.Process, nil)))
					}
					// Stored thread i is the produced state's thread
					// SymRename["thread-"][i] (i when unlisted).
					for i, h := range storedThreads {
						if h == "" {
							continue
						}
						j := int64(i)
						if to, ok := link.SymRename[threadPrefix][j]; ok {
							j = to
						}
						threadChecked++
						if j != int64(i) {
							threadRenamed++
						}
						if (j >= int64(len(concreteThreads)) || concreteThreads[j] != h) && len(bad) < 3 {
							bad = append(bad, fmt.Sprintf("%s: stored thread %d is not produced thread %d (renaming %v)", link.Name, i, j, link.SymRename))
						}
					}
				}
				defer func() { duplicateHook = nil }()
				func() {
					defer func() {
						if r := recover(); r != nil {
							want, ok := expectedErrors[name]
							if !ok || !strings.Contains(fmt.Sprint(r), want) {
								t.Fatalf("unexpected panic: %v", r)
							}
							errored++
						}
					}()
					f, err := readAstFromFile(spec)
					require.NoError(t, err)
					if f.GetFrontMatter().GetYaml() != "" {
						fm, err := ReadOptionsFromYamlString(f.GetFrontMatter().GetYaml())
						require.NoError(t, err)
						proto.Merge(cfg, fm)
					}
					p := NewProcessor([]*ast.File{f}, cfg, false, 0, filepath.Dir(spec), "", false, nil, nil, "")
					_, _, err = p.Start()
					require.NoError(t, err)
				}()
				runs++
				require.Empty(t, bad)
			})
		}
	}
	t.Logf("%d runs (%d stopped with an expected model error): %d deduplicated links checked, %d renamed, %d crash links; %d threads checked, %d reordered",
		runs, errored, checked, renamed, crashChecked, threadChecked, threadRenamed)
	require.Greater(t, renamed, 0)
	require.Greater(t, threadRenamed, 0)
	require.Greater(t, crashChecked, 0)
}

// renamedHash is p's dedup hash with its symmetric values renamed by r.
func renamedHash(p *Process, r SymRenaming) string {
	h, _ := renamedHashes(p, r)
	return h
}

// renamedHashes is renamedHash and p's thread hashes, by thread index, with
// its symmetric values renamed by r.
func renamedHashes(p *Process, r SymRenaming) (string, []string) {
	p2, refs, used := p.getUsedSymmetricValuesFromClone()
	// As getSymmetryTranslationsWithPerm does: the hash covers it.
	p2.RotationalLastAllocated = p.RotationalLastAllocated
	perm := map[*lib.SymmetricValue][]*lib.SymmetricValue{}
	for _, values := range used {
		for _, sv := range values {
			id := sv.GetId()
			if nid, ok := r[sv.GetPrefix()][id]; ok {
				id = nid
			}
			perm[sv] = []*lib.SymmetricValue{lib.NewSymmetricValueWithKind(sv.GetPrefix(), id, sv.GetKind())}
		}
	}
	h := p2.symmetricHashWithoutClone(refs, perm, 0)
	return h, p2.CachedThreadHashes
}

// renderRenamed prints p's state and role fields with its nominal values
// renamed by frame, roles in ref order, for failure messages.
func renderRenamed(p *Process, frame SymRenaming) string {
	perm := framePermutation(p, frame, nil)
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
		if id, ok := frame[role.Name][role.GetRef()]; ok {
			ref = fmt.Sprintf("%s#%d", role.Name, id)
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

// TestDuplicateRenamingFromCanonicalMaps checks the renaming Duplicate
// builds from two canonical maps. symCanon maps the k values a state holds
// one-to-one onto the canonical values 0..k-1, and two states that dedup
// to each other hold the same canonical values. So the composed renaming
// is exact on the values the stored state holds: each goes to the value of
// the successor with the same canonical image. What it does to a value
// neither state holds isn't observable, and completion only makes it a
// permutation.
func TestDuplicateRenamingFromCanonicalMaps(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	canon := func(held []int) map[int64]int64 {
		images := rng.Perm(len(held))
		m := map[int64]int64{}
		for i, v := range held {
			m[int64(v)] = int64(images[i])
		}
		return m
	}
	for iter := 0; iter < 2000; iter++ {
		k := 1 + rng.Intn(5)
		stored, successor := rng.Perm(8)[:k], rng.Perm(8)[:k]
		storedCanon, successorCanon := canon(stored), canon(successor)
		r := SymRenaming{"id": storedCanon}.then(SymRenaming{"id": successorCanon}.inverse()).completed()
		get := func(x int64) int64 {
			if y, ok := r["id"][x]; ok {
				return y
			}
			return x
		}
		for _, v := range stored {
			want := int64(-1)
			for w, c := range successorCanon {
				if c == storedCanon[int64(v)] {
					want = w
				}
			}
			require.Equal(t, want, get(int64(v)), "stored %v successor %v", storedCanon, successorCanon)
		}
		img := map[int64]bool{}
		for x := int64(0); x < 8; x++ {
			require.False(t, img[get(x)], "not a permutation: %v", r)
			img[get(x)] = true
		}
	}
}

// TestFailureTraceThroughCheckerAndFold runs the checker on a spec whose
// liveness loop is a self loop that swaps two ids through a choice link,
// then prints the counterexample as the console does: canonicalization,
// deduplication, the choice link, folding and printing together. Each
// printed Pass must hand the token to the id it chose, folded or not, and
// the loop must be the concrete one: two Passes, back to the first holder,
// as --no-symmetry-reduction prints it, not the reduced self loop.
func TestFailureTraceThroughCheckerAndFold(t *testing.T) {
	base := "."
	if dir := os.Getenv("RUNFILES_DIR"); dir != "" {
		base = filepath.Join(dir, "_main", "modelchecker")
	}
	defer lib.RestoreGlobalRefs(lib.SnapshotGlobalRefs())
	file, err := readAstFromFile(filepath.Join(base, "testdata", "liveness", "symmetry", "SwapChoice.json"))
	require.NoError(t, err)
	noDeadlock := false
	cfg := &ast.StateSpaceOptions{Options: &ast.Options{MaxActions: 10}, DeadlockDetection: &noDeadlock}
	p := NewProcessor([]*ast.File{file}, cfg, false, 0, "", "", false, nil, nil, "")
	root, _, err := p.Start()
	require.NoError(t, err)
	nodes, _, _, _ := GetAllNodes(root, 10)
	path, inv, err := CheckStrictLivenessScc(root, nodes)
	require.NoError(t, err)
	require.NotNil(t, inv)
	renamed := false
	for _, l := range path {
		renamed = renamed || l.SymRename != nil
	}
	require.True(t, renamed, "the loop should go through a renamed link")

	var folded bytes.Buffer
	WriteFailurePathStates(&folded, FoldChoiceStepsLines(path))
	assert.Equal(t, `------
Init
    holder=id0
--
state: {"done":false,"holder":"id0","ids":["id0","id1"]}
------
Pass
    v=id1
--
state: {"done":false,"holder":"id1","ids":["id0","id1"]}
------
Pass
    v=id0
--
state: {"done":false,"holder":"id0","ids":["id0","id1"]}
------
`, folded.String())

	// Unfolded, the same states print, with the choice as its own link.
	var unfolded bytes.Buffer
	WriteFailurePathStates(&unfolded, path)
	lastState := func(s string) string {
		i := strings.LastIndex(s, "state: ")
		return s[i : i+strings.Index(s[i:], "\n")]
	}
	assert.Equal(t, lastState(folded.String()), lastState(unfolded.String()))
	assert.Contains(t, unfolded.String(), "Any:v=id1")
	assert.Contains(t, unfolded.String(), "Any:v=id0")
}
