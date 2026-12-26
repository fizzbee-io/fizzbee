package modelchecker

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/modelchecker/liveness"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// sccGraph is the explored state graph converted for the liveness engine.
// Node i of the engine graph is nodes[i], and edge e is links[e].
type sccGraph struct {
	g          *liveness.Graph
	nodes      []*Node
	links      []*Link
	root       int
	index      map[*Node]int
	actionKeys []string // action identities, for diagnostics
	// The last symmetric check's universe and the renaming of each of its
	// lasso's edges, for pathLink.
	lastUniverse *symUniverse
	lastPerms    []perm
	reverse      [][]int // predecessors over non-crash edges, built on first use
	quiet        bool    // don't announce each property checked

	// What the graph was built from, to rebuild it for an assertion that
	// assumes different fairness (withAssumptions).
	rootNode *Node
	isOpen   func(*Node) bool
}

func (s *sccGraph) announce(what, name string) {
	if !s.quiet {
		fmt.Println(what, name)
	}
}

// isObservationNode reports whether n is a state between actions, where the
// enabledness of actions is observed for fairness.
func isObservationNode(n *Node) bool {
	return n.Name == "init" || n.Name == "yield" || n.Name == "crash"
}

// isFairChoiceNode reports whether n is a fair `any` choice inside an
// action. Its options are strongly fair, so their enabledness is observed
// there, but weak actions' enabledness is not.
func isFairChoiceNode(n *Node) bool {
	if isObservationNode(n) || len(n.Outbound) == 0 || !strings.HasPrefix(n.Outbound[0].Name, "Any:") {
		return false
	}
	f := n.Outbound[0].ChoiceFairness
	return f != ast.FairnessLevel_FAIRNESS_LEVEL_UNKNOWN && f != ast.FairnessLevel_FAIRNESS_LEVEL_UNFAIR
}

func newSccGraph(root *Node, nodes []*Node) *sccGraph {
	return newPartialSccGraph(root, nodes, nil)
}

