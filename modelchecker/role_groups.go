package modelchecker

// MANY role groups (prototype).
//
// cardinality.many(Role) creates one instance of a symmetric role whose
// Copies is MANY: it stands for any number (two or more) of identical
// members. The spec never sees the count. The engine keeps it exact enough
// with three rules, the same ones thread copies follow:
//
//   - Split. When a member of a MANY group acts, or is picked by oneof, one
//     member splits off as its own ONE instance with a fresh ID. The group
//     keeps ONE or MANY members, and both outcomes are explored.
//   - References follow the split. A reference is a population reference
//     when it is an element of a set or bag or a dict key, or sits inside
//     a tuple or record that is one of those. On a split, each population
//     reference to the group is duplicated for the new member, with the
//     same dict value. Any other place (a field, a global, a list slot, a
//     dict value) is an individual reference: it names one member, and
//     must never name a MANY group; checkGroupReferences reports one.
//   - Merge. At each yield, two group instances merge when swapping their
//     IDs leaves the state unchanged, ignoring their counts. The counts add
//     (ONE + ONE is MANY), and the merged-away instance's population
//     references are removed.
//   - Busy members stay apart. A member referenced individually, such as
//     the self of a running thread (a non-atomic action between its
//     steps) or a field or local, is never merged: the reference names it.
//     It can merge again once the reference is gone.
//
// The walks below open the containers they know. A group referenced from
// inside any other value type is an error, not skipped: a reference left
// behind would silently change the state space.
//
// What a MANY role means, and what it does not cover:
//
//   - Over-approximation. Every state an exact run with two or more
//     members reaches is reached (tests/differential_many_roles.py checks
//     this against N = 2..5). The converse does not always hold: after two
//     members merge, the group only knows it has two or more, and a later
//     split may leave MANY behind, as if there had been three. A violation
//     found with MANY can then be spurious; check it with a fixed N.
//   - Initialization. The role's Init runs once, for the group, and every
//     member starts with that state. An Init whose effect depends on how
//     many members there are (such as a global counter it increments) is
//     applied once, not once per member.
//   - representatives() returns one instance per group: len() of it, or a loop
//     that counts it, counts groups, not members.
//   - Action limits. max_concurrent_actions counts threads, and each thread
//     runs on one split-off member, so it bounds members mid-action as it
//     would with fixed roles. max_actions counts the actions on a path; a
//     MANY group may stand for more members than that many actions could
//     have produced. Limits keyed by one instance ("W#0.Work") and
//     max_concurrent_actions: -1 are refused (checkManyRoleOptions).
//   - Liveness assertions are refused: the split before a member acts is a
//     choice the concrete system does not make, and fairness is not yet
//     shown to carry over.
//   - Cost. Symmetry reduction tries every ordering of the role instances
//     in a state, so a state with many distinct instances (groups of
//     different states plus members held mid-action) is slow to store:
//     about 8 instances is the practical limit today.

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// stateRoots returns the values a walk over the state starts from: the
// heap, the roles' params and fields, the frames of every thread and the
// pending channel messages.
func (p *Process) stateRoots() []starlark.Value {
	roots := make([]starlark.Value, 0)
	for _, v := range p.Heap.state {
		roots = append(roots, v)
	}
	for _, v := range p.Heap.globals {
		roots = append(roots, v)
	}
	for _, r := range p.Roles {
		if r != nil {
			roots = append(roots, r.Params, r.Fields)
		}
	}
	addFrame := func(f *CallFrame) {
		if f == nil {
			return
		}
		for _, v := range f.vars {
			roots = append(roots, v)
		}
		for s := f.scope; s != nil; s = s.parent {
			for _, v := range s.vars {
				roots = append(roots, v)
			}
			// The values a for loop has yet to reach are state too.
			roots = append(roots, s.loopRange...)
		}
	}
	for _, t := range p.Threads {
		if t == nil {
			continue
		}
		for _, f := range t.Stack.RawArray() {
			addFrame(f)
		}
	}
	for _, msgs := range p.ChannelMessages {
		for _, m := range msgs {
			addFrame(m.frame)
			for _, v := range m.params {
				roots = append(roots, v)
			}
		}
	}
	if !excludeReturnsFromState {
		for _, v := range p.Returns {
			roots = append(roots, v)
		}
	}
	return roots
}

