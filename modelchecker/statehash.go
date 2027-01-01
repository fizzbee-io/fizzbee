package modelchecker

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"sort"

	"github.com/fizzbee-io/fizzbee/lib"
)

// hashHex is the digest every HashCode returns: hex of SHA-256 over the
// canonical binary encoding of the state.
func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// writeScopeChain writes the scope chain root-first. Child scopes share
// their parent's vars map, so the encoding of each distinct map is
// memoized by map pointer and re-appended instead of re-encoded.
func (s *Scope) writeScopeChain(e *lib.StateEncoder, memo map[uintptr][2]int) {
	if s == nil {
		return
	}
	s.parent.writeScopeChain(e, memo)
	key := reflect.ValueOf(s.vars).Pointer()
	if off, ok := memo[key]; ok && s.vars != nil {
		e.AppendRaw(e.Bytes()[off[0]:off[1]])
	} else {
		start := e.Len()
		e.WriteStringDict(s.vars)
		if s.vars != nil {
			memo[key] = [2]int{start, e.Len()}
		}
	}
	skip := sortedCopy(s.skipstmts)
	e.WriteUvarint(uint64(len(skip)))
	for _, n := range skip {
		e.WriteInt64(int64(n))
	}
	e.WriteUvarint(uint64(s.flow))
	e.WriteUvarint(uint64(len(s.loopVars)))
	for _, v := range s.loopVars {
		e.WriteString(v)
	}
	e.WriteUvarint(uint64(len(s.loopRange)))
	for _, v := range s.loopRange {
		e.WriteValue(v, 1)
	}
}

// writeFrame writes one call frame: its scope chain, program counter and
// receiver role.
func (c *CallFrame) writeFrame(e *lib.StateEncoder) {
	memo := make(map[uintptr][2]int, 2)
	depth := 0
	for s := c.scope; s != nil; s = s.parent {
		depth++
	}
	e.WriteUvarint(uint64(depth))
	c.scope.writeScopeChain(e, memo)
	// Function arguments live in vars, not in the scope chain. Without them,
	// two states that differ only in a paused call's argument hash alike.
	e.WriteStringDict(c.vars)
	e.WriteString(c.pc)
	if c.pc == "" && c.joinBlock != "" {
		// Only parked parallel joins write this, so other frames hash as before.
		e.WriteString(c.joinBlock)
	}
	if c.obj != nil {
		e.NoteRole(c.obj)
		e.WriteString(c.obj.RefString())
	} else {
		e.WriteString("")
	}
}

func (c *CallFrame) HashCode() string {
	e := lib.NewStateEncoder()
	c.writeFrame(e)
	h := hashHex(e.Bytes())
	e.Release()
	return h
}

func (s *CallStack) writeFrames(e *lib.StateEncoder) {
	if s == nil {
		e.WriteUvarint(0)
		return
	}
	arr := s.RawArray()
	e.WriteUvarint(uint64(len(arr)))
	for _, frame := range arr {
		frame.writeFrame(e)
	}
}

func (s *CallStack) HashCode() string {
	if s == nil {
		return ""
	}
	e := lib.NewStateEncoder()
	s.writeFrames(e)
	h := hashHex(e.Bytes())
	e.Release()
	return h
}

func (t *Thread) HashCode() string {
	return t.hashCode(nil)
}

// hashCode is HashCode, also adding to roles (when not nil) the roles the
// thread's frames refer to.
func (t *Thread) hashCode(roles map[*lib.Role]bool) string {
	if t == nil {
		return ""
	}
	e := lib.NewStateEncoder()
	e.CollectRoles(roles)
	t.Stack.writeFrames(e)
	if t.isBranch() {
		// Only parallel branches carry this, so other threads hash as
		// before. Where the branch was forked, and which frame's locals
		// it shares; its place in the fork forest is hashed by
		// treeThreadHashes.
		e.WriteString("branch")
		e.WriteString(t.ForkPath)
		e.WriteUvarint(uint64(t.ForkDepth))
		e.WriteString(t.Action)
		if t.SlotRole != nil {
			e.NoteRole(t.SlotRole)
			e.WriteString(t.SlotRole.RefString())
		} else {
			e.WriteString("")
		}
	}
	if t.Copies != nil {
		// Only grouped threads carry this, so ordinary threads hash as
		// before. The marker keeps a group of ONE apart from a plain thread.
		e.WriteString("copies")
		e.WriteUvarint(uint64(t.Copies.ValueCode()))
	}
	h := hashHex(e.Bytes())
	e.Release()
	return h
}