// newPartialSccGraph is newSccGraph for a graph still being explored. A link
// to a node that isOpen reports, one whose own links are not all known yet,
// is not an edge, but its action still counts as enabled where it starts.
// isOpen may be nil.
func newPartialSccGraph(root *Node, nodes []*Node, isOpen func(*Node) bool) *sccGraph {
	index := make(map[*Node]int, len(nodes))
	for i, n := range nodes {
		index[n] = i
	}
	s := &sccGraph{
		nodes:    nodes,
		index:    index,
		rootNode: root,
		isOpen:   isOpen,
		g: &liveness.Graph{
			NumNodes:       len(nodes),
			Enabled:        make([][]int, len(nodes)),
			ReadsEnabled:   make([]bool, len(nodes)),
			WeakUnobserved: make([]bool, len(nodes)),
		},
	}
	if r, ok := index[root]; ok {
		s.root = r
		s.g.Init = []int{r}
	}
	actions := map[string]int{}
	actionOf := func(key string, f liveness.Fairness) int {
		key = fmt.Sprintf("%s#%v", key, f)
		if a, ok := actions[key]; ok {
			return a
		}
		actions[key] = len(s.g.Actions)
		s.g.Actions = append(s.g.Actions, f)
		s.actionKeys = append(s.actionKeys, key)
		return actions[key]
	}
	// Fairness is owed by a role instance, not by its id (Graph.Owner).
	// Only plain roles: a symmetric link renames ids, which the
	// instance identity doesn't follow yet (issue #427).
	type ownerKey struct {
		name string
		ref  int64
	}
	owners := map[ownerKey]int{}
	var owner []int
	ownerSeen := map[int]bool{}
	ownerOf := func(a int, ro *RoleOwner) {
		for len(owner) <= a {
			owner = append(owner, -1)
		}
		f := s.g.Actions[a]
		if f != liveness.Weak && f != liveness.Strong {
			return
		}
		o := -1
		if ro != nil && !ro.Symmetric {
			k := ownerKey{ro.Name, ro.Ref}
			var ok bool
			if o, ok = owners[k]; !ok {
				o = len(owners)
				owners[k] = o
			}
		}
		// One identity names one action, so it can't have two owners.
		if ownerSeen[a] && owner[a] != o {
			panic(fmt.Sprintf("fairness identity %q has two owners", s.actionKeys[a]))
		}
		ownerSeen[a] = true
		owner[a] = o
	}

	for i, node := range nodes {
		observes := isObservationNode(node)
		choice := isFairChoiceNode(node)
		s.g.ReadsEnabled[i] = observes || choice
		s.g.WeakUnobserved[i] = choice
		for _, link := range node.Outbound {
			to, ok := index[link.Node]
			open := !ok && isOpen != nil && isOpen(link.Node)
			if !ok && !open {
				continue
			}
			var a int
			enabled := -1
			switch {
			case link.IsCrashLink():
				a = actionOf(link.Name, liveness.Crash)
			case link.IsFaultLink():
				// A fault's steps stay out of the loop. The continuation of a
				// fault already started keeps its strong fairness, so a run
				// can't leave a fault half done forever: it is enabled under
				// its usual identity, but taken as a crash-class edge.
				name := "internal|" + link.Name
				if observes || choice {
					var f ast.FairnessLevel
					name, f, _ = fairnessLinkName(node, link)
					if isFairLevel(f) {
						enabled = actionOf(name, toLivenessFairness(f))
						ownerOf(enabled, fairnessLinkOwner(node, link))
					}
				}
				a = actionOf(name, liveness.Crash)
			case observes || choice:
				// Same identity and fairness the cycle finder uses, including
				// strong fairness for fair choices and thread switches.
				name, f, _ := fairnessLinkName(node, link)
				a = actionOf(name, toLivenessFairness(f))
				ownerOf(a, fairnessLinkOwner(node, link))
			default:
				// Steps inside an action are neither observed nor counted as
				// taking an observed action.
				a = actionOf("internal|"+link.Name, liveness.Unfair)
			}
			if !slices.Contains(s.g.Enabled[i], a) {
				s.g.Enabled[i] = append(s.g.Enabled[i], a)
			}
			if enabled >= 0 && !slices.Contains(s.g.Enabled[i], enabled) {
				s.g.Enabled[i] = append(s.g.Enabled[i], enabled)
			}
			if open {
				continue
			}
			s.g.Edges = append(s.g.Edges, liveness.Edge{From: i, To: to, Action: a})
			s.links = append(s.links, link)
		}
	}
	if len(owners) > 0 {
		for len(owner) < len(s.g.Actions) {
			owner = append(owner, -1)
		}
		s.g.Owner = owner
		s.g.Alive = make([][]int, len(nodes))
		for i, node := range nodes {
			if node.Process == nil {
				continue
			}
			for _, r := range node.Process.Roles {
				if r == nil || r.Symmetric {
					continue
				}
				if o, ok := owners[ownerKey{r.Name, r.GetRef()}]; ok {
					s.g.Alive[i] = append(s.g.Alive[i], o)
				}
			}
		}
	}
	return s
}

// fairnessLinkOwner returns the role instance the fairness identity of
// fairnessLinkName(node, link) belongs to, or nil for none: the instance a
// choice or thread switch runs on, else the instance whose action the link
// starts.
func fairnessLinkOwner(node *Node, link *Link) *RoleOwner {
	if strings.HasPrefix(link.Name, "Any:") || strings.HasPrefix(link.Name, "thread-") {
		return roleOwnerOf(node.currentThread().currentFrame().obj)
	}
	return link.Owner
}

func toLivenessFairness(f ast.FairnessLevel) liveness.Fairness {
	switch f {
	case ast.FairnessLevel_FAIRNESS_LEVEL_STRONG:
		return liveness.Strong
	case ast.FairnessLevel_FAIRNESS_LEVEL_WEAK:
		return liveness.Weak
	}
	return liveness.Unfair
}

// configure sets the engine graph up for one property. q[i] says whether
// nodes[i] satisfies the property's state predicate; staying forever is only
// possible at observation nodes.
func (s *sccGraph) configure(q []bool, eventuallyAlways bool) {
	if eventuallyAlways {
		s.g.SetEventuallyAlways(q)
	} else {
		s.g.SetAlwaysEventually(q)
	}
	for i, n := range s.nodes {
		s.g.FailsIfStuck[i] = isObservationNode(n) && !q[i]
	}
}

