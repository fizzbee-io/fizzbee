package lib

import (
	"bytes"
	"encoding/binary"
	"math"
	"sort"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// SnapshotKey returns a key for the frozen snapshot of a deleted role
// instance: the role, its params and fields, and every value and role they
// reach. Two snapshots get the same key only when they are equal including
// aliasing, so the per-instance tracker can merge them.
//
// Aliasing has to count. Starlark has no identity operator and roles
// compare by id, so aliasing is observable only by a write followed by a
// read in the same evaluation (self.a["x"] = 2, then self.b["x"]). A role
// assertion runs on a private copy that keeps the aliasing, so two
// snapshots that differ only in aliasing can give different answers.
//
// Values without identity are written exactly, with their type (see
// leaf), not with the state encoding, which merges some on purpose.
//
// The key is a walk that numbers each mutable value on its first visit and
// writes a back-reference to that number on a revisit, which also ends
// cycles. A role is identified by its name and id, as everywhere else, so a
// role reached twice is written once. Unordered containers (dicts, sets)
// are walked in the order of their keys' plain encodings, which does not
// depend on aliasing, so the numbering is the same for equal snapshots.
//
// The key is a serialization the graph can be rebuilt from, so equal keys
// always mean equal snapshots. The converse holds too, except for bags and
// generic maps or sets whose elements tie in plain encoding while differing
// in aliasing: their order follows insertion, so such snapshots may get
// different keys. That only keeps equal snapshots apart, which costs
// tracker nodes but never merges different ones.
func SnapshotKey(r *Role) string {
	w := &snapshotWalker{
		ids:   make(map[any]int),
		roles: make(map[string]int),
	}
	w.value(r)
	return string(w.buf)
}

const (
	snapRef     byte = 'r' // back-reference to a mutable value
	snapRoleRef byte = 'q' // back-reference to a role
	snapRole    byte = 'O'
	snapList    byte = 'L'
	snapTuple   byte = 'P'
	snapDict    byte = 'D'
	snapSet     byte = 'E'
	snapRecord  byte = 'R'
	snapStruct  byte = 'Z'
	snapGMap    byte = 'M'
	snapGSet    byte = 'H'
	snapBag     byte = 'B'
	snapStub    byte = 'U'
	snapLeaf    byte = 'V'
)

type snapshotWalker struct {
	buf []byte
	// ids numbers the mutable values (pointers) by first visit.
	ids map[any]int
	// roles numbers the roles by name and id.
	roles map[string]int
}

func (w *snapshotWalker) tag(b byte)       { w.buf = append(w.buf, b) }
func (w *snapshotWalker) uvarint(n int)    { w.buf = binary.AppendUvarint(w.buf, uint64(n)) }
func (w *snapshotWalker) str(s string)     { w.uvarint(len(s)); w.buf = append(w.buf, s...) }
func (w *snapshotWalker) bytesOf(b []byte) { w.uvarint(len(b)); w.buf = append(w.buf, b...) }

// seen reports whether the mutable value v was visited before, writing a
// back-reference if so and numbering it if not.
func (w *snapshotWalker) seen(v any) bool {
	if n, ok := w.ids[v]; ok {
		w.tag(snapRef)
		w.uvarint(n)
		return true
	}
	w.ids[v] = len(w.ids)
	return false
}

func (w *snapshotWalker) value(v starlark.Value) {
	switch x := v.(type) {
	case *Role:
		key := x.Name + "#" + x.GetId().String()
		if n, ok := w.roles[key]; ok {
			w.tag(snapRoleRef)
			w.uvarint(n)
			return
		}
		w.roles[key] = len(w.roles)
		w.tag(snapRole)
		w.str(x.Name)
		w.value(x.GetId())
		w.value(x.Params)
		w.value(x.Fields)
		// A MANY role group's count (ONE or MANY) is part of what it is.
		if x.Copies != nil {
			w.value(x.Copies)
		} else {
			w.value(starlark.None)
		}
	case *RoleStub:
		w.tag(snapStub)
		w.value(x.Role)
		w.value(x.Channel)
	case *starlark.List:
		if w.seen(x) {
			return
		}
		w.tag(snapList)
		w.uvarint(x.Len())
		for i := 0; i < x.Len(); i++ {
			w.value(x.Index(i))
		}
	case starlark.Tuple:
		w.tag(snapTuple)
		w.uvarint(len(x))
		for _, el := range x {
			w.value(el)
		}
	case *Struct:
		if w.seen(x) {
			return
		}
		w.tag(snapRecord)
		w.str(x.constructor.String())
		w.uvarint(len(x.entries))
		for _, en := range x.entries { // sorted by name
			w.str(en.name)
			w.value(en.value)
		}
	case *starlarkstruct.Struct:
		// Immutable, but its fields can hold mutable values.
		names := x.AttrNames() // sorted
		w.tag(snapStruct)
		w.str(x.Constructor().String())
		w.uvarint(len(names))
		for _, name := range names {
			val, err := x.Attr(name)
			if err != nil {
				panic(err)
			}
			w.str(name)
			w.value(val)
		}
	case *starlark.Dict:
		if w.seen(x) {
			return
		}
		w.tag(snapDict)
		w.entries(x.Items())
	case *GenericMap:
		if w.seen(x) {
			return
		}
		w.tag(snapGMap)
		w.entries(x.Items())
	case *starlark.Set:
		if w.seen(x) {
			return
		}
		w.tag(snapSet)
		w.elements(collect(x))
	case *GenericSet:
		if w.seen(x) {
			return
		}
		w.tag(snapGSet)
		w.elements(collect(x))
	case *Bag:
		if w.seen(x) {
			return
		}
		w.tag(snapBag)
		w.elements(collect(x))
	default:
		w.leaf(v)
	}
}

// leaf writes a value with no identity of its own, exactly: unlike the
// state encoding, which merges some values on purpose (a string and the
// bytes of the same text, a model and a symmetric value of the same name,
// segments that differ only in their memoized value), every distinction
// an assertion can observe is kept. A false difference costs tracker
// nodes; a false equality would merge snapshots an assertion tells apart.
func (w *snapshotWalker) leaf(v starlark.Value) {
	switch x := v.(type) {
	case starlark.NoneType:
		w.tag('n')
	case starlark.Bool:
		w.tag('b')
		w.buf = append(w.buf, boolByte(bool(x)))
	case starlark.Int:
		w.tag('i')
		w.str(x.String())
	case starlark.Float:
		w.tag('f')
		w.buf = binary.BigEndian.AppendUint64(w.buf, math.Float64bits(float64(x)))
	case starlark.String:
		w.tag('s')
		w.str(string(x))
	case starlark.Bytes:
		w.tag('y')
		w.str(string(x))
	case *SymmetricValue:
		w.tag('v')
		w.str(x.GetPrefix())
		w.buf = binary.AppendVarint(w.buf, x.GetId())
		w.str(string(x.Kind))
		w.uvarint(x.Limit)
	case *ModelValue:
		w.tag('m')
		w.str(x.GetPrefix())
		w.buf = binary.AppendVarint(w.buf, x.GetId())
	case *CardinalityCounter:
		w.tag('k')
		w.buf = append(w.buf, x.ValueCode())
	case *Channel:
		w.tag('c')
		w.uvarint(x.Id)
		w.str(x.Name)
		w.str(x.ordering)
		w.str(x.delivery)
		w.str(x.blocking)
	case *Segment:
		w.tag('g')
		w.str(x.Domain.Name)
		w.buf = binary.AppendVarint(w.buf, x.Left)
		w.buf = binary.AppendVarint(w.buf, x.Right)
		w.buf = append(w.buf, boolByte(x.IsHead), boolByte(x.IsTail), boolByte(x.IsPoint), boolByte(x.Resolved))
		w.buf = binary.AppendVarint(w.buf, x.ResolvedID)
	default:
		if v.Type() == "range" {
			// By its parameters, not its elements: range(0, 4, 2) and
			// range(0, 3, 2) are equal sequences but repr() tells them apart.
			if start, stop, step, err := rangeBounds(v); err == nil {
				w.tag('a')
				w.buf = binary.AppendVarint(w.buf, start)
				w.buf = binary.AppendVarint(w.buf, stop)
				w.buf = binary.AppendVarint(w.buf, step)
				return
			}
		}
		// Anything else (functions, domains, ...): its type, its text and
		// its state encoding.
		w.tag(snapLeaf)
		w.str(v.Type())
		w.str(v.String())
		w.bytesOf(plainEncoding(v))
	}
}

// entries writes map entries in the order of their keys' plain encodings.
func (w *snapshotWalker) entries(items []starlark.Tuple) {
	w.uvarint(len(items))
	order := sortedByPlainEncoding(len(items), func(i int) starlark.Value { return items[i][0] })
	for _, i := range order {
		w.value(items[i][0])
		w.value(items[i][1])
	}
}

// elements writes set or bag elements in the order of their plain encodings.
func (w *snapshotWalker) elements(elems []starlark.Value) {
	w.uvarint(len(elems))
	order := sortedByPlainEncoding(len(elems), func(i int) starlark.Value { return elems[i] })
	for _, i := range order {
		w.value(elems[i])
	}
}

// sortedByPlainEncoding returns the indexes 0..n-1 ordered by the state
// encoding of at(i), which ignores aliasing. Ties keep their order.
func sortedByPlainEncoding(n int, at func(i int) starlark.Value) []int {
	keys := make([][]byte, n)
	order := make([]int, n)
	for i := range n {
		keys[i] = plainEncoding(at(i))
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return bytes.Compare(keys[order[a]], keys[order[b]]) < 0 })
	return order
}

func plainEncoding(v starlark.Value) []byte {
	e := NewStateEncoder()
	defer e.Release()
	e.WriteValue(v, 0)
	return bytes.Clone(e.Bytes())
}
