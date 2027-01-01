package modelchecker

import (
	ast "fizz/proto"
	"github.com/stretchr/testify/assert"
	"go.starlark.net/starlark"
	"testing"
)

func TestCheckInvariants(t *testing.T) {
	t.Run("alwaysTrue", func(t *testing.T) {
		file0 := &ast.File{
			Invariants: []*ast.Invariant{
				&ast.Invariant{Always: true, PyExpr: "True"},
			},
		}

		process := NewProcess("example", []*ast.File{file0}, nil)

		failed := CheckInvariants(process)
		assert.Len(t, failed[0], 0)
	})
	t.Run("alwaysFalse", func(t *testing.T) {
		file0 := &ast.File{
			Invariants: []*ast.Invariant{
				&ast.Invariant{Always: true, PyExpr: "False"},
			},
		}

		process := NewProcess("example", []*ast.File{file0}, nil)

		failed := CheckInvariants(process)
		assert.Len(t, failed[0], 1)
		assert.Equal(t, 0, failed[0][0])
	})
	t.Run("multipleSimple", func(t *testing.T) {
		file0 := &ast.File{
			Invariants: []*ast.Invariant{
				&ast.Invariant{Always: true, PyExpr: "True"},
				&ast.Invariant{Always: true, PyExpr: "False"},
			},
		}

		process := NewProcess("example", []*ast.File{file0}, nil)

		failed := CheckInvariants(process)
		assert.Len(t, failed[0], 1)
		assert.Equal(t, 1, failed[0][0])
	})
	t.Run("expr", func(t *testing.T) {
		file0 := &ast.File{
			Invariants: []*ast.Invariant{
				&ast.Invariant{Always: true, PyExpr: "x > 2"},
				&ast.Invariant{Always: true, PyExpr: "x < 2"},
			},
		}

		process := NewProcess("example", []*ast.File{file0}, nil)
		process.Heap.state["x"] = starlark.MakeInt(1)
		failed := CheckInvariants(process)
		assert.Len(t, failed[0], 1)
		assert.Equal(t, 0, failed[0][0])
	})

}

func TestRejectRoleInvariants(t *testing.T) {
	roleAssertion := func(name string, line int32) *ast.Invariant {
		return &ast.Invariant{
			Name:              name,
			TemporalOperators: []string{"always"},
			SourceInfo:        &ast.SourceInfo{Start: &ast.Position{Line: line}},
		}
	}
	t.Run("topLevelOnly", func(t *testing.T) {
		file := &ast.File{
			Invariants: []*ast.Invariant{roleAssertion("Safe", 3)},
			Roles:      []*ast.Role{{Name: "Server"}},
		}
		assert.Nil(t, RejectRoleInvariants(file))
	})
	t.Run("roleAssertion", func(t *testing.T) {
		file := &ast.File{
			Roles: []*ast.Role{{Name: "Server", Invariants: []*ast.Invariant{roleAssertion("ValuePositive", 5)}}},
		}
		err := RejectRoleInvariants(file)
		assert.NotNil(t, err)
		assert.Contains(t, err.Error(), "assertion 'ValuePositive' in role 'Server' (line 5)")
		assert.Contains(t, err.Error(), "issues/179")
	})
	t.Run("listsEveryOffender", func(t *testing.T) {
		file := &ast.File{
			Roles: []*ast.Role{
				{Name: "Server", Invariants: []*ast.Invariant{roleAssertion("A", 5), roleAssertion("B", 8)}},
				{Name: "Client", Invariants: []*ast.Invariant{roleAssertion("C", 12)}},
			},
		}
		err := RejectRoleInvariants(file)
		assert.NotNil(t, err)
		assert.Contains(t, err.Error(), "assertion 'A' in role 'Server' (line 5)")
		assert.Contains(t, err.Error(), "assertion 'B' in role 'Server' (line 8)")
		assert.Contains(t, err.Error(), "assertion 'C' in role 'Client' (line 12)")
	})
	t.Run("temporalAssertionsAccepted", func(t *testing.T) {
		// Checked per instance (role_assertions.go), so not rejected.
		file := &ast.File{
			Roles: []*ast.Role{{Name: "Server", Invariants: []*ast.Invariant{
				{Name: "Formula", Formula: &ast.Formula{}, Block: &ast.Block{}},
				{Name: "Prefixed", TemporalOperators: []string{"always", "eventually"}, Block: &ast.Block{}},
			}}},
		}
		assert.Nil(t, RejectRoleInvariants(file))
	})
	t.Run("deprecatedTemporalInvariantsBlock", func(t *testing.T) {
		// No body to run on an instance, so still rejected.
		file := &ast.File{
			Roles: []*ast.Role{{Name: "Server", Invariants: []*ast.Invariant{
				{Always: true, Eventually: true, PyExpr: "self.value >= 0", SourceInfo: &ast.SourceInfo{Start: &ast.Position{Line: 7}}},
			}}},
		}
		assert.NotNil(t, RejectRoleInvariants(file))
	})
	t.Run("deprecatedInvariantsBlock", func(t *testing.T) {
		file := &ast.File{
			Roles: []*ast.Role{{Name: "Server", Invariants: []*ast.Invariant{
				{Always: true, PyExpr: "self.value >= 0", SourceInfo: &ast.SourceInfo{Start: &ast.Position{Line: 7}}},
			}}},
		}
		err := RejectRoleInvariants(file)
		assert.NotNil(t, err)
		assert.Contains(t, err.Error(), "unnamed assertion in role 'Server' (line 7)")
	})
}