// roleSeed maps every role of p to itself, so that a deep clone seeded
// with it keeps role references instead of copying the roles.
func (p *Process) roleSeed() map[starlark.Value]starlark.Value {
	seed := make(map[starlark.Value]starlark.Value, len(p.Roles))
	for _, r := range p.Roles {
		if r != nil {
			seed[r] = r
		}
	}
	return seed
}

func (p *Process) findRole(r *lib.Role) *lib.Role {
	for _, x := range p.Roles {
		if x != nil && x.RefString() == r.RefString() {
			return x
		}
	}
	return nil
}

// containsRole reports whether v refers to r anywhere inside it.
func containsRole(v starlark.Value, r *lib.Role, seen map[starlark.Value]bool) bool {
	switch x := v.(type) {
	case *lib.Role:
		return x == r
	case *lib.RoleStub:
		// A stub names its role, like a plain reference.
		return x.Role == r
	case starlark.Tuple:
		for _, e := range x {
			if containsRole(e, r, seen) {
				return true
			}
		}
		return false
	}
	if seen[v] {
		return false
	}
	switch x := v.(type) {
	case *lib.Population:
		seen[v] = true
		for _, e := range x.Elems() {
			if containsRole(e, r, seen) {
				return true
			}
		}
	case *starlark.List, *starlark.Set, *lib.Bag, *lib.GenericSet:
		seen[v] = true
		it := v.(starlark.Iterable).Iterate()
		defer it.Done()
		var e starlark.Value
		for it.Next(&e) {
			if containsRole(e, r, seen) {
				return true
			}
		}
	case *starlark.Dict:
		seen[v] = true
		for _, item := range x.Items() {
			if containsRole(item[0], r, seen) || containsRole(item[1], r, seen) {
				return true
			}
		}
	case *lib.GenericMap:
		seen[v] = true
		for _, item := range x.Items() {
			if containsRole(item[0], r, seen) || containsRole(item[1], r, seen) {
				return true
			}
		}
	case *lib.Struct:
		seen[v] = true
		found := false
		x.EachField(func(_ string, fv starlark.Value) {
			if !found && containsRole(fv, r, seen) {
				found = true
			}
		})
		return found
	case *starlarkstruct.Struct:
		seen[v] = true
		for _, name := range x.AttrNames() {
			fv, _ := x.Attr(name)
			if containsRole(fv, r, seen) {
				return true
			}
		}
	}
	return false
}

func refersTo(v starlark.Value, r *lib.Role) bool {
	return containsRole(v, r, map[starlark.Value]bool{})
}

// walkContainers calls visit on every container reachable from the state
// roots, once each, without entering roles (their fields are roots).
func (p *Process) walkContainers(visit func(v starlark.Value)) {
	seen := map[starlark.Value]bool{}
	var walk func(v starlark.Value)
	walk = func(v starlark.Value) {
		if t, ok := v.(starlark.Tuple); ok {
			for _, e := range t {
				walk(e)
			}
			return
		}
		switch v.(type) {
		case *starlark.List, *starlark.Set, *lib.Bag, *lib.Population, *starlark.Dict, *lib.Struct, *starlarkstruct.Struct, *lib.GenericSet, *lib.GenericMap:
		default:
			p.checkOpaque(v)
			return
		}
		if seen[v] {
			return
		}
		seen[v] = true
		// Children first, then the container itself: visit may add
		// elements, which must not be walked again.
		switch x := v.(type) {
		case *starlark.Dict:
			for _, item := range x.Items() {
				walk(item[0])
				walk(item[1])
			}
		case *lib.GenericMap:
			for _, item := range x.Items() {
				walk(item[0])
				walk(item[1])
			}
		case *lib.Struct:
			x.EachField(func(_ string, fv starlark.Value) { walk(fv) })
		case *starlarkstruct.Struct:
			for _, name := range x.AttrNames() {
				fv, _ := x.Attr(name)
				walk(fv)
			}
		case *lib.Population:
			for _, e := range slices.Clone(x.Elems()) {
				walk(e)
			}
		default:
			it := v.(starlark.Iterable).Iterate()
			var e starlark.Value
			elems := make([]starlark.Value, 0)
			for it.Next(&e) {
				elems = append(elems, e)
			}
			it.Done()
			for _, e := range elems {
				walk(e)
			}
		}
		visit(v)
	}
	for _, root := range p.stateRoots() {
		walk(root)
	}
}

