package modelchecker

import (
	ast "fizz/proto"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/fizzbee-io/fizzbee/lib"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

type InvariantPosition struct {
	FileIndex      int
	InvariantIndex int
	// Note explains a counterexample, such as where a possibly fails, one
	// line per point. It is a string so positions stay comparable.
	Note string
	// Name names an assertion that isn't one of the file's, such as a role
	// assertion (Role.Name); InvariantIndex is -1 then.
	Name string
}

func NewInvariantPosition(fileIndex, invariantIndex int) *InvariantPosition {
	return &InvariantPosition{
		FileIndex:      fileIndex,
		InvariantIndex: invariantIndex,
	}
}

// RejectRoleInvariants returns an error when any role declares an assertion
// that isn't checked per instance. Only temporal role assertions are
// (role_assertions.go); any other would never run, and the spec would pass
// vacuously.
func RejectRoleInvariants(file *ast.File) error {
	offenders := make([]string, 0)
	for _, role := range file.GetRoles() {
		for _, invariant := range role.GetInvariants() {
			if isRoleTemporal(invariant) {
				// Temporal assertions in roles are checked per instance
				// (role_assertions.go).
				continue
			}
			name := "unnamed assertion"
			if invariant.GetName() != "" {
				name = fmt.Sprintf("assertion '%s'", invariant.GetName())
			}
			offenders = append(offenders, fmt.Sprintf("%s in role '%s' (line %d)",
				name, role.GetName(), invariant.GetSourceInfo().GetStart().GetLine()))
		}
	}
	if len(offenders) == 0 {
		return nil
	}
	return fmt.Errorf("only temporal assertions are supported inside roles, such as "+
		"always eventually, eventually always and leadsto: %s. "+
		"Declare safety assertions at the top level and loop over the role instances instead "+
		"(see https://github.com/fizzbee-io/fizzbee/issues/179)", strings.Join(offenders, ", "))
}

var returnsName = regexp.MustCompile(`\b__returns__\b`)

// RejectReturnsInAssertions refuses assertions that read __returns__. Since
// 2.0 the values an action returns aren't part of the state, so two paths
// that differ only in what they returned reach the same state, and an
// assertion on __returns__ would be checked on only one of them: a missed
// violation with no warning.
func RejectReturnsInAssertions(file *ast.File) error {
	offenders := make([]string, 0)
	check := func(inv *ast.Invariant, where string) {
		if !returnsName.MatchString(inv.String()) {
			return
		}
		name := "unnamed assertion"
		if inv.GetName() != "" {
			name = fmt.Sprintf("assertion '%s'", inv.GetName())
		}
		offenders = append(offenders, fmt.Sprintf("%s%s (line %d)", name, where, inv.GetSourceInfo().GetStart().GetLine()))
	}
	for _, inv := range file.GetInvariants() {
		check(inv, "")
	}
	for _, role := range file.GetRoles() {
		for _, inv := range role.GetInvariants() {
			check(inv, fmt.Sprintf(" in role '%s'", role.GetName()))
		}
	}
	if len(offenders) == 0 {
		return nil
	}
	return fmt.Errorf("__returns__ is no longer available in assertions: %s. "+
		"Action return values aren't part of the state since FizzBee 2.0, so an assertion on them "+
		"could miss violations. Store the value in a state variable and assert on that instead",
		strings.Join(offenders, ", "))
}

func CheckRefinement(process *Process, refinement *ast.Refinement, joinHashes JoinHashes) bool {
	if process.Parent == nil {
		return true
	}
	if process.Heap.CachedHashCode == process.Parent.Heap.CachedHashCode && process.Parent.Heap.CachedHashCode != "" {
		return true
	}
	fnName := ""
	for _, entry := range refinement.GetSpecs() {
		if entry.GetName() == "_" {
			fnName = entry.GetExpr().GetPyExpr()
			break
		}
	}
	fromState := ExecFunction(process.Parent.CloneForAssert(nil, 0), fnName).String()
	toState := ExecFunction(process.CloneForAssert(nil, 0), fnName).String()

	key := HashKey(fromState + "," + toState)

	if _, exists := joinHashes[key]; !exists {
		fmt.Println("Join hash not found for key:", key)
		return false
	}
	return true
}

func CheckTransitionInvariants(process *Process) map[int][]int {
	// before is where the step started: the nearest yield ancestor.
	before := process.Parent
	for before != nil && !before.IsYieldNode() && before.Parent != nil {
		before = before.Parent
	}
	if before == nil {
		return nil
	}
	if process.Heap.CachedHashCode == before.Heap.CachedHashCode && before.Heap.CachedHashCode != "" {
		return nil
	}
	defer lib.RestoreGlobalRefs(lib.SnapshotGlobalRefs())
	results := make(map[int][]int)
	for i, file := range process.Files {
		results[i] = make([]int, 0)
		for j, invariant := range file.Invariants {
			if invariant.Block != nil && slices.Contains(invariant.TemporalOperators, "transition") {
				passed := CheckTransitionAssertion(process, before, invariant, j)
				if !passed {
					results[i] = append(results[i], j)
				}
			}
		}
	}
	return results
}

// NextStatesProber lazily computes the successor yield-states of the process
// being checked, for the next_states() assertion builtin. nil means the
// builtin is unavailable in this evaluation context (composition joins,
// post-run re-evaluation).
type NextStatesProber func() []*NextTransition

func CheckInvariants(process *Process) map[int][]int {
	return CheckInvariantsWithProber(process, nil)
}

func CheckInvariantsWithProber(process *Process, prober NextStatesProber) map[int][]int {
	if len(process.Files) > 1 {
		panic("Invariant checking not supported for multiple files")
	}
	// Roles and channels an assertion creates, directly or in a func it
	// calls, are thrown away with it; don't let them shift the ids that
	// real exploration allocates next. Restored even if an assertion fails.
	defer lib.RestoreGlobalRefs(lib.SnapshotGlobalRefs())
	results := make(map[int][]int)
	for i, file := range process.Files {
		results[i] = make([]int, 0)
		for j, invariant := range file.Invariants {
			passed := false
			if invariant.Block == nil {
				passed = CheckInvariant(process, invariant)
				if invariant.Eventually && passed /*&& (len(process.Threads) == 0 || process.Name == "yield")*/ {
					process.Witness[i][j] = true
				} else if !invariant.Eventually && !passed {
					results[i] = append(results[i], j)
				}
			} else {
				if slices.Contains(invariant.TemporalOperators, "transition") {
					continue
				}
				if invariant.Formula != nil {
					if process.Atoms == nil {
						process.Atoms = make([]uint64, len(file.Invariants))
					}
					process.Atoms[j] = CheckFormulaAtoms(process, invariant, j, prober)
					continue
				}
				passed = CheckAssertion(process, invariant, j, prober)
				if (slices.Contains(invariant.TemporalOperators, "eventually") || slices.Contains(invariant.TemporalOperators, "exists")) && passed /*&& (len(process.Threads) == 0 || process.Name == "yield")*/ {
					process.Witness[i][j] = true
				} else if !(slices.Contains(invariant.TemporalOperators, "eventually") || slices.Contains(invariant.TemporalOperators, "exists")) && !passed {
					results[i] = append(results[i], j)
				}
			}
		}
	}
	if process.Atoms == nil && HasRoleFormulaAssertions(process.Files[0]) {
		// Role assertions are evaluated per instance after exploration, on
		// the states labeled here.
		process.Atoms = make([]uint64, len(process.Files[0].Invariants))
	}
	return results
}

func CheckInvariant(process *Process, invariant *ast.Invariant) bool {
	eventuallyAlways := invariant.Eventually && invariant.GetNested().GetAlways()
	if !invariant.Always && !(eventuallyAlways) {
		panic("Invariant checking not supported for non-always invariants")
	}
	if !eventuallyAlways && invariant.Nested != nil {
		panic("Invariant checking not supported for nested invariants")
	}
	pyExpr := invariant.PyExpr
	if eventuallyAlways && invariant.Nested != nil {
		pyExpr = invariant.Nested.PyExpr
	}
	cloned := process.CloneForAssert(nil, 0)
	cloned.enablePredicateCalls()
	// Builtins and constants first, so state variables shadow them, as in
	// assertion bodies (see lookupName).
	vars := maps.Clone(lib.Builtins)
	maps.Copy(vars, cloned.Heap.globals)
	maps.Copy(vars, cloned.Heap.state)
	cloned.addPredicateFuncs(vars)
	symCtx := cloned.createSymmetryContext()
	cond, err := cloned.Evaluator.EvalPyExprWithContext(process.Files[0].GetSourceInfo().GetFileName(), pyExpr, vars, symCtx)
	PanicOnError(err)
	return bool(cond.Truth())
}

func CheckAssertion(process *Process, invariant *ast.Invariant, index int, prober NextStatesProber) bool {
	if !slices.Contains(invariant.TemporalOperators, "always") && !slices.Contains(invariant.TemporalOperators, "exists") {
		panic("Invariant checking supported only for always/always-eventually/eventually-always/exists invariants" + strings.Join(invariant.TemporalOperators, ","))
	}
	return execAssertionFunction(process, assertionClone(process, prober), index, invariant)
}

// assertionClone is the process an assertion body runs on: a clone of
// process that can call fizz funcs, and see next_states() when prober is set.
func assertionClone(process *Process, prober NextStatesProber) *Process {
	return assertionCloneWithRefs(process, prober, make(map[starlark.Value]starlark.Value))
}

// assertionCloneWithRefs is assertionClone that leaves in refs the clone of
// each value of process it copied.
func assertionCloneWithRefs(process *Process, prober NextStatesProber, refs map[starlark.Value]starlark.Value) *Process {
	cloned := process.CloneWithRefs(nil, 0, refs)
	cloned.enablePredicateCalls()
	if prober != nil {
		// next_states() gives assertions one-step lookahead: the list of
		// successor transitions from the state under check, each a struct
		// with .name (transition label) and .state (successor heap vars).
		// Successors are computed lazily on first call and ignore
		// exploration bounds — see probeNextStates for the semantics.
		cloned.Heap.state["next_states"] = starlark.NewBuiltin("next_states",
			func(t *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				if err := starlark.UnpackArgs("next_states", args, kwargs); err != nil {
					return nil, err
				}
				transitions := prober()
				elems := make([]starlark.Value, 0, len(transitions))
				for _, tr := range transitions {
					var role starlark.Value = starlark.None
					if tr.Role != "" {
						role = starlark.String(tr.Role)
					}
					var roleId starlark.Value = starlark.None
					if tr.RoleId != nil {
						roleId = tr.RoleId
					}
					var action starlark.Value = starlark.None
					if tr.Action != "" {
						action = starlark.String(tr.Action)
					}
					// Field names deliberately avoid fizz grammar keywords:
					// `action` and `role` are reserved words, so `n.action`
					// would not parse in a spec. Hence action_name / role_ref.
					elems = append(elems, starlarkstruct.FromStringDict(starlark.String("transition"), starlark.StringDict{
						"name":        starlark.String(tr.Name),
						"kind":        starlark.String(tr.Kind),
						"role_ref":    role,
						"role_id":     roleId,
						"action_name": action,
						"state":       starlarkstruct.FromStringDict(starlark.String("state"), tr.State.Heap.state),
					}))
				}
				return starlark.NewList(elems), nil
			})
	}
	return cloned
}

// AssertionMessage returns the diagnostic for a failed safety assertion.
func (p *Process) AssertionMessage(index int) string {
	return p.assertionMessages[index]
}

// A nonempty tuple is truthy even when its first element is False. Recognize
// exactly (bool, string), preserving normal truth testing for other returns.
func assertionResult(value starlark.Value) (bool, string) {
	if pair, ok := value.(starlark.Tuple); ok && len(pair) == 2 {
		passed, isBool := pair[0].(starlark.Bool)
		message, isString := starlark.AsString(pair[1])
		if isBool && isString {
			return bool(passed), message
		}
	}
	return bool(value.Truth()), ""
}

func execAssertionFunction(process, cloned *Process, index int, invariant *ast.Invariant) bool {
	value := execFunctionBlock(cloned, invariant.Name, fmt.Sprintf("Invariants[%d]", index), cloned.assertionBindings[invariant.Name])
	passed, message := assertionResult(value)
	delete(process.assertionMessages, index)
	// Only a safety violation is a failure of this particular evaluation.
	// A false reachability or liveness predicate may still be satisfied later.
	ops := invariant.TemporalOperators
	if !passed && message != "" && len(ops) == 1 && (ops[0] == "always" || ops[0] == "transition") {
		if process.assertionMessages == nil {
			process.assertionMessages = make(map[int]string)
		}
		process.assertionMessages[index] = message
	}
	return passed
}

func ExecFunction(process *Process, name string) starlark.Value {
	def := process.SymbolTable[name]

	returnVal := execFunctionBlock(process, name, def.path+".Block", nil)
	return returnVal
}

// execFunctionBlock runs the block at pc on a new thread, with vars (if any)
// bound in its frame, and returns what it returns.
func execFunctionBlock(cloned *Process, name string, pc string, vars starlark.StringDict) starlark.Value {
	return execFunctionBlockOn(cloned, name, pc, vars, nil)
}

// execFunctionBlockOn is execFunctionBlock with self bound to obj, for a
// block declared in a role, such as a role assertion.
func execFunctionBlockOn(cloned *Process, name string, pc string, vars starlark.StringDict, obj *lib.Role) starlark.Value {
	numThreads := cloned.GetThreadsCount()
	assertThread := cloned.NewThread()
	if vars != nil {
		assertThread.currentFrame().vars = maps.Clone(vars)
	}
	if obj != nil {
		assertThread.currentFrame().obj = obj
	}

	assertThread.currentFrame().pc = pc
	assertThread.currentFrame().Name = name
	for {
		forks, _ := assertThread.Execute()
		if assertThread.Aborted {
			panic(fmt.Sprintf("%s: a require statement failed; an assertion can't disable a transition", name))
		}
		if cloned.GetThreadsCount() <= numThreads {
			return cloned.Returns[name]
		}
		if len(forks) > 0 {
			panic("Assertions should not include non-deterministic behavior")
		}

	}
}

func CheckTransitionAssertion(process, before *Process, invariant *ast.Invariant, index int) bool {
	beforeParam, afterParam := "before", "after"
	if len(invariant.Params) == 2 {
		beforeParam, afterParam = invariant.Params[0].GetName(), invariant.Params[1].GetName()
	} else if len(invariant.Params) != 0 {
		panic("Invariant should not have params or exactly 2 params")
	}
	cloned := process.CloneForAssert(nil, 0)
	cloned.enablePredicateCalls()
	afterStruct := starlarkstruct.FromStringDict(starlark.String(afterParam), cloned.Heap.state)
	beforeStruct := starlarkstruct.FromStringDict(starlark.String(beforeParam), before.Heap.state)
	cloned.Heap.state[afterParam] = afterStruct
	cloned.Heap.state[beforeParam] = beforeStruct
	cloned.stateSides = map[starlark.Value]*Process{afterStruct: cloned, beforeStruct: before}

	return execAssertionFunction(process, cloned, index, invariant)
}

func CheckSimpleExistsWitness(nodes []*Node) []*InvariantPosition {
	process := nodes[0].Process
	if len(process.Files) > 1 {
		panic("Invariant checking not supported for multiple files yet")
	}
	existsInvariantPositions := make([]*InvariantPosition, 0)
	for i, file := range process.Files {
		for j, invariant := range file.Invariants {
			if invariant.Block != nil && slices.Contains(invariant.TemporalOperators, "exists") {
				existsInvariantPositions = append(existsInvariantPositions, NewInvariantPosition(i, j))
			}
		}
	}
	for _, node := range nodes {
		if !node.IsYieldNode() {
			continue
		}
		if len(existsInvariantPositions) == 0 {
			break
		}
		satisfiedInvariants := make([]int, 0)
		for j, position := range existsInvariantPositions {
			// If the node has witness in this position, then the invariant is satisfied
			if node.Process.Witness[position.FileIndex][position.InvariantIndex] {
				satisfiedInvariants = append(satisfiedInvariants, j)
			}
		}
		// remove the satisfied invariants in reverse order to avoid index shifting
		for k := len(satisfiedInvariants) - 1; k >= 0; k-- {
			index := satisfiedInvariants[k]
			existsInvariantPositions = slices.Delete(existsInvariantPositions, index, index+1)
		}
	}
	return existsInvariantPositions
}

func CheckStrictLiveness(node *Node, nodes []*Node) ([]*Link, *InvariantPosition) {
	process := node.Process
	if len(process.Files) > 1 {
		panic("Invariant checking not supported for multiple files yet")
	}
	for i, file := range process.Files {
		for j, invariant := range file.Invariants {
			predicate := func(n *Node) (bool, bool) {
				return n.Process.GetThreadsCount() == 0 || n.Name == "yield", n.Process.Witness[i][j]
			}
			eventuallyAlways := false
			alwaysEventually := false
			if invariant.Block == nil {
				if invariant.Always && invariant.Eventually {
					alwaysEventually = true
				} else if invariant.Eventually && invariant.GetNested().GetAlways() {
					eventuallyAlways = true
				}
			} else {
				if slices.Contains(invariant.TemporalOperators, "eventually") &&
					invariant.TemporalOperators[0] == "eventually" && invariant.TemporalOperators[1] == "always" {
					eventuallyAlways = true
				} else if slices.Contains(invariant.TemporalOperators, "eventually") &&
					invariant.TemporalOperators[0] == "always" && invariant.TemporalOperators[1] == "eventually" {
					alwaysEventually = true
				}
			}
			if !eventuallyAlways && !alwaysEventually {
				continue
			}
			var failurePath []*Link
			isLive := true
			func() {
				// Restore even if the check panics: the graph is shared by
				// every assertion's check.
				defer applyAssumptions(nodes, invariant.GetAssumption())()
				if eventuallyAlways {
					fmt.Println("Checking eventually always", invariant.Name)
					failurePath, isLive = EventuallyAlwaysFinal(nodes, node, predicate)
				} else {
					fmt.Println("Checking always eventually", invariant.Name)
					failurePath, isLive = AlwaysEventuallyFinal(nodes, node, predicate)
				}
			}()
			if !isLive {
				return failurePath, NewInvariantPosition(i, j)
			}
		}

	}
	return nil, nil
}

func CheckFastLiveness(allNodes []*Node) ([]*Link, *InvariantPosition) {
	fmt.Println("Checking strict liveness with nondeterministic checker")
	node := allNodes[0]
	process := node.Process
	if len(process.Files) > 1 {
		panic("Invariant checking not supported for multiple files yet")
	}
	for i, file := range process.Files {
		for j, invariant := range file.Invariants {
			predicate := func(n *Node) (bool, bool) {
				return n.Process.GetThreadsCount() == 0, n.Process.Witness[i][j]
			}
			eventuallyAlways := false
			alwaysEventually := false
			if invariant.Block == nil {
				if invariant.Always && invariant.Eventually {
					alwaysEventually = true
				} else if invariant.Eventually && invariant.GetNested().GetAlways() {
					eventuallyAlways = true
				}
			} else {
				if slices.Contains(invariant.TemporalOperators, "eventually") &&
					invariant.TemporalOperators[0] == "eventually" && invariant.TemporalOperators[1] == "always" {
					eventuallyAlways = true
				} else if slices.Contains(invariant.TemporalOperators, "eventually") &&
					invariant.TemporalOperators[0] == "always" && invariant.TemporalOperators[1] == "eventually" {
					alwaysEventually = true
				}
			}
			if eventuallyAlways {
				fmt.Println("Checking eventually always", invariant.Name)
				failurePath, isLive := EventuallyAlwaysFast(allNodes, predicate)
				if !isLive {
					return failurePath, NewInvariantPosition(i, j)
				}
			} else if alwaysEventually {
				fmt.Println("Checking always eventually", invariant.Name)
				// Always Eventually
				failurePath, isLive := AlwaysEventuallyFast(allNodes, predicate)
				if !isLive {
					return failurePath, NewInvariantPosition(i, j)
				}
			}
		}

	}
	return nil, nil
}

func AlwaysEventuallyFast(nodes []*Node, predicate Predicate) ([]*Link, bool) {
	// For strong fairness.
	// For each good node, walk up the Strongly Fair inbound links, and mark them good as well. Eventually, you will
	// end up with nodes that cannot reach a good node either because of a cycle or because of stuttering

	falseNodes := make(map[*Node]bool)
	visited := make(map[*Node]bool)
	queue := lib.NewQueue[*Node]()
	for _, node := range nodes {
		relevant, value := predicate(node)
		if relevant && value {
			queue.Enqueue(node)
		} else {
			falseNodes[node] = true
		}
	}
	for queue.Count() > 0 {
		node, _ := queue.Dequeue()
		if visited[node] {
			continue
		}
		visited[node] = true
		for _, link := range node.Inbound {
			if visited[link.Node] || link.Node == node ||
				(link.Fairness != ast.FairnessLevel_FAIRNESS_LEVEL_STRONG && link.Fairness != ast.FairnessLevel_FAIRNESS_LEVEL_WEAK) {
				continue
			}
			delete(falseNodes, link.Node)
			queue.Enqueue(link.Node)
		}
	}
	if len(falseNodes) > 0 {
		var closestDeadNode *Node

		for node, _ := range falseNodes {
			//fmt.Println("-\n",node.String(), count)
			if closestDeadNode == nil || (closestDeadNode.GetThreadsCount() > 0 && node.GetThreadsCount() == 0) {
				closestDeadNode = node
				continue
			}
			if node.actionDepth > closestDeadNode.actionDepth {
				continue
			} else if node.actionDepth < closestDeadNode.actionDepth {
				closestDeadNode = node
			} else if node.forkDepth < closestDeadNode.forkDepth {
				closestDeadNode = node
			}
		}
		//fmt.Println("Closest dead node:", closestDeadNode.String())
		failurePath := pathToInit(nodes, closestDeadNode)
		path := findCyclePath(closestDeadNode, falseNodes)
		path = append(failurePath, path...)
		return path, false
	} else {
		fmt.Println("Always eventually  invariant passed")
	}
	return nil, true
}

func pathToInit(nodes []*Node, closestDeadNode *Node) []*Link {
	failurePath := make([]*Link, 0)

	node := closestDeadNode
	for node != nil {

		if len(node.Inbound) == 0 || node.Name == "init" || node == nodes[0] {
			failurePath = append(failurePath, InitNodeToLink(node))
			break
		}

		failurePath = append(failurePath, ReverseLink(node, node.Inbound[0]))
		node = node.Inbound[0].Node
	}
	slices.Reverse(failurePath)
	return failurePath
}

func InitNodeToLink(node *Node) *Link {
	return &Link{
		Node:     node,
		Name:     "Init",
		Labels:   node.Labels,
		Fairness: node.Fairness,
	}
}

func findCyclePath(startNode *Node, nodes map[*Node]bool) []*Link {
	type Wrapper struct {
		link    *Link
		path    []*Link
		visited map[*Node]bool
	}
	queue := lib.NewQueue[*Wrapper]()
	queue.Enqueue(&Wrapper{link: InitNodeToLink(startNode), path: make([]*Link, 0), visited: make(map[*Node]bool)})

	for queue.Count() > 0 {
		element, _ := queue.Dequeue()
		node := element.link.Node
		path := element.path
		visited := element.visited
		fairCount := 0
		for _, link := range node.Outbound {
			if link.Fairness != ast.FairnessLevel_FAIRNESS_LEVEL_STRONG &&
				link.Fairness != ast.FairnessLevel_FAIRNESS_LEVEL_WEAK {
				continue
			}
			if !nodes[link.Node] {
				continue
			}
			fairCount++
			pathCopy := slices.Clone(path)
			visitedCopy := maps.Clone(visited)

			pathCopy = append(pathCopy, link)
			if visitedCopy[node] {
				return path
			}
			visitedCopy[node] = true
			queue.Enqueue(&Wrapper{link: link, path: pathCopy, visited: visitedCopy})
		}
		if fairCount == 0 {
			pathCopy := slices.Clone(path)
			pathCopy = append(pathCopy, &Link{
				Node: node,
				Name: "stutter",
			})
			return pathCopy
		}
	}
	// TODO: Should this panic?
	panic("Cycle not found")
	//return nil
}

func EventuallyAlwaysFast(nodes []*Node, predicate Predicate) ([]*Link, bool) {
	// For strong fairness to support Eventually Always. The logic is,
	// For each bad node, walk up the Strongly Fair inbound links, and mark them bad as well. Eventually, you will
	// end up with only nodes that can never reach a bad node.
	// This is the list of good nodes.
	// Then use this fact to create a Predicate that can be used to check Always Eventually. That is,
	// if any behavior can reach these known good state via strong fair nodes, we know for sure that it will
	// never reach a bad state.

	trueNodes := make(map[*Node]bool)
	visited := make(map[*Node]bool)
	queue := lib.NewQueue[*Node]()
	for _, node := range nodes {
		if len(node.Outbound) == 0 {
			fmt.Println("Deadlock detected, at node: ", node.String())
			panic("Deadlock detected, at node: " + node.String())
		}
		relevant, value := predicate(node)
		if relevant && !value {
			queue.Enqueue(node)
		} else if relevant {
			trueNodes[node] = true
		}
	}
	//fmt.Println("True nodes len:", len(trueNodes))
	//fmt.Println("Queue len:", queue.Count())
	for queue.Count() > 0 {
		node, _ := queue.Dequeue()
		//fmt.Println("Dequeued Node:", node.String())
		if visited[node] {
			continue
		}
		visited[node] = true
		for _, link := range node.Inbound {
			//fmt.Println("Link:", link.Node.String())
			if visited[link.Node] {
				continue
			}
			delete(trueNodes, link.Node)
			queue.Enqueue(link.Node)
		}
	}
	//fmt.Println("True nodes len:", len(trueNodes))
	//fmt.Println("True nodes:", trueNodes)
	if len(trueNodes) > 0 {
		// Create a predicate that can be used to check Always Eventually
		predicate := func(n *Node) (bool, bool) {
			return true, trueNodes[n]
		}
		// Always Eventually
		failurePath, isLive := AlwaysEventuallyFast(nodes, predicate)

		return failurePath, isLive

	}
	fmt.Println("Every behavior leads to a bad state eventually")

	return CycleFinderFinalBfs(nodes[0], func(path []*Link, cycles int) (bool, *CycleCallbackResult) {
		return false, nil
	})
}

type Predicate func(n *Node) (bool, bool)

type CycleCallbackResult struct {
	missingLinks []*lib.Pair[*Node, []*Link]
}
type CycleCallback func(path []*Link, cycles int) (bool, *CycleCallbackResult)

func AlwaysEventuallyFinal(nodes []*Node, root *Node, predicate Predicate) ([]*Link, bool) {
	f := func(path []*Link, cycles int) (bool, *CycleCallbackResult) {
		mergeNode := path[len(path)-1].Node
		mergeIndex := -1
		// iterate over the path in order to find the earliest merge node forming the largest cycle
		// Then check if the property holds in that cycle
		for i := 0; i < len(path)-1; i++ {
			if path[i].Node == mergeNode {
				mergeIndex = i
				for j := i + 1; j < len(path); j++ {
					relevant, value := predicate(path[j].Node)
					if relevant && value {
						return true, nil
					}
				}
				break
			}

		}
		if mergeIndex == -1 {
			//fmt.Println("No merge node found")
			return true, nil
		}

		//fmt.Println("Live node NOT FOUND in the path")
		isFair, cycleCallbackResult := isFairCycle(path[mergeIndex:], false)
		if isFair {
			//fmt.Println("Fair cycle found")
			//isFairCycle(path[mergeIndex:], true)
			return false, nil
		} else {
			//fmt.Println("Not a fair cycle, and has fair exit link")
			return true, cycleCallbackResult
		}
	}
	return CycleFinderFinal(nodes, root, f)
}

func EventuallyAlwaysFinal(nodes []*Node, root *Node, predicate Predicate) ([]*Link, bool) {
	f := func(path []*Link, cycles int) (bool, *CycleCallbackResult) {
		mergeNode := path[len(path)-1].Node
		mergeIndex := 0
		deadNodeFound := false

		// iterate over the path in order to find the earliest merge node forming the largest cycle
		// Then check if the property holds in that cycle
		for i := 0; i < len(path)-1; i++ {
			if path[i].Node == mergeNode {
				mergeIndex = i
				for j := i + 1; j < len(path); j++ {
					relevant, value := predicate(path[j].Node)
					if relevant && !value {
						deadNodeFound = true
						break
					}
				}
				break
			}
		}

		if deadNodeFound {
			isFair, cycleCallbackResult := isFairCycle(path[mergeIndex:], false)
			if isFair {
				//fmt.Println("Fair cycle found")
				return false, nil
			} else {
				//fmt.Println("Not a fair cycle, and has fair exit link")
				return true, cycleCallbackResult
			}
			//return false, nil
		}
		return true, nil

		//fmt.Println("Dead node NOT FOUND in the path")
	}
	return CycleFinderFinal(nodes, root, f)
}

func isFairCycle(path []*Link, debugLog bool) (bool, *CycleCallbackResult) {
	strongFairLinksInChain := map[string]bool{}
	strongFairLinksOutOfChain := map[string]bool{}

	weakFairLinksInChain := map[string]bool{}
	weakFairLinksOutOfChain := map[string]bool{}

	chainLen := len(path)
	firstYield := -1
	prevNodeHasNonCrashLink := false
	nextNodeIsCrash := false
	if debugLog {
		for i, link := range path {
			//node := link.Node
			fmt.Println("i :", i, "Link.Name", link.Name /*"Node:", node.String(),*/, "choice fairness", link.ChoiceFairness)
		}
		fmt.Println("Checking fairness")
	}
	for i, link := range path {
		node := link.Node
		unvisitedWeakFairLinksOutOfChain := map[string]bool{}

		if debugLog {
			fmt.Println(i, ": link: ", link.Name, "Node:", node.String(), "choice fairness", link.ChoiceFairness)
		}
		if nextNodeIsCrash && prevNodeHasNonCrashLink {
			if debugLog {
				fmt.Println("Loop with a crash node, but previous node has non-crash link")
			}
			return false, nil
		}
		isChoiceLink := false
		if node.Name != "init" && node.Name != "yield" && node.Name != "crash" {
			if debugLog {
				fmt.Println("Node is not init or yield")
			}

			if len(node.Outbound) <= 0 || !strings.HasPrefix(node.Outbound[0].Name, "Any:") ||
				node.Outbound[0].ChoiceFairness == ast.FairnessLevel_FAIRNESS_LEVEL_UNKNOWN ||
				node.Outbound[0].ChoiceFairness == ast.FairnessLevel_FAIRNESS_LEVEL_UNFAIR {
				if debugLog {
					fmt.Println("Not a fair Any choice node")
				}
				continue

			}
			isChoiceLink = true
			if debugLog {
				fmt.Println("Fair Any choice node")
			}
		}
		if debugLog {
			fmt.Println("isChoiceLink", isChoiceLink)
		}
		if firstYield == -1 {
			firstYield = i
		}
		prevNodeHasNonCrashLink = false
		for _, outLink := range node.Outbound {
			//if outLink.IsCrashLink() {
			//	// TODO: Reevaluate if this this check here is still required
			//	if debugLog {
			//		fmt.Println("Skipping crash link", outLink.Name)
			//	}
			//	continue
			//}
			linkName, fairness, _ := fairnessLinkName(node, outLink)
			if debugLog {
				fmt.Println("Outlink:", outLink.Name, outLink.Fairness, outLink.Labels, outLink.Node.Name, outLink.ChoiceFairness, linkName, fairness)
			}
			if !isCrashLinkName(linkName) {
				prevNodeHasNonCrashLink = true
			} else if outLink.Node == path[(i+1)%chainLen].Node && outLink == path[(i+1)%chainLen] {
				nextNodeIsCrash = true
			}
			if fairness == ast.FairnessLevel_FAIRNESS_LEVEL_STRONG {
				if outLink.Node == path[(i+1)%chainLen].Node && outLink == path[(i+1)%chainLen] {
					// outlink points to the next node in the chain
					// It satisfies the strong fairness condition for that action
					strongFairLinksInChain[linkName] = true
					delete(strongFairLinksOutOfChain, linkName)
				} else if _, ok := strongFairLinksInChain[linkName]; !ok {
					strongFairLinksOutOfChain[linkName] = true
				}
			} else if fairness == ast.FairnessLevel_FAIRNESS_LEVEL_WEAK {
				if outLink.Node == path[(i+1)%chainLen].Node && outLink == path[(i+1)%chainLen] {
					if debugLog {
						fmt.Println("Weak Fair link in chain", linkName, outLink.Node.Name)
					}
					weakFairLinksInChain[linkName] = true
					delete(unvisitedWeakFairLinksOutOfChain, linkName)
				} else if _, ok := weakFairLinksInChain[linkName]; !ok {
					if debugLog {
						fmt.Println("Weak Fair link out of chain", linkName, outLink.Node.Name)
					}
					unvisitedWeakFairLinksOutOfChain[linkName] = true
				}
			}
		}
		if debugLog {
			fmt.Println("Unvisited weak fair links out of chain", unvisitedWeakFairLinksOutOfChain)
		}
		if i == firstYield {
			weakFairLinksOutOfChain = unvisitedWeakFairLinksOutOfChain
		} else {
			for k, _ := range weakFairLinksOutOfChain {
				if isChoiceLink != strings.HasPrefix(k, "Any:") {
					if debugLog {
						fmt.Println("Not deleting weak Fair link out of chain", k, isChoiceLink)
					}
					continue
				}
				if _, ok := unvisitedWeakFairLinksOutOfChain[k]; !ok {
					if debugLog {
						fmt.Println("Deleting weak Fair link out of chain", k, isChoiceLink)
					}
					delete(weakFairLinksOutOfChain, k)
				}
			}

		}
		if debugLog {
			fmt.Println("weakFairLinksOutOfChain", weakFairLinksOutOfChain)
		}
	}
	if debugLog {
		fmt.Println("strong out: ", len(strongFairLinksOutOfChain),
			", strong in: ", len(strongFairLinksInChain),
			", weak out: ", len(weakFairLinksOutOfChain),
			", weak in: ", len(weakFairLinksInChain))
		fmt.Println("Strong Fair Links in chain:", strongFairLinksInChain)
		fmt.Println("Strong Fair Links out of chain:", strongFairLinksOutOfChain)
		fmt.Println("Weak Fair Links in chain:", weakFairLinksInChain)
		fmt.Println("Weak Fair Links out of chain:", weakFairLinksOutOfChain)
		fmt.Println("Checking fairness done. Is Fair:", !(len(strongFairLinksOutOfChain) > 0 || len(weakFairLinksOutOfChain) > 0))
	}
	if len(strongFairLinksOutOfChain) > 0 || len(weakFairLinksOutOfChain) > 0 {
		cycleCallbackResult := findMissingLinks(path, strongFairLinksOutOfChain, weakFairLinksOutOfChain)
		return false, cycleCallbackResult
	}
	return true, nil
}

func fairnessLinkName(node *Node, outLink *Link) (string, ast.FairnessLevel, bool) {
	linkName := outLink.Name
	isChoiceLink := strings.HasPrefix(linkName, "Any:")
	isThreadLink := strings.HasPrefix(linkName, "thread-")
	fairness := outLink.Fairness
	if isChoiceLink {
		linkName = linkName + "|" + node.currentThread().currentPc()
		if node.currentThread().currentFrame().obj != nil {
			linkName = linkName + "|" + node.currentThread().currentFrame().obj.RefStringShort()
		}
		fairness = ast.FairnessLevel_FAIRNESS_LEVEL_STRONG
	} else if isThreadLink {
		linkName = linkName + "|" + node.currentThread().currentPc()
		if node.currentThread().currentFrame().obj != nil {
			linkName = linkName + "|" + node.currentThread().currentFrame().obj.RefStringShort()
		}
		fairness = ast.FairnessLevel_FAIRNESS_LEVEL_STRONG
	}
	return linkName, fairness, isChoiceLink
}

func findMissingLinks(path []*Link, strongFairLinksOutOfChain map[string]bool, weakFairLinksOutOfChain map[string]bool) *CycleCallbackResult {
	missingLinks := make([]*lib.Pair[*Node, []*Link], 0)
	for _, link := range path {
		node := link.Node
		nodeMissingLinks := make([]*Link, 0)
		for _, outLink := range node.Outbound {
			linkName, fairness, _ := fairnessLinkName(node, outLink)
			if fairness == ast.FairnessLevel_FAIRNESS_LEVEL_STRONG {
				if _, ok := strongFairLinksOutOfChain[linkName]; ok {
					nodeMissingLinks = append(nodeMissingLinks, outLink)
				}
			} else if fairness == ast.FairnessLevel_FAIRNESS_LEVEL_WEAK {
				if _, ok := weakFairLinksOutOfChain[linkName]; ok {
					nodeMissingLinks = append(nodeMissingLinks, outLink)
				}
			}
		}
		if len(nodeMissingLinks) > 0 {
			pair := lib.NewPair(node, nodeMissingLinks)
			missingLinks = append(missingLinks, &pair)
		}
	}
	return &CycleCallbackResult{missingLinks: missingLinks}

}

func CycleFinderFinal(nodes []*Node, root *Node, callback CycleCallback) ([]*Link, bool) {
	visited := make(map[*Node]bool)
	globalVisited := make(map[*Node]bool)
	rootLink := InitNodeToLink(root)
	path := []*Link{rootLink}

	for _, node := range nodes {
		if visited[node] {
			continue
		}
		if node == root {
			path = []*Link{rootLink}
		} else {
			//continue
			link := InitNodeToLink(node)
			link.Name = "crash"
			path = []*Link{link}
		}

		failedPath, isLive := cycleFinderHelper(node, callback, visited, 0, path, globalVisited)
		if !isLive {
			//fmt.Println("CycleFinderFinal: failedPath found in node", node.String())
			failedPathFull := ExtractFailurePath(node, root)

			return append(failedPathFull, failedPath[1:]...), isLive
		}
	}
	return nil, true
}

func cycleFinderHelper(node *Node, callback CycleCallback, visited map[*Node]bool, cycles int, path []*Link, globalVisited map[*Node]bool) ([]*Link, bool) {
	if visited[node] {
		//fmt.Println("\n\nCycle detected in the path:")
		////fmt.Println("Path:", path)
		////fmt.Println("Cycle found")
		//for i, link := range path {
		//	fmt.Println(i, link.Name, link.Node.HashCode(), link.Node.String())
		//
		//}
		//fmt.Println("Visited node", node.HashCode(), node.String())
		isLive, result := callback(path, cycles)
		//fmt.Println("Is live:", isLive, "Result:", result)
		if !isLive || result == nil || len(path) > 200 || cycles > 5 {
			return path, isLive
		}
		for _, links := range result.missingLinks {
			//fmt.Println("Missing links from node", i, links.First.String())
			for _, l := range links.Second {
				//fmt.Println(j, l.Name, l.Node.String())
				// Find the next larger cycle including the missing link one by one.
				// That is, copy path, and visited, globalVisited and recursively call cycleFinderHelper for each of the missing link/node

				pathCopy := slices.Clone(path)
				visitedCopy := maps.Clone(visited)
				// Add the links from last node in path to the missing link.
				for k1, oldLink := range path {
					if oldLink.Node == path[len(path)-1].Node {
						for _, oldLink2 := range path[k1+1:] {
							pathCopy = append(pathCopy, oldLink2)
							if oldLink2.Node == links.First {
								break
							}
						}
						break
					}
				}

				pathCopy = append(pathCopy, l)
				//globalVisitedCopy := maps.Clone(globalVisited)
				failedPath, success := cycleFinderHelper(l.Node, callback, visitedCopy, cycles+1, pathCopy, globalVisited)
				if !success {
					return failedPath, false
				}
			}

		}
		return path, isLive
	}

	visited[node] = true
	if globalVisited[node] {
		//fmt.Println("Skipping node", node.String())
		return nil, true
	}
	globalVisited[node] = true
	hasFair := false
	pendingAction := false
	for _, link := range node.Outbound {
		if link.Fairness == ast.FairnessLevel_FAIRNESS_LEVEL_STRONG ||
			link.Fairness == ast.FairnessLevel_FAIRNESS_LEVEL_WEAK {
			hasFair = true
		}
		if strings.HasPrefix(link.Name, "thread-") {
			pendingAction = true
		}
	}

	if (node.Name == "yield" || node.Name == "crash" || node.Name == "init") && !hasFair && !pendingAction {
		pathCopy := slices.Clone(path)
		pathCopy = append(pathCopy, &Link{
			Node: node,
			Name: "stutter",
		})

		isLive, _ := callback(pathCopy, cycles)
		if !isLive {
			return pathCopy, false
		}

	}
	// Traverse outbound links
	for _, link := range node.Outbound {
		if link.IsCrashLink() || link.IsFaultLink() {
			//fmt.Println("Skipping crash link", link.Name, "from node", node.String(), "to node", link.Node.String())
			continue
		}
		pathCopy := slices.Clone(path)
		visitedCopy := maps.Clone(visited)
		pathCopy = append(pathCopy, link)
		failedPath, success := cycleFinderHelper(link.Node, callback, visitedCopy, cycles, pathCopy, globalVisited)
		if !success {
			return failedPath, false
		}
	}

	return nil, true
}

func CycleFinderFinalBfs(node *Node, callback CycleCallback) ([]*Link, bool) {
	visited := make(map[*Node]bool)
	path := make([]*Link, 0)
	return cycleFinderHelperBfs(node, callback, visited, path)
}

func cycleFinderHelperBfs(root *Node, callback CycleCallback, visited map[*Node]bool, path []*Link) ([]*Link, bool) {
	type Wrapper struct {
		link    *Link
		path    []*Link
		visited map[*Node]bool
	}
	queue := lib.NewQueue[*Wrapper]()
	queue.Enqueue(&Wrapper{link: InitNodeToLink(root), path: path, visited: visited})
	for queue.Count() > 0 {
		element, _ := queue.Dequeue()
		node := element.link.Node
		path = element.path
		visited = element.visited

		if visited[node] {
			path = append(path, element.link)
			//fmt.Println("\n\nCycle detected in the path:")
			//fmt.Println("Path:", path)
			live, _ := callback(path, 1)
			if live {
				continue
			}
			return path, false
		}
		visited[node] = true
		path = append(path, element.link)

		fairCount := 0
		// Traverse outbound links
		for _, outLink := range node.Outbound {
			if outLink.Fairness == ast.FairnessLevel_FAIRNESS_LEVEL_STRONG ||
				outLink.Fairness == ast.FairnessLevel_FAIRNESS_LEVEL_WEAK {
				fairCount++
			}
			pathCopy := slices.Clone(path)
			visitedCopy := maps.Clone(visited)
			queue.Enqueue(&Wrapper{link: outLink, path: pathCopy, visited: visitedCopy})

		}
		if fairCount == 0 {
			pathCopy := slices.Clone(path)
			pathCopy = append(pathCopy, &Link{
				Node: node,
				Name: "stutter",
			})
			live, _ := callback(pathCopy, 1)
			if live {
				continue
			}
			return pathCopy, false

		}
	}
	return nil, true
}

func NewDictFromStringDict(vals starlark.StringDict) *starlark.Dict {
	result := starlark.NewDict(len(vals))
	for k, v := range vals {
		err := result.SetKey(starlark.String(k), v)
		// Should not fail
		PanicOnError(err)
	}
	return result
}

// Tarjan's algorithm helper structure
type tarjanData struct {
	index   int
	lowLink int
	onStack bool
}

func CheckLivenessSccAlwaysEventually(nodes []*Node, invPos InvariantPosition) (bool, error) {
	// Map each node to its Tarjan data
	tarjan := make(map[*Node]*tarjanData)
	var stack []*Node
	var index int
	var sccs [][]*Node

	// Tarjan's algorithm to find SCCs
	var strongConnect func(node *Node)
	strongConnect = func(node *Node) {
		data := &tarjanData{index: index, lowLink: index, onStack: true}
		tarjan[node] = data
		stack = append(stack, node)
		index++

		for _, link := range node.Outbound {
			next := link.Node
			if _, exists := tarjan[next]; !exists {
				// Visit unvisited node
				strongConnect(next)
				data.lowLink = min(data.lowLink, tarjan[next].lowLink)
			} else if tarjan[next].onStack {
				// Update lowLink for back edges
				data.lowLink = min(data.lowLink, tarjan[next].index)
			}
		}

		// If node is a root of an SCC
		if data.lowLink == data.index {
			var scc []*Node
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				tarjan[w].onStack = false
				scc = append(scc, w)
				if w == node {
					break
				}
			}
			sccs = append(sccs, scc)
		}
	}

	// Initialize Tarjan's algorithm
	for _, node := range nodes {
		if _, visited := tarjan[node]; !visited {
			strongConnect(node)
		}
	}

	// Check each SCC for liveness property
	for i, scc := range sccs {
		fmt.Println("SCC:", i, len(scc))
		for j, node := range scc {
			fmt.Println(j, node.String())
		}
		//if isTerminalSCC(scc) {
		//	// Check if every node in this SCC satisfies P
		//	for _, node := range scc {
		//		if !node.Process.Witness[invPos.FileIndex][invPos.InvariantIndex] {
		//			return false, fmt.Errorf("liveness property violated in SCC containing node %+v", node)
		//		}
		//	}
		//}
	}

	return true, nil
}

// Helper to determine if an SCC is terminal
func isTerminalSCC(scc []*Node) bool {
	nodeSet := make(map[*Node]struct{})
	for _, node := range scc {
		nodeSet[node] = struct{}{}
	}

	for _, node := range scc {
		for _, link := range node.Outbound {
			if _, inSCC := nodeSet[link.Node]; !inSCC {
				return false
			}
		}
	}
	return true
}

func ExtractFailurePath(node *Node, rootNode *Node) []*Link {
	failurePath := make([]*Link, 0)
	for node != nil {

		if len(node.Inbound) == 0 || node.Name == "init" || node == rootNode {
			link := InitNodeToLink(node)
			failurePath = append(failurePath, link)
			break
		}
		outLink := ReverseLink(node, node.Inbound[0])
		failurePath = append(failurePath, outLink)
		node = node.Inbound[0].Node
	}
	slices.Reverse(failurePath)
	return failurePath
}
