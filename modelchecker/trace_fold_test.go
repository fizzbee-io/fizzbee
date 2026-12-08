package modelchecker

import "testing"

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

func TestShortChoicePopulation(t *testing.T) {
	got := shortChoice("pool=population([role Getter#0 (fields(awake = False)) ×MANY, role Getter#14 (fields(awake = True)) ×1])")
	if want := "pool={Getter}"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
