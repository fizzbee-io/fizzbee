package lib

import (
	"fmt"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"math"
)

var ItertoolsModule = &starlarkstruct.Module{
	Name: "itertools",
	Members: starlark.StringDict{
		"chain":                         starlark.NewBuiltin("chain", itertoolsChain),
		"combinations":                  starlark.NewBuiltin("combinations", itertoolsCombinations),
		"permutations":                  starlark.NewBuiltin("permutations", itertoolsPermutations),
		"product":                       starlark.NewBuiltin("product", itertoolsProduct),
		"combinations_with_replacement": starlark.NewBuiltin("combinations_with_replacement", itertoolsCombinationsWithReplacement),
	},
}

func itertoolsChain(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var iterables []starlark.Iterable
	if err := starlark.UnpackArgs("chain", args, kwargs, "*", &iterables); err != nil {
		return nil, err
	}
	var result []starlark.Value
	for _, iterable := range iterables {
		iter := iterable.Iterate()
		defer iter.Done()
		var v starlark.Value
		for iter.Next(&v) {
			result = append(result, v)
		}
	}
	return starlark.NewList(result), nil
}

func itertoolsCombinations(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var iterable starlark.Iterable
	var r int
	if err := starlark.UnpackArgs("combinations", args, kwargs, "iterable", &iterable, "r", &r); err != nil {
		return nil, err
	}

	items := []starlark.Value{}
	iter := iterable.Iterate()
	defer iter.Done()
	var v starlark.Value
	for iter.Next(&v) {
		items = append(items, v)
	}
	n := len(items)
	if r > n || r < 0 {
		return starlark.NewList(nil), nil
	}

	var result []starlark.Value
	var comb func(start int, curr []int)
	comb = func(start int, curr []int) {
		if len(curr) == r {
			comb := make([]starlark.Value, r)
			for i, idx := range curr {
				comb[i] = items[idx]
			}
			result = append(result, starlark.Tuple(comb))
			return
		}
		for i := start; i <= n-(r-len(curr)); i++ {
			comb(i+1, append(curr, i))
		}
	}
	comb(0, []int{})
	return starlark.NewList(result), nil
}

func itertoolsPermutations(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var iterable starlark.Iterable
	var r int
	if err := starlark.UnpackArgs("permutations", args, kwargs, "iterable", &iterable, "r", &r); err != nil {
		return nil, err
	}

	items := []starlark.Value{}
	iter := iterable.Iterate()
	defer iter.Done()
	var v starlark.Value
	for iter.Next(&v) {
		items = append(items, v)
	}
	n := len(items)
	if r > n || r < 0 {
		return starlark.NewList(nil), nil
	}

	var result []starlark.Value
	used := make([]bool, n)
	curr := []int{}

	var permute func()
	permute = func() {
		if len(curr) == r {
			p := make([]starlark.Value, r)
			for i, idx := range curr {
				p[i] = items[idx]
			}
			result = append(result, starlark.Tuple(p))
			return
		}
		for i := 0; i < n; i++ {
			if !used[i] {
				used[i] = true
				curr = append(curr, i)
				permute()
				curr = curr[:len(curr)-1]
				used[i] = false
			}
		}
	}
	permute()
	return starlark.NewList(result), nil
}

// itertoolsProduct implements itertools.product(*iterables, repeat=1) with
// Python's semantics: the result is the cartesian product of the iterables,
// with the sequence of iterables repeated `repeat` times. repeat=0, or no
// iterables, yields a single empty tuple. A negative repeat is an error, as
// in Python. Tuples are emitted in lexicographic order of the input
// positions (the rightmost element advances fastest).
func itertoolsProduct(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	repeat := 1
	for _, kv := range kwargs {
		name := string(kv[0].(starlark.String))
		if name != "repeat" {
			return nil, fmt.Errorf("product: unexpected keyword argument %q", name)
		}
		if err := starlark.AsInt(kv[1], &repeat); err != nil {
			return nil, fmt.Errorf("product: repeat: %w", err)
		}
	}
	if repeat < 0 {
		return nil, fmt.Errorf("product: repeat argument cannot be negative")
	}

	// Materialize all iterables once, as Python does, before repeating.
	pools := make([][]starlark.Value, len(args))
	for i, arg := range args {
		it, ok := arg.(starlark.Iterable)
		if !ok {
			return nil, fmt.Errorf("product: argument %d is not iterable", i)
		}
		iter := it.Iterate()
		var v starlark.Value
		for iter.Next(&v) {
			pools[i] = append(pools[i], v)
		}
		iter.Done()
	}
	// As in CPython, a tuple width that overflows is an error rather than a
	// crash. With no iterables the width is 0 whatever repeat is.
	if len(pools) > 0 && repeat > math.MaxInt/len(pools) {
		return nil, fmt.Errorf("product: repeat argument too large")
	}
	var all [][]starlark.Value
	if len(pools) > 0 {
		all = make([][]starlark.Value, 0, len(pools)*repeat)
		for r := 0; r < repeat; r++ {
			all = append(all, pools...)
		}
	}
	for _, pool := range all {
		if len(pool) == 0 {
			return starlark.NewList(nil), nil
		}
	}

	// Odometer over indices. Each tuple gets its own backing array, so
	// tuples never alias each other.
	var result []starlark.Value
	idx := make([]int, len(all))
	for {
		tup := make(starlark.Tuple, len(all))
		for i, j := range idx {
			tup[i] = all[i][j]
		}
		result = append(result, tup)
		k := len(all) - 1
		for ; k >= 0; k-- {
			idx[k]++
			if idx[k] < len(all[k]) {
				break
			}
			idx[k] = 0
		}
		if k < 0 {
			break
		}
	}
	return starlark.NewList(result), nil
}

func itertoolsCombinationsWithReplacement(thread *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var iterable starlark.Iterable
	var r int
	if err := starlark.UnpackArgs("combinations_with_replacement", args, kwargs, "iterable", &iterable, "r", &r); err != nil {
		return nil, err
	}

	items := []starlark.Value{}
	iter := iterable.Iterate()
	defer iter.Done()
	var v starlark.Value
	for iter.Next(&v) {
		items = append(items, v)
	}
	n := len(items)
	if r < 0 || n == 0 {
		return starlark.NewList(nil), nil
	}

	var result []starlark.Value
	var comb func(start int, curr []int)
	comb = func(start int, curr []int) {
		if len(curr) == r {
			comb := make([]starlark.Value, r)
			for i, idx := range curr {
				comb[i] = items[idx]
			}
			result = append(result, starlark.Tuple(comb))
			return
		}
		for i := start; i < n; i++ {
			comb(i, append(curr, i)) // allow same index
		}
	}
	comb(0, []int{})
	return starlark.NewList(result), nil
}
