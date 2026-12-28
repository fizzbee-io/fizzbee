package modelchecker

// Liveness under symmetry reduction (issue #427): the glue between the
// explored graph's link renamings (Link.SymRename) and the liveness engine's
// symmetric check (liveness.CheckSymmetric).

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/fizzbee-io/fizzbee/modelchecker/liveness"
	"go.starlark.net/starlark"
)

// symmetricLivenessOff reports whether FIZZ_SYM_LIVENESS=off turns the
// liveness check's handling of link renamings off, to compare with the
// old behavior.
func symmetricLivenessOff() bool {
	return os.Getenv("FIZZ_SYM_LIVENESS") == "off"
}

type symPoint struct {
	prefix string
	id     int64
}

// symUniverse numbers every symmetric value the renamings mention.
type symUniverse struct {
	points []symPoint
	index  map[symPoint]int
	byPfx  map[string][]int // point indices per prefix, sorted by id
	re     *regexp.Regexp
}

type perm []int32

func identityPerm(n int) perm {
	p := make(perm, n)
	for i := range p {
		p[i] = int32(i)
	}
	return p
}

// compose returns the permutation applying p, then q.
func (p perm) then(q perm) perm {
	out := make(perm, len(p))
	for i, v := range p {
		out[i] = q[v]
	}
	return out
}

func (p perm) inverse() perm {
	out := make(perm, len(p))
	for i, v := range p {
		out[v] = int32(i)
	}
	return out
}

func (p perm) key() string {
	var b strings.Builder
	for _, v := range p {
		b.WriteString(strconv.Itoa(int(v)))
		b.WriteByte(',')
	}
	return b.String()
}

func (p perm) isIdentity() bool {
	for i, v := range p {
		if int(v) != i {
			return false
		}
	}
	return true
}

// symmetryDomains returns the limit of each nominal symmetric domain the
// spec declares, by value prefix, and the prefixes of its other symmetric
// domains (ordinal, interval, rotational).
func (s *sccGraph) symmetryDomains() (nominal map[string]int, other map[string]bool) {
	nominal, other = map[string]int{}, map[string]bool{}
	if s.rootNode == nil || s.rootNode.Process == nil || s.rootNode.Process.Heap == nil {
		return nominal, other
	}
	for _, v := range s.rootNode.Process.Heap.globals {
		d, ok := v.(*lib.SymmetryDomain)
		switch {
		case !ok:
		case d.Kind != lib.SymmetryKindNominal:
			other[d.Name] = true
		case !d.Materialize:
			nominal[d.Name] = d.Limit
		}
	}
	return nominal, other
}

// universe is the universe of the graph's links plus every value of each
// nominal domain, so values that no renaming names still get permuted.
//
// It leaves out ordinal, interval and rotational domains: the check treats
// their renamings as the identity, as before, since a link's renaming of
// them is exact only on the values the state holds and is not yet known to
// be a sound frame for fairness. Nominal values, symmetric roles and
// threads are followed.
func (s *sccGraph) universe() *symUniverse {
	nominal, other := s.symmetryDomains()
	return newSymUniverseWith(s.links, nominal, other)
}

func newSymUniverseWith(links []*Link, domains map[string]int, skip map[string]bool) *symUniverse {
	u := &symUniverse{index: map[symPoint]int{}, byPfx: map[string][]int{}}
	add := func(prefix string, id int64) {
		pt := symPoint{prefix, id}
		if _, ok := u.index[pt]; !ok {
			u.index[pt] = len(u.points)
			u.points = append(u.points, pt)
		}
	}
	for _, prefix := range slices.Sorted(maps.Keys(domains)) {
		for id := 0; id < domains[prefix]; id++ {
			add(prefix, int64(id))
		}
	}
	for _, l := range links {
		for prefix, m := range l.SymRename {
			if skip[prefix] {
				continue
			}
			for k, v := range m {
				add(prefix, k)
				add(prefix, v)
			}
		}
	}
	var prefixes []string
	for i, pt := range u.points {
		if _, ok := u.byPfx[pt.prefix]; !ok {
			prefixes = append(prefixes, regexp.QuoteMeta(pt.prefix))
		}
		u.byPfx[pt.prefix] = append(u.byPfx[pt.prefix], i)
	}
	for _, idx := range u.byPfx {
		sort.Slice(idx, func(a, b int) bool { return u.points[idx[a]].id < u.points[idx[b]].id })
	}
	if len(prefixes) > 0 {
		sort.Strings(prefixes)
		u.re = regexp.MustCompile(`\b(` + strings.Join(prefixes, "|") + `)(#?)(\d+)\b`)
	}
	return u
}