func iterElems(v starlark.Iterable) []starlark.Value {
	it := v.Iterate()
	defer it.Done()
	elems := make([]starlark.Value, 0)
	var e starlark.Value
	for it.Next(&e) {
		elems = append(elems, e)
	}
	return elems
}

// isLeaf reports whether v holds no other values the walks must see.
func isLeaf(v starlark.Value) bool {
	switch v.(type) {
	case nil, starlark.String, starlark.Int, starlark.Bool, starlark.NoneType, starlark.Float, starlark.Bytes,
		*lib.ModelValue, *lib.SymmetricValue, *lib.CardinalityCounter, *lib.Role, *lib.RoleStub, *lib.Channel,
		*starlark.Function, *starlark.Builtin:
		return true
	}
	switch v.Type() {
	case "module", "failed_module", "range":
		return true
	}
	return false
}

// holdsGroup reports whether a value of a type the walks do not open
// reaches a MANY role group, looking through whatever it exposes.
func holdsGroup(v starlark.Value, depth int) bool {
	if r, ok := v.(*lib.Role); ok {
		return r.Copies != nil
	}
	if st, ok := v.(*lib.RoleStub); ok {
		return st.Role != nil && st.Role.Copies != nil
	}
	if isLeaf(v) {
		return false
	}
	if depth > 20 {
		// Fail closed: a value nested too deep to look through could hold
		// a group whose references would not follow a split or merge.
		return true
	}
	switch x := v.(type) {
	case starlark.IterableMapping:
		for _, item := range x.Items() {
			if holdsGroup(item[0], depth+1) || holdsGroup(item[1], depth+1) {
				return true
			}
		}
		return false
	case starlark.Iterable:
		for _, e := range iterElems(x) {
			if holdsGroup(e, depth+1) {
				return true
			}
		}
		return false
	case starlark.HasAttrs:
		for _, name := range x.AttrNames() {
			fv, err := x.Attr(name)
			if err == nil && fv != nil && holdsGroup(fv, depth+1) {
				return true
			}
		}
	}
	return false
}

// checkOpaque fails when a value of a type the walks do not open holds a
// group: its references could not follow a split or merge.
func (p *Process) checkOpaque(v starlark.Value) {
	if isLeaf(v) {
		return
	}
	p.PanicIfFalse(!holdsGroup(v, 0), nil,
		fmt.Sprintf("A MANY role group is, or may be, referenced from inside a %s (or nested more than 20 levels deep inside it), which cardinality.many does not support yet. "+
			"Keep group members in a set, bag or population, or as dict keys (a tuple or record inside one of those is fine).", v.Type()))
}

// unsupportedRef fails when a container the walks open but cannot update
// in place refers to r.
func (p *Process) unsupportedRef(v starlark.Value, r *lib.Role) {
	p.PanicIfFalse(!refersTo(v, r), nil,
		fmt.Sprintf("MANY role %s in a %s is not supported yet", r.Name, v.Type()))
}

