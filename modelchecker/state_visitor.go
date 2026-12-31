package modelchecker

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/fizzbee-io/fizzbee/lib"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// StateVisitor defines the interface for visiting state elements during traversal
type StateVisitor interface {
	VisitSymmetricValue(sv *lib.SymmetricValue)
}

// SegmentVisitor is implemented by state visitors that also want the ordinal
// segments held in the state.
type SegmentVisitor interface {
	VisitSegment(s *lib.Segment)
}

// RoleVisitor is implemented by state visitors that also want each role
// reached in the state, and ModelValueVisitor by those that want each model
// value (a plain role's __id__ stored as a value is one).
type RoleVisitor interface {
	VisitRole(r *lib.Role)
}

type ModelValueVisitor interface {
	VisitModelValue(mv *lib.ModelValue)
}

// UsedSymmetricValuesCollector collects all SymmetricValue instances in the current state
type UsedSymmetricValuesCollector struct {
	usedValues map[string]map[int64]bool                // prefix -> set of IDs
	limits     map[string]int                           // prefix -> Limit (for rotational domains)
	pointers   map[string]map[int64]*lib.SymmetricValue // prefix -> ID -> actual pointer from state
}

// NewUsedSymmetricValuesCollector creates a new collector
func NewUsedSymmetricValuesCollector() *UsedSymmetricValuesCollector {
	return &UsedSymmetricValuesCollector{
		usedValues: make(map[string]map[int64]bool),
		limits:     make(map[string]int),
		pointers:   make(map[string]map[int64]*lib.SymmetricValue),
	}
}

// VisitSymmetricValue records that a symmetric value is used in the state
func (c *UsedSymmetricValuesCollector) VisitSymmetricValue(sv *lib.SymmetricValue) {
	prefix := sv.GetPrefix()
	id := sv.GetId()

	if c.usedValues[prefix] == nil {
		c.usedValues[prefix] = make(map[int64]bool)
		c.pointers[prefix] = make(map[int64]*lib.SymmetricValue)
	}
	c.usedValues[prefix][id] = true
	c.pointers[prefix][id] = sv // Store the actual pointer
	if sv.Limit > 0 {
		c.limits[prefix] = sv.Limit
	}
}

