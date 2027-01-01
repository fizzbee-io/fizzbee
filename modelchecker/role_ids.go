package modelchecker

import (
	"strconv"
	"strings"

	"github.com/fizzbee-io/fizzbee/lib"
	"go.starlark.net/starlark"
)

// Role ids are allocated per state: a new role gets the lowest number its
// role name doesn't use in the state (see lib.RoleIdsInUseFunc). A number
// counts as used while anything in the state refers to it: a live role, an
// id stored as a value (a role's __id__), or a channel message addressed to
// the role. Roles nothing refers to are left out of the state hash
// (writeReachableRoles).

// visitStateRoots walks what the state holds apart from its role list: the
// state variables, every thread's frames and the pending channel messages.
// Values an action returned aren't state, so a role only a return holds is
// deleted at that step. These are the roots a clone copies from
// (CloneWithRefs).
func (p *Process) visitStateRoots(visitor StateVisitor) {
	p.visitStateRootsFrom(visitor, make(map[starlark.Value]bool))
}

// visitStateRootsFrom is visitStateRoots sharing visited with the caller.
func (p *Process) visitStateRootsFrom(visitor StateVisitor, visited map[starlark.Value]bool) {
	visitStringDict(p.Heap.state, visitor, visited)
	visitFrame := func(frame *CallFrame) {
		if frame == nil {
			return
		}
		visitStringDict(frame.vars, visitor, visited)
		if frame.obj != nil {
			visitStarlarkValue(frame.obj, visitor, visited)
		}
		visitScope(frame.scope, visitor, visited)
	}
	for _, thread := range p.Threads {
		if thread == nil {
			continue
		}
		for _, frame := range thread.Stack.RawArray() {
			visitFrame(frame)
		}
		if thread.SlotRole != nil {
			// A branch holds its run's slot on this role.
			visitStarlarkValue(thread.SlotRole, visitor, visited)
		}
	}
	for _, messages := range p.ChannelMessages {
		for _, msg := range messages {
			if msg == nil {
				continue
			}
			visitStringDict(msg.params, visitor, visited)
			visitFrame(msg.frame)
		}
	}
}

// roleIdsVisitor collects the ids of one role name that the state refers to
// as values.
type roleIdsVisitor struct {
	name string
	ids  map[int64]bool
}

func (v *roleIdsVisitor) VisitSymmetricValue(sv *lib.SymmetricValue) {
	if sv.GetPrefix() == v.name {
		v.ids[sv.GetId()] = true
	}
}

func (v *roleIdsVisitor) VisitModelValue(mv *lib.ModelValue) {
	if mv.GetPrefix() == v.name {
		v.ids[mv.GetId()] = true
	}
}

func (v *roleIdsVisitor) VisitRole(r *lib.Role) {
	if r.Name == v.name {
		v.ids[r.GetRef()] = true
	}
}

// roleIdsInUse returns the ids of role name that the state refers to: those
// of reachable roles, ids stored as values, and receivers of pending
// channel messages. The caller adds the ids of the role list.
func (p *Process) roleIdsInUse(name string) map[int64]bool {
	v := &roleIdsVisitor{name: name, ids: make(map[int64]bool)}
	p.visitStateRoots(v)
	prefix := name + "#"
	for _, messages := range p.ChannelMessages {
		for _, msg := range messages {
			if msg == nil || !strings.HasPrefix(msg.receiver, prefix) {
				continue
			}
			if id, err := strconv.ParseInt(msg.receiver[len(prefix):], 10, 64); err == nil {
				v.ids[id] = true
			}
		}
	}
	return v.ids
}

// allRolesVisitor collects every role the state reaches.
type allRolesVisitor struct{ roles map[*lib.Role]bool }

func (v *allRolesVisitor) VisitSymmetricValue(*lib.SymmetricValue) {}
func (v *allRolesVisitor) VisitRole(r *lib.Role)                   { v.roles[r] = true }

// pruneDeadRoles drops the roles nothing in the state refers to from the
// role list. It runs at the states between steps; inside a step, deleted
// roles stay listed so their ids aren't reused (rolesForFork).
func (p *Process) pruneDeadRoles() {
	if len(p.Roles) == 0 {
		return
	}
	v := &allRolesVisitor{roles: map[*lib.Role]bool{}}
	p.visitStateRoots(v)
	kept := p.Roles[:0:0]
	for _, r := range p.Roles {
		if r != nil && v.roles[r] {
			kept = append(kept, r)
		}
	}
	if len(kept) != len(p.Roles) {
		p.Roles = kept
		p.CachedHashCode = ""
	}
}