// copyPopulationRefs duplicates every population reference to old for
// newRole: a set or bag element, or dict key, that refers to old gets a
// counterpart with newRole in its place.
func (p *Process) copyPopulationRefs(old, newRole *lib.Role) {
	seed := p.roleSeed()
	seed[old] = newRole
	subst := func(v starlark.Value) starlark.Value {
		refs := make(map[starlark.Value]starlark.Value, len(seed))
		for k, x := range seed {
			refs[k] = x
		}
		c, err := deepCloneStarlarkValue(v, refs)
		if err != nil {
			p.PanicOnError(nil, "MANY role split: copying a reference", err)
		}
		return c
	}
	p.walkContainers(func(v starlark.Value) {
		switch x := v.(type) {
		case *starlark.Set:
			for _, e := range iterElems(x) {
				if refersTo(e, old) {
					p.PanicOnError(nil, "MANY role split", x.Insert(subst(e)))
				}
			}
		case *lib.Bag:
			for _, e := range iterElems(x) {
				if refersTo(e, old) {
					p.PanicOnError(nil, "MANY role split", x.Insert(subst(e)))
				}
			}
		case *lib.Population:
			for _, e := range slices.Clone(x.Elems()) {
				if refersTo(e, old) {
					p.PanicOnError(nil, "MANY role split", x.Insert(subst(e)))
				}
			}
		case *starlark.Dict:
			for _, item := range x.Items() {
				if refersTo(item[0], old) {
					p.PanicOnError(nil, "MANY role split", x.SetKey(subst(item[0]), subst(item[1])))
				}
			}
		case *lib.GenericSet, *lib.GenericMap:
			p.unsupportedRef(v, old)
		}
	})
}

// removePopulationRefs removes every population reference to r.
func (p *Process) removePopulationRefs(r *lib.Role) {
	p.walkContainers(func(v starlark.Value) {
		switch x := v.(type) {
		case *starlark.Set:
			for _, e := range iterElems(x) {
				if refersTo(e, r) {
					_, err := x.Delete(e)
					p.PanicOnError(nil, "MANY role merge", err)
				}
			}
		case *lib.Bag:
			for _, e := range iterElems(x) {
				if refersTo(e, r) {
					_, err := x.Delete(e)
					p.PanicOnError(nil, "MANY role merge", err)
				}
			}
		case *lib.Population:
			for _, e := range slices.Clone(x.Elems()) {
				if refersTo(e, r) {
					_, err := x.Delete(e)
					p.PanicOnError(nil, "MANY role merge", err)
				}
			}
		case *starlark.Dict:
			for _, item := range x.Items() {
				if refersTo(item[0], r) {
					_, _, err := x.Delete(item[0])
					p.PanicOnError(nil, "MANY role merge", err)
				}
			}
		case *lib.GenericSet, *lib.GenericMap:
			p.unsupportedRef(v, r)
		}
	})
}

func (p *Process) invalidateHashes() {
	p.CachedHashCode = ""
	p.CachedThreadHashes = nil
	p.Heap.CachedHashCode = ""
}

// splitRole splits one member off the group r of p: r keeps left copies,
// and the returned new ONE instance gets a copy of every population
// reference to r.
func (p *Process) splitRole(r *lib.Role, left *lib.CardinalityCounter) *lib.Role {
	seed := p.roleSeed()
	clone := func(v starlark.Value) (starlark.Value, error) {
		refs := make(map[starlark.Value]starlark.Value, len(seed))
		for k, x := range seed {
			refs[k] = x
		}
		return deepCloneStarlarkValue(v, refs)
	}
	n, err := r.SplitOff(&p.Roles, p.roleIdsInUse(r.Name), clone)
	p.PanicOnError(nil, "MANY role split", err)
	r.Copies = left
	p.copyPopulationRefs(r, n)
	p.invalidateHashes()
	return n
}

// uncappedConcurrencySetting returns the first max_concurrent_actions: -1
// setting in the spec's options ("options" or "action_options.<key>"), or
// "" if there is none.
func (p *Processor) uncappedConcurrencySetting() string {
	if p.config.GetOptions().GetMaxConcurrentActions() < 0 {
		return "options"
	}
	keys := make([]string, 0, len(p.config.GetActionOptions()))
	for k := range p.config.GetActionOptions() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if p.config.GetActionOptions()[k].GetMaxConcurrentActions() < 0 {
			return "action_options." + k
		}
	}
	return ""
}

