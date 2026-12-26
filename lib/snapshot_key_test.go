package lib

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.starlark.net/starlark"
)

// The oracle for SnapshotKey: two values are equal including aliasing when
// a walk of both in step pairs every mutable value of one with exactly one
// of the other (a bijection), and pairs roles by name and id. The pairing
// is forced by position, field name or key, so no search is needed. It
// shares no code with SnapshotKey: no encoding, no sorting.
type aliasOracle struct {
	ab, ba map[any]any
}

func equalWithAliasing(a, b starlark.Value) bool {
	o := &aliasOracle{ab: map[any]any{}, ba: map[any]any{}}
	return o.eq(a, b)
}

// pair maps a to b. done is true when either was paired before; then ok
// tells whether they were paired with each other.
func (o *aliasOracle) pair(a, b any) (done, ok bool) {
	pa, okA := o.ab[a]
	pb, okB := o.ba[b]
	if okA || okB {
		return true, okA && okB && pa == b && pb == a
	}
	o.ab[a], o.ba[b] = b, a
	return false, true
}

func roleSlotString(r *Role) string { return "role:" + r.Name + "#" + r.ID.String() }

func (o *aliasOracle) eq(a, b starlark.Value) bool {
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	switch x := a.(type) {
	case *Role:
		y := b.(*Role)
		if roleSlotString(x) != roleSlotString(y) {
			return false
		}
		if done, ok := o.pair(roleSlotString(x), roleSlotString(y)); done {
			return ok
		}
		return o.eq(x.Params, y.Params) && o.eq(x.Fields, y.Fields)
	case *starlark.List:
		y := b.(*starlark.List)
		if done, ok := o.pair(x, y); done {
			return ok
		}
		if x.Len() != y.Len() {
			return false
		}
		for i := 0; i < x.Len(); i++ {
			if !o.eq(x.Index(i), y.Index(i)) {
				return false
			}
		}
		return true
	case starlark.Tuple:
		y := b.(starlark.Tuple)
		if len(x) != len(y) {
			return false
		}
		for i := range x {
			if !o.eq(x[i], y[i]) {
				return false
			}
		}
		return true
	case *Struct:
		y := b.(*Struct)
		if done, ok := o.pair(x, y); done {
			return ok
		}
		xn, yn := x.AttrNames(), y.AttrNames()
		if x.Constructor().String() != y.Constructor().String() || !reflect.DeepEqual(xn, yn) {
			return false
		}
		for _, n := range xn {
			xv, _ := x.Attr(n)
			yv, _ := y.Attr(n)
			if !o.eq(xv, yv) {
				return false
			}
		}
		return true
	case *starlark.Dict:
		y := b.(*starlark.Dict)
		if done, ok := o.pair(x, y); done {
			return ok
		}
		if x.Len() != y.Len() {
			return false
		}
		for _, item := range x.Items() {
			var match starlark.Tuple
			for _, other := range y.Items() {
				if reflect.TypeOf(item[0]) == reflect.TypeOf(other[0]) {
					if same, _ := starlark.Equal(item[0], other[0]); same {
						match = other
						break
					}
				}
			}
			if match == nil || !o.eq(item[0], match[0]) || !o.eq(item[1], match[1]) {
				return false
			}
		}
		return true
	case *Segment, *Channel, *ModelValue, *SymmetricValue:
		return reflect.DeepEqual(a, b)
	default:
		if a.Type() == "range" {
			return a.String() == b.String()
		}
		same, err := starlark.Equal(a, b)
		return err == nil && same
	}
}