// check runs the engine for one property and returns the counterexample in
// the cycle finder's failure path format, or nil.
func (s *sccGraph) check(q []bool, eventuallyAlways bool) ([]*Link, error) {
	s.configure(q, eventuallyAlways)
	l, err := s.runCheck(s.g, nil, nil)
	if err != nil || l == nil {
		return nil, err
	}
	path := []*Link{InitNodeToLink(s.nodes[s.root])}
	for i, e := range append(slices.Clone(l.Prefix), l.Loop...) {
		path = append(path, s.pathLink(s.links[e], i))
	}
	if l.Stutter {
		path = append(path, &Link{Node: s.nodes[l.Start], Name: "stutter"})
	}
	return path, nil
}

// runCheck runs the engine on g, the engine graph or its product with a
// property automaton (base and baseNode map g's edges and nodes to the
// engine graph's, nil when g is the engine graph). When a link renames,
// the check follows the renamings (symmetricCheck).
func (s *sccGraph) runCheck(g *liveness.Graph, base, baseNode []int) (*liveness.Lasso, error) {
	s.lastPerms = nil
	if symmetricLivenessOff() || !s.hasSymRenames() {
		return liveness.Check(g)
	}
	return s.symmetricCheck(g, base, baseNode)
}

// livenessOperators returns which supported liveness form an invariant has.
func livenessOperators(invariant *ast.Invariant) (alwaysEventually, eventuallyAlways bool) {
	if invariant.Block == nil {
		if invariant.Always && invariant.Eventually {
			return true, false
		}
		return false, invariant.Eventually && invariant.GetNested().GetAlways()
	}
	ops := invariant.TemporalOperators
	if len(ops) < 2 || !slices.Contains(ops, "eventually") {
		return false, false
	}
	return ops[0] == "always" && ops[1] == "eventually", ops[0] == "eventually" && ops[1] == "always"
}

// strictLivenessPredicate is the state predicate the strict cycle finder
// checks for invariant j of file i. Only nodes between actions, or with no
// running threads, count as satisfying or violating it.
func strictLivenessPredicate(nodes []*Node, i, j int, eventuallyAlways bool) []bool {
	q := make([]bool, len(nodes))
	for k, n := range nodes {
		relevant := n.Process.GetThreadsCount() == 0 || n.Name == "yield"
		witness := n.Process.Witness[i][j]
		if eventuallyAlways {
			q[k] = !relevant || witness
		} else {
			q[k] = relevant && witness
		}
	}
	return q
}

// letters returns which nodes are labeled, and the letter of each labeled
// node.
func (s *sccGraph) letters(labeled func(*Node) bool, letter func(*Node) uint64) ([]bool, []uint64) {
	isLabeled, letters := make([]bool, len(s.nodes)), make([]uint64, len(s.nodes))
	for i, node := range s.nodes {
		isLabeled[i] = labeled(node)
		if isLabeled[i] {
			letters[i] = letter(node)
		}
	}
	return isLabeled, letters
}

// canReach reports, for every node, whether some path from it reaches a
// target node. The path can take fair and unfair links, but not crashes.
func (s *sccGraph) canReach(target []bool) []bool {
	if s.reverse == nil {
		s.reverse = make([][]int, len(s.nodes))
		for _, e := range s.g.Edges {
			if s.g.Actions[e.Action] != liveness.Crash {
				s.reverse[e.To] = append(s.reverse[e.To], e.From)
			}
		}
	}
	reached := slices.Clone(target)
	var queue []int
	for i, t := range target {
		if t {
			queue = append(queue, i)
		}
	}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		for _, from := range s.reverse[i] {
			if !reached[from] {
				reached[from] = true
				queue = append(queue, from)
			}
		}
	}
	return reached
}

