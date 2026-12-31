package modelchecker

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"go.starlark.net/starlark"
)

// FoldChoiceSteps returns the failure path for display, with each choice
// link folded into the step it was made in: "Delete" then "Any:id=0"
// shows as one step, "Delete [id=0]", ending at the state after the
// choice. The links are copied; the path and the graph are not changed.
//
// A choice link is a fork inside a step: "Any:x=v" (a oneof or any, or
// a split of a MANY thread or role group), "Stmt:N" (a branch of a oneof
// block) and "For:v" (an iteration of a parallel for). The model checker
// adds one only while the step that forked is still running, so the link
// before it in a path is always that step's action or continuation link,
// or a choice link already folded into it. The states between the links
// are the middle of one step, where no other thread can run; the json
// keeps them. A choice link with no step before it (a path that starts
// with one) is kept as it is, and so are the choice links after it: no
// step is known to own them.
func FoldChoiceSteps(path []*Link) []*Link {
	return foldChoiceSteps(path, func(name, choice string, first bool) string {
		if first {
			return name + " [" + choice + "]"
		}
		return strings.TrimSuffix(name, "]") + "; " + choice + "]"
	})
}

// FoldChoiceStepsLines is FoldChoiceSteps for the console: each choice goes
// on its own indented line under the step's action, so a long chosen value
// does not hide the action.
//
//	Getter#0.Get
//	    id=0
//	    t=Putter#0
func FoldChoiceStepsLines(path []*Link) []*Link {
	return foldChoiceSteps(path, func(name, choice string, _ bool) string {
		return name + "\n    " + choice
	})
}

// isChoiceLink reports whether a link is a choice to fold into its step.
// A "checkpoint" link is a fork inside a step too, but it is not folded:
// the spec writer puts a checkpoint where they want the trace to show the
// state, so it stays a step of its own, and the choices after it fold
// into it.
func isChoiceLink(name string) bool {
	return strings.HasPrefix(name, "Any:") || strings.HasPrefix(name, "Stmt:") || strings.HasPrefix(name, "For:")
}

// choiceText is how a choice link reads inside its step: "Any:" dropped,
// "Stmt:" and "For:" kept, as the rest says nothing alone.
func choiceText(name string) string {
	return shortChoice(strings.TrimPrefix(name, "Any:"))
}

func foldChoiceSteps(path []*Link, join func(name, choice string, first bool) string) []*Link {
	out := make([]*Link, 0, len(path))
	choices := 0    // choices folded into out's last link
	inStep := false // out's last link is a step, with its choices folded in
	for _, link := range path {
		if link == nil {
			continue
		}
		if !isChoiceLink(link.Name) || !inStep {
			out = append(out, link)
			choices = 0
			inStep = !isChoiceLink(link.Name)
			continue
		}
		// The choice's label names values in the frame of the state the
		// step reached; the step's renaming brings it into the frame the
		// step left, which the folded link's label is in.
		step := out[len(out)-1]
		out[len(out)-1] = foldLink(step, link, join(step.Name, choiceText(renameLabel(link.Name, step.SymRename)), choices == 0))
		choices++
	}
	return out
}

// foldLink is the step link step followed by its choice link. The step
// owns what describes the step: its type, action, owner, fairness and
// thread (ReqId). The choice owns what describes where the step got to:
// the end node, the choice's fairness and the threads map. Labels,
// messages and collapsed-step names are joined in order; failed
// invariants are joined; returns are joined, a later link's value winning
// on a name both set (an action's return is set when it ends, so it is
// the later one); weights multiply, as they do along a collapsed path.
// The renamings compose: the choice's, then the step's.
func foldLink(step, choice *Link, name string) *Link {
	merged := *step
	merged.Name = name
	merged.Node = choice.Node
	merged.SymRename = choice.SymRename.then(step.SymRename)
	merged.ChoiceFairness = choice.ChoiceFairness
	merged.ThreadsMap = choice.ThreadsMap
	merged.Prints = slices.Concat(step.Prints, choice.Prints)
	merged.Labels = append(append([]string(nil), step.Labels...), choice.Labels...)
	merged.Messages = append(append(step.Messages[:0:0], step.Messages...), choice.Messages...)
	merged.Choices = append(append([]string(nil), step.Choices...), choice.Choices...)
	if step.Weight != 0 || choice.Weight != 0 {
		merged.Weight = linkWeight(step) * linkWeight(choice)
	}
	if len(step.Returns) > 0 || len(choice.Returns) > 0 {
		merged.Returns = maps.Clone(step.Returns)
		if merged.Returns == nil {
			merged.Returns = starlark.StringDict{}
		}
		// The choice's returns are in the frame of the state the step
		// reached, like its label.
		for k, v := range displayValues(choice.Returns, step.SymRename, nil) {
			merged.Returns[k] = v
		}
	}
	if len(step.FailedInvariants) > 0 || len(choice.FailedInvariants) > 0 {
		merged.FailedInvariants = map[int][]int{}
		for _, m := range []map[int][]int{step.FailedInvariants, choice.FailedInvariants} {
			for k, v := range m {
				merged.FailedInvariants[k] = append(merged.FailedInvariants[k], v...)
			}
		}
	}
	return &merged
}

var roleStart = regexp.MustCompile(`role (\S+#\d+) \(`)

// shortChoice prints a role in a choice as its reference, "Getter#0",
// without its params and fields: the state under the step shows them.
func shortChoice(s string) string {
	var b strings.Builder
	for {
		m := roleStart.FindStringSubmatchIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:m[0]])
		b.WriteString(s[m[2]:m[3]])
		// Skip the parenthesized params and fields, nested parentheses and
		// all. Unbalanced text is kept as it is.
		depth, end := 0, -1
		for i := m[1] - 1; i < len(s); i++ {
			switch s[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				end = i + 1
				break
			}
		}
		if end < 0 {
			b.WriteString(s[m[3]:])
			return b.String()
		}
		s = s[end:]
	}
}
