package modelchecker

import (
	"reflect"
	"testing"

	ast "fizz/proto"

	"go.starlark.net/starlark"
)

func names(links []*Link) []string {
	var out []string
	for _, l := range links {
		out = append(out, l.Name)
	}
	return out
}

func TestFoldChoiceSteps(t *testing.T) {
	a, b, c, d := &Node{}, &Node{}, &Node{}, &Node{}
	path := []*Link{
		{Name: "init", Node: a},
		{Name: "Putter#0.Put", Node: b},
		{Name: "Any:Putter left=1", Node: c},
		{Name: "Any:t=role Getter#0 (fields(awake = False)) ×MANY left=MANY", Node: d},
	}
	got := FoldChoiceSteps(path)
	if len(got) != 2 {
		t.Fatalf("got %d steps, want 2", len(got))
	}
	want := "Putter#0.Put [Putter left=1; t=Getter#0 ×MANY left=MANY]"
	if got[1].Name != want || got[1].Node != d {
		t.Errorf("got %q ending at %p, want %q ending at %p", got[1].Name, got[1].Node, want, d)
	}
	lines := FoldChoiceStepsLines(path)
	wantLines := "Putter#0.Put\n    Putter left=1\n    t=Getter#0 ×MANY left=MANY"
	if len(lines) != 2 || lines[1].Name != wantLines {
		t.Errorf("console form: got %q, want %q", lines[len(lines)-1].Name, wantLines)
	}
	if path[1].Name != "Putter#0.Put" {
		t.Errorf("the input path was changed: %q", path[1].Name)
	}
}

func TestFoldChoiceStepsShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		path []string
		want []string
	}{
		{"choices first in the path stay as they are", []string{"Any:x=1", "Any:y=2", "A", "Any:z=3"}, []string{"Any:x=1", "Any:y=2", "A [z=3]"}},
		{"each step keeps its own choices", []string{"A", "Any:x=1", "B", "Any:x=2"}, []string{"A [x=1]", "B [x=2]"}},
		{"a continuation's choice stays with it", []string{"A", "thread-0", "Any:x=1"}, []string{"A", "thread-0 [x=1]"}},
		{"oneof blocks and parallel for fold too", []string{"A", "Stmt:1", "For:2", "Any:x=1"}, []string{"A [Stmt:1; For:2; x=1]"}},
		{"brackets in a value", []string{"A", "Any:x=[1, 2]", "Any:y=[3]"}, []string{"A [x=[1, 2]; y=[3]]"}},
		{"crash is a step", []string{"A", "crash", "Any:x=1"}, []string{"A", "crash [x=1]"}},
		{"a checkpoint stays a step", []string{"A", "Any:x=1", "checkpoint", "Any:y=2"}, []string{"A [x=1]", "checkpoint [y=2]"}},
	} {
		var path []*Link
		for i, n := range tc.path {
			path = append(path, &Link{Name: n, Node: &Node{}})
			if i == 1 {
				path = append(path, nil) // nil links are skipped
			}
		}
		if got := names(FoldChoiceSteps(path)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFoldChoiceStepsKeepsWhatLinksCarry(t *testing.T) {
	msg1, msg2 := &ast.Message{}, &ast.Message{}
	end := &Node{}
	path := []*Link{
		{Name: "A", Type: "action", Action: "A", ReqId: 2, Fairness: ast.FairnessLevel_FAIRNESS_LEVEL_FAULT,
			Prints: []string{"before"},
			Labels: []string{"l1"}, Messages: []*ast.Message{msg1}, FailedInvariants: map[int][]int{0: {1}},
			Returns: starlark.StringDict{"r": starlark.MakeInt(1), "s": starlark.MakeInt(1)}, Weight: 0.5},
		{Name: "Any:x=1", Node: end, ThreadsMap: map[int]int{0: 9}, Labels: []string{"l2"}, Messages: []*ast.Message{msg2},
			Prints:           []string{"after"},
			FailedInvariants: map[int][]int{0: {2}}, Returns: starlark.StringDict{"r": starlark.MakeInt(2)}, Weight: 0.5},
		{Name: "Any:y=1", Node: end, ThreadsMap: map[int]int{0: 1}},
	}
	got := FoldChoiceSteps(path)[0]
	if got.Type != "action" || got.Action != "A" || got.ReqId != 2 || got.Fairness != ast.FairnessLevel_FAIRNESS_LEVEL_FAULT {
		t.Errorf("the step's own fields: got type %q action %q thread %d fairness %v", got.Type, got.Action, got.ReqId, got.Fairness)
	}
	if got.Node != end || !reflect.DeepEqual(got.ThreadsMap, map[int]int{0: 1}) {
		t.Errorf("end node or threads map not the choice's")
	}
	if got.Weight != 0.25 {
		t.Errorf("Weight: got %v, want 0.25", got.Weight)
	}
	if want := (starlark.StringDict{"r": starlark.MakeInt(2), "s": starlark.MakeInt(1)}); got.Returns.String() != want.String() {
		t.Errorf("Returns: got %v, want %v (the later value wins)", got.Returns, want)
	}
	if !reflect.DeepEqual(got.Labels, []string{"l1", "l2"}) {
		t.Errorf("Labels: got %v", got.Labels)
	}
	for _, link := range []*Link{got, mergeCollapsedLink(path[0], path[1])} {
		if !reflect.DeepEqual(link.Prints, []string{"before", "after"}) {
			t.Errorf("Prints: got %v", link.Prints)
		}
	}
	if len(got.Messages) != 2 || got.Messages[0] != msg1 || got.Messages[1] != msg2 {
		t.Errorf("Messages: got %v", got.Messages)
	}
	if !reflect.DeepEqual(got.FailedInvariants, map[int][]int{0: {1, 2}}) {
		t.Errorf("FailedInvariants: got %v", got.FailedInvariants)
	}
	if len(path[0].Labels) != 1 || len(path[1].Labels) != 1 {
		t.Errorf("the input links were changed")
	}
}

func TestShortChoice(t *testing.T) {
	for in, want := range map[string]string{
		"t=role Getter#0 (fields(awake = False))":                     "t=Getter#0",
		"t=role Node#3 (params(id = 3),fields(log = (1, (2, 3))))":    "t=Node#3",
		"pair=(role A#0 (fields(x = 1)), role B#1 (fields(y = (2))))": "pair=(A#0, B#1)",
		"x=1":                      "x=1",
		"t=role Broken#0 (fields(": "t=Broken#0 (fields(",
	} {
		if got := shortChoice(in); got != want {
			t.Errorf("shortChoice(%q) = %q, want %q", in, got, want)
		}
	}
}
