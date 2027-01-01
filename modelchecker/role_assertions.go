package modelchecker

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/fizzbee-io/fizzbee/modelchecker/liveness"
	"go.starlark.net/starlark"
)

// Role assertions are temporal formulas declared inside a role, such as
//
//	role TaskRunner:
//	    assertion Finishes:
//	        return self.status == "running" leadsto self.status == "done"
//
// Each one is checked for every instance of the role on its own. An
// instance is born on the link where it becomes reachable and dies on the
// link where it stops being reachable (Link.Born, Link.Died, recorded by
// role_lifetimes.go). A later instance that reuses its id is a different
// one. The formula is checked on a graph of (state, tracked instance) pairs,
// so the number of atoms stays fixed however many instances exist.
//
// After an instance is deleted, the rest of the system keeps running: the
// tracker still follows the state graph, under the same fairness, and the
// assertion reads the instance's frozen snapshot, the values it had at the
// end of the step that deleted it, with self.__deleted__ true. Global state
// keeps changing; everything reached through self (other roles it refers
// to included) stays as it was.
//
// An assertion runs on a private copy: of the state, with self the copy of
// the instance in it, or, after the deletion, of the state and, separately,
// of the snapshot. Anything it writes is discarded.
//
// Which assertions: any temporal formula (`return P leadsto Q`, `return
// P unless Q`, ...), and the prefixed always-eventually and
// eventually-always forms. A safety property written as a formula, such as
// weak until, is checked like any formula, from the instance's birth. The
// prefixed `always` assertion (`return always P`, per-instance safety) is
// still rejected (RejectRoleInvariants); it comes with per-instance safety
// assertions.
//
// Not supported yet: symmetric roles (a symmetric link renames ids, which
// isn't followed yet, issue #427) and `possibly` inside role assertions.

type roleAssertion struct {
	roleIndex, invIndex int
	role                *ast.Role
	inv                 *ast.Invariant
}

func (ra roleAssertion) name() string { return ra.role.Name + "." + ra.inv.Name }

func (ra roleAssertion) pc() string {
	return fmt.Sprintf("Roles[%d].Invariants[%d]", ra.roleIndex, ra.invIndex)
}

// isRoleTemporal reports whether a role assertion is checked per instance:
// a temporal formula, or a prefixed always-eventually or eventually-always
// assertion (which `return always eventually P` parses into). Only the
// assertion syntax with a body: the deprecated invariants block has none to
// run on an instance.
func isRoleTemporal(inv *ast.Invariant) bool {
	return inv.GetBlock() != nil && (inv.GetFormula() != nil || classicFormula(inv) != nil)
}

// formula is the property checked on each instance.
func (ra roleAssertion) formula() *liveness.Formula {
	if ra.inv.Formula != nil {
		return toLivenessFormula(ra.inv.Formula, nil)
	}
	return classicFormula(ra.inv)
}

func roleFormulaAssertions(file *ast.File) []roleAssertion {
	var out []roleAssertion
	for i, role := range file.GetRoles() {
		for j, inv := range role.GetInvariants() {
			if isRoleTemporal(inv) {
				out = append(out, roleAssertion{i, j, role, inv})
			}
		}
	}
	return out
}

// HasRoleFormulaAssertions reports whether a role in file declares a
// temporal formula assertion.
func HasRoleFormulaAssertions(file *ast.File) bool {
	for _, role := range file.GetRoles() {
		for _, inv := range role.GetInvariants() {
			if isRoleTemporal(inv) {
				return true
			}
		}
	}
	return false
}

// instancesOf returns the plain instances of role name that p's state
// reaches, by id: the same notion of alive as Link.Born and Link.Died.
func instancesOf(p *Process, name string) map[int64]*lib.Role {
	out := map[int64]*lib.Role{}
	for slot, r := range reachablePlainRoles(p) {
		if slot.name == name {
			out[slot.id] = r
		}
	}
	return out
}

