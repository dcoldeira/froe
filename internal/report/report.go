// Package report writes down the runs froe gave up on.
//
// A stuck run is the best evidence there is of what froe gets wrong, and it
// used to scroll away. A report is one Markdown file: what was asked, why froe
// stopped, and every step in between, short enough to read. It stays on this
// machine: nothing in froe sends one anywhere.
package report

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dcoldeira/froe/internal/agent"
	"github.com/dcoldeira/froe/internal/provider"
	"github.com/dcoldeira/froe/internal/session"
)

const (
	titlePrefix = "# froe gave up: "
	// The report is for reading; the session has every result in full.
	maxResultLines = 15
	maxResultBytes = 1500
	tailLines      = 4
	// An edit's arguments are the change itself, so they get more room.
	maxArgsBytes = 4000
)

// Run is what a report is made from.
type Run struct {
	When    time.Time
	Reason  string
	Task    string
	Project string
	Commit  string // the project's git commit, "" outside git
	Session string // "" when nothing was stored
	Version string // froe's own
	Model   string
	Effort  string
	Window  int
	Metrics *agent.Metrics
	Steps   []provider.Message // the transcript, the task first
	Closing string             // the answer the model gave when stopped
}

// Dir is where reports live: next to the session database.
func Dir() string { return filepath.Join(filepath.Dir(session.DefaultPath()), "reports") }

// Save writes the report and returns its path. Only the user can read it: it
// quotes the project's code.
func Save(dir string, r Run) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// Names sort by time. Two runs can stop in the same second.
	base := r.When.Format("2006-01-02-150405")
	for n := 1; ; n++ {
		name := base + ".md"
		if n > 1 {
			name = fmt.Sprintf("%s-%d.md", base, n)
		}
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = f.WriteString(Render(r))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return path, err
	}
}

// Render is the report as Markdown.
func Render(r Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s\n\n", titlePrefix, oneLine(r.Reason))
	b.WriteString("This file quotes the project's code and command output. Read it before you share it.\n\n")

	field := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&b, "- %s: %s\n", name, value)
		}
	}
	field("when", r.When.Format("2006-01-02 15:04:05"))
	field("project", r.Project)
	field("commit", r.Commit)
	field("froe", r.Version)
	model := r.Model
	if r.Effort != "" {
		model += ", " + r.Effort + " effort"
	}
	if r.Window > 0 {
		model += fmt.Sprintf(", %d token window", r.Window)
	}
	field("model", model)
	if m := r.Metrics; m != nil {
		field("run", fmt.Sprintf("%d turns, %d tool calls (%d failed), %.0f s",
			m.Turns, m.ToolCalls, m.ToolErrors, m.Elapsed.Seconds()))
		field("files changed, still on disk", strings.Join(m.FilesChanged, ", "))
	}
	if r.Session != "" {
		field("in full", "`froe sessions -show "+r.Session+"`")
	}

	b.WriteString("\n## Task\n\n" + fence(r.Task))
	if c := strings.TrimSpace(r.Closing); c != "" {
		b.WriteString("\n## What the model had when it was stopped\n\n" + fence(c))
	}

	b.WriteString("\n## Steps\n")
	results := map[int]string{}
	steps := r.Steps
	for i, m := range steps {
		if m.Role == provider.RoleTool {
			results[i] = m.Content
		}
	}
	n := 0
	for i, m := range steps {
		switch m.Role {
		case provider.RoleUser:
			if i > 0 { // the first is the task
				b.WriteString("\n**froe told the model:**\n\n" + fence(shorten(m.Content)))
			}
		case provider.RoleAssistant:
			if t := strings.TrimSpace(m.Content); t != "" {
				b.WriteString("\n**The model said:**\n\n" + fence(shorten(t)))
			}
			// Results follow their calls in order. Matching by position, not by
			// id: some runtimes reuse ids, and then every step would show the
			// same result.
			for j, c := range m.ToolCalls {
				n++
				fmt.Fprintf(&b, "\n### %d. %s\n\n%s", n, c.Name, fence(cut(c.Arguments, maxArgsBytes)))
				if res, ok := results[i+1+j]; ok {
					b.WriteString("\n" + fence(shorten(res)))
				} else {
					b.WriteString("\nfroe stopped the run here, before the result went back to the model.\n")
				}
			}
		}
	}
	return b.String()
}

// Entry is one saved report.
type Entry struct {
	Path    string
	Name    string // the file name without .md, which is what the user types
	Reason  string
	Project string
}

// List returns the saved reports, newest first. No directory means none.
func List(dir string) ([]Entry, error) {
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), ".md")
		if !ok || f.IsDir() {
			continue
		}
		e := Entry{Path: filepath.Join(dir, f.Name()), Name: name}
		data, err := os.ReadFile(e.Path)
		if err != nil {
			return nil, err
		}
		head, _, _ := strings.Cut(string(data), "\n## ")
		for _, l := range strings.Split(head, "\n") {
			if v, ok := strings.CutPrefix(l, titlePrefix); ok {
				e.Reason = v
			} else if v, ok := strings.CutPrefix(l, "- project: "); ok {
				e.Project = v
			}
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// fence quotes s as a code block that its own backticks cannot close.
func fence(s string) string {
	marks := "```"
	for strings.Contains(s, marks) {
		marks += "`"
	}
	return marks + "\n" + strings.TrimRight(s, "\n") + "\n" + marks + "\n"
}

// shorten keeps the start of a long text and its last lines, and says how much
// is missing. The end matters: froe's own notes to the model come after a result.
func shorten(s string) string {
	s = strings.TrimRight(s, "\n")
	lines := strings.Split(s, "\n")
	if len(lines) <= maxResultLines {
		return cut(s, maxResultBytes)
	}
	head := lines[:maxResultLines-tailLines]
	tail := lines[len(lines)-tailLines:]
	return cut(strings.Join(head, "\n"), maxResultBytes) +
		fmt.Sprintf("\n… (%d lines in all)\n", len(lines)) +
		cut(strings.Join(tail, "\n"), maxResultBytes)
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + fmt.Sprintf("… (%d bytes in all)", len(s))
}