// GetUsedIds returns a sorted list of IDs that are used for a given prefix
func (c *UsedSymmetricValuesCollector) GetUsedIds(prefix string) []int64 {
	if c.usedValues[prefix] == nil {
		return []int64{}
	}

	ids := make([]int64, 0, len(c.usedValues[prefix]))
	for id := range c.usedValues[prefix] {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// GetUsedSymmetricValues returns the actual SymmetricValue pointers for a given prefix
func (c *UsedSymmetricValuesCollector) GetUsedSymmetricValues(prefix string, kind lib.SymmetryKind) []*lib.SymmetricValue {
	ids := c.GetUsedIds(prefix)
	values := make([]*lib.SymmetricValue, len(ids))
	for i, id := range ids {
		// Return the actual pointers from the state
		values[i] = c.pointers[prefix][id]
	}
	return values
}

// HasUsedValues returns true if any symmetric values with the given prefix are used
func (c *UsedSymmetricValuesCollector) HasUsedValues(prefix string) bool {
	return len(c.usedValues[prefix]) > 0
}

// GetAllUsedIDs returns all used IDs organized by prefix/domain name.
// This is used by the symmetry module to initialize its cache.
func (c *UsedSymmetricValuesCollector) GetAllUsedIDs() map[string][]int64 {
	result := make(map[string][]int64)
	for prefix, idSet := range c.usedValues {
		ids := make([]int64, 0, len(idSet))
		for id := range idSet {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		result[prefix] = ids
	}
	return result
}

// visitStarlarkValue recursively traverses a starlark value and calls visitor for each SymmetricValue found
func visitStarlarkValue(value starlark.Value, visitor StateVisitor, visited map[starlark.Value]bool) {
	if value == nil {
		return
	}

	// Check if already visited to avoid infinite loops
	if isPointerType(value) {
		if visited[value] {
			return
		}
		visited[value] = true
	}

	switch value.Type() {
	case "NoneType", "int", "float", "bool", "string", "bytes", "function",
		"builtin_function_or_method", "range", "symmetric_values",
		"Channel", "cardinality_counter":
		return

	case "model_value":
		if mv, ok := visitor.(ModelValueVisitor); ok {
			mv.VisitModelValue(value.(*lib.ModelValue))
		}
		return

	case "symmetric_value":
		sv := value.(*lib.SymmetricValue)
		visitor.VisitSymmetricValue(sv)

	case "struct":
		if st, ok := value.(*starlarkstruct.Struct); ok {
			for _, name := range st.AttrNames() {
				if field, err := st.Attr(name); err == nil {
					visitStarlarkValue(field, visitor, visited)
				}
			}
		}

	case "symmetry_segment":
		if sv, ok := visitor.(SegmentVisitor); ok {
			sv.VisitSegment(value.(*lib.Segment))
		}

	case "list":
		list := value.(*starlark.List)
		iter := list.Iterate()
		defer iter.Done()
		var elem starlark.Value
		for iter.Next(&elem) {
			visitStarlarkValue(elem, visitor, visited)
		}

	case "tuple":
		tuple := value.(starlark.Tuple)
		for i := 0; i < tuple.Len(); i++ {
			visitStarlarkValue(tuple.Index(i), visitor, visited)
		}

	case "set":
		set := value.(*starlark.Set)
		iter := set.Iterate()
		defer iter.Done()
		var elem starlark.Value
		for iter.Next(&elem) {
			visitStarlarkValue(elem, visitor, visited)
		}

	case "dict":
		dict := value.(*starlark.Dict)
		for _, item := range dict.Items() {
			key, val := item[0], item[1]
			visitStarlarkValue(key, visitor, visited)
			visitStarlarkValue(val, visitor, visited)
		}

	case "bag":
		bag := value.(*lib.Bag)
		iter := bag.Iterate()
		defer iter.Done()
		var elem starlark.Value
		for iter.Next(&elem) {
			visitStarlarkValue(elem, visitor, visited)
		}

	case "population":
		for _, elem := range value.(*lib.Population).Elems() {
			visitStarlarkValue(elem, visitor, visited)
		}

	case "genericset":
		gset := value.(*lib.GenericSet)
		iter := gset.Iterate()
		defer iter.Done()
		var elem starlark.Value
		for iter.Next(&elem) {
			visitStarlarkValue(elem, visitor, visited)
		}

	case "genericmap":
		gmap := value.(*lib.GenericMap)
		for _, item := range gmap.Items() {
			key, val := item[0], item[1]
			visitStarlarkValue(key, visitor, visited)
			visitStarlarkValue(val, visitor, visited)
		}

	case "record":
		record := value.(*lib.Struct)
		dict := starlark.StringDict{}
		record.ToStringDict(dict)
		for _, val := range dict {
			visitStarlarkValue(val, visitor, visited)
		}

	case "role":
		role := value.(*lib.Role)
		if rv, ok := visitor.(RoleVisitor); ok {
			rv.VisitRole(role)
		}
		if role.IsSymmetric() {
			roleId := lib.NewSymmetricValue(role.Name, role.GetRef())
			visitor.VisitSymmetricValue(roleId) // roleId is already a pointer now
		}
		visitStarlarkValue(role.Fields, visitor, visited)
		visitStarlarkValue(role.Params, visitor, visited)

	case "RoleStub":
		stub := value.(*lib.RoleStub)
		visitStarlarkValue(stub.Role, visitor, visited)
	}
}

// isPointerType returns true if the value is a pointer type that could cause cycles
func isPointerType(value starlark.Value) bool {
	switch value.Type() {
	case "list", "set", "dict", "bag", "population", "genericset", "genericmap", "record", "role", "RoleStub", "struct":
		return true
	default:
		return false
	}
}

// visitStringDict visits all values in a starlark.StringDict
func visitStringDict(dict starlark.StringDict, visitor StateVisitor, visited map[starlark.Value]bool) {
	for _, value := range dict {
		visitStarlarkValue(value, visitor, visited)
	}
}

// AcceptVisitor traverses the entire process state calling visitor for each SymmetricValue
func (p *Process) AcceptVisitor(visitor StateVisitor) {
	// The same roots allocation and pruning use (visitStateRoots), so every
	// walk agrees on what the state is, then the role list, which also
	// holds roles deleted earlier in the current step.
	p.acceptVisitorFrom(visitor, make(map[starlark.Value]bool))
}

func (p *Process) acceptVisitorFrom(visitor StateVisitor, visited map[starlark.Value]bool) {
	p.visitStateRootsFrom(visitor, visited)
	for _, role := range p.Roles {
		if role != nil {
			visitStarlarkValue(role, visitor, visited)
		}
	}
}

// acceptVisitorWithReturns is AcceptVisitor that also visits Returns, which
// aren't part of the state. Ordinal respacing and the failure trace rewrite
// Returns too, so they need every value held there.
func (p *Process) acceptVisitorWithReturns(visitor StateVisitor) {
	visited := make(map[starlark.Value]bool)
	p.acceptVisitorFrom(visitor, visited)
	visitStringDict(p.Returns, visitor, visited)
}

func visitScope(scope *Scope, visitor StateVisitor, visited map[starlark.Value]bool) {
	if scope == nil {
		return
	}
	visitStringDict(scope.vars, visitor, visited)
	for _, value := range scope.loopRange {
		visitStarlarkValue(value, visitor, visited)
	}
	if scope.parent != nil {
		visitScope(scope.parent, visitor, visited)
	}
}

// getUsedSymmetricValues returns the symmetric values that are actually used in the process state
func (p *Process) getUsedSymmetricValues() [][]*lib.SymmetricValue {
	collector := NewUsedSymmetricValuesCollector()
	p.AcceptVisitor(collector)

	// Build a map of materialized rotational domains from globals
	materializedDomains := make(map[string]*lib.SymmetryDomain)
	for _, val := range p.Heap.globals {
		if domain, ok := val.(*lib.SymmetryDomain); ok {
			if domain.Materialize && domain.Kind == lib.SymmetryKindRotational {
				materializedDomains[domain.Name] = domain
			}
		}
	}

	// Get all symmetric value definitions
	defs := p.Heap.GetSymmetryDefs()

	result := make([][]*lib.SymmetricValue, 0)
	for _, def := range defs {
		if def.Len() == 0 {
			continue
		}

		// Get the prefix from the first element
		prefix := def.Index(0).GetPrefix()
		kind := def.Index(0).GetKind()

		// For materialized rotational domains, return the full set [0..limit-1]
		if domain, ok := materializedDomains[prefix]; ok {
			fullSet := make([]*lib.SymmetricValue, domain.Limit)
			for i := 0; i < domain.Limit; i++ {
				fullSet[i] = lib.NewRotationalSymmetricValue(prefix, int64(i), domain.Limit)
			}
			result = append(result, fullSet)
			continue
		}

		// Get the actually used values
		usedValues := collector.GetUsedSymmetricValues(prefix, kind)

		if len(usedValues) > 0 {
			result = append(result, usedValues)
		}
	}

	return result
}

// getUsedSymmetricValuesFromRefs extracts SymmetricValue pointers from refs map after cloning
// This is an alternative to using StateVisitor - the refs map keys ARE the original pointers
func (p *Process) getUsedSymmetricValuesFromRefs() [][]*lib.SymmetricValue {
	// Clone with nil permutations just to populate refs
	refs := make(map[starlark.Value]starlark.Value)
	_ = p.CloneWithRefs(nil, 0, refs)

	// Extract SymmetricValues from refs keys, grouped by prefix
	byPrefix := make(map[string]map[int64]*lib.SymmetricValue)
	for key := range refs {
		if sv, ok := key.(*lib.SymmetricValue); ok {
			prefix := sv.GetPrefix()
			if byPrefix[prefix] == nil {
				byPrefix[prefix] = make(map[int64]*lib.SymmetricValue)
			}
			byPrefix[prefix][sv.GetId()] = sv
		}
	}

	// Build a map of materialized rotational domains from globals
	materializedDomains := make(map[string]*lib.SymmetryDomain)
	for _, val := range p.Heap.globals {
		if domain, ok := val.(*lib.SymmetryDomain); ok {
			if domain.Materialize && domain.Kind == lib.SymmetryKindRotational {
				materializedDomains[domain.Name] = domain
			}
		}
	}

	// Get all symmetric value definitions to maintain ordering
	defs := p.Heap.GetSymmetryDefs()

	result := make([][]*lib.SymmetricValue, 0)
	for _, def := range defs {
		if def.Len() == 0 {
			continue
		}

		prefix := def.Index(0).GetPrefix()

		// For materialized rotational domains, return the full set
		if domain, ok := materializedDomains[prefix]; ok {
			fullSet := make([]*lib.SymmetricValue, domain.Limit)
			for i := 0; i < domain.Limit; i++ {
				fullSet[i] = lib.NewRotationalSymmetricValue(prefix, int64(i), domain.Limit)
			}
			result = append(result, fullSet)
			continue
		}

		// Get values from refs for this prefix
		if prefixMap, ok := byPrefix[prefix]; ok && len(prefixMap) > 0 {
			// Sort by ID
			ids := make([]int64, 0, len(prefixMap))
			for id := range prefixMap {
				ids = append(ids, id)
			}
			slices.Sort(ids)

			values := make([]*lib.SymmetricValue, len(ids))
			for i, id := range ids {
				values[i] = prefixMap[id]
			}
			result = append(result, values)
		}
	}

	return result
}

// getActualSymmetricValuePointers returns a map from prefix to the actual SymmetricValue pointers
// found during cloning. These are the real pointers that will be encountered when cloning
// with permutations, so they should be used as map keys for efficient O(1) lookup.
func (p *Process) getActualSymmetricValuePointers() map[string][]*lib.SymmetricValue {
	_, _, result := p.cloneAndGetSymmetricValuePointers()
	return result
}

// cloneAndGetSymmetricValuePointers does a preliminary clone and returns both:
// 1. The map from prefix to actual SymmetricValue pointers (for use as permutation map keys)
// 2. These pointers are the REAL pointers from the state, not newly created ones
// This replaces both getUsedSymmetricValues() and GetSymmetryRoles() with a single clone operation.
func (p *Process) cloneAndGetSymmetricValuePointers() (*Process, map[starlark.Value]starlark.Value, map[string][]*lib.SymmetricValue) {
	// Clone with nil permutations to populate refs with actual pointers
	refs := make(map[starlark.Value]starlark.Value)
	p2 := p.CloneWithRefs(nil, 0, refs)

	// Count total SymmetricValue pointers vs unique (prefix, id) pairs
	totalSVPointers := 0
	totalRolePointers := 0
	uniquePairs := make(map[string]bool)
	rolesByName := make(map[string]int)
	for _, val := range refs {
		if sv, ok := val.(*lib.SymmetricValue); ok {
			totalSVPointers++
			key := fmt.Sprintf("%s:%d", sv.GetPrefix(), sv.GetId())
			uniquePairs[key] = true
		}
		if role, ok := val.(*lib.Role); ok {
			totalRolePointers++
			rolesByName[role.Name]++
		}
	}
	if totalSVPointers != len(uniquePairs) {
		// fmt.Printf("DEBUG: Found %d SymmetricValue pointers but only %d unique (prefix,id) pairs\n", totalSVPointers, len(uniquePairs))
	}
	if totalRolePointers > 0 {
		// fmt.Printf("DEBUG: Found %d Role pointers: %v\n", totalRolePointers, rolesByName)
	}

	// Extract SymmetricValues from refs - collect ALL pointers, not just unique (prefix, id)
	// Group by (prefix, id) to track multiple pointers with same logical value
	type svKey struct {
		prefix string
		id     int64
	}
	allPointersByKey := make(map[svKey][]*lib.SymmetricValue)
	for _, val := range refs {
		if sv, ok := val.(*lib.SymmetricValue); ok {
			key := svKey{prefix: sv.GetPrefix(), id: sv.GetId()}
			allPointersByKey[key] = append(allPointersByKey[key], sv)
		}
	}

	// For the result, we just need one representative pointer per (prefix, id) for permutation generation
	// But we'll need all pointers for mutation - store them in p2 for later use
	byPrefix := make(map[string]map[int64]*lib.SymmetricValue)
	for key, ptrs := range allPointersByKey {
		if byPrefix[key.prefix] == nil {
			byPrefix[key.prefix] = make(map[int64]*lib.SymmetricValue)
		}
		// Use the first pointer as representative
		byPrefix[key.prefix][key.id] = ptrs[0]
	}

	// Convert to sorted slices
	result := make(map[string][]*lib.SymmetricValue)
	for prefix, idMap := range byPrefix {
		ids := make([]int64, 0, len(idMap))
		for id := range idMap {
			ids = append(ids, id)
		}
		slices.Sort(ids)

		values := make([]*lib.SymmetricValue, len(ids))
		for i, id := range ids {
			values[i] = idMap[id]
		}
		result[prefix] = values
	}

	return p2, refs, result
}

// getUsedSymmetricValuesFromClone returns the symmetric values grouped for permutation generation.
// This replaces getUsedSymmetricValues() by using actual pointers from cloning.
// Returns [][]*lib.SymmetricValue in the same format as getUsedSymmetricValues.
// Also returns the refs map which contains ALL SymmetricValue pointers (for mutation during hashing).
func (p *Process) getUsedSymmetricValuesFromClone() (*Process, map[starlark.Value]starlark.Value, [][]*lib.SymmetricValue) {
	p2, refs, byPrefix := p.cloneAndGetSymmetricValuePointers()

	// Build a map of materialized rotational domains from globals
	materializedDomains := make(map[string]*lib.SymmetryDomain)
	for _, val := range p.Heap.globals {
		if domain, ok := val.(*lib.SymmetryDomain); ok {
			if domain.Materialize && domain.Kind == lib.SymmetryKindRotational {
				materializedDomains[domain.Name] = domain
			}
		}
	}

	// Get all symmetric value definitions to maintain ordering
	defs := p.Heap.GetSymmetryDefs()

	// Track which prefixes we've already added
	addedPrefixes := make(map[string]bool)

	result := make([][]*lib.SymmetricValue, 0)

	// First, add values from definitions (to maintain ordering)
	for _, def := range defs {
		if def.Len() == 0 {
			continue
		}

		prefix := def.Index(0).GetPrefix()
		addedPrefixes[prefix] = true

		// For materialized rotational domains, return the full set
		if domain, ok := materializedDomains[prefix]; ok {
			fullSet := make([]*lib.SymmetricValue, domain.Limit)
			for i := 0; i < domain.Limit; i++ {
				fullSet[i] = lib.NewRotationalSymmetricValue(prefix, int64(i), domain.Limit)
			}
			result = append(result, fullSet)
			continue
		}

		// Get values from refs for this prefix
		if values, ok := byPrefix[prefix]; ok && len(values) > 0 {
			result = append(result, values)
		}
	}

	// Then, add any remaining prefixes (e.g., symmetric roles not in definitions)
	for prefix, values := range byPrefix {
		if !addedPrefixes[prefix] && len(values) > 0 {
			result = append(result, values)
		}
	}

	return p2, refs, result
}

// WriteFailurePathStates prints each step of a failure path: the step name,
// action and transition prints, the state, assertion prints, returns and
// each role's fields.
//
// Ordinal values print as their ranks (ts0, ts1, ...) instead of the sparse
// internal IDs (ts2305843009213693951). Ranks are computed over every ordinal
// value seen anywhere in the path, so a value keeps the same label from step
// to step, and labels within any one state keep the values' order. The values
// come from the same visitor that collects symmetric values for symmetry
// reduction, which covers the heap, role fields and params, call frames,
// channel messages and returns.
//
// The rewrite happens on the values, not on the printed text: each step's
// state is cloned with its ordinal values swapped for values whose ID is the
// rank, the same way symmetry reduction clones a state under a permutation.
// So a plain string that happens to read like an ordinal value, and values
// of other domains, print unchanged.
//
// Symmetric values compare and hash by domain name and ID only, not kind. If
// a domain name is used by both ordinal and non-ordinal values on the path,
// a rank could equal another value's ID and the two would merge in a set or
// dict of the clone, so that domain keeps its raw IDs.
//
// Nil links, or links without a node, are skipped, as in ordinalRanks.
func WriteFailurePathStates(w io.Writer, path []*Link) {
	ranks := ordinalRanks(path)
	strip := func(s string) string { return strings.ReplaceAll(s, lib.SymmetryPrefix, "") }
	// frame maps the stored values of the current state to the values of
	// the run: a link into a deduplicated state records the renaming from
	// the stored representative to the state the action produced, so each
	// state prints in the run's values rather than the representative's.
	var frame SymRenaming
	for _, link := range path {
		if link == nil || link.Node == nil || link.Node.Process == nil {
			continue
		}
		// The link's name and returns are in the frame of the state it
		// leaves: the action ran there. Returns are the link's, not the
		// stored state's: they aren't part of the state, so two links into
		// one stored state can return different values.
		label := renameLabel(link.Name, frame)
		returns := displayValues(link.Returns, frame, ranks)
		if link.SymRename != nil {
			frame = link.SymRename.then(frame)
		}
		node := link.Node
		fmt.Fprintf(w, "------\n%s\n", label)
		for _, msg := range link.Prints {
			fmt.Fprintf(w, "print: %s\n", msg)
		}
		perm := framePermutation(node.Process, frame, ordinalDisplayPermutation(node.Process, ranks))
		refs := make(map[starlark.Value]starlark.Value)
		state := node.Heap.state
		if perm != nil {
			state = CloneDict(state, refs, perm, 0)
		}
		fmt.Fprintf(w, "--\nstate: %s\n", strip(StringDictToJsonString(state)))
		for _, msg := range node.Prints {
			fmt.Fprintf(w, "print: %s\n", msg)
		}
		if len(returns) > 0 {
			fmt.Fprintf(w, "returns: %s\n", strip(returns.String()))
		}
		for _, role := range node.Roles {
			var fields starlark.Value = role.Fields
			if perm != nil {
				cloned, err := deepCloneStarlarkValueWithPermutations(role.Fields, refs, perm, 0)
				if err != nil {
					panic(err)
				}
				fields = cloned
			}
			name := role.RefStringShort()
			if id, ok := frame[role.Name][role.GetRef()]; ok {
				name = fmt.Sprintf("%s#%d", role.Name, id)
			}
			if role.Copies != nil {
				name += " ×" + role.Copies.String()
			}
			fmt.Fprintf(w, "%s: %s\n", name, strip(fields.String()))
		}
	}
	fmt.Fprintln(w, "------")
}

type ordinalKey struct {
	prefix string
	id     int64
}

// ordinalRanks maps every ordinal value seen along path to its rank among the
// values of its domain on the whole path. A domain name that also has
// non-ordinal values on the path is left out (see WriteFailurePathStates).
// Returns nil if no domain is ranked.
func ordinalRanks(path []*Link) map[ordinalKey]int64 {
	ids := make(map[string][]int64)
	seen := make(map[ordinalKey]bool)
	mixed := make(map[string]bool)
	for _, link := range path {
		if link == nil || link.Node == nil || link.Node.Process == nil {
			continue
		}
		collector := NewUsedSymmetricValuesCollector()
		visited := make(map[starlark.Value]bool)
		link.Node.Process.acceptVisitorFrom(collector, visited)
		visitStringDict(link.Returns, collector, visited)
		for prefix, values := range collector.pointers {
			for id, sv := range values {
				k := ordinalKey{prefix, id}
				if sv.GetKind() != lib.SymmetryKindOrdinal {
					mixed[prefix] = true
					continue
				}
				if seen[k] {
					continue
				}
				seen[k] = true
				ids[prefix] = append(ids[prefix], id)
			}
		}
	}
	for prefix := range mixed {
		delete(ids, prefix)
	}
	if len(ids) == 0 {
		return nil
	}
	ranks := make(map[ordinalKey]int64, len(seen))
	for prefix, list := range ids {
		slices.Sort(list)
		for rank, id := range list {
			ranks[ordinalKey{prefix, id}] = int64(rank)
		}
	}
	return ranks
}

// ordinalDisplayPermutation returns the substitution that clones p's values
// for display: each ordinal value maps to one with its rank as ID, and every
// other symmetric value maps to itself (the clone needs an entry for each).
// Returns nil when p holds no ordinal value.
func ordinalDisplayPermutation(p *Process, ranks map[ordinalKey]int64) map[*lib.SymmetricValue][]*lib.SymmetricValue {
	if ranks == nil || p == nil {
		return nil
	}
	collector := NewUsedSymmetricValuesCollector()
	p.acceptVisitorWithReturns(collector)
	perm := make(map[*lib.SymmetricValue][]*lib.SymmetricValue)
	anyOrdinal := false
	for prefix, values := range collector.pointers {
		for id, sv := range values {
			display := sv
			if rank, ok := ranks[ordinalKey{prefix, id}]; ok && sv.GetKind() == lib.SymmetryKindOrdinal {
				display = lib.NewSymmetricValueWithKind(prefix, rank, lib.SymmetryKindOrdinal)
				anyOrdinal = true
			}
			perm[sv] = []*lib.SymmetricValue{display}
		}
	}
	if !anyOrdinal {
		return nil
	}
	return perm
}

// displayValues is d as a trace prints it: nominal values renamed by
// frame, and ordinal values shown as their ranks on the path.
func displayValues(d starlark.StringDict, frame SymRenaming, ranks map[ordinalKey]int64) starlark.StringDict {
	if len(d) == 0 || (frame == nil && ranks == nil) {
		return d
	}
	collector := NewUsedSymmetricValuesCollector()
	visitStringDict(d, collector, make(map[starlark.Value]bool))
	perm := make(map[*lib.SymmetricValue][]*lib.SymmetricValue)
	changed := false
	for prefix, values := range collector.pointers {
		for id, sv := range values {
			display := sv
			if rank, ok := ranks[ordinalKey{prefix, id}]; ok && sv.GetKind() == lib.SymmetryKindOrdinal {
				display = lib.NewSymmetricValueWithKind(prefix, rank, lib.SymmetryKindOrdinal)
				changed = true
			} else if nid, ok := frame[prefix][id]; ok && nid != id && sv.GetKind() == lib.SymmetryKindNominal {
				display = lib.NewSymmetricValueWithKind(prefix, nid, sv.GetKind())
				changed = true
			}
			perm[sv] = []*lib.SymmetricValue{display}
		}
	}
	if !changed {
		return d
	}
	return CloneDict(d, make(map[starlark.Value]starlark.Value), perm, 0)
}

// framePermutation renames p's nominal symmetric values by frame, on top of
// base, an ordinal display permutation (nil when none). Ordinal and
// interval values keep base's display. Returns base when frame renames
// nothing in p.
func framePermutation(p *Process, frame SymRenaming, base map[*lib.SymmetricValue][]*lib.SymmetricValue) map[*lib.SymmetricValue][]*lib.SymmetricValue {
	if frame == nil || p == nil {
		return base
	}
	collector := NewUsedSymmetricValuesCollector()
	p.acceptVisitorWithReturns(collector)
	perm := make(map[*lib.SymmetricValue][]*lib.SymmetricValue)
	renamed := false
	for prefix, values := range collector.pointers {
		for id, sv := range values {
			display := sv
			if b, ok := base[sv]; ok {
				display = b[0]
			}
			if nid, ok := frame[prefix][id]; ok && nid != id && sv.GetKind() == lib.SymmetryKindNominal {
				display = lib.NewSymmetricValueWithKind(prefix, nid, sv.GetKind())
				renamed = true
			}
			perm[sv] = []*lib.SymmetricValue{display}
		}
	}
	if !renamed {
		return base
	}
	return perm
}

var labelTokenRe = regexp.MustCompile(`\b([A-Za-z_][A-Za-z_]*?)(#?)(\d+)\b`)

// renameLabel renames the symmetric values and role refs named in a link
// label by frame. Labels are plain strings, so this matches tokens: a
// role ref "Name#3" whose role name frame renames, and a value "id3" whose
// prefix frame renames, wherever they stand as words. That covers the
// labels the checker emits today: "Worker#0.Work" for a role action, and
// "Any:v=id1" or "Any:v=(id0, Worker#1)" for a choice, the chosen value's
// String(). Temporary: a word in an action name that happens to spell a
// renamed prefix and a number, such as an action "id1" next to a domain
// "id", is renamed too. Structured action identities on links will replace
// this.
func renameLabel(name string, frame SymRenaming) string {
	if frame == nil {
		return name
	}
	return labelTokenRe.ReplaceAllStringFunc(name, func(tok string) string {
		m := labelTokenRe.FindStringSubmatch(tok)
		mp, ok := frame[m[1]]
		if !ok {
			return tok
		}
		id, err := strconv.ParseInt(m[3], 10, 64)
		if err != nil {
			return tok
		}
		if nid, ok := mp[id]; ok {
			return m[1] + m[2] + strconv.FormatInt(nid, 10)
		}
		return tok
	})
}
