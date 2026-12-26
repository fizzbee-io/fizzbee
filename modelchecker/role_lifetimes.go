package modelchecker

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/fizzbee-io/fizzbee/lib"
)

// Role lifetimes. A plain role instance is born on the link where it becomes
// reachable from the state roots (visitStateRoots), and dies on the link
// where it stops being reachable. A role held only by a running action's
// locals or receiver is still reachable, so it dies when that action no
// longer holds it. Ids are not reused within a link (rolesForFork), so an
// instance is its (name, id) on both ends of a link.
//
// Symmetric roles are not tracked: their ids are permuted between states.

// roleSlot is a plain role instance's identity within one link.
type roleSlot struct {
	name string
	id   int64
}

func slotOf(r *lib.Role) roleSlot { return roleSlot{r.Name, r.GetRef()} }

// reachablePlainRoles returns the plain roles the state reaches, by slot.
func reachablePlainRoles(p *Process) map[roleSlot]*lib.Role {
	v := &allRolesVisitor{roles: map[*lib.Role]bool{}}
	p.visitStateRoots(v)
	out := make(map[roleSlot]*lib.Role, len(v.roles))
	for r := range v.roles {
		if !r.IsSymmetric() {
			out[slotOf(r)] = r
		}
	}
	return out
}

// roleLifetimes returns the plain role instances born and died on the link
// from parent to child, each sorted by name and id.
//
// A born instance is its object in child. A died instance is its frozen
// snapshot: the object child still lists (a role deleted during a step
// stays in the role list until the step ends), so its values include the
// changes made by the step that deleted it, and its fields reach the other
// values and roles as they were in child. Nothing in child refers to it,
// and stored states are not changed, so it stays as it was.
func roleLifetimes(parent, child *Process) (born, died []*lib.Role) {
	before := reachablePlainRoles(parent)
	after := reachablePlainRoles(child)
	for slot, r := range after {
		if before[slot] == nil {
			born = append(born, r)
		}
	}
	var listed map[roleSlot]*lib.Role
	for slot, r := range before {
		if after[slot] != nil {
			continue
		}
		if listed == nil {
			listed = make(map[roleSlot]*lib.Role, len(child.Roles))
			for _, l := range child.Roles {
				if l != nil && !l.IsSymmetric() {
					listed[slotOf(l)] = l
				}
			}
		}
		l := listed[slot]
		if l == nil {
			// rolesForFork keeps every plain role listed until the step
			// ends, so this is a bug. Its values in parent would be a wrong
			// snapshot.
			panic(fmt.Sprintf("role %s died on a link but is not listed in its end state", r.RefStringShort()))
		}
		died = append(died, l)
	}
	bySlot := func(a, b *lib.Role) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.GetRef(), b.GetRef()))
	}
	slices.SortFunc(born, bySlot)
	slices.SortFunc(died, bySlot)
	return born, died
}
