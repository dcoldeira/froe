package report

import (
	"fmt"
	"strings"
)

// Brief is a report squeezed for a model's window: everything up to the steps
// as it is, then one or two lines a step. When that is still over maxBytes the
// middle steps go, because a run is explained by how it started and how it ended.
func Brief(report string, maxBytes int) string {
	head, rest, ok := strings.Cut(report, "\n## Steps\n")
	if !ok {
		return cut(report, maxBytes)
	}
	head = cut(head, maxBytes/2)

	var steps []string
	size := len(head)
	for _, s := range parseSteps(rest) {
		steps = append(steps, s.line())
		size += len(steps[len(steps)-1])
	}
	from, to := len(steps)/3, len(steps)/3 // steps[from:to] are left out
	for size > maxBytes && to-from < len(steps) {
		// Twice as many are kept from the end as from the start: the end is
		// where the run went wrong.
		if from > 0 && 2*from > len(steps)-to {
			from--
			size -= len(steps[from])
		} else {
			size -= len(steps[to])
			to++
		}
	}
	var b strings.Builder
	b.WriteString(head + "\n## Steps, shortened\n\n")
	for i, s := range steps {
		if i >= from && i < to {
			if i == from {
				fmt.Fprintf(&b, "(%d steps left out here)\n", to-from)
			}
			continue
		}
		b.WriteString(s)
	}
	return b.String()
}

// step is a tool call with its result, or something the model or froe said.
type step struct {
	title  string
	blocks []string // the quoted texts: arguments then result, or what was said
	note   string   // froe's own line outside a quote
}

// parseSteps reads the steps back from what Render wrote. Only lines outside a
// quoted block count as structure: a result can hold any Markdown.
func parseSteps(s string) []step {
	var out []step
	fence := ""
	var block []string
	for _, l := range strings.Split(s, "\n") {
		switch {
		case fence != "":
			if l != fence {
				block = append(block, l)
				continue
			}
			if n := len(out); n > 0 {
				out[n-1].blocks = append(out[n-1].blocks, strings.Join(block, "\n"))
			}
			fence, block = "", nil
		case strings.HasPrefix(l, "```"):
			fence = l
		case strings.HasPrefix(l, "### "):
			num, name, _ := strings.Cut(strings.TrimPrefix(l, "### "), ". ")
			out = append(out, step{title: "step " + num + ", " + name})
		case strings.HasPrefix(l, "**"):
			out = append(out, step{title: strings.Trim(l, "*:")})
		case strings.TrimSpace(l) != "" && len(out) > 0:
			out[len(out)-1].note = l
		}
	}
	return out
}

func (s step) line() string {
	var b strings.Builder
	b.WriteString(s.title)
	for i, t := range s.blocks {
		if i == 0 {
			b.WriteString(": " + cut(oneLine(t), 240))
			continue
		}
		// The first line of a result says what came back. The last lines are
		// where an error, or froe's note to the model, would be.
		first, more, _ := strings.Cut(t, "\n")
		b.WriteString("\n   → " + cut(oneLine(first), 160))
		if more = oneLine(more); more != "" {
			if len(more) > 260 {
				more = "… " + strings.ToValidUTF8(more[len(more)-260:], "")
			}
			b.WriteString("\n     " + more)
		}
	}
	if s.note != "" {
		b.WriteString("\n   " + s.note)
	}
	return b.String() + "\n"
}
