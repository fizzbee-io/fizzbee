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
// Membership (`x in p`) works, oneof picks one member, and distinct()
// returns one representative per group, which is enough for quantifiers
// such as all(...) and any(...).
//
// It does not implement starlark.Iterable, Sequence or Indexable on
// purpose: len(p), p[i] and `for x in p` are errors.
type Population struct {
	bag *Bag
}

var populationMethods = map[string]*starlark.Builtin{
	"distinct": starlark.NewBuiltin("distinct", population_distinct),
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
// the engine only: the spec sees them through distinct().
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

func population_distinct(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackPositionalArgs(b.Name(), args, kwargs, 0); err != nil {
		return nil, err
	}
	p := b.Receiver().(*Population)
	elems := make([]starlark.Value, len(p.bag.elems))
	copy(elems, p.bag.elems)
	return starlark.NewList(elems), nil
}

var (
	_ starlark.Container  = (*Population)(nil)
	_ starlark.HasAttrs   = (*Population)(nil)
	_ starlark.Comparable = (*Population)(nil)
)
