package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dcoldeira/froe/internal/agent"
	"github.com/dcoldeira/froe/internal/perms"
)

// chatView draws a run for `froe chat`: the answer as formatted text, each
// tool call as one readable line. `froe do` keeps the plain renderer, whose
// stdout is meant to be piped.
//
// Everything goes to os.Stderr, which the screen has pointed at itself.
type chatView struct {
	st     style
	scr    *screen
	reason bool

	mu    sync.Mutex
	gap   bool   // the last thing written was a blank line
	tool  string // the call in progress
	args  string
	asked bool // ask has already shown the call in progress
}

const maxOutputLines = 6

func (v *chatView) print(s string) { fmt.Fprint(os.Stderr, s) }

// space leaves one blank line before a new block.
func (v *chatView) space() {
	if !v.gap {
		v.print("\n")
		v.gap = true
	}
}

func (v *chatView) line(s string) {
	v.print(s + "\n")
	v.gap = false
}

// user shows a submitted prompt as a block of its own.
func (v *chatView) user(text string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.space()
	for _, l := range strings.Split(clean(text), "\n") {
		v.line(v.st.blue("┃") + " " + l)
	}
	v.space()
}

// run draws one run's events. footer names what answered, for the last line.
func (v *chatView) run(ctx context.Context, events <-chan agent.Event, footer string, out **agent.Metrics) error {
	var md *markdown
	endText := func() {
		if md != nil {
			md.flush()
			v.gap = md.blank || (!md.written && v.gap)
			md = nil
		}
	}
	thinking := false
	defer v.scr.setActivity("")

	for {
		var ev agent.Event
		var ok bool
		select {
		case <-ctx.Done():
			v.mu.Lock()
			defer v.mu.Unlock()
			endText()
			v.space()
			v.line("  " + v.st.dim("stopped"))
			return nil
		case ev, ok = <-events:
			if !ok {
				return nil
			}
		}

		v.mu.Lock()
		if thinking && ev.Kind != agent.KindReasoning {
			v.line("")
			v.gap, thinking = true, false
		}
		switch ev.Kind {
		case agent.KindText:
			if md == nil {
				if strings.TrimSpace(ev.Text) == "" {
					break
				}
				v.space()
				md = &markdown{st: v.st, out: v.print}
				ev.Text = strings.TrimLeft(ev.Text, "\n")
			}
			md.feed(ev.Text)

		case agent.KindReasoning:
			if v.reason {
				if !thinking {
					endText()
					v.space()
					v.print("  ")
					thinking = true
				}
				v.print(v.st.dim(strings.ReplaceAll(clean(ev.Text), "\n", " ")))
			}

		case agent.KindToolStart:
			endText()
			v.tool, v.args, v.asked = ev.Tool, ev.Args, false
			icon, title := toolTitle(ev.Tool, ev.Args)
			first, _, _ := strings.Cut(title, "\n")
			v.scr.setActivity(icon + " " + first)

		case agent.KindToolResult:
			endText()
			v.scr.setActivity("")
			if strings.HasPrefix(ev.Tool, "(") {
				v.nudge(ev.Tool, ev.Result)
				break
			}
			v.result(ev.Tool, ev.Result)
			v.tool = ""

		case agent.KindToolDenied:
			endText()
			v.scr.setActivity("")
			if !v.asked && v.tool != "" {
				v.call(v.tool, v.args)
			}
			v.line("    " + v.st.yellow("declined"))
			v.tool = ""

		case agent.KindError, agent.KindDone:
			endText()
			if ev.Metrics != nil {
				if out != nil {
					*out = ev.Metrics
				}
				v.space()
				if s := changedFiles(v.st, *ev.Metrics, ev.Kind == agent.KindError); s != "" {
					v.line(s)
				}
				v.line(v.footer(footer, *ev.Metrics))
			}
			v.mu.Unlock()
			if ev.Kind == agent.KindError {
				return ev.Err
			}
			return nil
		}
		v.mu.Unlock()
	}
}

// call writes the line that names a tool call.
func (v *chatView) call(tool, args string) {
	icon, title := toolTitle(tool, args)
	first, more, multi := strings.Cut(title, "\n")
	if multi {
		first += v.st.dim(" " + moreLines(strings.Count(more, "\n")+1))
	}
	v.line("  " + v.st.dim(icon) + " " + first)
}

func (v *chatView) result(tool, result string) {
	result = strings.TrimRight(clean(result), "\n")
	failed := strings.HasPrefix(result, "error:") || (tool == "bash" && strings.HasPrefix(result, "exit status"))

	if v.tool == "" {
		v.tool = tool // refused before it started
	}
	if !v.asked {
		v.call(v.tool, v.args)
	}
	switch {
	case failed:
		v.output(result, v.st.red)
	case tool == "bash":
		if result != "(no output)" {
			v.output(result, v.st.dim)
		}
	case tool == "glob" || tool == "grep":
		n := 0
		for _, l := range strings.Split(result, "\n") {
			if l != "" && !strings.HasPrefix(l, "(") {
				n++
			}
		}
		switch {
		case n == 0 || strings.HasPrefix(strings.ToLower(result), "no "):
			v.line("    " + v.st.dim("nothing found"))
		case n == 1:
			v.line("    " + v.st.dim("1 result"))
		default:
			v.line("    " + v.st.dim(fmt.Sprintf("%d results", n)))
		}
	}
}

