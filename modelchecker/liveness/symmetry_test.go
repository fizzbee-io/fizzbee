package liveness

import (
	"fmt"
	"math/rand"
	"testing"
)

// testRenamer: permutations of {0..k-1}, actions are (template, point)
// pairs encoded as template*k + point, plus point-free actions after them.
type testRenamer struct {
	k     int
	perms [][]int
	index map[string]int
	g     *Graph
	nTmpl int
}

func (r *testRenamer) intern(p []int) int {
	key := fmt.Sprint(p)
	if i, ok := r.index[key]; ok {
		return i
	}
	r.index[key] = len(r.perms)
	r.perms = append(r.perms, p)
	return len(r.perms) - 1
}

func (r *testRenamer) Identity() int { return 0 }
func (r *testRenamer) Then(p, q int) int {
	out := make([]int, r.k)
	for i := range out {
		out[i] = r.perms[q][r.perms[p][i]]
	}
	return r.intern(out)
}
func (r *testRenamer) Inverse(p int) int {
	out := make([]int, r.k)
	for i, v := range r.perms[p] {
		out[v] = i
	}
	return r.intern(out)
}
func (r *testRenamer) Rename(a, p int) int {
	if a >= r.nTmpl*r.k {
		return a
	}
	return (a/r.k)*r.k + r.perms[p][a%r.k]
}

func allPerms(k int) [][]int {
	if k == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range allPerms(k - 1) {
		for pos := 0; pos <= len(p); pos++ {
			q := append(append(append([]int{}, p[:pos]...), k-1), p[pos:]...)
			out = append(out, q)
		}
	}
	return out
}

// unwind builds the (node, frame) unwinding of a reduced graph from its init
// node: every (node, frame) pair the run can reach.
func unwind(g *Graph, rename []int, r *testRenamer) *Graph {
	type key struct{ n, f int }
	idx := map[key]int{}
	var nodes []key
	visit := func(k key) int {
		if i, ok := idx[k]; ok {
			return i
		}
		idx[k] = len(nodes)
		nodes = append(nodes, k)
		return idx[k]
	}
	u := &Graph{Actions: g.Actions, NumAcceptSets: g.NumAcceptSets}
	visit(key{g.Init[0], 0})
	for i := 0; i < len(nodes); i++ {
		cur := nodes[i]
		for e, edge := range g.Edges {
			if edge.From != cur.n {
				continue
			}
			to := visit(key{edge.To, r.Then(rename[e], cur.f)})
			u.Edges = append(u.Edges, Edge{From: i, To: to, Action: r.Rename(edge.Action, cur.f)})
		}
	}
	u.NumNodes = len(nodes)
	u.Init = []int{0}
	u.Enabled = make([][]int, len(nodes))
	if g.Accept != nil {
		u.Accept = make([]uint64, len(nodes))
	}
	if g.LoopAllowed != nil {
		u.LoopAllowed = make([]bool, len(nodes))
	}
	if g.FailsIfStuck != nil {
		u.FailsIfStuck = make([]bool, len(nodes))
	}
	if g.Owner != nil {
		u.Owner = g.Owner
		u.Alive = make([][]int, len(nodes))
	}
	for i, k := range nodes {
		if g.Owner != nil {
			u.Alive[i] = g.Alive[k.n]
		}
		for _, a := range g.Enabled[k.n] {
			u.Enabled[i] = append(u.Enabled[i], r.Rename(a, k.f))
		}
		if g.Accept != nil {
			u.Accept[i] = g.Accept[k.n]
		}
		if g.LoopAllowed != nil {
			u.LoopAllowed[i] = g.LoopAllowed[k.n]
		}
		if g.FailsIfStuck != nil {
			u.FailsIfStuck[i] = g.FailsIfStuck[k.n]
		}
	}
	return u
}