// derivePossibly computes each possibly of formula f into one more atom of
// the letters, innermost first: the atom holds at a labeled node when some
// path from it reaches a labeled node where the possibly's operand holds.
// It returns the atom each possibly became.
func (s *sccGraph) derivePossibly(f *ast.Formula, isLabeled []bool, letters []uint64) (map[*ast.Formula]int, error) {
	occurrences, atoms := possiblyOccurrences(f)
	if atoms+len(occurrences) > 64 {
		return nil, fmt.Errorf("%d atoms and %d uses of possibly; at most 64 atoms in all are supported", atoms, len(occurrences))
	}
	derived := map[*ast.Formula]int{}
	for k, p := range occurrences {
		bit := atoms + k
		target := make([]bool, len(s.nodes))
		for i := range s.nodes {
			target[i] = isLabeled[i] && holdsInState(p.Args[0], letters[i], derived)
		}
		for i, ok := range s.canReach(target) {
			if ok && isLabeled[i] {
				letters[i] |= 1 << uint(bit)
			}
		}
		derived[p] = bit
	}
	return derived, nil
}

// possiblyNotes explains a counterexample for each possibly that is false
// somewhere on it, in source order: the first step after which it is false.
func (s *sccGraph) possiblyNotes(path []*Link, derived map[*ast.Formula]int, isLabeled []bool, letters []uint64) []string {
	occurrences := slices.Collect(maps.Keys(derived))
	slices.SortFunc(occurrences, func(a, b *ast.Formula) int {
		pa, pb := a.GetSourceInfo().GetStart(), b.GetSourceInfo().GetStart()
		return cmp.Or(cmp.Compare(pa.GetLine(), pb.GetLine()), cmp.Compare(pa.GetColumn(), pb.GetColumn()))
	})
	var notes []string
	for _, p := range occurrences {
		bit := derived[p]
		for k, link := range path {
			i, ok := s.index[link.Node]
			if !ok || !isLabeled[i] || letters[i]&(1<<uint(bit)) != 0 {
				continue
			}
			start := p.GetSourceInfo().GetStart()
			notes = append(notes, fmt.Sprintf("the possibly at line %d, column %d is false in the state after %s (step %d; Init is step 0): "+
				"no path from there, without a crash, reaches its condition",
				start.GetLine(), start.GetColumn(), link.Name, k))
			break
		}
	}
	return notes
}

// checkFormula checks formula f on the state graph through the product with
// its negation's automaton. The letter of a labeled node, one where
// invariants were evaluated, is letters[i]; other nodes, the steps inside an
// action, repeat the letter before them.
func (s *sccGraph) checkFormula(f *liveness.Formula, isLabeled []bool, letters []uint64) ([]*Link, error) {
	canStop := make([]bool, len(s.nodes))
	for i, node := range s.nodes {
		canStop[i] = isObservationNode(node)
	}
	p, err := liveness.NewProduct(s.g, liveness.Not(f), isLabeled, letters, canStop)
	if err != nil {
		return nil, err
	}
	l, err := s.runCheck(p.Graph, p.Edge, p.Node)
	if err != nil || l == nil {
		return nil, err
	}
	path := []*Link{InitNodeToLink(s.nodes[s.root])}
	for i, e := range append(slices.Clone(l.Prefix), l.Loop...) {
		path = append(path, s.pathLink(s.links[p.Edge[e]], i))
	}
	if l.Stutter {
		path = append(path, &Link{Node: s.nodes[p.Node[l.Start]], Name: "stutter"})
	}
	return path, nil
}

// checkFormulaAssertion checks formula assertion j of the first file. With
// classic set, a prefixed always-eventually or eventually-always assertion
// is checked through the product too, with its witness as the only atom.
// It reports whether invariant j was checked, and notes that explain the
// counterexample.
func (s *sccGraph) checkFormulaAssertion(invariant *ast.Invariant, j int, classic bool) (bool, []*Link, []string, error) {
	if invariant.Formula != nil {
		s.announce("Checking formula", invariant.Name)
		isLabeled, letters := s.letters(
			func(n *Node) bool { return n.Process.Atoms != nil },
			func(n *Node) uint64 { return n.Process.Atoms[j] })
		derived, err := s.derivePossibly(invariant.Formula, isLabeled, letters)
		if err != nil {
			return true, nil, nil, err
		}
		path, err := s.checkFormula(toLivenessFormula(invariant.Formula, derived), isLabeled, letters)
		var notes []string
		if path != nil {
			notes = s.possiblyNotes(path, derived, isLabeled, letters)
		}
		return true, path, notes, err
	}
	if f := classicFormula(invariant); classic && f != nil {
		if _, eventuallyAlways := livenessOperators(invariant); eventuallyAlways {
			s.announce("Checking eventually always", invariant.Name)
		} else {
			s.announce("Checking always eventually", invariant.Name)
		}
		// The same nodes strictLivenessPredicate counts.
		relevant := func(n *Node) bool { return n.Process.GetThreadsCount() == 0 || n.Name == "yield" }
		isLabeled, letters := s.letters(relevant, func(n *Node) uint64 {
			if n.Process.Witness[0][j] {
				return 1
			}
			return 0
		})
		path, err := s.checkFormula(f, isLabeled, letters)
		return true, path, nil, err
	}
	return false, nil, nil, nil
}