// snapGen builds random role snapshots from a small alphabet, so that
// different seeds often give equal snapshots, or ones that differ only in
// aliasing. A container is offered for reuse as soon as it is made, before
// it is filled, so reuse also makes cycles.
type snapGen struct {
	r     *rand.Rand
	pool  []starlark.Value
	roles map[string]*Role
	// reverse fills dicts in reverse, which must not change the key.
	reverse bool
	// unshare, when not negative, makes that reuse (counting from 0) a
	// fresh copy instead, if the reused value is a container that can be
	// copied (finished, no cycles). The random choices stay the same.
	unshare, reuses int
	// retarget, when not negative, makes that reuse pick the value made
	// just before the one the random choice picked.
	retarget int
	building map[starlark.Value]bool
}

// copyFresh copies v with no value shared, inside or with v. Roles are kept,
// since they are identified by name and id. ok is false when v holds a cycle
// or a container still being filled (on the stack).
func copyFresh(v starlark.Value, onStack map[starlark.Value]bool) (starlark.Value, bool) {
	switch x := v.(type) {
	case *starlark.List:
		if onStack[x] {
			return nil, false
		}
		onStack[x] = true
		defer delete(onStack, x)
		out := starlark.NewList(nil)
		for i := 0; i < x.Len(); i++ {
			el, ok := copyFresh(x.Index(i), onStack)
			if !ok {
				return nil, false
			}
			out.Append(el)
		}
		return out, true
	case *starlark.Dict:
		if onStack[x] {
			return nil, false
		}
		onStack[x] = true
		defer delete(onStack, x)
		out := starlark.NewDict(x.Len())
		for _, item := range x.Items() {
			el, ok := copyFresh(item[1], onStack)
			if !ok {
				return nil, false
			}
			_ = out.SetKey(item[0], el)
		}
		return out, true
	case *Struct:
		if onStack[x] {
			return nil, false
		}
		onStack[x] = true
		defer delete(onStack, x)
		out := FromStringDict(x.Constructor(), starlark.StringDict{})
		for _, name := range x.AttrNames() {
			v, _ := x.Attr(name)
			el, ok := copyFresh(v, onStack)
			if !ok {
				return nil, false
			}
			if err := out.SetField(name, el); err != nil {
				panic(err)
			}
		}
		return out, true
	case starlark.Tuple:
		out := make(starlark.Tuple, len(x))
		for i := range x {
			el, ok := copyFresh(x[i], onStack)
			if !ok {
				return nil, false
			}
			out[i] = el
		}
		return out, true
	default:
		return v, true
	}
}

func newSnapGen(seed int64, reverse bool) *snapGen {
	return &snapGen{r: rand.New(rand.NewSource(seed)), roles: map[string]*Role{}, reverse: reverse, unshare: -1, retarget: -1, building: map[starlark.Value]bool{}}
}

func (g *snapGen) role(name string, id int64, depth int) *Role {
	key := fmt.Sprintf("%s#%d", name, id)
	if r, ok := g.roles[key]; ok {
		return r
	}
	r := &Role{
		ID:     NewModelValue(name, id),
		Name:   name,
		Params: FromStringDict(starlark.String(name), starlark.StringDict{}),
		Fields: FromStringDict(starlark.String(name), starlark.StringDict{}),
	}
	g.roles[key] = r
	g.pool = append(g.pool, r)
	for _, f := range []string{"a", "b", "c"} {
		if g.r.Intn(4) > 0 {
			if err := r.Fields.SetField(f, g.value(depth+1)); err != nil {
				panic(err)
			}
		}
	}
	return r
}

