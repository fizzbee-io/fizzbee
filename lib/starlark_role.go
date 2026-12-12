package lib

import (
	ast "fizz/proto"
	"fmt"
	"strconv"
	"strings"

	"go.starlark.net/starlark"
)

var (
	roleMethods = map[string]*starlark.Builtin{
		//"clear": starlark.NewBuiltin("clear", dict_clear),
	}
)

// GlobalRefsSnapshot captures the package-level allocation counters that
// action execution mutates as a side effect (channel ids).
// Speculative execution that will be discarded (e.g. the next_states()
// assertion probe) must snapshot before executing and restore after, so the
// discarded runs don't shift the ref numbering of subsequent real
// exploration.
type GlobalRefsSnapshot struct {
	nextChannelId int
}

func SnapshotGlobalRefs() GlobalRefsSnapshot {
	return GlobalRefsSnapshot{nextChannelId: nextChannelId}
}

func RestoreGlobalRefs(s GlobalRefsSnapshot) {
	nextChannelId = s.nextChannelId
}

type Role struct {
	ID          starlark.Value // Can be *ModelValue or *SymmetricValue
	Name        string
	Symmetric   bool
	Params      *Struct
	Fields      *Struct
	Methods     map[string]*starlark.Function
	RoleMethods map[string]*starlark.Builtin
	InitValues  *Struct

	// Deleted is what self.__deleted__ reads. Only the private copy of a
	// deleted instance's snapshot, made to evaluate a role assertion after
	// the deletion, sets it. A role in the state never has it set.
	Deleted bool

	// Copies is set on an instance of a role created with
	// cardinality.many: it stands for ONE or MANY identical members. Nil
	// for an ordinary instance. Like Thread.Copies, the counter is
	// immutable and shared between clones.
	Copies *CardinalityCounter

	// Ref field is removed. Use GetRef() to retrieve the integer ID from the ID field.
}

func (r *Role) AddMethod(name string, val starlark.Value) error {
	if val.Type() != "function" {
		return fmt.Errorf("value must be a function. got %s", val.Type())
	}
	r.Methods[name] = val.(*starlark.Function)
	return nil
}

func AddSelfParamBuiltin(role *Role, val *starlark.Function) func(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return func(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		newArgs := make([]starlark.Value, 0, len(args)+1)
		newArgs = append(newArgs, role)
		newArgs = append(newArgs, args...)
		return val.CallInternal(thread, newArgs, kwargs)
	}
}

func (r *Role) SetField(name string, val starlark.Value) error {
	// If name is found in Params or BuiltinAttrNames, then fail
	// Otherwise call Fields.SetField
	if name == "__deleted__" {
		return fmt.Errorf("cannot set reserved field __deleted__ on role %s", r.Name)
	}
	if _, err := r.Params.Attr(name); err == nil {
		return fmt.Errorf("cannot set immutable field %s on role %s", name, r.Name)
	} else if _, ok := err.(starlark.NoSuchAttrError); !ok {
		return err
	} else if v, _ := BuiltinAttr(r, name, roleMethods); v != nil {
		return fmt.Errorf("cannot override builtins %s on role %s", name, r.Name)
	}
	return r.Fields.SetField(name, val)
}

func (r *Role) Attr(name string) (starlark.Value, error) {
	if name == "__id__" {
		return r.GetId(), nil
	}
	if name == "__deleted__" {
		return starlark.Bool(r.Deleted), nil
	}
	if v, err := r.Fields.Attr(name); err == nil {
		return v, nil
	} else if _, ok := err.(starlark.NoSuchAttrError); !ok {
		return v, err
	} else if v, err := r.Params.Attr(name); err == nil {
		return v, nil
	} else if _, ok := err.(starlark.NoSuchAttrError); !ok {
		return v, err
	} else if v, ok := r.Methods[name]; ok {
		return starlark.NewBuiltin(name, AddSelfParamBuiltin(r, v)), nil
	}
	return BuiltinAttr(r, name, r.RoleMethods)
}

func (r *Role) GetId() starlark.Value {
	return r.ID
}

// GetRef returns the integer reference ID from the underlying ID object
func (r *Role) GetRef() int64 {
	if sv, ok := r.ID.(*SymmetricValue); ok {
		return sv.GetId()
	}
	if mv, ok := r.ID.(*ModelValue); ok {
		return mv.id
	}
	return -1
}

func (r *Role) AttrNames() []string {
	return BuiltinAttrNames(r.RoleMethods)
}

// String is the role's reference, "role A#0". A role inside another value
// (a field, a list, a message) prints as its reference only, as in the JSON
// export, and never expands its fields: roles can refer to each other
// (a.peer = b; b.peer = a), and expanding them recursed forever. The trace
// and the dot file print each role's fields once, on its own line
// (role.Fields.String()), so they are one level deep.
func (r *Role) String() string {
	if r.Copies != nil {
		// A MANY role (cardinality.many) shows its copies count, as on its
		// own line in the trace.
		return r.RefString() + " ×" + r.Copies.String()
	}
	return r.RefString()
}