// CheckFormulaAssertions checks every formula assertion. With classic set,
// prefixed liveness assertions go through the formula product as well.
func CheckFormulaAssertions(root *Node, nodes []*Node, classic bool) ([]*Link, *InvariantPosition, error) {
	process := root.Process
	if len(process.Files) > 1 {
		panic("Invariant checking not supported for multiple files yet")
	}
	s := newSccGraph(root, nodes)
	for j, invariant := range process.Files[0].Invariants {
		var checked bool
		var path []*Link
		var notes []string
		var err error
		s.withAssumptions(invariant, func(s *sccGraph) {
			checked, path, notes, err = s.checkFormulaAssertion(invariant, j, classic)
		})
		if err != nil {
			return nil, nil, fmt.Errorf("assertion %s: %w", invariant.Name, err)
		}
		if checked && path != nil {
			pos := NewInvariantPosition(0, j)
			pos.Note = strings.Join(notes, "\n")
			return path, pos, nil
		}
	}
	return nil, nil, nil
}

// HasFormulaAssertions reports whether file has a temporal formula assertion.
func HasFormulaAssertions(file *ast.File) bool {
	for _, invariant := range file.Invariants {
		if invariant.Formula != nil {
			return true
		}
	}
	return false
}

// declaresNominal reports whether file declares a nominal symmetry domain.
func declaresNominal(file *ast.File) bool {
	found := false
	walkAST(file.ProtoReflect(), func(m protoreflect.Message) {
		if c, ok := m.Interface().(*ast.CallStmt); ok && c.GetName() == "nominal" && len(c.GetVars()) > 0 {
			found = true
			return
		}
		// A domain built inside an expression keeps its source.
		m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
			if fd.Kind() == protoreflect.StringKind && !fd.IsList() && strings.Contains(v.String(), "symmetry.nominal(") {
				found = true
			}
			return !found
		})
	})
	return found
}

// walkAST calls fn on m and every message under it.
func walkAST(m protoreflect.Message, fn func(protoreflect.Message)) {
	fn(m)
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.Kind() == protoreflect.MessageKind && fd.IsList():
			l := v.List()
			for i := 0; i < l.Len(); i++ {
				walkAST(l.Get(i).Message(), fn)
			}
		case fd.Kind() == protoreflect.MessageKind && !fd.IsMap():
			walkAST(v.Message(), fn)
		}
		return true
	})
}

// SymmetricFairActions lists the fair actions of symmetric roles, as
// Role.Action, and the fair choices of a spec with a nominal symmetry
// domain, when file has a liveness assertion. Symmetry reduction can hide
// a liveness violation that depends on them: a link into a stored
// symmetric state renames the role ids and symmetric values, and the
// fairness check doesn't follow the renaming (issue #427).
func SymmetricFairActions(file *ast.File) []string {
	hasLiveness := false
	for _, invariant := range file.Invariants {
		alwaysEventually, eventuallyAlways := livenessOperators(invariant)
		if invariant.Formula != nil || alwaysEventually || eventuallyAlways {
			hasLiveness = true
			break
		}
	}
	if !hasLiveness {
		return nil
	}
	var actions []string
	for _, role := range file.Roles {
		if !slices.Contains(role.Modifiers, "symmetric") {
			continue
		}
		for _, action := range role.Actions {
			if action.Name != "Init" && isFairLevel(action.GetFairness().GetLevel()) {
				actions = append(actions, role.Name+"."+action.Name)
			}
		}
	}
	// The check can't see statically which values a choice ranges over, so
	// any fair choice in a spec with a nominal domain counts.
	if declaresNominal(file) {
		walkAST(file.ProtoReflect(), func(m protoreflect.Message) {
			if a, ok := m.Interface().(*ast.AnyStmt); ok && isFairLevel(a.GetFairness().GetLevel()) {
				actions = append(actions, fmt.Sprintf("fair choice at line %d", a.GetSourceInfo().GetStart().GetLine()))
			}
		})
	}
	for _, name := range assumedFairSymmetricActions(file) {
		if !slices.Contains(actions, name) {
			actions = append(actions, name)
		}
	}
	return actions
}