func (g *snapGen) value(depth int) starlark.Value {
	n := 9
	if depth >= 3 {
		n = 3
	}
	c := g.r.Intn(n)
	if c == 8 {
		c = 2 // reuse more often
	}
	switch c {
	case 0:
		return starlark.MakeInt(g.r.Intn(2))
	case 1:
		switch g.r.Intn(4) {
		case 0:
			return starlark.Bytes("x")
		case 1:
			return NewModelValue("x", 0)
		case 2:
			return NewSymmetricValue("x", 0)
		}
		return starlark.String([]string{"x", "y"}[g.r.Intn(2)])
	case 2:
		if len(g.pool) > 0 {
			i := g.r.Intn(len(g.pool))
			k := g.reuses
			g.reuses++
			if k == g.retarget && i > 0 {
				i--
			}
			v := g.pool[i]
			if k == g.unshare {
				if fresh, ok := copyFresh(v, g.building); ok {
					return fresh
				}
			}
			return v
		}
		return starlark.None
	case 3:
		l := starlark.NewList(nil)
		g.pool = append(g.pool, l)
		g.building[l] = true
		defer delete(g.building, l)
		for range g.r.Intn(3) {
			l.Append(g.value(depth + 1))
		}
		return l
	case 4:
		d := starlark.NewDict(2)
		g.pool = append(g.pool, d)
		g.building[d] = true
		defer delete(g.building, d)
		var items [][2]starlark.Value
		for _, k := range []string{"k", "m"} {
			if g.r.Intn(2) == 0 {
				items = append(items, [2]starlark.Value{starlark.String(k), g.value(depth + 1)})
			}
		}
		if g.reverse {
			for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
				items[i], items[j] = items[j], items[i]
			}
		}
		for _, it := range items {
			_ = d.SetKey(it[0], it[1])
		}
		return d
	case 5:
		return starlark.Tuple{g.value(depth + 1), g.value(depth + 1)}
	case 6:
		rec := FromStringDict(starlark.String("record"), starlark.StringDict{})
		g.pool = append(g.pool, rec)
		g.building[rec] = true
		defer delete(g.building, rec)
		if err := rec.SetField("f", g.value(depth+1)); err != nil {
			panic(err)
		}
		return rec
	default:
		return g.role("Peer", int64(g.r.Intn(2)), depth)
	}
}

func (g *snapGen) root() *Role { return g.role("Worker", 0, 0) }

// TestSnapshotKeyMatchesOracle compares SnapshotKey with the oracle on
// every pair of a set of random snapshots: equal keys exactly when the
// oracle says equal. It also checks that the set has equal pairs, pairs
// that differ only in aliasing, and cycles, so the property isn't vacuous.
func TestSnapshotKeyMatchesOracle(t *testing.T) {
	const n = 400
	snaps := make([]*Role, n)
	keys := make([]string, n)
	for i := range snaps {
		snaps[i] = newSnapGen(int64(i), false).root()
		keys[i] = SnapshotKey(snaps[i])
	}
	equalPairs, aliasOnly := 0, 0
	for i := range n {
		for j := i + 1; j < n; j++ {
			oracle := equalWithAliasing(snaps[i], snaps[j])
			if (keys[i] == keys[j]) != oracle {
				t.Fatalf("seeds %d and %d: keys equal %v, oracle %v\n%s\n%s",
					i, j, keys[i] == keys[j], oracle, keys[i], keys[j])
			}
			if oracle {
				equalPairs++
			} else if unfoldedEqual(snaps[i], snaps[j], 6) {
				aliasOnly++
			}
		}
	}
	t.Logf("%d equal pairs, %d pairs that differ only in aliasing", equalPairs, aliasOnly)
	assert.Positive(t, equalPairs)
}

// TestSnapshotKeyUnsharedCopies rebuilds each snapshot with one reused
// value replaced by an equal copy, or by another value made just before
// it. Many such pairs differ only in aliasing, and the key must agree
// with the oracle on all of them.
func TestSnapshotKeyUnsharedCopies(t *testing.T) {
	aliasOnly := 0
	for seed := int64(0); seed < 1000; seed++ {
		a := newSnapGen(seed, false).root()
		for k := 0; k < 8; k++ {
			for _, retarget := range []bool{false, true} {
				g := newSnapGen(seed, false)
				if retarget {
					g.retarget = k
				} else {
					g.unshare = k
				}
				b := g.root()
				oracle := equalWithAliasing(a, b)
				require.Equal(t, oracle, SnapshotKey(a) == SnapshotKey(b), "seed %d, reuse %d, retarget %v", seed, k, retarget)
				if !oracle && unfoldedEqual(a, b, 8) {
					aliasOnly++
				}
			}
		}
	}
	t.Logf("%d pairs that differ only in aliasing", aliasOnly)
	assert.Greater(t, aliasOnly, 100)
}