// checkManyRoleOptions stops the run on spec options that MANY role
// groups cannot honour:
//   - Liveness (eventually) assertions: the split before a member acts is
//     an extra choice, and fairness is not yet shown to carry over.
//   - action_options that apply per instance: keys naming one instance
//     ("Worker#0.Work") and the per-instance keys "Worker#.Work". A group's
//     members share one ID until they split, so a per-instance count is
//     kept for the group, not its members, and IDs are renamed by symmetry
//     reduction. Role-wide keys ("Worker.Work") count all of the role's
//     threads and executions, as they do without groups.
//
// The liveness check runs once. The options are checked for each role name
// the first time it has a group, since cardinality.many may run in any
// action, not only Init.
func (p *Processor) checkManyRoleOptions(proc *Process) {
	if !p.manyOptionsChecked.Load() {
		for _, file := range p.Files {
			invariants := slices.Clone(file.Invariants)
			for _, role := range file.Roles {
				invariants = append(invariants, role.Invariants...)
			}
			for _, inv := range invariants {
				if inv.Eventually || slices.Contains(inv.TemporalOperators, "eventually") {
					proc.PanicIfFalse(false, inv.GetSourceInfo(), fmt.Sprintf("cardinality.many does not support liveness assertions yet (%s). "+
						"Check liveness with a fixed number of roles.", inv.Name))
				}
			}
		}
		p.manyOptionsChecked.Store(true)
	}
	for _, r := range proc.Roles {
		if r == nil || r.Copies == nil {
			continue
		}
		if _, done := p.manyRolesChecked.LoadOrStore(r.Name, true); done {
			continue
		}
		for key := range p.config.GetActionOptions() {
			name, rest, ok := strings.Cut(key, "#")
			if !ok || name != r.Name {
				continue
			}
			action := rest
			if k := strings.Index(rest, "."); k >= 0 {
				action = rest[k+1:]
			}
			proc.PanicIfFalse(false, nil, fmt.Sprintf("action_options key %q applies per instance of %s, a role created with cardinality.many: "+
				"its members have no fixed IDs until they split. Use %q, which counts the whole role, instead.", key, name, name+"."+action))
		}
	}
}

var splitLeftCounts = []*lib.CardinalityCounter{lib.NewCardinalityCounter(1), lib.NewCardinalityCounter(2)}

// splitRoleForAction forks before a member of the MANY group r runs an
// action: in each fork the group keeps ONE or MANY members, and the action
// runs on the member that split off.
func (t *Thread) splitRoleForAction(r *lib.Role) []*Process {
	p := t.Process
	forks := make([]*Process, 0, 2)
	for _, left := range splitLeftCounts {
		f := p.Fork()
		fr := f.findRole(r)
		n := f.splitRole(fr, left)
		f.currentThread().currentFrame().obj = n
		f.Name = "Any:" + r.Name + " left=" + left.String()
		f.ChoiceFairness = ast.FairnessLevel_FAIRNESS_LEVEL_WEAK
		forks = append(forks, f)
	}
	// As for thread copies: keep this step apart from the yield it
	// started from.
	p.Name = "Split " + r.Name + ": " + t.actionName()
	p.Enable()
	t.currentFrame().pc = t.currentFrame().pc + ".split"
	return forks
}

// splitPickedRole is oneof picking the MANY group r in fork: it returns
// one fork per count left, each with the member that split off.
func splitPickedRole(fork *Process, r *lib.Role) ([]*Process, []*lib.Role) {
	forks := make([]*Process, 0, 2)
	picked := make([]*lib.Role, 0, 2)
	for _, left := range splitLeftCounts {
		f := fork.Fork()
		// fork itself is not a node: link to the process that ran oneof,
		// whose Enabled state its forks inherit.
		f.Parent = fork.Parent
		n := f.splitRole(f.findRole(r), left)
		f.Name = fork.Name + " left=" + left.String()
		f.Enabled = fork.Enabled
		f.ChoiceFairness = fork.ChoiceFairness
		forks = append(forks, f)
		picked = append(picked, n)
	}
	return forks, picked
}