func (r *Role) MarshalJSON() ([]byte, error) {
	b := strings.Builder{}
	b.WriteString("{\"name\": ")
	WriteJSONString(&b, r.Name)
	b.WriteString(",\"ref\": ")
	b.WriteString(strconv.FormatInt(r.GetRef(), 10))
	b.WriteString(",\"ref_string\": ")
	WriteJSONString(&b, r.RefStringShort())
	if r.Copies != nil {
		b.WriteString(",\"copies\": ")
		WriteJSONString(&b, r.Copies.String())
	}
	b.WriteString(",\"params\": ")
	params, err := r.Params.MarshalJSON()
	if err != nil {
		return nil, err
	}
	b.Write(params)
	b.WriteString(",")
	b.WriteString("\"fields\": ")
	fields, err := r.Fields.MarshalJSON()
	if err != nil {
		return nil, err
	}
	b.Write(fields)
	b.WriteString("}")
	s := b.String()
	return []byte(s), nil
}

func (r *Role) RefString() string {
	return GenerateRefString(r.Name, r.GetRef())
}

func GenerateRefString(name string, ref int64) string {
	return fmt.Sprintf("role %s#%d", name, ref)
}

func (r *Role) RefStringShort() string {
	return fmt.Sprintf("%s#%d", r.Name, r.GetRef())
}

func (r *Role) Type() string {
	return "role"
}

func (r *Role) Freeze() {

}

func (r *Role) Truth() starlark.Bool {
	return true
}

func (r *Role) Hash() (uint32, error) {
	hash, _ := starlark.String(r.Name).Hash()
	return hash + uint32(r.GetRef()), nil
}

func (r *Role) IsSymmetric() bool {
	return r.Symmetric
}

var _ starlark.HasAttrs = (*Role)(nil)
var _ starlark.HasSetField = (*Role)(nil)
var _ starlark.Value = (*Role)(nil)

func CreateRoleBuiltin(astRole *ast.Role, symmetric bool, roles *[]*Role) *starlark.Builtin {
	name := astRole.Name
	return starlark.NewBuiltin(name, func(t *starlark.Thread, b *starlark.Builtin,
		args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		return newRole(t, astRole, symmetric, roles, kwargs)
	})
}

// CreateRoleBuiltinFromThread is CreateRoleBuiltin for an environment
// shared by every process: the role list to append to is the thread local
// RolesKey, set by the evaluator for the running process.
func CreateRoleBuiltinFromThread(astRole *ast.Role, symmetric bool) *starlark.Builtin {
	name := astRole.Name
	return starlark.NewBuiltin(name, func(t *starlark.Thread, b *starlark.Builtin,
		args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		roles, ok := t.Local(RolesKey).(*[]*Role)
		if !ok || roles == nil {
			return nil, fmt.Errorf("%s: role constructor called outside a process", name)
		}
		return newRole(t, astRole, symmetric, roles, kwargs)
	})
}

// FizzFuncBuiltin returns a builtin for a top-level fizz func that runs it
// through the thread's FizzCallKey, so one builtin serves every process.
func FizzFuncBuiltin(name string) *starlark.Builtin {
	return starlark.NewBuiltin(name, fizz_func_always_error)
}

// RoleIdsInUseFunc returns the ids of role name that the running process's
// state refers to (reachable roles, ids stored as values, channel message
// receivers). It returns a new map the caller may change.
type RoleIdsInUseFunc func(name string) map[int64]bool

// lowestUnusedRoleRef returns the lowest non-negative id that role name
// doesn't use in the running process: not in its role list and, when the
// thread's symmetry context can say, not referred to anywhere in its state.
// The id depends only on the state, not on what else the run has explored.
func lowestUnusedRoleRef(t *starlark.Thread, name string, roles []*Role) int64 {
	var used map[int64]bool
	if t != nil {
		if ctx, ok := t.Local(SymmetryContextKey).(*SymmetryContext); ok && ctx != nil && ctx.RoleIdsInUse != nil {
			used = ctx.RoleIdsInUse(name)
		}
	}
	return lowestRoleRefNotIn(name, roles, used)
}

// lowestRoleRefNotIn returns the lowest non-negative id of role name that
// is neither in used (which it may change) nor in roles.
func lowestRoleRefNotIn(name string, roles []*Role, used map[int64]bool) int64 {
	if used == nil {
		used = make(map[int64]bool, len(roles))
	}
	for _, r := range roles {
		if r != nil && r.Name == name {
			used[r.GetRef()] = true
		}
	}
	var id int64
	for used[id] {
		id++
	}
	return id
}

func newRole(t *starlark.Thread, astRole *ast.Role, symmetric bool, roles *[]*Role, kwargs []starlark.Tuple) (starlark.Value, error) {
	name := astRole.Name
	{
		params := FromKeywords(starlark.String("params"), kwargs)
		nextRef := lowestUnusedRoleRef(t, name, *roles)
		fields := FromStringDict(starlark.String("fields"), starlark.StringDict{})
		initValues := FromStringDict(starlark.String("init_values"), starlark.StringDict{})
		roleMethods := NewRoleMethodBuiltins(astRole)

		var id starlark.Value
		if symmetric {
			MarkSymmetryUsed()
			id = NewSymmetricValue(name, nextRef)
		} else {
			id = NewModelValue(name, nextRef)
		}

		r := &Role{ID: id, Name: name, Symmetric: symmetric, Params: params, Fields: fields, Methods: map[string]*starlark.Function{}, RoleMethods: roleMethods, InitValues: initValues}
		*roles = append(*roles, r)
		return r, nil
	}
}

