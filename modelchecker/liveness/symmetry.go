package liveness

import "fmt"

// Fairness on a symmetry-reduced graph (issue #427).
//
// With symmetry reduction, an edge may lead to a stored representative that
// is a renaming of the state the action produced. Fairness is per concrete
// instance (Worker#0.Work, a choice of id1, thread-1), so a loop of the
// reduced graph must be judged with the instances renamed along the way:
// otherwise a worker can look continuously enabled when concretely the
// token passes between two of them.
//
// CheckSymmetric unwinds each candidate component of the reduced graph over
// (node, frame) pairs, where the frame renames the node's stored values into
// the concrete run's, and runs the plain check on that unwinding. Every pair
// stands for a concrete state, so fairness is judged on concrete instances:
// this is the annotated quotient structure unwound (Emerson and Sistla,
// "Symmetry and model checking", 1996). Only components that could hold a
// fair accepting loop are unwound, and each one from one node: the unwinding
// of a strongly connected component is, up to renaming, the same from any of
// its nodes and frames, and fairness is invariant under renaming.

// Renamer is the symmetry of a reduced graph. Renamings are indices;
// Identity is the identity.
type Renamer interface {
	Identity() int
	// Then returns the renaming that applies p, then q.
	Then(p, q int) int
	Inverse(p int) int
	// Rename returns action a with its symmetric values renamed by p. It may
	// add actions to the graph, with a's fairness and, when the graph has
	// owners, a's owner.
	Rename(a, p int) int
}

// FrameKeyer is optionally implemented by a Renamer: FrameKey(n, f)
// identifies the concrete state node n stands for under frame f, so that
// frames differing only by a symmetry of the state itself unwind to one
// node. Without it, unwinding keys by (node, frame).
type FrameKeyer interface {
	FrameKey(n, f int) string
}

// CheckSymmetric reports whether g, a reduced graph whose edge e leads to a
// representative renamed by edgeRename[e], has a fair accepting loop or a
// fair stutter. A loop's edges are edges of g; the caller follows the
// renamings along them to print the concrete run.
func CheckSymmetric(g *Graph, edgeRename []int, r Renamer) (*Lasso, error) {
	if err := g.validate(); err != nil {
		return nil, err
	}
	g.buildOut()
	c := &checker{g: g, mark: make([]int, g.NumNodes)}
	c.bfs()
	// A stutter is a property of the state alone: enabledness and the
	// predicate are invariant under renaming.
	if n := c.stutterNode(); n >= 0 {
		return &Lasso{Prefix: c.prefix(n), Start: n, Stutter: true}, nil
	}
	var nodes []int
	for n := 0; n < g.NumNodes; n++ {
		if c.depth[n] >= 0 && g.loopAllowed(n) {
			nodes = append(nodes, n)
		}
	}
	t := newTarjan(g)
	for _, nodes := range t.components(nodes) {
		comp := c.analyze(nodes)
		// Renaming keeps a node's acceptance sets, so a component that
		// misses one misses it in every frame.
		if len(comp.edges) == 0 || comp.accept != g.acceptMask() {
			continue
		}
		l, err := c.unwoundLasso(nodes, edgeRename, r)
		if err != nil || l != nil {
			return l, err
		}
	}
	return nil, nil
}

// MaxUnwoundNodes caps the unwinding of one component.
var MaxUnwoundNodes = 5_000_000

// UnwoundSizes records the size of each component unwound, for diagnostics.
var UnwoundSizes []int

// unwoundLasso unwinds the component nodes over the renamings of its own
// edges, from (start, identity), runs the plain check on it, and maps a
// loop it finds back to edges of the reduced graph. The prefix runs from
// the root to start in the reduced graph, then inside the unwinding. start
// is the component's node nearest the root, as the plain check's loops
// start at the first node of their component it reaches (so a loop starts
// at the state an action leaves, not halfway through one).
func (c *checker) unwoundLasso(nodes []int, edgeRename []int, r Renamer) (*Lasso, error) {
	g := c.g
	in := make(map[int]bool, len(nodes))
	for _, n := range nodes {
		in[n] = true
	}
	type key struct{ n, f int }
	type fkey struct {
		n int
		s string
	}
	idx := map[key]int{}
	byState := map[fkey]int{}
	keyer, _ := r.(FrameKeyer)
	var un []key
	visit := func(k key) int {
		if i, ok := idx[k]; ok {
			return i
		}
		if keyer != nil {
			fk := fkey{k.n, keyer.FrameKey(k.n, k.f)}
			if i, ok := byState[fk]; ok {
				idx[k] = i
				return i
			}
			byState[fk] = len(un)
		}
		idx[k] = len(un)
		un = append(un, k)
		return idx[k]
	}
	u := &Graph{NumAcceptSets: g.NumAcceptSets}
	var edgeBase []int
	start := nodes[0]
	for _, n := range nodes {
		if c.depth[n] < c.depth[start] || (c.depth[n] == c.depth[start] && n < start) {
			start = n
		}
	}
	visit(key{start, r.Identity()})
	for i := 0; i < len(un); i++ {
		if len(un) > MaxUnwoundNodes {
			return nil, fmt.Errorf("unwinding a component of %d nodes passed %d nodes", len(nodes), MaxUnwoundNodes)
		}
		cur := un[i]
		for _, e := range g.out[cur.n] {
			edge := g.Edges[e]
			if g.Actions[edge.Action] == Crash || !in[edge.To] {
				continue
			}
			to := visit(key{edge.To, r.Then(edgeRename[e], cur.f)})
			u.Edges = append(u.Edges, Edge{From: i, To: to, Action: r.Rename(edge.Action, cur.f)})
			edgeBase = append(edgeBase, e)
		}
	}
	UnwoundSizes = append(UnwoundSizes, len(un))
	n := len(un)
	u.NumNodes = n
	u.Init = []int{0}
	u.Enabled = make([][]int, n)
	u.ReadsEnabled = make([]bool, n)
	u.WeakUnobserved = make([]bool, n)
	if g.Accept != nil {
		u.Accept = make([]uint64, n)
	}
	for i, k := range un {
		for _, a := range g.enabled(k.n) {
			u.Enabled[i] = append(u.Enabled[i], r.Rename(a, k.f))
		}
		u.ReadsEnabled[i] = g.readsEnabled(k.n)
		u.WeakUnobserved[i] = g.WeakUnobserved != nil && g.WeakUnobserved[k.n]
		if g.Accept != nil {
			u.Accept[i] = g.Accept[k.n]
		}
	}
	u.Actions = g.Actions // after Rename may have added actions
	if g.Owner != nil {
		// Owners are plain role instances, which renamings leave alone:
		// Rename gives an action it adds its original's owner, and each
		// copy of a node has its node's live instances.
		u.Owner = g.Owner
		u.Alive = make([][]int, n)
		for i, k := range un {
			u.Alive[i] = g.Alive[k.n]
		}
	}
	l, err := Check(u)
	if err != nil || l == nil {
		return nil, err
	}
	if l.Stutter {
		return nil, fmt.Errorf("internal error: unexpected stutter inside an unwound component")
	}
	out := &Lasso{Prefix: c.prefix(start), Start: un[l.Start].n}
	for _, e := range l.Prefix {
		out.Prefix = append(out.Prefix, edgeBase[e])
	}
	for _, e := range l.Loop {
		out.Loop = append(out.Loop, edgeBase[e])
	}
	return out, nil
}