// CheckStrictLivenessScc is CheckStrictLiveness on the SCC-based engine.
func CheckStrictLivenessScc(root *Node, nodes []*Node) ([]*Link, *InvariantPosition, error) {
	process := root.Process
	if len(process.Files) > 1 {
		panic("Invariant checking not supported for multiple files yet")
	}
	return newSccGraph(root, nodes).checkStrictLiveness(process.Files, nil)
}

// checkStrictLiveness checks every liveness and formula assertion of files
// but those skip reports, and returns the first counterexample found.
func (s *sccGraph) checkStrictLiveness(files []*ast.File, skip func(*ast.Invariant) bool) ([]*Link, *InvariantPosition, error) {
	for i, file := range files {
		for j, invariant := range file.Invariants {
			if skip != nil && skip(invariant) {
				continue
			}
			var path []*Link
			var pos *InvariantPosition
			var err error
			s.withAssumptions(invariant, func(s *sccGraph) {
				path, pos, err = s.checkLivenessAssertion(invariant, i, j)
			})
			if err != nil || path != nil {
				return path, pos, err
			}
		}
	}
	return nil, nil, nil
}

// checkLivenessAssertion checks invariant j of file i if it is a liveness or
// formula assertion, and returns its counterexample.
func (s *sccGraph) checkLivenessAssertion(invariant *ast.Invariant, i, j int) ([]*Link, *InvariantPosition, error) {
	if checked, path, notes, err := s.checkFormulaAssertion(invariant, j, false); checked {
		if err != nil {
			return nil, nil, fmt.Errorf("assertion %s: %w", invariant.Name, err)
		}
		if path != nil {
			pos := NewInvariantPosition(i, j)
			pos.Note = strings.Join(notes, "\n")
			return path, pos, nil
		}
		return nil, nil, nil
	}
	alwaysEventually, eventuallyAlways := livenessOperators(invariant)
	if !alwaysEventually && !eventuallyAlways {
		return nil, nil, nil
	}
	if eventuallyAlways {
		s.announce("Checking eventually always", invariant.Name)
	} else {
		s.announce("Checking always eventually", invariant.Name)
	}
	path, err := s.check(strictLivenessPredicate(s.nodes, i, j, eventuallyAlways), eventuallyAlways)
	if err != nil {
		return nil, nil, fmt.Errorf("liveness %s: %w", invariant.Name, err)
	}
	if path != nil {
		return path, NewInvariantPosition(i, j), nil
	}
	return nil, nil, nil
}

// toLasso maps a failure path in the cycle finder's format (an Init link,
// then real links, ending either with a "stutter" link or with a link back
// to a node already on the path) onto the engine graph.
func (s *sccGraph) toLasso(path []*Link) (*liveness.Lasso, error) {
	// The cycle finder rebuilds prefix links as copies, so match each step
	// by its endpoints and name rather than by pointer.
	type step struct {
		from, to int
		name     string
	}
	edgeOf := make(map[step]int, len(s.links))
	for e, l := range s.links {
		k := step{s.g.Edges[e].From, s.g.Edges[e].To, l.Name}
		if _, ok := edgeOf[k]; !ok {
			edgeOf[k] = e
		}
	}
	if len(path) == 0 {
		return nil, fmt.Errorf("empty path")
	}
	stutter := path[len(path)-1].Name == "stutter"
	if stutter {
		path = path[:len(path)-1]
	}
	var edges []int
	nodes := []*Node{path[0].Node}
	for i, l := range path[1:] {
		from, okFrom := s.index[nodes[len(nodes)-1]]
		to, okTo := s.index[l.Node]
		e, ok := edgeOf[step{from, to, l.Name}]
		if !okFrom || !okTo || !ok {
			return nil, fmt.Errorf("step %d (%s) is not a link of the explored graph", i+1, l.Name)
		}
		edges = append(edges, e)
		nodes = append(nodes, l.Node)
	}
	l := &liveness.Lasso{Stutter: stutter}
	last := nodes[len(nodes)-1]
	if stutter {
		l.Prefix, l.Start = edges, slices.Index(s.nodes, last)
		return l, nil
	}
	start := slices.Index(nodes, last)
	if start == len(nodes)-1 {
		return nil, fmt.Errorf("path does not end in a loop")
	}
	l.Prefix, l.Start, l.Loop = edges[:start], slices.Index(s.nodes, last), edges[start:]
	return l, nil
}

