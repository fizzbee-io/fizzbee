package lib

import (
	"fmt"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"
)

// rolePrinter formats a value that may contain roles. Roles can refer to
// each other (a.peer = b; b.peer = a), so a role met again while it is
// still being printed is written as a short reference ("role A#0") instead
// of recursing forever. The set of roles being printed belongs to one print
// operation, so independent prints never affect each other.
//
// The values that can hold roles (containers, both struct types, role
// stubs) are walked here with the same output as their own String methods;
// any other value prints with its String. Mutable containers are tracked
// as well, so a container that holds itself doesn't recurse forever either.
type rolePrinter struct {
	visiting map[*Role]bool
	// containers holds the mutable containers being printed. A list or dict
	// can hold itself (xs.append(xs)); one met again prints as "[...]" or
	// "{...}", as starlark prints a list or dict that contains itself.
	containers map[starlark.Value]bool
}

func newRolePrinter() *rolePrinter {
	return &rolePrinter{visiting: map[*Role]bool{}, containers: map[starlark.Value]bool{}}
}

// enterContainer marks a mutable container as being printed. It reports
// false, having written a placeholder, when the container is already being
// printed.
func (p *rolePrinter) enterContainer(b *strings.Builder, v starlark.Value) bool {
	if p.containers[v] {
		switch v.(type) {
		case *starlark.List, *Bag:
			b.WriteString("[...]")
		case *starlark.Dict, *GenericMap, *GenericSet:
			b.WriteString("{...}")
		default:
			b.WriteString("...")
		}
		return false
	}
	p.containers[v] = true
	return true
}

func (p *rolePrinter) String(v starlark.Value) string {
	b := &strings.Builder{}
	p.write(b, v)
	return b.String()
}

func (p *rolePrinter) writeSeq(b *strings.Builder, open, close string, elems []starlark.Value) {
	b.WriteString(open)
	for i, e := range elems {
		if i > 0 {
			b.WriteString(", ")
		}
		p.write(b, e)
	}
	b.WriteString(close)
}

// writeConstructor writes a struct's constructor as both struct types do:
// a string constructor without quotes.
func (p *rolePrinter) writeConstructor(b *strings.Builder, c starlark.Value) {
	if s, ok := c.(starlark.String); ok {
		b.WriteString(s.GoString())
	} else {
		b.WriteString(c.String())
	}
}

func (p *rolePrinter) writeStruct(b *strings.Builder, s *Struct) {
	p.writeConstructor(b, s.constructor)
	b.WriteByte('(')
	for i, e := range s.entries {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(e.name)
		b.WriteString(" = ")
		p.write(b, e.value)
	}
	b.WriteByte(')')
}

func (p *rolePrinter) write(b *strings.Builder, v starlark.Value) {
	switch v.(type) {
	case *Struct, *starlark.List, *starlark.Dict, *starlark.Set, *GenericMap, *GenericSet, *Bag:
		if !p.enterContainer(b, v) {
			return
		}
		defer delete(p.containers, v)
	}
	switch x := v.(type) {
	case *Role:
		if p.visiting[x] {
			b.WriteString(x.RefString())
			return
		}
		p.visiting[x] = true
		defer delete(p.visiting, x)
		fmt.Fprintf(b, "role %s#%d (", x.Name, x.GetRef())
		if len(x.Params.AttrNames()) > 0 {
			p.writeStruct(b, x.Params)
			b.WriteString(",")
		}
		p.writeStruct(b, x.Fields)
		b.WriteString(")")
	case *Struct:
		p.writeStruct(b, x)
	case *starlarkstruct.Struct:
		// The immutable struct(...) value. It can't refer to itself, but it
		// can hold a role whose field holds the struct.
		p.writeConstructor(b, x.Constructor())
		b.WriteByte('(')
		for i := 0; i < x.Len(); i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			name, value := x.AttrAt(i)
			b.WriteString(name)
			b.WriteString(" = ")
			p.write(b, value)
		}
		b.WriteByte(')')
	case starlark.String:
		b.WriteString(syntax.Quote(string(x), false))
	case *RoleStub:
		fmt.Fprintf(b, "RoleStub(role=%s, channel=%s, rolevalue=", x.Role.RefStringShort(), x.Channel.RefStringShort())
		p.write(b, x.Role)
		b.WriteString(")")
	case *starlark.List:
		elems := make([]starlark.Value, x.Len())
		for i := range elems {
			elems[i] = x.Index(i)
		}
		p.writeSeq(b, "[", "]", elems)
	case starlark.Tuple:
		if len(x) == 1 {
			p.writeSeq(b, "(", ",)", x)
		} else {
			p.writeSeq(b, "(", ")", x)
		}
	case *starlark.Set:
		var elems []starlark.Value
		iter := x.Iterate()
		var e starlark.Value
		for iter.Next(&e) {
			elems = append(elems, e)
		}
		iter.Done()
		p.writeSeq(b, "set([", "])", elems)
	case *starlark.Dict:
		p.writeItems(b, x.Items())
	case *GenericMap:
		p.writeItems(b, sortByKeys(x.entries))
	case *GenericSet:
		sorted := sortByKeys(x.dict.entries)
		elems := make([]starlark.Value, len(sorted))
		for i, entry := range sorted {
			elems[i] = entry[0]
		}
		p.writeSeq(b, "{", "}", elems)
	case *Bag:
		p.writeSeq(b, "[", "]", x.elems)
	default:
		b.WriteString(v.String())
	}
}

func (p *rolePrinter) writeItems(b *strings.Builder, items []starlark.Tuple) {
	b.WriteByte('{')
	for i, item := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		p.write(b, item[0])
		b.WriteString(": ")
		p.write(b, item[1])
	}
	b.WriteByte('}')
}