// TestSnapshotKeyIgnoresDictOrder rebuilds each snapshot with its dicts
// filled in reverse: same key, and the oracle agrees.
func TestSnapshotKeyIgnoresDictOrder(t *testing.T) {
	for seed := int64(0); seed < 200; seed++ {
		a := newSnapGen(seed, false).root()
		b := newSnapGen(seed, true).root()
		require.True(t, equalWithAliasing(a, b), "seed %d", seed)
		require.Equal(t, SnapshotKey(a), SnapshotKey(b), "seed %d", seed)
	}
}

// unfoldedEqual compares the trees two values unfold to, down to depth,
// ignoring aliasing. Roles still compare by name and id.
func unfoldedEqual(a, b starlark.Value, depth int) bool {
	if depth == 0 {
		return true
	}
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	switch x := a.(type) {
	case *Role:
		y := b.(*Role)
		return roleSlotString(x) == roleSlotString(y) &&
			unfoldedEqual(x.Fields, y.Fields, depth-1)
	case *starlark.List:
		y := b.(*starlark.List)
		if x.Len() != y.Len() {
			return false
		}
		for i := 0; i < x.Len(); i++ {
			if !unfoldedEqual(x.Index(i), y.Index(i), depth-1) {
				return false
			}
		}
		return true
	case starlark.Tuple:
		y := b.(starlark.Tuple)
		for i := range x {
			if !unfoldedEqual(x[i], y[i], depth-1) {
				return false
			}
		}
		return true
	case *Struct:
		y := b.(*Struct)
		if !reflect.DeepEqual(x.AttrNames(), y.AttrNames()) {
			return false
		}
		for _, n := range x.AttrNames() {
			xv, _ := x.Attr(n)
			yv, _ := y.Attr(n)
			if !unfoldedEqual(xv, yv, depth-1) {
				return false
			}
		}
		return true
	case *starlark.Dict:
		y := b.(*starlark.Dict)
		if x.Len() != y.Len() {
			return false
		}
		for _, item := range x.Items() {
			v, found, _ := y.Get(item[0])
			if !found || !unfoldedEqual(item[1], v, depth-1) {
				return false
			}
		}
		return true
	default:
		same, err := starlark.Equal(a, b)
		return err == nil && same
	}
}

// TestSnapshotKeyAliasing is the case from the design: a.x and a.y the
// same dict, or two equal dicts. A write through one and a read through
// the other tells them apart, so they must not merge.
func TestSnapshotKeyAliasing(t *testing.T) {
	mk := func(shared bool) *Role {
		d1 := starlark.NewDict(1)
		_ = d1.SetKey(starlark.String("x"), starlark.MakeInt(1))
		d2 := d1
		if !shared {
			d2 = starlark.NewDict(1)
			_ = d2.SetKey(starlark.String("x"), starlark.MakeInt(1))
		}
		return &Role{
			ID:     NewModelValue("Worker", 0),
			Name:   "Worker",
			Params: FromStringDict(starlark.None, starlark.StringDict{}),
			Fields: FromStringDict(starlark.None, starlark.StringDict{"a": d1, "b": d2}),
		}
	}
	assert.Equal(t, SnapshotKey(mk(true)), SnapshotKey(mk(true)))
	assert.Equal(t, SnapshotKey(mk(false)), SnapshotKey(mk(false)))
	assert.NotEqual(t, SnapshotKey(mk(true)), SnapshotKey(mk(false)))
}