// roleAtoms evaluates the atoms of a role assertion in the state of process,
// on a private copy of it. role is the instance in that state, or, when
// deleted, its frozen snapshot, which is copied on its own.
func roleAtoms(process *Process, ra roleAssertion, role *lib.Role, deleted bool, prints *[]string) (atoms uint64, err error) {
	defer lib.RestoreGlobalRefs(lib.SnapshotGlobalRefs())
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	refs := make(map[starlark.Value]starlark.Value)
	cloned := assertionCloneWithRefs(process, nil, refs)
	cloned.printTo = prints
	var self *lib.Role
	if deleted {
		// Its own copy, apart from the state's: the snapshot reads the
		// values everything it reaches had when it was deleted.
		c, err := deepCloneStarlarkValue(role, make(map[starlark.Value]starlark.Value))
		if err != nil {
			return 0, err
		}
		self = c.(*lib.Role)
		self.Deleted = true
	} else {
		c, ok := refs[role].(*lib.Role)
		if !ok {
			return 0, fmt.Errorf("instance %s not found in the copy of its state", role.RefStringShort())
		}
		self = c
	}
	result := execFunctionBlockOn(cloned, ra.inv.Name, ra.pc(), nil, self)
	if b, ok := result.(starlark.Bool); ok && ra.inv.Formula == nil {
		// A prefixed assertion returns its one atom.
		if b {
			return 1, nil
		}
		return 0, nil
	}
	list, ok := result.(*starlark.List)
	if !ok {
		return 0, fmt.Errorf("expected the list of atom values, got %v", result)
	}
	if list.Len() > 64 {
		return 0, fmt.Errorf("%d atoms; at most 64 are supported", list.Len())
	}
	for i := 0; i < list.Len(); i++ {
		if list.Index(i).Truth() {
			atoms |= 1 << uint(i)
		}
	}
	return atoms, nil
}

// CheckRoleAssertions checks every role formula assertion, one instance at
// a time, and returns the first counterexample.
func CheckRoleAssertions(root *Node, nodes []*Node) ([]*Link, *InvariantPosition, error) {
	file := root.Process.Files[0]
	assertions := roleFormulaAssertions(file)
	if len(assertions) == 0 {
		return nil, nil, nil
	}
	s := newSccGraph(root, nodes)
	for _, ra := range assertions {
		if slices.Contains(ra.role.Modifiers, "symmetric") {
			return nil, nil, fmt.Errorf("assertion %s: role assertions on symmetric roles are not supported yet", ra.name())
		}
		if ra.inv.Formula != nil {
			if occ, _ := possiblyOccurrences(ra.inv.Formula); len(occ) > 0 {
				return nil, nil, fmt.Errorf("assertion %s: possibly is not supported in role assertions yet", ra.name())
			}
		}
		var path []*Link
		var note string
		var err error
		s.withAssumptions(ra.inv, func(s *sccGraph) {
			var stats roleTrackStats
			path, note, stats, err = s.checkRoleAssertion(ra)
			if err == nil && roleTrackStatsEnabled {
				fmt.Println(stats)
			}
		})
		if err != nil {
			return nil, nil, fmt.Errorf("assertion %s: %w", ra.name(), err)
		}
		if path != nil {
			pos := NewInvariantPosition(0, -1)
			pos.Name = ra.name()
			pos.Note = note
			return path, pos, nil
		}
	}
	return nil, nil, nil
}

// trackKey is a node of the tracked graph: state graph node n while
// following instance id (-1 before any is chosen). After the instance is
// deleted (dead), the rest of the system keeps running: the node still
// follows the state graph, and the assertion reads the instance's frozen
// snapshot snap with the state at n.
type trackKey struct {
	n    int
	id   int64
	dead bool
	snap int
	// seen: the instance has been in a checked state (one between
	// actions). An instance deleted before that, inside the action that
	// created it, is never observed, and its assertion is skipped.
	seen bool
}

// roleOn returns the instance of role name with id that roles lists, or nil.
func roleOn(roles []*lib.Role, name string, id int64) *lib.Role {
	for _, r := range roles {
		if r.Name == name && r.GetRef() == id {
			return r
		}
	}
	return nil
}

