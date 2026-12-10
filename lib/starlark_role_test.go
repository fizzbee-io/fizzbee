package lib

import (
	"sync"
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

// TestRoleStringCycle: two roles that refer to each other (directly, or
// through a list) print without recursing forever. A role met again while it
// is still being printed is written as a short reference.
func TestRoleStringCycle(t *testing.T) {
	a, b := mkPrintRole(0), mkPrintRole(1)
	require.NoError(t, a.Fields.SetField("peer", b))
	require.NoError(t, b.Fields.SetField("peers", starlark.NewList([]starlark.Value{a})))

	assert.Equal(t, "role A#0 (fields(peer = role A#1 (fields(peers = [role A#0]))))", a.String())
	assert.Equal(t, "fields(peer = role A#1 (fields(peers = [role A#0])))", a.FieldsString())

	// A self reference.
	require.NoError(t, a.Fields.SetField("self", a))
	assert.Contains(t, a.String(), "self = role A#0)")

	// Each print starts from its own root.
	assert.Equal(t, "role A#1 (fields(peers = [role A#0 (fields(peer = role A#1, self = role A#0))]))", b.String())
}

// TestRoleStringCycleContainers: cycles through every container the printer
// walks (dict, tuple, record, genericmap, genericset, bag, the immutable
// struct and a channel stub) terminate.
func TestRoleStringCycleContainers(t *testing.T) {
	a := mkPrintRole(0)
	d := starlark.NewDict(1)
	require.NoError(t, d.SetKey(starlark.String("me"), a))
	gm := NewGenericMap()
	require.NoError(t, gm.SetKey(starlark.MakeInt(1), a))
	gs := NewGenericSet()
	require.NoError(t, gs.Insert(a))
	containers := map[string]starlark.Value{
		"dict":       d,
		"tuple":      starlark.Tuple{a},
		"record":     FromStringDict(starlark.String("record"), starlark.StringDict{"r": a}),
		"genericmap": gm,
		"genericset": gs,
		"bag":        NewBag([]starlark.Value{a}),
		"struct":     starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{"owner": a}),
		"stub":       NewRoleStub(a, &Channel{Id: 3}),
	}
	want := map[string]string{
		"dict":       `{"me": role A#0}`,
		"tuple":      `(role A#0,)`,
		"record":     `record(r = role A#0)`,
		"genericmap": `{1: role A#0}`,
		"genericset": `{role A#0}`,
		"bag":        `[role A#0]`,
		"struct":     `struct(owner = role A#0)`,
		"stub":       `RoleStub(role=A#0, channel=channel#3, rolevalue=role A#0)`,
	}
	for name, c := range containers {
		require.NoError(t, a.Fields.SetField("c", c))
		assert.Equal(t, "role A#0 (fields(c = "+want[name]+"))", a.String(), name)
	}
}

// TestRolePrinterMatchesString: for values without roles, the printer's
// output is the value's own String, so adding the cycle guard changed no
// existing output.
func TestRolePrinterMatchesString(t *testing.T) {
	d := starlark.NewDict(2)
	require.NoError(t, d.SetKey(starlark.String("b"), starlark.MakeInt(2)))
	require.NoError(t, d.SetKey(starlark.String("a"), starlark.Tuple{starlark.String("x\n")}))
	set := starlark.NewSet(2)
	require.NoError(t, set.Insert(starlark.MakeInt(3)))
	require.NoError(t, set.Insert(starlark.MakeInt(1)))
	gm := NewGenericMap()
	require.NoError(t, gm.SetKey(starlark.String("k"), starlark.NewList([]starlark.Value{starlark.None})))
	gs := NewGenericSet()
	require.NoError(t, gs.Insert(starlark.MakeInt(2)))
	require.NoError(t, gs.Insert(starlark.MakeInt(1)))
	values := []starlark.Value{
		starlark.None, starlark.True, starlark.MakeInt(7), starlark.Float(1.5), starlark.String(`q"uote`),
		starlark.NewList([]starlark.Value{starlark.MakeInt(1), starlark.String("s")}),
		starlark.Tuple{}, starlark.Tuple{starlark.MakeInt(1)}, starlark.Tuple{starlark.MakeInt(1), starlark.MakeInt(2)},
		d, set, gm, gs, NewBag([]starlark.Value{starlark.MakeInt(1), starlark.MakeInt(1)}),
		FromStringDict(starlark.String("rec"), starlark.StringDict{"x": d, "y": starlark.None}),
		FromStringDict(starlark.None, starlark.StringDict{"x": starlark.MakeInt(1)}),
		starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{"b": d, "a": starlark.None}),
		starlarkstruct.FromStringDict(starlark.String("point"), starlark.StringDict{"x": starlark.MakeInt(1)}),
	}
	// Lists and dicts that hold themselves.
	selfList := starlark.NewList(nil)
	require.NoError(t, selfList.Append(starlark.MakeInt(1)))
	require.NoError(t, selfList.Append(selfList))
	selfDict := starlark.NewDict(1)
	require.NoError(t, selfDict.SetKey(starlark.String("me"), selfDict))
	values = append(values, selfList, selfDict, starlark.NewList([]starlark.Value{selfList, selfDict}))
	for _, v := range values {
		assert.Equal(t, v.String(), newRolePrinter().String(v), v.Type())
	}
}

// TestRoleStringSelfContainingList: a role holding a list that holds both
// itself and the role prints without recursing forever.
func TestRoleStringSelfContainingList(t *testing.T) {
	a := mkPrintRole(0)
	items := starlark.NewList(nil)
	require.NoError(t, items.Append(items))
	require.NoError(t, items.Append(a))
	d := starlark.NewDict(1)
	require.NoError(t, d.SetKey(starlark.String("me"), d))
	require.NoError(t, a.Fields.SetField("items", items))
	require.NoError(t, a.Fields.SetField("d", d))
	assert.Equal(t, `role A#0 (fields(d = {"me": {...}}, items = [[...], role A#0]))`, a.String())
}

// TestRoleStringConcurrent: prints of the same roles on several goroutines
// don't affect each other; each expands its own root in full.
func TestRoleStringConcurrent(t *testing.T) {
	a, b := mkPrintRole(0), mkPrintRole(1)
	require.NoError(t, a.Fields.SetField("peer", b))
	require.NoError(t, b.Fields.SetField("peer", a))
	wantA := "role A#0 (fields(peer = role A#1 (fields(peer = role A#0))))"
	wantB := "role A#1 (fields(peer = role A#0 (fields(peer = role A#1))))"
	var wg sync.WaitGroup
	errs := make(chan string, 400)
	for i := 0; i < 200; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if s := a.String(); s != wantA {
				errs <- s
			}
		}()
		go func() {
			defer wg.Done()
			if s := b.String(); s != wantB {
				errs <- s
			}
		}()
	}
	wg.Wait()
	close(errs)
	for s := range errs {
		t.Errorf("unexpected print: %s", s)
	}
}
