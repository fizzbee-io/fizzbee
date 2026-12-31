package modelchecker

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	ast "fizz/proto"
	"github.com/fizzbee-io/fizzbee/lib"
	"github.com/stretchr/testify/require"
)

func lifetimeSpec(t *testing.T, spec string) *ast.File {
	t.Helper()
	base := "."
	if dir := os.Getenv("RUNFILES_DIR"); dir != "" {
		base = filepath.Join(dir, "_main", "modelchecker")
	}
	file, err := readAstFromFile(filepath.Join(base, "testdata", "role_lifetimes", spec+".json"))
	require.Nil(t, err)
	return file
}

// lifetimeLinks runs spec with role lifetimes recorded and returns every
// link of the graph, as "parent -Name-> child: born [...] died [...]",
// with each died role's fields.
func lifetimeLinks(t *testing.T, spec string, collapse bool) []string {
	t.Helper()
	file := lifetimeSpec(t, spec)
	noDeadlock := false
	stateConfig := &ast.StateSpaceOptions{
		Options:           &ast.Options{MaxActions: 10, MaxConcurrentActions: 1},
		DeadlockDetection: &noDeadlock,
	}
	p := NewProcessor([]*ast.File{file}, stateConfig, false, 0, "", "", false, nil, nil, "")
	p.recordRoleLifetimes = true
	p.SetExperimentalCollapseSteps(collapse)
	_, failed, err := p.Start()
	require.Nil(t, err)
	require.Nil(t, failed)

	names := map[*Node]string{}
	name := func(n *Node) string {
		if s, ok := names[n]; ok {
			return s
		}
		names[n] = fmt.Sprintf("n%d", len(names))
		return names[n]
	}
	roles := func(rs []*lib.Role, withFields bool) string {
		var out []string
		for _, r := range rs {
			s := r.RefStringShort()
			if withFields {
				s += r.Fields.String()
			}
			out = append(out, s)
		}
		return "[" + strings.Join(out, " ") + "]"
	}
	var links []string
	seen := map[*Node]bool{p.Init: true}
	queue := []*Node{p.Init}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, l := range n.Outbound {
			if len(l.Born)+len(l.Died) > 0 {
				links = append(links, fmt.Sprintf("%s -%s-> %s: born %s died %s",
					name(n), l.Name, name(l.Node), roles(l.Born, false), roles(l.Died, true)))
			}
			if !seen[l.Node] {
				seen[l.Node] = true
				queue = append(queue, l.Node)
			}
		}
	}
	sort.Strings(links)
	return links
}

func TestRoleLifetimesFailureTracePrints(t *testing.T) {
	file := lifetimeSpec(t, "MergedDeletion")
	assertion, err := parseAstFromString(`{"invariants":[
		{"name":"Finishes","temporalOperators":["always","eventually"],"block":{"flow":"FLOW_ATOMIC","stmts":[
			{"pyStmt":{"code":"print(self.status)"}},
			{"returnStmt":{"pyExpr":"self.status == 'done'","expr":{"pyExpr":"self.status == 'done'"}}}
		]}}
	]}`)
	require.NoError(t, err)
	file.Roles[0].Invariants = assertion.Invariants
	opts := &ast.StateSpaceOptions{Options: &ast.Options{MaxActions: 10, MaxConcurrentActions: 1}}
	p := NewProcessor([]*ast.File{file}, opts, false, 0, "", "", false, nil, nil, "")
	root, failed, err := p.Start()
	require.NoError(t, err)
	require.Nil(t, failed)
	nodes, _, _, _ := GetAllNodes(root, opts.Options.MaxActions)
	path, _, err := CheckRoleAssertions(root, nodes)
	require.NoError(t, err)
	require.NotEmpty(t, path)
	// FinishAndRemove and Kill reach the same state. Only the instance
	// deleted by Kill fails, even if a new runner later reuses its id.
	for _, step := range path {
		require.Equal(t, []string{"running"}, step.Node.Prints)
	}
}

// TestRoleLifetimesMergedDeletion: FinishAndRemove and Kill reach the same
// stored state, runner = None. Each link keeps its own snapshot of the
// deleted runner, with the deleting step's changes. Restart makes a new
// runner with the same id, born on its link.
func TestRoleLifetimesMergedDeletion(t *testing.T) {
	want := []string{
		`n0 -FinishAndRemove-> n1: born [] died [Runner#0fields(status = "done")]`,
		`n0 -Kill-> n1: born [] died [Runner#0fields(status = "running")]`,
		`n1 -Restart-> n0: born [Runner#0] died []`,
	}
	for _, collapse := range []bool{false, true} {
		require.Equal(t, want, lifetimeLinks(t, "MergedDeletion", collapse), "collapse=%v", collapse)
	}
}

// TestRoleLifetimesLocalOnly: Temp's runner, held only by a local, is born
// on the link into the choice and dies on the link out of it, after the
// change it made. With the choice collapsed into one link, it is neither
// born nor died. Hold's runner lives in a local across a yield, so it dies
// on the link where the action's thread ends.
func TestRoleLifetimesLocalOnly(t *testing.T) {
	require.Equal(t, []string{
		`n0 -Temp-> n1: born [Runner#0] died []`,
		`n1 -Any:c=1-> n2: born [] died [Runner#0fields(status = "seen")]`,
		`n1 -Any:c=2-> n3: born [] died [Runner#0fields(status = "seen")]`,
		`n2 -Hold-> n4: born [Runner#0] died []`,
		`n3 -Hold-> n5: born [Runner#0] died []`,
		`n6 -thread-0-> n7: born [] died [Runner#0fields(status = "held")]`,
	}, lifetimeLinks(t, "LocalOnly", false))
	require.Equal(t, []string{
		`n0 -Hold-> n1: born [Runner#0] died []`,
		`n2 -Hold-> n3: born [Runner#0] died []`,
		`n4 -thread-0-> n5: born [] died [Runner#0fields(status = "held")]`,
	}, lifetimeLinks(t, "LocalOnly", true))
}

// TestRoleLifetimesOffByDefault: nothing is recorded unless asked for.
func TestRoleLifetimesOffByDefault(t *testing.T) {
	base := "."
	if dir := os.Getenv("RUNFILES_DIR"); dir != "" {
		base = filepath.Join(dir, "_main", "modelchecker")
	}
	file, err := readAstFromFile(filepath.Join(base, "testdata", "role_lifetimes", "MergedDeletion.json"))
	require.Nil(t, err)
	p := NewProcessor([]*ast.File{file}, &ast.StateSpaceOptions{Options: &ast.Options{MaxActions: 10}}, false, 0, "", "", false, nil, nil, "")
	_, _, err = p.Start()
	require.Nil(t, err)
	for _, node := range p.visited {
		for _, l := range node.Outbound {
			require.Empty(t, l.Born)
			require.Empty(t, l.Died)
		}
	}
}