func (s *sccGraph) checkRoleAssertion(ra roleAssertion) ([]*Link, string, roleTrackStats, error) {
	s.announce("Checking role assertion", ra.name())
	stats := roleTrackStats{name: ra.name(), states: len(s.nodes)}
	start := time.Now()
	g := s.g
	name := ra.role.Name
	// The instances alive in each state, computed for the states the
	// tracker reaches while following one.
	live := make([]map[int64]*lib.Role, len(s.nodes))
	liveAt := func(n int) map[int64]*lib.Role {
		if live[n] == nil {
			live[n] = instancesOf(s.nodes[n].Process, name)
		}
		return live[n]
	}
	out := make([][]int, len(s.nodes))
	for e, edge := range g.Edges {
		out[edge.From] = append(out[edge.From], e)
	}

	// Frozen snapshots of deleted instances, merged when equal including
	// aliasing (lib.SnapshotKey).
	var snaps []*lib.Role
	snapIds := map[string]int{}
	snapshotOf := func(r *lib.Role) int {
		key := lib.SnapshotKey(r)
		if i, ok := snapIds[key]; ok {
			return i
		}
		snapIds[key] = len(snaps)
		snaps = append(snaps, r)
		return len(snaps) - 1
	}

	type atomKey struct {
		n    int
		id   int64
		dead bool
		snap int
	}
	atomCache := map[atomKey]uint64{}
	// The same state can be checked with different instances or snapshots.
	// Keep their output separate until the failing instance is known.
	rolePrints := map[atomKey][]string{}
	var prints []string
	var evalErr error
	// atomsOf evaluates the assertion in state n on instance id, or, when
	// dead, on its frozen snapshot snap.
	atomsOf := func(n int, id int64, dead bool, snap int) uint64 {
		k := atomKey{n, id, dead, snap}
		if a, ok := atomCache[k]; ok {
			return a
		}
		role := liveAt(n)[id]
		if dead {
			role = snaps[snap]
		}
		stats.evaluations++
		a, err := roleAtoms(s.nodes[n].Process, ra, role, dead, &prints)
		if len(prints) > 0 {
			rolePrints[k] = prints
			prints = nil
		}
		if err != nil && evalErr == nil {
			what := "in"
			if dead {
				what = "after the deletion of"
			}
			evalErr = fmt.Errorf("evaluating it %s %s#%d: %v", what, name, id, err)
		}
		atomCache[k] = a
		return a
	}

	tg := &liveness.Graph{Actions: g.Actions, Owner: g.Owner}
	var keys []trackKey
	var labeled, canStop []bool
	var letters []uint64
	var edgeBase []int
	ids := map[trackKey]int{}
	nodeOf := func(k trackKey) int {
		if i, ok := ids[k]; ok {
			return i
		}
		i := len(keys)
		ids[k] = i
		keys = append(keys, k)
		if g.Owner != nil {
			tg.Alive = append(tg.Alive, g.Alive[k.n])
		}
		tg.Enabled = append(tg.Enabled, g.Enabled[k.n])
		tg.ReadsEnabled = append(tg.ReadsEnabled, g.ReadsEnabled[k.n])
		tg.WeakUnobserved = append(tg.WeakUnobserved, g.WeakUnobserved[k.n])
		isLabeled := k.id >= 0 && s.nodes[k.n].Process.Atoms != nil
		labeled = append(labeled, isLabeled)
		var l uint64
		if isLabeled {
			l = atomsOf(k.n, k.id, k.dead, k.snap)
		}
		letters = append(letters, l)
		canStop = append(canStop, isObservationNode(s.nodes[k.n]))
		return i
	}
	addEdge := func(from int, to trackKey, e int) {
		tg.Edges = append(tg.Edges, liveness.Edge{From: from, To: nodeOf(to), Action: g.Edges[e].Action})
		edgeBase = append(edgeBase, e)
	}

	checked := func(n int) bool { return s.nodes[n].Process.Atoms != nil }
	tg.Init = append(tg.Init, nodeOf(trackKey{n: s.root, id: -1}))
	for _, id := range sortedIds(liveAt(s.root)) {
		tg.Init = append(tg.Init, nodeOf(trackKey{n: s.root, id: id, seen: checked(s.root)}))
	}
	for i := 0; i < len(keys); i++ {
		k := keys[i]
		for _, e := range out[k.n] {
			link := s.links[e]
			to := g.Edges[e].To
			switch {
			case k.dead:
				addEdge(i, trackKey{n: to, id: k.id, dead: true, snap: k.snap}, e)
			case k.id < 0:
				addEdge(i, trackKey{n: to, id: -1}, e)
				for _, r := range link.Born {
					if r.Name == name {
						addEdge(i, trackKey{n: to, id: r.GetRef(), seen: checked(to)}, e)
					}
				}
			default:
				if d := roleOn(link.Died, name, k.id); d != nil {
					if k.seen {
						addEdge(i, trackKey{n: to, id: k.id, dead: true, snap: snapshotOf(d)}, e)
					}
					// Else deleted before it was ever observed: nothing to
					// check.
					continue
				}
				if liveAt(to)[k.id] == nil {
					return nil, "", stats, fmt.Errorf("internal error: %s#%d is gone after link %q, which records no death", name, k.id, link.Name)
				}
				addEdge(i, trackKey{n: to, id: k.id, seen: k.seen || checked(to)}, e)
			}
		}
	}
	tg.NumNodes = len(keys)
	stats.nodes, stats.edges, stats.snapshots = len(keys), len(tg.Edges), len(snaps)
	for _, k := range keys {
		if k.dead {
			stats.deadNodes++
		}
	}
	stats.build = time.Since(start)
	start = time.Now()
	if evalErr != nil {
		return nil, "", stats, evalErr
	}

	p, err := liveness.NewProduct(tg, liveness.Not(ra.formula()), labeled, letters, canStop)
	if err != nil {
		return nil, "", stats, err
	}
	l, err := liveness.Check(p.Graph)
	stats.check = time.Since(start)
	if err != nil || l == nil {
		return nil, "", stats, err
	}
	path := []*Link{InitNodeToLink(s.nodes[s.root])}
	var steps []trackKey
	for _, e := range append(slices.Clone(l.Prefix), l.Loop...) {
		path = append(path, s.links[edgeBase[p.Edge[e]]])
		steps = append(steps, keys[p.Node[p.Graph.Edges[e].To]])
	}
	end := keys[p.Node[l.Start]]
	first := end
	if all := append(slices.Clone(l.Prefix), l.Loop...); len(all) > 0 {
		first = keys[p.Node[p.Graph.Edges[all[0]].From]]
	}
	if l.Stutter {
		path = append(path, &Link{Node: s.nodes[end.n], Name: "stutter"})
	}
	if len(rolePrints) > 0 {
		// Copy only the trace entries with output. A path can revisit a
		// state after the instance was created or deleted.
		tracked := append([]trackKey{first}, steps...)
		if l.Stutter {
			tracked = append(tracked, end)
		}
		for i, k := range tracked {
			if msgs := rolePrints[atomKey{k.n, k.id, k.dead, k.snap}]; len(msgs) > 0 {
				l, n := *path[i], *path[i].Node
				n.Prints = slices.Concat(n.Prints, msgs)
				l.Node = &n
				path[i] = &l
			}
		}
	}
	var snap *lib.Role
	if end.dead {
		snap = snaps[end.snap]
	}
	return path, roleNote(ra, first.id >= 0, end, steps, snap), stats, nil
}

