package lib

import (
	"fmt"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// Population is what cardinality.many returns: the members of a role, where
// an element may be a MANY group standing for any number of identical
// members. The spec cannot count or index it, and cannot iterate it
// directly, since each of those would see groups instead of members.
// Membership (`x in p`) works, oneof picks one member, and representatives()
// returns one representative per group, which is enough for quantifiers
// such as all(...) and any(...).
//
// It does not implement starlark.Iterable, Sequence or Indexable on
// purpose: len(p), p[i] and `for x in p` are errors.
//
// It is not a multiset, though it wraps a Bag. The count of a group lives
// on the role instance (Role.Copies), not here: each instance appears once,
// and the Bag is used only for its sorted elements, hashing and encoding.
// CappedCountStore, the engine's multiset with ONE/MANY counts, is not
// used either. It merges entries whose canonical key is equal, but two
// groups are equal only up to swapping their IDs across the whole state
// (their fields, their threads, other roles' references to them), which
// no per-element key captures; the merge uses a swap test instead. Each
// group must also stay a role instance, since threads, self and the role
// list point at it. Split and merge do mirror the store's RemoveOutcomes
// (ONE or MANY left) and AddCount.
//
// Open question: the same split and merge could cover nominal symmetric
// values (symmetry.nominal), which are unordered and interchangeable like
// symmetric roles. The count would have to be part of the value, since a
// value has no identity to hang it on.
type Population struct {
	bag *Bag
}

var populationMethods = map[string]*starlark.Builtin{
	"representatives": starlark.NewBuiltin("representatives", population_representatives),
	"remove":          starlark.NewBuiltin("remove", population_remove),
}

func NewPopulation(elems []starlark.Value) *Population {
	return &Population{bag: NewBag(elems)}
}

// PopulationFromSortedSlice wraps elems without sorting them; see
// BagFromSortedSlice.
func PopulationFromSortedSlice(elems []starlark.Value) *Population {
	return &Population{bag: BagFromSortedSlice(elems)}
}

// Elems returns the elements, one per instance (a group counts once). For
// the engine only: the spec sees them through representatives().
func (p *Population) Elems() []starlark.Value {
	return p.bag.elems
}

// Insert and Delete keep the population's elements in step with role
// splits and merges.
func (p *Population) Insert(v starlark.Value) error { return p.bag.Insert(v) }

func (p *Population) Delete(v starlark.Value) (bool, error) { return p.bag.Delete(v) }

func (p *Population) Has(x starlark.Value) (bool, error) { return p.bag.Has(x) }

func (p *Population) String() string {
	buf := new(strings.Builder)
	buf.WriteString("population(")
	buf.WriteString(p.bag.String())
	buf.WriteByte(')')
	return buf.String()
}

func (p *Population) Type() string { return "population" }

func (p *Population) Freeze() {}

func (p *Population) Truth() starlark.Bool { return p.bag.Len() > 0 }

func (p *Population) Hash() (uint32, error) {
	return 0, fmt.Errorf("unhashable type: population")
}

func (p *Population) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	return p.bag.CompareSameType(op, y.(*Population).bag, depth)
}

func (p *Population) Attr(name string) (starlark.Value, error) {
	return BuiltinAttr(p, name, populationMethods)
}

func (p *Population) AttrNames() []string {
	return BuiltinAttrNames(populationMethods)
}

func population_representatives(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	p := b.Receiver().(*Population)
	elems := make([]starlark.Value, len(p.bag.elems))
	copy(elems, p.bag.elems)
	return starlark.NewList(elems), nil
}

// population_remove: pop.remove(member) takes one member out of the
// population. The member must stand for exactly one: pick it with oneof,
// which splits it off its group. Removing a whole MANY group is refused,
// since it would remove an unknown number of members.
func population_remove(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var x starlark.Value
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &x); err != nil {
		return nil, err
	}
	r, ok := x.(*Role)
	if !ok {
		return nil, fmt.Errorf("remove: argument must be a role, got %s", x.Type())
	}
	if r.Copies != nil && r.Copies.IsMany() {
		return nil, fmt.Errorf("remove: %s stands for MANY members; pick one with oneof first", r.RefString())
	}
	p := b.Receiver().(*Population)
	found, err := p.Delete(r)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("remove: %s is not in the population", r.RefString())
	}
	return starlark.None, nil
}

var (
	_ starlark.Container  = (*Population)(nil)
	_ starlark.HasAttrs   = (*Population)(nil)
	_ starlark.Comparable = (*Population)(nil)
)
