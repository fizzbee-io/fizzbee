package lib

import (
	"math/rand"
	"strings"
	"testing"

	"go.starlark.net/starlark"
)

func evalItertools(t *testing.T, expr string) (starlark.Value, error) {
	t.Helper()
	thread := &starlark.Thread{Name: "itertools_test"}
	env := starlark.StringDict{"itertools": ItertoolsModule}
	return starlark.Eval(thread, "<expr>", expr, env)
}

// Expected values were produced by CPython 3's itertools.product, with
// repr() quotes switched to Starlark's double quotes. They pin both the
// set of tuples and their order.
func TestItertoolsProductMatchesPython(t *testing.T) {
	cases := []struct{ expr, want string }{
		{`itertools.product([1, 2], repeat=2)`, `[(1, 1), (1, 2), (2, 1), (2, 2)]`},
		{`itertools.product(["a", "b"], [0, 1], repeat=2)`, `[("a", 0, "a", 0), ("a", 0, "a", 1), ("a", 0, "b", 0), ("a", 0, "b", 1), ("a", 1, "a", 0), ("a", 1, "a", 1), ("a", 1, "b", 0), ("a", 1, "b", 1), ("b", 0, "a", 0), ("b", 0, "a", 1), ("b", 0, "b", 0), ("b", 0, "b", 1), ("b", 1, "a", 0), ("b", 1, "a", 1), ("b", 1, "b", 0), ("b", 1, "b", 1)]`},
		{`itertools.product([1, 2], repeat=0)`, `[()]`},
		{`itertools.product(repeat=3)`, `[()]`},
		{`itertools.product()`, `[()]`},
		{`itertools.product([1, 2], [], repeat=2)`, `[]`},
		{`itertools.product([], repeat=0)`, `[()]`},
		{`itertools.product([1, 2], repeat=1)`, `[(1,), (2,)]`},
		{`itertools.product([1, 2])`, `[(1,), (2,)]`},
		{`itertools.product([1, 2], [3, 4], [5, 6], [7, 8])`, `[(1, 3, 5, 7), (1, 3, 5, 8), (1, 3, 6, 7), (1, 3, 6, 8), (1, 4, 5, 7), (1, 4, 5, 8), (1, 4, 6, 7), (1, 4, 6, 8), (2, 3, 5, 7), (2, 3, 5, 8), (2, 3, 6, 7), (2, 3, 6, 8), (2, 4, 5, 7), (2, 4, 5, 8), (2, 4, 6, 7), (2, 4, 6, 8)]`},
		{`itertools.product([0, 1], repeat=4)`, `[(0, 0, 0, 0), (0, 0, 0, 1), (0, 0, 1, 0), (0, 0, 1, 1), (0, 1, 0, 0), (0, 1, 0, 1), (0, 1, 1, 0), (0, 1, 1, 1), (1, 0, 0, 0), (1, 0, 0, 1), (1, 0, 1, 0), (1, 0, 1, 1), (1, 1, 0, 0), (1, 1, 0, 1), (1, 1, 1, 0), (1, 1, 1, 1)]`},
		// No iterables: width 0 for any repeat, and no work proportional to it.
		{`itertools.product(repeat=4611686018427387904)`, `[()]`},
		{`itertools.product([1, 2, 3], [4], repeat=2)`, `[(1, 4, 1, 4), (1, 4, 2, 4), (1, 4, 3, 4), (2, 4, 1, 4), (2, 4, 2, 4), (2, 4, 3, 4), (3, 4, 1, 4), (3, 4, 2, 4), (3, 4, 3, 4)]`},
	}
	for _, c := range cases {
		got, err := evalItertools(t, c.expr)
		if err != nil {
			t.Errorf("%s: unexpected error: %v", c.expr, err)
			continue
		}
		if got.String() != c.want {
			t.Errorf("%s:\n got  %s\n want %s", c.expr, got.String(), c.want)
		}
	}
}

func TestItertoolsProductErrors(t *testing.T) {
	cases := []struct{ expr, wantErr string }{
		{`itertools.product([1, 2], repeat=-1)`, "repeat argument cannot be negative"},
		{`itertools.product([1, 2], repeat="2")`, "repeat"},
		{`itertools.product([1, 2], times=2)`, "unexpected keyword argument"},
		{`itertools.product(1)`, "not iterable"},
		// Width overflows int64; CPython raises OverflowError here too.
		{`itertools.product([1, 2], [3], repeat=4611686018427387904)`, "repeat argument too large"},
	}
	for _, c := range cases {
		_, err := evalItertools(t, c.expr)
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: got error %v, want one containing %q", c.expr, err, c.wantErr)
		}
	}
}

// Property test against an independent reference: the i-th tuple of a
// product is the mixed-radix decoding of i over the (repeated) pools, with
// the last pool as the least significant digit. Every tuple is checked after
// the whole result is built, so a tuple overwritten later through shared
// storage (an earlier implementation appended to a shared accumulator) shows
// up as a wrong value.
func TestItertoolsProductProperty(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for iter := 0; iter < 500; iter++ {
		nPools := rng.Intn(4)
		repeat := rng.Intn(4)
		args := make(starlark.Tuple, nPools)
		pools := make([][]starlark.Value, nPools)
		for i := range args {
			size := rng.Intn(4)
			for j := 0; j < size; j++ {
				pools[i] = append(pools[i], starlark.MakeInt(rng.Intn(100)))
			}
			args[i] = starlark.NewList(append([]starlark.Value(nil), pools[i]...))
		}
		kwargs := []starlark.Tuple{{starlark.String("repeat"), starlark.MakeInt(repeat)}}
		got, err := itertoolsProduct(nil, nil, args, kwargs)
		if err != nil {
			t.Fatalf("pools=%v repeat=%d: %v", pools, repeat, err)
		}

		var all [][]starlark.Value
		for r := 0; r < repeat; r++ {
			all = append(all, pools...)
		}
		total := 1
		for _, p := range all {
			total *= len(p)
		}
		list := got.(*starlark.List)
		if list.Len() != total {
			t.Fatalf("pools=%v repeat=%d: got %d tuples, want %d", pools, repeat, list.Len(), total)
		}
		for i := 0; i < total; i++ {
			want := make(starlark.Tuple, len(all))
			rem := i
			for k := len(all) - 1; k >= 0; k-- {
				want[k] = all[k][rem%len(all[k])]
				rem /= len(all[k])
			}
			eq, err := starlark.Equal(list.Index(i), want)
			if err != nil || !eq {
				t.Fatalf("pools=%v repeat=%d: tuple %d = %v, want %v", pools, repeat, i, list.Index(i), want)
			}
		}
	}
}