func TestRejectReturnsInAssertions(t *testing.T) {
	assertion := func(name, expr string) *ast.Invariant {
		return &ast.Invariant{
			Name:              name,
			TemporalOperators: []string{"always"},
			PyExpr:            expr,
			SourceInfo:        &ast.SourceInfo{Start: &ast.Position{Line: 4}},
		}
	}
	file := &ast.File{Invariants: []*ast.Invariant{assertion("Ok", "x < 3")}}
	assert.Nil(t, RejectReturnsInAssertions(file))

	// A longer name that only contains it is fine.
	file.Invariants = append(file.Invariants, assertion("Other", "my__returns__x == 1"))
	assert.Nil(t, RejectReturnsInAssertions(file))

	file.Invariants = append(file.Invariants, assertion("Top", "'A' not in __returns__"))
	file.Roles = []*ast.Role{{Name: "Server", Invariants: []*ast.Invariant{assertion("InRole", "__returns__ == {}")}}}
	err := RejectReturnsInAssertions(file)
	if !assert.Error(t, err) {
		return
	}
	assert.Contains(t, err.Error(), "assertion 'Top' (line 4)")
	assert.Contains(t, err.Error(), "assertion 'InRole' in role 'Server' (line 4)")
	assert.NotContains(t, err.Error(), "'Ok'")
	assert.NotContains(t, err.Error(), "'Other'")
}

func TestAssertionFailureMessage(t *testing.T) {
	assertion := func(name, kind, expr string) *ast.Invariant {
		return &ast.Invariant{
			Name: name, TemporalOperators: []string{kind},
			Block: &ast.Block{Flow: ast.Flow_FLOW_ATOMIC, Stmts: []*ast.Statement{
				{ReturnStmt: &ast.ReturnStmt{PyExpr: expr, Expr: &ast.Expr{PyExpr: expr}}},
			}},
		}
	}
	file := &ast.File{Invariants: []*ast.Invariant{
		assertion("Nonnegative", "always", `(x >= 0, "negative")`),
		assertion("Empty", "always", `(x == 0, "x is " + str(x))`),
		assertion("Unchanged", "transition", `(before.x == after.x, "was " + str(before.x))`),
		assertion("Plain", "always", "False"),
		assertion("Reach", "exists", `(x == 0, "not reached yet")`),
	}}
	before := NewProcess("yield", []*ast.File{file}, nil)
	before.Heap.state["x"] = starlark.MakeInt(0)
	after := before.CloneForAssert(nil, 0)
	after.Heap.state["x"] = starlark.MakeInt(1)

	assert.Equal(t, []int{1, 3}, CheckInvariants(after)[0])
	assert.Equal(t, []int{2}, CheckTransitionInvariants(after)[0])
	assert.Empty(t, after.AssertionMessage(0))
	assert.Equal(t, "x is 1", after.AssertionMessage(1))
	assert.Equal(t, "was 0", after.AssertionMessage(2))
	assert.Empty(t, after.AssertionMessage(3))
	assert.False(t, after.Witness[0][4])
	assert.Empty(t, after.AssertionMessage(4))
	assert.Empty(t, after.CloneForAssert(nil, 0).AssertionMessage(1))

	after.Heap.state["x"] = starlark.MakeInt(0)
	assert.Equal(t, []int{3}, CheckInvariants(after)[0])
	assert.True(t, after.Witness[0][4])
	assert.Empty(t, after.AssertionMessage(1))
}