// roleNote names the instance a counterexample is about, where it was
// created and, if it was, deleted, with its snapshot.
func roleNote(ra roleAssertion, fromInit bool, end trackKey, steps []trackKey, snap *lib.Role) string {
	born, died := -1, -1
	for i, k := range steps {
		if !fromInit && k.id == end.id && born < 0 && !k.dead {
			born = i + 1
		}
		if k.dead && died < 0 {
			died = i + 1
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "the instance is %s#%d", ra.role.Name, end.id)
	if born > 0 {
		fmt.Fprintf(&b, ", created at step %d (Init is step 0)", born)
	} else {
		b.WriteString(", present from Init (step 0)")
	}
	if died > 0 && snap != nil {
		fmt.Fprintf(&b, ", deleted at step %d with %s", died, snap.Fields.String())
	}
	return b.String()
}

func sortedIds(m map[int64]*lib.Role) []int64 {
	ids := make([]int64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// roleTrackStatsEnabled prints the size of each tracked graph and the time
// spent on it, for measuring the tracker's cost (FIZZ_ROLE_TRACK_STATS=1).
var roleTrackStatsEnabled = os.Getenv("FIZZ_ROLE_TRACK_STATS") == "1"

type roleTrackStats struct {
	name             string
	states           int
	nodes, deadNodes int
	edges, snapshots int
	evaluations      int
	build, check     time.Duration
}

func (t roleTrackStats) String() string {
	return fmt.Sprintf("Role assertion %s: %d states, %d tracked nodes (%d after a deletion), %d tracked edges, %d snapshots, %d evaluations, build %v, check %v",
		t.name, t.states, t.nodes, t.deadNodes, t.edges, t.snapshots, t.evaluations, t.build, t.check)
}