// complete turns a renaming of the values a state uses into a permutation of
// the universe: the values it leaves out map to the values it doesn't hit,
// in id order.
func (u *symUniverse) complete(r SymRenaming) perm {
	p := identityPerm(len(u.points))
	for prefix, idx := range u.byPfx {
		m := r[prefix]
		if len(m) == 0 {
			continue
		}
		hit := map[int64]bool{}
		for k, v := range m {
			p[u.index[symPoint{prefix, k}]] = int32(u.index[symPoint{prefix, v}])
			hit[v] = true
		}
		var from, to []int
		for _, i := range idx {
			id := u.points[i].id
			if _, mapped := m[id]; !mapped {
				from = append(from, i)
			}
			if !hit[id] {
				to = append(to, i)
			}
		}
		for j := range from {
			p[from[j]] = int32(to[j])
		}
	}
	return p
}

// rename applies p to the symmetric values named in an action key.
func (u *symUniverse) rename(key string, p perm) string {
	if u.re == nil || p.isIdentity() {
		return key
	}
	return u.re.ReplaceAllStringFunc(key, func(tok string) string {
		m := u.re.FindStringSubmatch(tok)
		id, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil {
			return tok
		}
		i, ok := u.index[symPoint{m[1], id}]
		if !ok {
			return tok
		}
		return m[1] + m[2] + strconv.FormatInt(u.points[p[i]].id, 10)
	})
}

// hasSymRenames reports whether any link of the graph renames a value the
// symmetric check follows (see universe).
func (s *sccGraph) hasSymRenames() bool {
	_, other := s.symmetryDomains()
	for _, l := range s.links {
		for prefix, m := range l.SymRename {
			if !skipRenaming(prefix, m, other) {
				return true
			}
		}
	}
	return false
}

func skipRenaming(prefix string, m map[int64]int64, skip map[string]bool) bool {
	if skip[prefix] {
		return true
	}
	for k, v := range m {
		if k != v {
			return false
		}
	}
	return true
}

// symRenamer implements liveness.Renamer over interned permutations of a
// universe.
type symRenamer struct {
	s        *sccGraph
	u        *symUniverse
	keys2    map[[2]int]string
	g        *liveness.Graph
	keys     *[]string
	perms    []perm
	permIdx  map[string]int
	then     map[[2]int]int
	inv      map[int]int
	renamed  map[[2]int]int
	actionIx map[string]int
	// nodeBase maps g's nodes to the engine graph's (s.nodes), nil when g
	// is the engine graph.
	nodeBase []int
}

func newSymRenamer(s *sccGraph) (*symRenamer, []int) {
	u := s.universe()
	r := &symRenamer{s: s, keys2: map[[2]int]string{}, u: u, g: s.g, keys: &s.actionKeys, permIdx: map[string]int{},
		then: map[[2]int]int{}, inv: map[int]int{}, renamed: map[[2]int]int{}, actionIx: map[string]int{}}
	r.intern(identityPerm(len(u.points)))
	for a, k := range s.actionKeys {
		r.actionIx[k] = a
	}
	edgeRename := make([]int, len(s.links))
	for e, l := range s.links {
		edgeRename[e] = r.intern(u.complete(l.SymRename))
	}
	return r, edgeRename
}

func (r *symRenamer) intern(p perm) int {
	k := p.key()
	if i, ok := r.permIdx[k]; ok {
		return i
	}
	r.permIdx[k] = len(r.perms)
	r.perms = append(r.perms, p)
	return len(r.perms) - 1
}

func (r *symRenamer) Identity() int { return 0 }

func (r *symRenamer) Then(p, q int) int {
	if p == 0 {
		return q
	}
	if q == 0 {
		return p
	}
	k := [2]int{p, q}
	if i, ok := r.then[k]; ok {
		return i
	}
	i := r.intern(r.perms[p].then(r.perms[q]))
	r.then[k] = i
	return i
}

func (r *symRenamer) Inverse(p int) int {
	if i, ok := r.inv[p]; ok {
		return i
	}
	i := r.intern(r.perms[p].inverse())
	r.inv[p] = i
	return i
}

func (r *symRenamer) Rename(a, p int) int {
	if p == 0 {
		return a
	}
	k := [2]int{a, p}
	if b, ok := r.renamed[k]; ok {
		return b
	}
	key := r.u.rename((*r.keys)[a], r.perms[p])
	b, ok := r.actionIx[key]
	if !ok {
		b = len(r.g.Actions)
		r.g.Actions = append(r.g.Actions, r.g.Actions[a])
		if r.g.Owner != nil {
			r.g.Owner = append(r.g.Owner, r.g.Owner[a])
		}
		*r.keys = append(*r.keys, key)
		r.actionIx[key] = b
	}
	r.renamed[k] = b
	return b
}