// NewRoleMethodBuiltins returns the builtins that stand for a role's fizz
// functions, called through the thread's FizzCallKey.
func NewRoleMethodBuiltins(astRole *ast.Role) map[string]*starlark.Builtin {
	roleMethods := make(map[string]*starlark.Builtin, len(astRole.Functions))
	for _, function := range astRole.Functions {
		roleMethods[function.Name] = starlark.NewBuiltin(function.Name, fizz_func_always_error)
	}
	return roleMethods
}

// SetInitValue sets the init value of an ephemeral field. A role's init
// values are shared by its clones and, through the state codec, by every
// decoded role with equal ones, so they are never changed in place: this
// replaces the struct.
func (r *Role) SetInitValue(name string, v starlark.Value) {
	s := NewEmptyStruct(r.InitValues.constructor, len(r.InitValues.entries)+1)
	s.entries = append(s.entries, r.InitValues.entries...)
	if err := s.SetField(name, v); err != nil {
		// s is new and unfrozen, so SetField can't fail.
		panic(fmt.Sprintf("Role.SetInitValue(%s): %v", name, err))
	}
	r.InitValues = s
}

func fizz_func_always_error(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if call, ok := t.Local(FizzCallKey).(FizzCallFunc); ok && call != nil {
		recv, _ := b.Receiver().(*Role)
		return call(t, recv, b.Name(), args, kwargs)
	}

	return starlark.None, fmt.Errorf("%s: %v", b.Name(), "Currently, fizz functions can be called only in the following ways. \n See https://fizzbee.io/tutorials/limitations/#fizz-functions-can-be-called-only-in-a-limited-ways for more details and workaround.")
}

// CreateResolveRoleBuiltIn returns a builtin resolve_role, when called with a role's __id__ (GetId()), returns
// the Role object in the roles array with the given id.
func CreateResolveRoleBuiltIn(roles *[]*Role) *starlark.Builtin {
	return starlark.NewBuiltin("resolve_role", func(t *starlark.Thread, b *starlark.Builtin,
		args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		return resolveRole(roles, args)
	})
}

// CreateResolveRoleBuiltInFromThread is CreateResolveRoleBuiltIn over the
// role list in the thread local RolesKey.
func CreateResolveRoleBuiltInFromThread() *starlark.Builtin {
	return starlark.NewBuiltin("resolve_role", func(t *starlark.Thread, b *starlark.Builtin,
		args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		roles, ok := t.Local(RolesKey).(*[]*Role)
		if !ok || roles == nil {
			return nil, fmt.Errorf("resolve_role called outside a process")
		}
		return resolveRole(roles, args)
	})
}

func resolveRole(roles *[]*Role, args starlark.Tuple) (starlark.Value, error) {
	{
		if len(args) != 1 {
			return nil, fmt.Errorf("resolve_role expects exactly one argument")
		}
		idValue := args[0]
		if idValue.Type() != ModelValueType && idValue.Type() != SymmetricValueType {
			return nil, fmt.Errorf("resolve_role expects a ModelValue or SymmetricValue, got %s", idValue.Type())
		}
		for _, role := range *roles {
			if role.GetId().String() == idValue.String() {
				return role, nil
			}
		}
		return nil, fmt.Errorf("role with id %d not found", idValue)
	}
}

// SplitOff returns a new member split off a group: a ONE instance with a
// fresh ID and a copy of r's params and fields, made by clone, which must
// clone a struct the way the process clone does. The new role is added to
// roles. r keeps its own ID; the caller sets the count it keeps.
//
// The new ID is the lowest one the state doesn't use, as for any new role:
// used holds the IDs of r's role that the state refers to apart from its
// role list (nil for none), and SplitOff may change it. The ID depends only
// on the state, so replaying a trace gives the IDs the trace names.
func (r *Role) SplitOff(roles *[]*Role, used map[int64]bool, clone func(starlark.Value) (starlark.Value, error)) (*Role, error) {
	params, err := clone(r.Params)
	if err != nil {
		return nil, err
	}
	fields, err := clone(r.Fields)
	if err != nil {
		return nil, err
	}
	nextRef := lowestRoleRefNotIn(r.Name, *roles, used)
	var id starlark.Value
	if r.Symmetric {
		id = NewSymmetricValue(r.Name, nextRef)
	} else {
		id = NewModelValue(r.Name, nextRef)
	}
	n := &Role{ID: id, Name: r.Name, Symmetric: r.Symmetric, Params: params.(*Struct), Fields: fields.(*Struct),
		Methods: r.Methods, RoleMethods: r.RoleMethods, InitValues: r.InitValues, Copies: NewCardinalityCounter(1)}
	*roles = append(*roles, n)
	return n, nil
}
