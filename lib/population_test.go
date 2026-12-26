package lib

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.starlark.net/starlark"
)

func TestPopulationRemove(t *testing.T) {
	role := func(id int64, copies *CardinalityCounter) *Role {
		return &Role{ID: NewModelValue("P#", id), Name: "P", Copies: copies}
	}
	remove := func(p *Population, x starlark.Value) error {
		m, err := p.Attr("remove")
		require.NoError(t, err)
		_, err = starlark.Call(&starlark.Thread{}, m, starlark.Tuple{x}, nil)
		return err
	}
	has := func(p *Population, x starlark.Value) bool {
		ok, err := p.Has(x)
		require.NoError(t, err)
		return ok
	}
	one, many := NewCardinalityCounter(1), NewCardinalityCounter(2)

	// A ONE member split off a MANY group is removed; the group stays.
	group, picked := role(0, many), role(1, one)
	p := NewPopulation([]starlark.Value{group, picked})
	require.NoError(t, remove(p, picked))
	assert.False(t, has(p, picked))
	assert.True(t, has(p, group))

	// Removing it again: it is no longer a member.
	assert.ErrorContains(t, remove(p, picked), "is not in the population")

	// A MANY group is refused and left in place.
	assert.ErrorContains(t, remove(p, group), "stands for MANY members")
	assert.True(t, has(p, group))

	// A member of another population is refused.
	stranger := role(5, one)
	other := NewPopulation([]starlark.Value{stranger})
	assert.ErrorContains(t, remove(p, stranger), "is not in the population")
	assert.True(t, has(other, stranger))

	// An ordinary role (no copies) is removed.
	plain := role(7, nil)
	p = NewPopulation([]starlark.Value{plain})
	require.NoError(t, remove(p, plain))
	assert.False(t, bool(p.Truth()))

	// Only roles can be removed.
	assert.ErrorContains(t, remove(p, starlark.MakeInt(1)), "argument must be a role")
}