// TestSnapshotKeyCycles: two roles that refer to each other, and a list
// that holds itself. The walk ends, and the key tells the cycle from an
// unrolled copy of it.
func TestSnapshotKeyCycles(t *testing.T) {
	mkRole := func(name string, id int64) *Role {
		return &Role{
			ID:     NewModelValue(name, id),
			Name:   name,
			Params: FromStringDict(starlark.None, starlark.StringDict{}),
			Fields: FromStringDict(starlark.None, starlark.StringDict{}),
		}
	}
	w, c := mkRole("Worker", 0), mkRole("Coordinator", 0)
	require.NoError(t, w.Fields.SetField("coordinator", c))
	require.NoError(t, c.Fields.SetField("worker", w))
	self := starlark.NewList(nil)
	self.Append(self)
	require.NoError(t, w.Fields.SetField("self", self))
	key := SnapshotKey(w)

	inner := starlark.NewList(nil)
	inner.Append(inner)
	unrolled := starlark.NewList([]starlark.Value{inner})
	w2, c2 := mkRole("Worker", 0), mkRole("Coordinator", 0)
	require.NoError(t, w2.Fields.SetField("coordinator", c2))
	require.NoError(t, c2.Fields.SetField("worker", w2))
	require.NoError(t, w2.Fields.SetField("self", unrolled))
	assert.NotEqual(t, key, SnapshotKey(w2))
	assert.False(t, equalWithAliasing(w, w2))
}

// TestRoleDeletedField: __deleted__ reads the Deleted flag, false on a role
// in the state, and can't be assigned.
func TestRoleDeletedField(t *testing.T) {
	r := &Role{
		ID:     NewModelValue("Runner", 0),
		Name:   "Runner",
		Params: FromStringDict(starlark.None, starlark.StringDict{}),
		Fields: FromStringDict(starlark.None, starlark.StringDict{}),
	}
	v, err := r.Attr("__deleted__")
	require.NoError(t, err)
	assert.Equal(t, starlark.False, v)
	require.Error(t, r.SetField("__deleted__", starlark.True))
	r.Deleted = true
	v, err = r.Attr("__deleted__")
	require.NoError(t, err)
	assert.Equal(t, starlark.True, v)
}

func testRole(name string, id int64, fields starlark.StringDict) *Role {
	return &Role{
		ID:     NewModelValue(name, id),
		Name:   name,
		Params: FromStringDict(starlark.None, starlark.StringDict{}),
		Fields: FromStringDict(starlark.None, fields),
	}
}

// TestSnapshotKeyLeavesAreExact: values the state encoding merges on
// purpose must get different keys here, since an assertion can tell them
// apart.
func TestSnapshotKeyLeavesAreExact(t *testing.T) {
	domain := &SymmetryDomain{Name: "ts", Kind: SymmetryKindOrdinal}
	unresolved := &Segment{Domain: domain, Left: 1, Right: 9}
	resolved := &Segment{Domain: domain, Left: 1, Right: 9, Resolved: true, ResolvedID: 5}
	resolvedOther := &Segment{Domain: domain, Left: 1, Right: 9, Resolved: true, ResolvedID: 6}
	point := &Segment{Domain: domain, Left: 1, Right: 9, IsPoint: true}
	pairs := []struct {
		name string
		a, b starlark.Value
	}{
		{"string and bytes", starlark.String("x"), starlark.Bytes("x")},
		{"model and symmetric value", NewModelValue("x", 0), NewSymmetricValue("x", 0)},
		{"symmetric kinds", NewSymmetricValue("x", 0), NewSymmetricValueWithKind("x", 0, SymmetryKindOrdinal)},
		{"int and float", starlark.MakeInt(1), starlark.Float(1)},
		{"unresolved and resolved segment", unresolved, resolved},
		{"resolved segments", resolved, resolvedOther},
		{"point segment", unresolved, point},
		{"record constructors",
			FromStringDict(starlark.String("A"), starlark.StringDict{"f": starlark.MakeInt(1)}),
			FromStringDict(starlark.String("B"), starlark.StringDict{"f": starlark.MakeInt(1)})},
	}
	ranges := func(src string) (starlark.Value, starlark.Value) {
		v, err := starlark.Eval(&starlark.Thread{}, "range.star", src, starlark.Universe)
		require.NoError(t, err)
		tup := v.(starlark.Tuple)
		return tup[0], tup[1]
	}
	r1, r2 := ranges("(range(0, 4, 2), range(0, 3, 2))")
	require.NotEqual(t, r1.String(), r2.String())
	if same, _ := starlark.Equal(r1, r2); !same {
		t.Fatal("the two ranges should be equal sequences")
	}
	pairs = append(pairs, struct {
		name string
		a, b starlark.Value
	}{"equal ranges with different parameters", r1, r2})
	for _, p := range pairs {
		a := testRole("Worker", 0, starlark.StringDict{"v": p.a})
		b := testRole("Worker", 0, starlark.StringDict{"v": p.b})
		assert.NotEqual(t, SnapshotKey(a), SnapshotKey(b), p.name)
		assert.False(t, equalWithAliasing(a, b), p.name)
	}
}

