package modelchecker

import (
	"maps"
	"regexp"
	"strings"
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
// keeps them.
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
	choices := 0 // choices folded into out's last link
	for _, link := range path {
		if link == nil {
			continue
		}
		if len(out) == 0 || !isChoiceLink(link.Name) {
			out = append(out, link)
			choices = 0
			continue
		}
		out[len(out)-1] = foldLink(out[len(out)-1], link, join(out[len(out)-1].Name, choiceText(link.Name), choices == 0))
		choices++
	}
	return out
}

// foldLink is the step link step followed by its choice link: it ends where
// choice ends and carries what both carry.
func foldLink(step, choice *Link, name string) *Link {
	merged := *choice
	merged.Name = name
	merged.Type = step.Type
	merged.Labels = append(append([]string(nil), step.Labels...), choice.Labels...)
	merged.Messages = append(append(merged.Messages[:0:0], step.Messages...), choice.Messages...)
	if len(step.Returns) > 0 {
		merged.Returns = maps.Clone(step.Returns)
		for k, v := range choice.Returns {
			merged.Returns[k] = v
		}
	}
	if len(step.FailedInvariants) > 0 {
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