// swapTester answers whether swapping two group instances leaves a state
// unchanged. It clones the state once, with every group's count set to
// ONE (a swap moves no count but a and b's, so this only drops their
// difference), and hashes it once; each test then hashes the clone with
// the two IDs exchanged.
type swapTester struct {
	f    *Process
	refs map[starlark.Value]starlark.Value
	h0   string
}

func (p *Process) newSwapTester() *swapTester {
	f, refs := p.forkWithRefs()
	one := lib.NewCardinalityCounter(1)
	for _, r := range f.Roles {
		if r != nil && r.Copies != nil {
			r.Copies = one
		}
	}
	return &swapTester{f: f, refs: refs, h0: f.symmetricHashWithoutClone(refs, nil, 0)}
}

func (s *swapTester) swapEqual(a, b *lib.Role) bool {
	fa, fb := s.f.findRole(a), s.f.findRole(b)
	if fa == nil || fb == nil {
		return false
	}
	sa, ok1 := fa.ID.(*lib.SymmetricValue)
	sb, ok2 := fb.ID.(*lib.SymmetricValue)
	if !ok1 || !ok2 {
		return false
	}
	perm := map[*lib.SymmetricValue][]*lib.SymmetricValue{
		sa: {lib.NewSymmetricValue(sb.GetPrefix(), sb.GetId())},
		sb: {lib.NewSymmetricValue(sa.GetPrefix(), sa.GetId())},
	}
	return s.f.symmetricHashWithoutClone(s.refs, perm, 0) == s.h0
}

// mergeRoleGroups merges interchangeable group instances, until none are
// left to merge.
func (p *Process) mergeRoleGroups() {
	changed := false
	for {
		merged := false
		groups := make([]*lib.Role, 0)
		for _, r := range p.Roles {
			if r != nil && r.Copies != nil {
				groups = append(groups, r)
			}
		}
		held := p.individuallyReferenced()
		var tester *swapTester
	outer:
		for i := 0; i < len(groups); i++ {
			for j := i + 1; j < len(groups); j++ {
				a, b := groups[i], groups[j]
				if held[a] || held[b] {
					continue
				}
				if a.Name != b.Name || a.Fields.String() != b.Fields.String() || a.Params.String() != b.Params.String() {
					continue
				}
				if tester == nil {
					tester = p.newSwapTester()
				}
				if !tester.swapEqual(a, b) {
					continue
				}
				a.Copies = a.Copies.Plus(b.Copies)
				p.removePopulationRefs(b)
				for k, r := range p.Roles {
					if r == b {
						p.Roles = append(p.Roles[:k], p.Roles[k+1:]...)
						break
					}
				}
				p.invalidateHashes()
				merged = true
				changed = true
				break outer
			}
		}
		if !merged {
			break
		}
	}
	if changed {
		p.invalidateHashes()
	}
}