// framesHash is the hash of t's frames alone: identical threads of a
// capped action share it, whatever their copy counts.
func (t *Thread) framesHash() string {
	e := lib.NewStateEncoder()
	t.Stack.writeFrames(e)
	h := hashHex(e.Bytes())
	e.Release()
	return h
}

// HashCode returns a string hash of the global state.
func (h *Heap) HashCode() string {
	if h.CachedHashCode != "" {
		return h.CachedHashCode
	}
	roles := make(map[*lib.Role]bool)
	e := lib.NewStateEncoder()
	e.CollectRoles(roles)
	e.WriteStringDict(h.state)
	h.CachedHashCode = hashHex(e.Bytes())
	e.Release()
	h.CachedRoles = make([]*lib.Role, 0, len(roles))
	for r := range roles {
		h.CachedRoles = append(h.CachedRoles, r)
	}
	return h.CachedHashCode
}

func (cm *ChannelMessage) HashCode() string {
	return cm.hashCode(nil)
}

// hashCode is HashCode, also adding to roles (when not nil) the roles the
// message's params and frame refer to.
func (cm *ChannelMessage) hashCode(roles map[*lib.Role]bool) string {
	e := lib.NewStateEncoder()
	e.CollectRoles(roles)
	e.WriteString(cm.receiver)
	e.WriteString(cm.function)
	e.WriteStringDict(cm.params)
	e.WriteString(cm.frame.HashCode())
	h := hashHex(e.Bytes())
	e.Release()
	return h
}

