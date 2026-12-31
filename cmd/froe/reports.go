package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/dcoldeira/froe/internal/agent"
	"github.com/dcoldeira/froe/internal/report"
	"github.com/dcoldeira/froe/internal/session"
)

// saveReport writes a report if froe gave up on the run, and returns its path,
// or "" when there is none. Like the session store, it never stops the user
// working: a report that cannot be written is one line on stderr.
func saveReport(runErr error, task, project string, sess *session.Session, a *agent.Agent, m *agent.Metrics) string {
	if !agent.GaveUp(runErr) {
		return ""
	}
	r := report.Run{
		When: time.Now(), Reason: runErr.Error(), Task: task,
		Project: project, Commit: headCommit(project), Version: version,
		Model: a.Model.ID, Effort: a.Model.Effort, Window: a.ContextWindow,
		Metrics: m, Steps: a.Transcript(), Closing: a.ClosingAnswer(),
	}
	if sess != nil {
		r.Session = sess.ID
	}
	path, err := report.Save(report.Dir(), r)
	if err != nil {
		fmt.Fprintf(os.Stderr, "  (could not save a report: %v)\n", err)
		return ""
	}
	return path
}

// headCommit is the commit the project is on, or "" outside git.
func headCommit(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func runReports(args []string) error {
	fs := flag.NewFlagSet("reports", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		limit = fs.Int("limit", 15, "how many to list")
		show  = fs.String("show", "", "print a report by name, or the newest with: -show last")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	list, err := report.List(report.Dir())
	if err != nil {
		return err
	}
	if *show != "" {
		for _, e := range list {
			if *show == "last" || *show == e.Name {
				data, err := os.ReadFile(e.Path)
				if err != nil {
					return err
				}
				_, err = os.Stdout.Write(data)
				return err
			}
		}
		return fmt.Errorf("no report %q (see `froe reports`)", *show)
	}

	st := newStyle(os.Stdout)
	if len(list) == 0 {
		fmt.Fprintln(os.Stderr, st.dim("  no reports: froe has not given up on a run yet"))
		return nil
	}
	for i, e := range list {
		if i == *limit {
			break
		}
		fmt.Printf("%s  %s\n    %s\n", e.Name, e.Reason, st.dim(prettyDir(e.Project)))
	}
	fmt.Fprintf(os.Stderr, "\n%s\n", st.dim("  read one with: froe reports -show <name>   (or -show last)\n  they are plain files in "+prettyDir(report.Dir())))
	return nil
}