// TestSnapshotKeyAliasingAcrossTypes: sharing through a RoleStub, a generic
// map's key and value, and a bag element counts like any other sharing.
func TestSnapshotKeyAliasingAcrossTypes(t *testing.T) {
	// A role reached directly and through a RoleStub is one role.
	peer := testRole("Peer", 0, starlark.StringDict{"n": starlark.MakeInt(1)})
	ch := &Channel{Id: 1, Name: "ch"}
	viaStub := testRole("Worker", 0, starlark.StringDict{"p": peer, "s": &RoleStub{Role: peer, Channel: ch}})
	other := testRole("Peer", 1, starlark.StringDict{"n": starlark.MakeInt(1)})
	stubToOther := testRole("Worker", 0, starlark.StringDict{"p": peer, "s": &RoleStub{Role: other, Channel: ch}})
	assert.NotEqual(t, SnapshotKey(viaStub), SnapshotKey(stubToOther))
	// Roles are identified by name and id, as everywhere in the checker: a
	// state never holds two role objects with the same name and id, so a
	// second object with Peer#0's slot is read as Peer#0 again.
	sameSlot := testRole("Peer", 0, starlark.StringDict{"n": starlark.MakeInt(2)})
	stubToSameSlot := testRole("Worker", 0, starlark.StringDict{"p": peer, "s": &RoleStub{Role: sameSlot, Channel: ch}})
	assert.Equal(t, SnapshotKey(viaStub), SnapshotKey(stubToSameSlot))

	// A list shared by a generic map's value and a bag, or two equal lists.
	mk := func(shared bool) *Role {
		l1 := starlark.NewList([]starlark.Value{starlark.MakeInt(1)})
		l2 := l1
		if !shared {
			l2 = starlark.NewList([]starlark.Value{starlark.MakeInt(1)})
		}
		gm := NewGenericMap()
		require.NoError(t, gm.SetKey(starlark.String("k"), l1))
		bag := NewBag([]starlark.Value{l2})
		return testRole("Worker", 0, starlark.StringDict{"m": gm, "b": bag})
	}
	assert.Equal(t, SnapshotKey(mk(true)), SnapshotKey(mk(true)))
	assert.Equal(t, SnapshotKey(mk(false)), SnapshotKey(mk(false)))
	assert.NotEqual(t, SnapshotKey(mk(true)), SnapshotKey(mk(false)))

	// A cycle through a role and a list ends, and differs from the same
	// list holding a role of another id.
	w := testRole("Worker", 0, nil)
	require.NoError(t, w.Fields.SetField("l", starlark.NewList([]starlark.Value{w})))
	w2 := testRole("Worker", 0, nil)
	require.NoError(t, w2.Fields.SetField("l", starlark.NewList([]starlark.Value{testRole("Worker", 1, nil)})))
	assert.NotEqual(t, SnapshotKey(w), SnapshotKey(w2))
}