func (p *Process) HashCode() string {
	if p.CachedHashCode != "" {
		return p.CachedHashCode
	}
	// referenced collects the roles the state refers to (outside the role
	// list) while its parts are hashed; roles nothing refers to any more
	// are left out of the hash below.
	referenced := make(map[*lib.Role]bool)
	threadHashes := make([]string, len(p.Threads))
	p.CachedThreadHashes = make([]string, len(threadHashes))
	for i, thread := range p.Threads {
		threadHashes[i] = thread.hashCode(referenced)
		// Having a second copy of the thread hashes as the first one
		// will be sorted to create the process hash
		p.CachedThreadHashes[i] = threadHashes[i]
	}
	if p.hasBranches() {
		// Parallel branches: hash the ownership forest, so that which
		// parent waits for which branches is part of the state.
		threadHashes = p.treeThreadHashes(threadHashes, referenced)
		copy(p.CachedThreadHashes, threadHashes)
	}

	e := lib.NewStateEncoder()
	defer e.Release()

	// Use the Current thread's hash first, not the index
	currentThreadHash := ""
	if len(threadHashes) > 0 && p.Current >= 0 {
		currentThreadHash = threadHashes[p.Current]
	}
	e.WriteString(currentThreadHash)

	// Sort the thread hashes to make the hash deterministic. Removed
	// threads leave a nil entry whose hash is "", and those never counted
	// towards the state, so only the non-empty hashes are written.
	sort.Strings(threadHashes)
	live := 0
	for _, hash := range threadHashes {
		if hash != "" {
			live++
		}
	}
	e.WriteUvarint(uint64(live))
	for _, hash := range threadHashes {
		if hash != "" {
			e.WriteString(hash)
		}
	}

	// Include each role's state to distinguish processes with different
	// role states. In value position a role is only its reference, so this
	// is the one place the role's params and fields are hashed.
	heapHash := p.Heap.HashCode()
	for _, r := range p.Heap.CachedRoles {
		referenced[r] = true
	}
	channelMsgKeys := make([]int, 0, len(p.ChannelMessages))
	for k := range p.ChannelMessages {
		channelMsgKeys = append(channelMsgKeys, k)
	}
	sort.Ints(channelMsgKeys)
	var msgHashes []string
	for _, k := range channelMsgKeys {
		for _, message := range p.ChannelMessages[k] {
			msgHashes = append(msgHashes, message.hashCode(referenced))
		}
	}

	// Roles nothing refers to any more (deleted ones) are left out, so a
	// state hashes the same before and after its next clone drops them.
	p.writeReachableRoles(e, referenced)
	// hash the heap variables as well
	e.WriteString(heapHash)

	// The id fresh() last gave out in a rotational domain decides which
	// one it gives out next.
	lastAllocated := make([]string, 0, len(p.RotationalLastAllocated))
	for name := range p.RotationalLastAllocated {
		lastAllocated = append(lastAllocated, name)
	}
	sort.Strings(lastAllocated)
	e.WriteUvarint(uint64(len(lastAllocated)))
	for _, name := range lastAllocated {
		e.WriteString(name)
		e.WriteInt64(p.RotationalLastAllocated[name])
	}

	channelKeys := make([]int, 0, len(p.Channels))
	for k := range p.Channels {
		channelKeys = append(channelKeys, k)
	}
	sort.Ints(channelKeys)
	e.WriteUvarint(uint64(len(channelKeys)))
	for _, k := range channelKeys {
		channel := p.Channels[k]
		e.WriteInt64(int64(k))
		e.WriteString(channel.String())
	}

	m := 0
	for _, k := range channelMsgKeys {
		// TODO: Sort the messages, for unordered channels
		for range p.ChannelMessages[k] {
			e.WriteInt64(int64(k))
			e.WriteString(msgHashes[m])
			m++
		}
	}
	p.CachedHashCode = hashHex(e.Bytes())
	return p.CachedHashCode
}

// treeThreadHashes turns the per-thread hashes of a process with parallel
// branches into hashes of the fork forest. Its nodes are the live threads
// and the ended threads some live branch descends from (ghosts: an ended
// thread's branches still run, and children, descendants and the action's
// slot go by that lineage). A node's subtree hash covers its own hash and
// the sorted multiset of its children's subtree hashes; its context hash adds
// its parent's context hash, which tells a branch of one thread from the
// same branch of another. Each slot gets its context hash, so the sorted
// multiset of them is independent of slot order and ids, and the current
// thread is still named by its own entry.
func (p *Process) treeThreadHashes(own []string, roles map[*lib.Role]bool) []string {
	type node struct {
		own    string
		parent int // Id, 0 for a root
		kids   []int
	}
	nodes := make(map[int]*node)
	for i, t := range p.Threads {
		if t != nil {
			nodes[t.Id] = &node{own: own[i], parent: t.parentId()}
		}
	}
	for _, t := range p.Threads {
		if t == nil {
			continue
		}
		for k, a := range t.Lineage {
			if _, ok := nodes[a.Id]; ok {
				continue
			}
			// A ghost: it has ended, but t descends from it.
			e := lib.NewStateEncoder()
			e.CollectRoles(roles)
			e.WriteString("ghost")
			e.WriteString(a.ForkPath)
			e.WriteUvarint(uint64(a.ForkDepth))
			parent := 0
			if k > 0 {
				parent = t.Lineage[k-1].Id
			} else {
				// The root thread of the run: it holds the slot.
				e.WriteString(t.Action)
				if t.SlotRole != nil {
					e.NoteRole(t.SlotRole)
					e.WriteString(t.SlotRole.RefString())
				} else {
					e.WriteString("")
				}
			}
			nodes[a.Id] = &node{own: hashHex(e.Bytes()), parent: parent}
			e.Release()
		}
	}
	for id, n := range nodes {
		if n.parent != 0 {
			nodes[n.parent].kids = append(nodes[n.parent].kids, id)
		}
	}
	subtree := make(map[int]string, len(nodes))
	var sub func(id int) string
	sub = func(id int) string {
		if h, ok := subtree[id]; ok {
			return h
		}
		n := nodes[id]
		kids := make([]string, 0, len(n.kids))
		for _, c := range n.kids {
			kids = append(kids, sub(c))
		}
		sort.Strings(kids)
		e := lib.NewStateEncoder()
		e.WriteString(n.own)
		e.WriteUvarint(uint64(len(kids)))
		for _, k := range kids {
			e.WriteString(k)
		}
		subtree[id] = hashHex(e.Bytes())
		e.Release()
		return subtree[id]
	}
	context := make(map[int]string, len(nodes))
	var ctx func(id int) string
	ctx = func(id int) string {
		if h, ok := context[id]; ok {
			return h
		}
		n := nodes[id]
		parent := ""
		if n.parent != 0 {
			parent = ctx(n.parent)
		}
		e := lib.NewStateEncoder()
		e.WriteString(sub(id))
		e.WriteString(parent)
		context[id] = hashHex(e.Bytes())
		e.Release()
		return context[id]
	}
	out := make([]string, len(p.Threads))
	for i, t := range p.Threads {
		if t != nil {
			out[i] = ctx(t.Id)
		}
	}
	return out
}