// output shows the start of a tool's output, line by line as it was.
func (v *chatView) output(text string, colour func(string) string) {
	lines := strings.Split(text, "\n")
	shown := lines
	if len(lines) > maxOutputLines {
		shown = lines[:maxOutputLines]
	}
	for _, l := range shown {
		l = strings.ReplaceAll(l, "\t", "    ")
		v.line("    " + colour(fitWidth(l, 400)))
	}
	if n := len(lines) - len(shown); n > 0 {
		v.line("    " + v.st.dim(moreLines(n)))
	}
}

// nudge reports a check froe made on the model's work.
func (v *chatView) nudge(kind, text string) {
	label := map[string]string{
		"(verify)": "not checked", "(apply)": "not applied", "(retry)": "retry",
		"(leftovers)": "still matching", "(evidence)": "no evidence yet",
		"(checklist)": "not finished", "(parse)": "unreadable tool call", "(done)": "done",
		"(compile)": "does not compile yet",
	}[kind]
	if label == "" {
		label = strings.Trim(kind, "()")
	}
	v.line("  " + v.st.yellow("↺ "+label+":") + " " + v.st.dim(truncate(clean(text), 200)))
}

func (v *chatView) footer(who string, m agent.Metrics) string {
	parts := []string{who, duration(m.Elapsed)}
	if m.ToolCalls > 0 {
		s := fmt.Sprintf("%d tool calls", m.ToolCalls)
		if m.ToolCalls == 1 {
			s = "1 tool call"
		}
		if m.ToolErrors > 0 {
			s += fmt.Sprintf(" (%d failed)", m.ToolErrors)
		}
		parts = append(parts, s)
	}
	parts = append(parts, fmt.Sprintf("%s in, %s out", count(m.PromptTokens), count(m.CompletionTokens)))
	return "  " + v.st.blue("▣") + " " + v.st.dim(strings.Join(parts, " · "))
}

// ask shows what is waiting for approval in full, then reads the answer. It is
// perms.Gate's Prompt.
func (v *chatView) ask(req perms.Request) perms.Decision {
	// The gate asks from the agent's goroutine. Wait for the events before the
	// question to be drawn, so the answer's last words do not land under it.
	for i := 0; i < 50; i++ {
		v.mu.Lock()
		if v.tool == req.Tool && !v.asked {
			break
		}
		v.mu.Unlock()
		if i == 49 {
			v.mu.Lock()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	v.asked = true
	v.space()
	icon, title := "→", req.Summary
	switch req.Tool {
	case "bash":
		icon, title = "$", req.Detail
	case "edit_file":
		icon, title = "←", "Edit "+strings.TrimPrefix(req.Summary, "edit ")
	case "write_file":
		icon, title = "←", "Write "+strings.TrimPrefix(req.Summary, "write ")
	}
	for i, l := range strings.Split(strings.TrimRight(clean(title), "\n"), "\n") {
		if i == 0 {
			v.line("  " + v.st.yellow(icon) + " " + v.st.bold(l))
		} else {
			v.line("    " + v.st.bold(l))
		}
	}
	if req.Tool != "bash" && req.Detail != "" {
		for _, l := range strings.Split(strings.TrimRight(clean(req.Detail), "\n"), "\n") {
			v.line("    " + v.scr.diffLine(req.Tool, strings.ReplaceAll(l, "\t", "    ")))
		}
	}
	v.mu.Unlock()

	d := v.scr.ask(req)
	if d == perms.AlwaysAllow {
		v.mu.Lock()
		v.line("    " + v.st.dim("always allowed from now on"))
		v.mu.Unlock()
	}
	return d
}

// toolTitle says what a call does in a few words, instead of its raw JSON.
func toolTitle(tool, args string) (icon, title string) {
	var a map[string]any
	_ = json.Unmarshal([]byte(args), &a)
	str := func(k string) string {
		if a[k] == nil {
			return ""
		}
		return clean(fmt.Sprint(a[k]))
	}
	in := func(s, k, word string) string {
		if v := str(k); v != "" {
			return s + " " + word + " " + v
		}
		return s
	}
	switch tool {
	case "bash":
		return "$", strings.TrimSpace(str("command"))
	case "read_file":
		t := "Read " + str("path")
		if p := str("pages"); p != "" {
			return "→", t + " pages " + p
		}
		return "→", in(t, "offset", "from line")
	case "edit_file":
		return "←", "Edit " + str("path")
	case "write_file":
		return "←", "Write " + str("path")
	case "glob":
		return "✱", "Find " + str("pattern")
	case "grep":
		return "✱", in(in(fmt.Sprintf("Search %q", str("pattern")), "path", "in"), "glob", "in")
	case "web_search":
		return "✱", fmt.Sprintf("Web search %q", str("query"))
	case "git_log":
		return "→", strings.TrimSpace("Git log " + str("path"))
	case "git_blame":
		return "→", "Git blame " + str("path")
	case "remember":
		return "→", "Remember: " + str("fact")
	}
	return "→", strings.TrimSpace(tool + " " + truncate(clean(args), 100))
}

func moreLines(n int) string {
	if n == 1 {
		return "… +1 line"
	}
	return fmt.Sprintf("… +%d lines", n)
}

func duration(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return clock(d)
}

// clock is a running time in whole seconds.
func clock(d time.Duration) string {
	s := int(d.Seconds())
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dm%02ds", s/60, s%60)
}

// count shortens a token count: 374773 is 375k.
func count(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 10000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprintf("%dk", (n+500)/1000)
}
