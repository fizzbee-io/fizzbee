package modelchecker

import (
	ast "fizz/proto"
	"testing"
)

// TestSimulationWarnings: a role with a temporal assertion gets the
// "not checked in simulation mode" warning; a role without one, or with only
// a top-level assertion, does not.
func TestSimulationWarnings(t *testing.T) {
	roleAssertion := &ast.Invariant{
		Name:              "Finishes",
		Block:             &ast.Block{},
		TemporalOperators: []string{"always", "eventually"},
	}
	cases := []struct {
		name string
		file *ast.File
		want int
	}{
		{"no roles", &ast.File{}, 0},
		{"role without assertions", &ast.File{Roles: []*ast.Role{{Name: "A"}}}, 0},
		{"top-level assertion only", &ast.File{Invariants: []*ast.Invariant{roleAssertion}}, 0},
		{"role assertion", &ast.File{Roles: []*ast.Role{{Name: "A", Invariants: []*ast.Invariant{roleAssertion}}}}, 1},
	}
	for _, c := range cases {
		got := simulationWarnings(c.file)
		if len(got) != c.want {
			t.Errorf("%s: got warnings %v, want %d", c.name, got, c.want)
		}
		if c.want == 1 && got[0] != RoleAssertionsSkippedWarning {
			t.Errorf("%s: got %q", c.name, got[0])
		}
	}
}