// visitRoleRefs calls visit for every reference to a role in the state,
// with whether it is a population reference (an element of a set, bag or
// population, or a dict key, or inside a tuple or record that is one) and
// where it was found. A thread's self is an individual reference.
func (p *Process) visitRoleRefs(visit func(r *lib.Role, population bool, where string)) {
	// A container is visited once per context: the same value can be
	// reached both as a population reference (inside a set element) and as
	// an individual one (a variable), and each path must be checked.
	type visitKey struct {
		v          starlark.Value
		population bool
	}
	seen := map[visitKey]bool{}
	var check func(v starlark.Value, population bool, where string)
	check = func(v starlark.Value, population bool, where string) {
		switch x := v.(type) {
		case *lib.Role:
			visit(x, population, where)
			return
		case *lib.RoleStub:
			// A stub names its role, like a plain reference.
			visit(x.Role, population, where)
			return
		case starlark.Tuple:
			for _, e := range x {
				check(e, population, where)
			}
			return
		}
		key := visitKey{v, population}
		if seen[key] {
			return
		}
		switch x := v.(type) {
		case *lib.Population:
			seen[key] = true
			for _, e := range x.Elems() {
				check(e, true, where)
			}
		case *starlark.Set, *lib.Bag, *lib.GenericSet:
			seen[key] = true
			for _, e := range iterElems(x.(starlark.Iterable)) {
				check(e, true, where)
			}
		case *starlark.List:
			seen[key] = true
			for _, e := range iterElems(x) {
				check(e, false, where)
			}
		case *starlark.Dict:
			seen[key] = true
			for _, item := range x.Items() {
				check(item[0], true, where)
				check(item[1], false, where)
			}
		case *lib.GenericMap:
			seen[key] = true
			for _, item := range x.Items() {
				check(item[0], true, where)
				check(item[1], false, where)
			}
		case *lib.Struct:
			seen[key] = true
			x.EachField(func(_ string, fv starlark.Value) { check(fv, population, where) })
		case *starlarkstruct.Struct:
			seen[key] = true
			for _, name := range x.AttrNames() {
				fv, _ := x.Attr(name)
				check(fv, population, where)
			}
		}
	}
	for name, v := range p.Heap.globals {
		check(v, false, "Variable "+name)
	}
	for name, v := range p.Heap.state {
		check(v, false, "Variable "+name)
	}
	for _, r := range p.Roles {
		if r == nil {
			continue
		}
		r.Fields.EachField(func(name string, fv starlark.Value) {
			check(fv, false, "Field "+r.RefStringShort()+"."+name)
		})
		r.Params.EachField(func(name string, pv starlark.Value) {
			check(pv, false, "Param "+r.RefStringShort()+"."+name)
		})
	}
	// Returns are part of the state unless excluded: a returned group is an
	// individual reference like any other.
	if !excludeReturnsFromState {
		for name, v := range p.Returns {
			check(v, false, "Return "+name)
		}
	}
	checkFrame := func(f *CallFrame, where string) {
		if f == nil {
			return
		}
		if f.obj != nil {
			visit(f.obj, false, where+" self")
		}
		for name, v := range f.vars {
			check(v, false, where+" local "+name)
		}
		for sc := f.scope; sc != nil; sc = sc.parent {
			for name, v := range sc.vars {
				check(v, false, where+" local "+name)
			}
			for _, v := range sc.loopRange {
				check(v, false, where+" loop range")
			}
		}
	}
	for _, t := range p.Threads {
		if t == nil {
			continue
		}
		for _, f := range t.Stack.RawArray() {
			checkFrame(f, "Thread "+f.Name)
		}
	}
	for _, msgs := range p.ChannelMessages {
		for _, m := range msgs {
			checkFrame(m.frame, "Message")
			for name, v := range m.params {
				check(v, false, "Message param "+name)
			}
		}
	}
}

// individuallyReferenced returns the role instances some individual
// reference names: these must not merge.
func (p *Process) individuallyReferenced() map[*lib.Role]bool {
	held := map[*lib.Role]bool{}
	p.visitRoleRefs(func(r *lib.Role, population bool, _ string) {
		if !population {
			held[r] = true
		}
	})
	return held
}

// checkGroupReferences reports a MANY group stored where it names one
// member: a field, a global, a local, a thread's self, a list slot, a dict
// value or a tuple outside a set, bag, population or dict key.
func (p *Process) checkGroupReferences() {
	live := make(map[*lib.Role]bool, len(p.Roles))
	for _, r := range p.Roles {
		live[r] = true
	}
	p.visitRoleRefs(func(r *lib.Role, population bool, where string) {
		// A split or merge that missed a reference leaves it naming a
		// role instance the state no longer has.
		p.PanicIfFalse(live[r], nil,
			fmt.Sprintf("internal error: %s refers to %s, which a MANY role split or merge removed", where, r.RefStringShort()))
		p.PanicIfFalse(population || r.Copies == nil || !r.Copies.IsMany(), nil,
			fmt.Sprintf("%s holds the MANY group %s where one member is expected. "+
				"Pick one member with oneof, or keep the group in a set or bag.", where, r.RefStringShort()))
	})
}

// hasRoleGroups reports whether any role instance is a group.
func (p *Process) hasRoleGroups() bool {
	for _, r := range p.Roles {
		if r != nil && r.Copies != nil {
			return true
		}
	}
	return false
}
