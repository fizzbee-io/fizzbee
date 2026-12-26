package modelchecker

import "slices"

// SymRenaming renames symmetric values: prefix -> old id -> new id. Values
// not listed are unchanged. A nil renaming is the identity.
//
// It is a finite-support permutation that keeps track of which held value
// is which across canonicalized states. That is the whole meaning of a
// nominal renaming. For ordinal, interval and rotational values it only
// pairs the values a state holds; it is not the domain transformation
// (rank squash, shift, rotation) behind them, so code that needs those
// semantics, such as liveness over ordinal domains, needs a typed
// representation instead.
type SymRenaming map[string]map[int64]int64

// inverse returns r's inverse.
func (r SymRenaming) inverse() SymRenaming {
	inv := SymRenaming{}
	for prefix, m := range r {
		im := make(map[int64]int64, len(m))
		for k, v := range m {
			im[v] = k
		}
		inv[prefix] = im
	}
	return inv
}

// completed extends each map of r, a one-to-one map from the stored
// node's values to the successor's, to a permutation of the values it
// names: a value only the successor uses maps to a value only the stored
// node uses, in id order. Renamings compose exactly only as permutations;
// composing the partial maps can send two values to one (two variables
// holding the same id in a printed trace).
func (r SymRenaming) completed() SymRenaming {
	if r == nil {
		return nil
	}
	out := SymRenaming{}
	for prefix, m := range r {
		nm := make(map[int64]int64, len(m))
		img := map[int64]bool{}
		for k, v := range m {
			nm[k] = v
			img[v] = true
		}
		var from, to []int64
		for _, v := range m {
			if _, ok := m[v]; !ok {
				from = append(from, v)
			}
		}
		for k := range m {
			if !img[k] {
				to = append(to, k)
			}
		}
		slices.Sort(from)
		slices.Sort(to)
		for i := range from {
			nm[from[i]] = to[i]
		}
		out[prefix] = nm
	}
	return out.trim()
}

// then returns the renaming that applies r, then o.
func (r SymRenaming) then(o SymRenaming) SymRenaming {
	rinv := r.inverse()
	out := SymRenaming{}
	for prefix, m := range r {
		om := o[prefix]
		nm := make(map[int64]int64, len(m))
		for k, v := range m {
			if w, ok := om[v]; ok {
				v = w
			}
			nm[k] = v
		}
		out[prefix] = nm
	}
	for prefix, om := range o {
		nm := out[prefix]
		if nm == nil {
			nm = map[int64]int64{}
			out[prefix] = nm
		}
		for k, v := range om {
			if _, mapped := r[prefix][k]; mapped {
				continue
			}
			// r sends k elsewhere unless k is also one of r's images; a
			// value r leaves alone is k itself.
			if _, isImage := rinv[prefix][k]; isImage {
				continue
			}
			nm[k] = v
		}
	}
	return out.trim()
}

// trim drops identity entries, and returns nil for the identity renaming.
func (r SymRenaming) trim() SymRenaming {
	out := SymRenaming{}
	for prefix, m := range r {
		for k, v := range m {
			if k != v {
				if out[prefix] == nil {
					out[prefix] = map[int64]int64{}
				}
				out[prefix][k] = v
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
