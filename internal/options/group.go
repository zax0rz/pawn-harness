package options

import "strings"

// Groups arranges a menu as a short first choice and a second one. Without
// item types every carried thing can be tried with every item verb, so a flat
// menu grows with verbs times things. Exits stay separate choices. Other
// options are grouped by the first word of their command. No option is lost.
func Groups(m Menu) []Group {
	var out []Group
	index := map[string]int{}
	for _, o := range m.Options {
		name, _, _ := strings.Cut(o.Command, " ")
		key := "verb " + name
		if o.TargetKind == TargetExit {
			name = o.Command
			key = "exit " + name
		}
		i, ok := index[key]
		if !ok {
			i = len(out)
			index[key] = i
			out = append(out, Group{Name: name})
		}
		out[i].Options = append(out[i].Options, o)
	}
	return out
}
