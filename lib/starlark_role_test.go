package lib

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

func mkPrintRole(id int64) *Role {
	return &Role{
		ID:     NewModelValue("A", id),
		Name:   "A",
		Params: FromStringDict(starlark.String("params"), starlark.StringDict{}),
		Fields: FromStringDict(starlark.String("fields"), starlark.StringDict{}),
	}
}

// TestRoleStringCycle: a role prints as its reference, and its fields one
// level deep, so roles that refer to each other or to themselves, directly
// or through any value that holds them, print without recursing.
func TestRoleStringCycle(t *testing.T) {
	a, b := mkPrintRole(0), mkPrintRole(1)
	require.NoError(t, a.Fields.SetField("peer", b))
	require.NoError(t, b.Fields.SetField("peer", a))
	require.NoError(t, a.Fields.SetField("self", a))

	items := starlark.NewList(nil)
	require.NoError(t, items.Append(items))
	require.NoError(t, items.Append(a))
	d := starlark.NewDict(1)
	require.NoError(t, d.SetKey(starlark.String("me"), a))
	gm := NewGenericMap()
	require.NoError(t, gm.SetKey(starlark.MakeInt(1), a))
	gs := NewGenericSet()
	require.NoError(t, gs.Insert(a))
	holders := []starlark.Value{
		items, d, starlark.Tuple{a}, starlark.NewSet(0), gm, gs, NewBag([]starlark.Value{a}),
		FromStringDict(starlark.String("record"), starlark.StringDict{"r": a}),
		starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{"owner": a}),
		NewRoleStub(a, &Channel{Id: 3}),
	}
	for _, h := range holders {
		require.NoError(t, b.Fields.SetField("h", h))
		require.NoError(t, a.Fields.SetField("h", h))
		_ = h.String()
		_ = a.Fields.String()
		_ = b.Fields.String()
	}

	assert.Equal(t, "role A#0", a.String())
	assert.Equal(t, `fields(h = RoleStub(role=A#0, channel=channel#3, rolevalue=role A#0), peer = role A#1, self = role A#0)`, a.Fields.String())
	assert.Equal(t, `[[...], role A#0]`, items.String())
	assert.Equal(t, `{"me": role A#0}`, d.String())
	assert.Equal(t, `struct(owner = role A#0)`, holders[8].String())
}
