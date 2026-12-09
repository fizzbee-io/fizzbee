package lib

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.starlark.net/starlark"
)

// TestRoleStringCycle: two roles that refer to each other (directly, or
// through a list) print without recursing forever. A role met again while it
// is still being printed is written as a short reference.
func TestRoleStringCycle(t *testing.T) {
	mkRole := func(id int64) *Role {
		return &Role{
			ID:     NewModelValue("A", id),
			Name:   "A",
			Params: FromStringDict(starlark.String("params"), starlark.StringDict{}),
			Fields: FromStringDict(starlark.String("fields"), starlark.StringDict{}),
		}
	}
	a, b := mkRole(0), mkRole(1)
	require.NoError(t, a.Fields.SetField("peer", b))
	require.NoError(t, b.Fields.SetField("peers", starlark.NewList([]starlark.Value{a})))

	assert.Equal(t, "role A#0 (fields(peer = role A#1 (fields(peers = [role A#0]))))", a.String())
	assert.Equal(t, "fields(peer = role A#1 (fields(peers = [role A#0])))", a.FieldsString())

	// A self reference.
	require.NoError(t, a.Fields.SetField("self", a))
	assert.Contains(t, a.String(), "self = role A#0)")

	// The guard is released afterwards: printing b now starts from b.
	assert.Equal(t, "role A#1 (fields(peers = [role A#0 (fields(peer = role A#1, self = role A#0))]))", b.String())
	assert.Empty(t, rolesBeingPrinted)
}