// symmetricCheck runs the liveness check on g, the engine graph or its
// product with a property automaton, following the links' renamings. base
// maps g's edges to the engine graph's and baseNode its nodes, both nil when
// g is the engine graph. A lasso's edges are g's; pathLink gives each one's
// link as the concrete run took it.
func (s *sccGraph) symmetricCheck(g *liveness.Graph, base []int, baseNode []int) (*liveness.Lasso, error) {
	r, linkRename := newSymRenamer(s)
	r.nodeBase = baseNode
	r.g = g
	edgeRename := make([]int, len(g.Edges))
	for e := range g.Edges {
		be := e
		if base != nil {
			be = base[e]
		}
		edgeRename[e] = linkRename[be]
	}
	// Rename appends to g.Actions (and g.Owner) and s.actionKeys.
	n := len(g.Actions)
	liveness.UnwoundSizes = nil
	l, err := liveness.CheckSymmetric(g, edgeRename, r)
	if g != s.g {
		// A product graph's actions are the engine graph's: keep the engine
		// graph's in step with s.actionKeys for the next check.
		s.g.Actions = append(s.g.Actions, g.Actions[len(s.g.Actions):]...)
		if s.g.Owner != nil {
			s.g.Owner = append(s.g.Owner, g.Owner[len(s.g.Owner):]...)
		}
	}
	if l != nil {
		s.lastUniverse, s.lastPerms = r.u, nil
		for _, e := range append(append([]int{}, l.Prefix...), l.Loop...) {
			s.lastPerms = append(s.lastPerms, r.perms[edgeRename[e]])
		}
	}
	if os.Getenv("FIZZ_SYM_DEBUG") != "" {
		fmt.Printf("symmetric liveness: %d nodes, %d renamings, %d -> %d actions, violation=%v, unwound components %v\n",
			g.NumNodes, len(r.perms), n, len(g.Actions), l != nil, liveness.UnwoundSizes)
	}
	return l, err
}

// FrameKey is the hash of node n's state with its symmetric values renamed
// by frame f, roles in canonical order: the concrete state the pair stands
// for.
func (r *symRenamer) FrameKey(n, f int) string {
	k := [2]int{n, f}
	if h, ok := r.keys2[k]; ok {
		return h
	}
	bn := n
	if r.nodeBase != nil {
		bn = r.nodeBase[n]
	}
	node := r.s.nodes[bn]
	frame := SymRenaming{}
	// The state hash sorts threads, so it can't tell frames that differ
	// only in which run is thread-i apart: keep the thread part of the
	// frame in the key, so those frames stay separate nodes.
	var threads strings.Builder
	for i, to := range r.perms[f] {
		from := r.u.points[i]
		if from.prefix == "thread-" {
			if int(to) != i {
				fmt.Fprintf(&threads, "|%d>%d", from.id, r.u.points[to].id)
			}
			continue
		}
		if int(to) == i {
			continue
		}
		if frame[from.prefix] == nil {
			frame[from.prefix] = map[int64]int64{}
		}
		frame[from.prefix][from.id] = r.u.points[to].id
	}
	h := renamedStateHash(node.Process, frame) + threads.String()
	r.keys2[k] = h
	return h
}

// renamedStateHash hashes p with its symmetric values renamed by frame and
// its roles sorted, so that equal concrete states get equal hashes.
func renamedStateHash(p *Process, frame SymRenaming) string {
	perm := framePermutation(p, frame, nil)
	refs := make(map[starlark.Value]starlark.Value)
	var p2 *Process
	if perm == nil {
		p2 = p.CloneWithRefs(nil, 0, refs)
	} else {
		p2 = p.CloneWithRefs(perm, 0, refs)
	}
	return p2.canonicalHashWithoutSymmetry()
}

// pathLink is the link at position i of the last symmetric check's lasso
// (Prefix, then Loop), with its renaming total over the universe: failure
// traces compose these, and composing partial maps loses values that one
// map names and the other doesn't. Without a recorded check it is link
// itself.
func (s *sccGraph) pathLink(link *Link, i int) *Link {
	if s.lastPerms == nil || i >= len(s.lastPerms) || link == nil {
		return link
	}
	cp := *link
	cp.SymRename = s.lastUniverse.totalRenaming(s.lastPerms[i], link.SymRename)
	return &cp
}

// totalRenaming is full as a SymRenaming over every universe value, with
// orig's thread map.
func (u *symUniverse) totalRenaming(full perm, orig SymRenaming) SymRenaming {
	ren := SymRenaming{}
	for j, pt := range u.points {
		if pt.prefix == "thread-" {
			continue
		}
		if ren[pt.prefix] == nil {
			ren[pt.prefix] = map[int64]int64{}
		}
		ren[pt.prefix][pt.id] = u.points[full[j]].id
	}
	if t, ok := orig["thread-"]; ok {
		ren["thread-"] = t
	}
	return ren.trim()
}