// TestCheckSymmetricMatchesUnwinding compares CheckSymmetric on random
// reduced graphs with the plain check on their whole unwinding.
func TestCheckSymmetricMatchesUnwinding(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	fails, total := 0, 0
	for iter := 0; iter < 30000; iter++ {
		k := 1 + rng.Intn(3)
		nTmpl := 1 + rng.Intn(3)
		nFree := rng.Intn(2)
		r := &testRenamer{k: k, index: map[string]int{}, nTmpl: nTmpl}
		ps := allPerms(k)
		id := make([]int, k)
		for i := range id {
			id[i] = i
		}
		r.intern(id)
		for _, p := range ps {
			r.intern(p)
		}
		nActions := nTmpl*k + nFree
		actions := make([]Fairness, nActions)
		for tmpl := 0; tmpl < nTmpl; tmpl++ {
			f := []Fairness{Unfair, Weak, Strong}[rng.Intn(3)]
			for p := 0; p < k; p++ {
				actions[tmpl*k+p] = f
			}
		}
		for a := nTmpl * k; a < nActions; a++ {
			actions[a] = []Fairness{Unfair, Weak, Strong}[rng.Intn(3)]
		}
		n := 1 + rng.Intn(5)
		g := &Graph{NumNodes: n, Init: []int{0}, Actions: actions, Enabled: make([][]int, n)}
		var rename []int
		for e := 0; e < n+rng.Intn(2*n+1); e++ {
			from, to := rng.Intn(n), rng.Intn(n)
			a := rng.Intn(nActions)
			g.Edges = append(g.Edges, Edge{From: from, To: to, Action: a})
			rename = append(rename, rng.Intn(len(r.perms)))
		}
		// Owners per template, so a renamed action keeps its owner, as
		// plain role instances do under the model checker's renamings.
		if rng.Intn(2) == 0 {
			nOwners := 1 + rng.Intn(2)
			tmplOwner := make([]int, nTmpl+nFree)
			for i := range tmplOwner {
				tmplOwner[i] = rng.Intn(nOwners+1) - 1
			}
			g.Owner = make([]int, nActions)
			for a := range g.Owner {
				if a < nTmpl*k {
					g.Owner[a] = tmplOwner[a/k]
				} else {
					g.Owner[a] = tmplOwner[nTmpl+a-nTmpl*k]
				}
			}
			used := map[int]bool{}
			for _, o := range g.Owner {
				used[o] = true
			}
			g.Alive = make([][]int, n)
			for i := range g.Alive {
				for o := 0; o < nOwners; o++ {
					if used[o] && rng.Intn(4) != 0 {
						g.Alive[i] = append(g.Alive[i], o)
					}
				}
			}
		}
		g.EnabledFromEdges()
		// Extra enabled actions model fair actions whose links lead outside
		// the explored part, as at a node still being explored.
		for i := 0; i < n; i++ {
			if rng.Intn(3) == 0 {
				a := rng.Intn(nActions)
				if !containsInt(g.Enabled[i], a) {
					g.Enabled[i] = append(g.Enabled[i], a)
				}
			}
		}
		q := make([]bool, n)
		for i := range q {
			q[i] = rng.Intn(3) != 0
		}
		if rng.Intn(2) == 0 {
			g.SetAlwaysEventually(q)
		} else {
			g.SetEventuallyAlways(q)
		}
		u := unwind(g, rename, r)
		want, err := Check(u)
		if err != nil {
			t.Fatal(err)
		}
		r.g = g
		gotL, err := CheckSymmetric(g, rename, r)
		if err != nil {
			t.Fatal(err)
		}
		got := gotL != nil
		if gotL != nil && !gotL.Stutter {
			if err := validateSymLasso(g, rename, r, gotL); err != nil {
				t.Fatalf("iter %d: invalid lasso: %v", iter, err)
			}
		}
		total++
		if want != nil {
			fails++
		}
		if got != (want != nil) {
			t.Fatalf("iter %d: CheckSymmetric says violation=%v, unwinding says %v\ngraph %+v\nrename %v perms %v", iter, got, want != nil, g, rename, r.perms)
		}
	}
	t.Logf("%d graphs, %d with a violation", total, fails)
}

// validateSymLasso checks that a lasso's loop, followed with frames, is a
// fair accepting loop of the unwinding: it returns to its start in the same
// frame after some number of laps, and ValidateLasso accepts that loop on
// the unwinding.
func validateSymLasso(g *Graph, rename []int, r *testRenamer, l *Lasso) error {
	// Walk the prefix and loop in frames, unwinding as we go.
	u := unwind(g, rename, r)
	// Map (node, frame) -> unwound index, as unwind numbered them.
	type key struct{ n, f int }
	idx := map[key]int{}
	{
		// Recompute unwind's numbering.
		var nodes []key
		visit := func(k key) int {
			if i, ok := idx[k]; ok {
				return i
			}
			idx[k] = len(nodes)
			nodes = append(nodes, k)
			return idx[k]
		}
		visit(key{g.Init[0], 0})
		for i := 0; i < len(nodes); i++ {
			cur := nodes[i]
			for e, edge := range g.Edges {
				if edge.From == cur.n {
					visit(key{edge.To, r.Then(rename[e], cur.f)})
				}
			}
		}
	}
	edgeOf := func(from key, e int) (int, key, error) {
		to := key{g.Edges[e].To, r.Then(rename[e], from.f)}
		fi, ti := idx[from], idx[to]
		for ue, edge := range u.Edges {
			if edge.From == fi && edge.To == ti && edge.Action == r.Rename(g.Edges[e].Action, from.f) {
				return ue, to, nil
			}
		}
		return -1, to, fmt.Errorf("no unwound edge for %d from %v", e, from)
	}
	cur := key{g.Init[0], 0}
	ul := &Lasso{}
	for _, e := range l.Prefix {
		ue, next, err := edgeOf(cur, e)
		if err != nil {
			return err
		}
		ul.Prefix = append(ul.Prefix, ue)
		cur = next
	}
	ul.Start = idx[cur]
	start := cur
	for lap := 0; lap < 10; lap++ {
		for _, e := range l.Loop {
			ue, next, err := edgeOf(cur, e)
			if err != nil {
				return err
			}
			ul.Loop = append(ul.Loop, ue)
			cur = next
		}
		if cur == start {
			return ValidateLasso(u, ul)
		}
	}
	return fmt.Errorf("loop does not return to its start frame")
}
