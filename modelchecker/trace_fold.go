package modelchecker

import (
	"regexp"
	"strings"
)

// FoldChoiceSteps returns the failure path for display, with each choice
// step ("Any:x=v", a oneof or a MANY group split) folded into the step
// before it: "Getter#0.Get" then "Any:Getter left=1" shows as one step,
// "Getter#0.Get [Getter left=1]", ending at the state after the choice.
// The links are copied; the path and the graph are not changed.
func FoldChoiceSteps(path []*Link) []*Link {
	return foldChoiceSteps(path, appendChoice)
}

// FoldChoiceStepsLines is FoldChoiceSteps for the console: each choice goes
// on its own indented line under the step's action, so a long chosen value
// does not hide the action.
//
//	Getter#0.Get
//	    Getter left=1
//	    t=Putter#0
func FoldChoiceStepsLines(path []*Link) []*Link {
	return foldChoiceSteps(path, func(name, choice string) string {
		return name + "\n    " + choice
	})
}

func foldChoiceSteps(path []*Link, join func(name, choice string) string) []*Link {
	out := make([]*Link, 0, len(path))
	for _, link := range path {
		if link == nil {
			continue
		}
		if len(out) > 0 && strings.HasPrefix(link.Name, "Any:") {
			prev := out[len(out)-1]
			merged := *link
			merged.Name = join(prev.Name, shortChoice(strings.TrimPrefix(link.Name, "Any:")))
			out[len(out)-1] = &merged
			continue
		}
		out = append(out, link)
	}
	return out
}

func appendChoice(name, choice string) string {
	if strings.HasSuffix(name, "]") {
		return name[:len(name)-1] + "; " + choice + "]"
	}
	return name + " [" + choice + "]"
}

var (
	roleWithFields = regexp.MustCompile(`role (\S+#\d+) \(fields\([^()]*\)\)`)
	bareRole       = regexp.MustCompile(`role (\S+#\d+)`)
	populationVal  = regexp.MustCompile(`population\(\[([^\[\]]*)\]\)`)
	roleName       = regexp.MustCompile(`(\w+)#\d+`)
)

// shortChoice shortens the values a choice prints: a role as its name,
// without its fields, and a population as {members}.
func shortChoice(s string) string {
	s = roleWithFields.ReplaceAllString(s, "$1")
	s = bareRole.ReplaceAllString(s, "$1")
	s = populationVal.ReplaceAllStringFunc(s, func(m string) string {
		return "{" + strings.Join(roleNamesIn(m), ", ") + "}"
	})
	return s
}

// roleNamesIn lists the role names in a population's text once each, in
// order: "population([Getter#0 ×MANY, Getter#14 ×1])" gives [Getter]. The
// instance ids and copy counts say nothing to a reader of a choice.
func roleNamesIn(pop string) []string {
	var names []string
	seen := map[string]bool{}
	for _, m := range roleName.FindAllStringSubmatch(pop, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			names = append(names, m[1])
		}
	}
	return names
}