// cycleFinderLoop returns l's loop in the form the cycle finder passes to
// isFairCycle: a link into the loop's start node, then the loop's links,
// the last of which returns to that node. The cycle finder's first link is
// the one it arrived by; any link into the start node serves, since
// isFairCycle reads only its target there.
func (s *sccGraph) cycleFinderLoop(l *liveness.Lasso) []*Link {
	loop := []*Link{s.links[l.Loop[len(l.Loop)-1]]}
	for _, e := range l.Loop {
		loop = append(loop, s.links[e])
	}
	return loop
}

// CheckStrictLivenessShadow runs the cycle finder and the SCC engine on
// every liveness property, prints how they compare, and returns the cycle
// finder's result. Each counterexample either one reports is checked against
// the fairness definition on the same graph, so a disagreement shows which
// side is wrong.
func CheckStrictLivenessShadow(root *Node, nodes []*Node) ([]*Link, *InvariantPosition) {
	process := root.Process
	if len(process.Files) > 1 {
		panic("Invariant checking not supported for multiple files yet")
	}
	s := newSccGraph(root, nodes)
	var failurePath []*Link
	var failed *InvariantPosition
	verdict := func(s *sccGraph, path []*Link) string {
		if path == nil {
			return "PASS"
		}
		l, err := s.toLasso(path)
		if err == nil {
			err = liveness.ValidateLasso(s.g, l)
		}
		if err != nil {
			return "FAIL (counterexample invalid: " + err.Error() + ")"
		}
		if l.Stutter {
			return "FAIL (counterexample valid, stutter)"
		}
		// Also judge the loop by the cycle finder's own fairness check, so a
		// disagreement separates a search miss from a definition mismatch.
		if fair, _ := isFairCycle(s.cycleFinderLoop(l), false); !fair {
			return "FAIL (counterexample valid, but unfair by the cycle finder's check)"
		}
		return "FAIL (counterexample valid)"
	}
	for i, file := range process.Files {
		for j, invariant := range file.Invariants {
			alwaysEventually, eventuallyAlways := livenessOperators(invariant)
			if !alwaysEventually && !eventuallyAlways {
				continue
			}
			predicate := func(n *Node) (bool, bool) {
				return n.Process.GetThreadsCount() == 0 || n.Name == "yield", n.Process.Witness[i][j]
			}
			q := strictLivenessPredicate(nodes, i, j, eventuallyAlways)
			// Both engines see the fairness the assertion assumes.
			s.withAssumptions(invariant, func(s *sccGraph) {
				var oldPath []*Link
				var live bool
				if eventuallyAlways {
					oldPath, live = EventuallyAlwaysFinal(nodes, root, predicate)
				} else {
					oldPath, live = AlwaysEventuallyFinal(nodes, root, predicate)
				}
				if live {
					oldPath = nil
				}
				newPath, err := s.check(q, eventuallyAlways)
				newVerdict := verdict(s, newPath)
				if err != nil {
					newVerdict = "ERROR " + err.Error()
				}
				oldVerdict := verdict(s, oldPath)
				tag := "agree"
				if (oldPath == nil) != (newPath == nil) || err != nil {
					tag = "DISAGREE"
				}
				fmt.Printf("Liveness shadow %s %s: cycle finder %s, scc %s\n", tag, invariant.Name, oldVerdict, newVerdict)
				if oldPath != nil && failed == nil {
					failurePath, failed = oldPath, NewInvariantPosition(i, j)
				}
			})
		}
	}
	return failurePath, failed
}