// writeReachableRoles writes the roles of p.Roles that the state refers to,
// directly (referenced: from the state variables, threads and channel
// messages) or through other such roles' params and fields, in p.Roles
// order. Each role's encoding notes the roles it refers to, so reachability
// costs no walk beyond the encoding itself.
func (p *Process) writeReachableRoles(e *lib.StateEncoder, referenced map[*lib.Role]bool) {
	// Usually the state refers to every role directly: write them as they
	// are, with no reachability work.
	all := true
	for _, r := range p.Roles {
		if r != nil && !referenced[r] {
			all = false
			break
		}
	}
	if all {
		live := 0
		for _, r := range p.Roles {
			if r != nil {
				live++
			}
		}
		e.WriteUvarint(uint64(live))
		for _, r := range p.Roles {
			if r != nil {
				e.WriteRole(r)
			}
		}
		return
	}
	type encoded struct {
		bytes []byte
		refs  map[*lib.Role]bool
	}
	encodings := make(map[*lib.Role]encoded, len(p.Roles))
	for _, r := range p.Roles {
		if r == nil {
			continue
		}
		refs := make(map[*lib.Role]bool)
		re := lib.NewStateEncoder()
		re.CollectRoles(refs)
		re.WriteRole(r)
		encodings[r] = encoded{bytes: append([]byte(nil), re.Bytes()...), refs: refs}
		re.Release()
	}
	reached := make(map[*lib.Role]bool, len(p.Roles))
	var queue []*lib.Role
	for r := range referenced {
		if !reached[r] {
			reached[r] = true
			queue = append(queue, r)
		}
	}
	for len(queue) > 0 {
		r := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for next := range encodings[r].refs {
			if !reached[next] {
				reached[next] = true
				queue = append(queue, next)
			}
		}
	}
	live := 0
	for _, r := range p.Roles {
		if r != nil && reached[r] {
			live++
		}
	}
	e.WriteUvarint(uint64(live))
	for _, r := range p.Roles {
		if r != nil && reached[r] {
			e.AppendRaw(encodings[r].bytes)
		}
	}
	// Inside a step, deleted roles still hold their ids (rolesForFork), so
	// two mid-step states differ by which ids are held. Between steps they
	// were pruned and this writes nothing.
	var held []string
	for _, r := range p.Roles {
		if r != nil && !reached[r] {
			held = append(held, fmt.Sprintf("%s#%d", r.Name, r.GetRef()))
		}
	}
	if len(held) > 0 {
		sort.Strings(held)
		e.WriteUvarint(uint64(len(held)))
		for _, h := range held {
			e.WriteString(h)
		}
	}
}
