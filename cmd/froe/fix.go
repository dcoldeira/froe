package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dcoldeira/froe/internal/perms"
	"github.com/dcoldeira/froe/internal/repo"
	"github.com/dcoldeira/froe/internal/report"
)

const froeModule = "module github.com/dcoldeira/froe"

// fixBriefBytes is how much of a report goes to the model up front, about 4k
// tokens.
const fixBriefBytes = 12000

// fixMaxTurns is more than froe do gets: the run has a report to understand
// before the ordinary work of a change and its test starts.
const fixMaxTurns = 40

// fixGuide stands in for the project map and the README, which took 10k of a
// 32k window. Measured 2026-12-31 on one report, one run each: with them, 25
// turns of reading, some places more than once, and no edit; without them, the
// first edit came on turn 6 in one run and on turn 21 in another.
const fixGuide = `# Where things are in froe

You are at the root of froe's source. Use relative paths.

- internal/agent/agent.go: the loop. Every note, limit and stop the report shows is decided in run(), and the texts are constants or small functions below it.
- internal/agent/verify_test.go: scripted, a fake model that plays back replies (reply{call: ...} or reply{text: ...}) and records what it was sent.
- internal/agent/testhelpers_test.go: newTestAgent. internal/agent/apply_test.go: events, which runs an agent and returns its error.
- internal/agent/stuck_test.go: short examples of tests about runs that are stopped.
- internal/tools/: one file per tool.

Your window is small. Read a place once, edit it while you still have it, then write the test.`

// fixTask is the whole task. The report is context, not part of it: the task's
// own words steer the loop (checklists, leftovers, checks), and a report is full
// of numbered steps and quoted text from somebody else's project.
const fixTask = `You are working on your own source code. The project context ends with a report of a run that froe, this program, gave up on in some project. Find out whether froe made that run fail or made it worse: a wrong or unclear note to the model, a tool result that misled it, a limit that came too early, a loop that was not caught.

The bug in the other project is not your task, and its code is not here.

If froe is at fault, make the smallest change to froe that would have helped, in the code and not only in a prompt if you can. Add a unit test that fails without the change, and run the tests. Make up the test's names and text: nothing from the report's project may be copied into froe, which is public.

Change files only with edit_file and write_file, never with a script in bash: the user approves each change and has to be able to read it as a diff. The tests that exist stay as they are and must pass. They hold what was learned from other runs, so a run that loops must still be stopped.

In comments, write only what the code does and what the report shows. Never write that something was measured or seen anywhere else: comments in this code that say so are records of real runs.

If froe did nothing wrong and the model simply misunderstood, say so in two sentences and change nothing. That is a good answer.`

func runFix(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fix", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		model    = fs.String("model", "", "model id (default: best available by role)")
		effort   = fs.String("effort", "", "how much the model thinks, if it has levels")
		maxTurns = fs.Int("max-turns", fixMaxTurns, "stop after this many turns")
	)
	fs.Usage = func() {
		fmt.Fprint(os.Stderr, "usage: froe fix [flags] <report>\n\n"+
			"Experimental: read every change it proposes with care.\n\n"+
			"Works on froe itself: run it in a checkout of froe's source. <report> is a name\n"+
			"from `froe reports`, a file, or: last. froe reads what went wrong in that run and\n"+
			"proposes a change to its own code on a new branch. It asks before every edit and\n"+
			"command, and commits nothing.\n\nflags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("name one report")
	}

	entry, err := findReport(fs.Arg(0))
	if err != nil {
		return err
	}
	data, err := os.ReadFile(entry.Path)
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root := repo.FindRoot(cwd)
	if err := isFroeSource(root); err != nil {
		return err
	}
	gate := askEveryTime{perms.NewGate(perms.ModeAsk)}
	if !gate.Interactive() {
		return errors.New("froe fix asks before every change, so it needs a terminal")
	}

	st := newStyle(os.Stderr)
	branch, err := startFixBranch(ctx, root, entry.Name)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s %s\n  %s\n", st.dim("→"), st.bold("on branch "+branch.name),
		st.dim("every edit and command asks first; [a]lways counts once here. Nothing is committed."))

	runErr := doTask(ctx, doOptions{
		Task: fixTask, Root: root, Model: *model, Effort: *effort, MaxTurns: *maxTurns,
		System: defaultSystem, Gate: gate, Named: []string{entry.Path},
		NoContext: true,
		Extra:     fixGuide + "\n\n" + fixReport(entry.Path, string(data)),
	})
	return errors.Join(runErr, finishFix(ctx, branch, st))
}

// fixReport is the report as the model gets it, without the lines that say where
// the run was. Seen 2026-12-31: with "project: /tmp/project" in it, the model
// took that for the directory it was working in.
func fixReport(path, text string) string {
	var keep []string
	head, rest, _ := strings.Cut(text, "\n## ")
	for _, l := range strings.Split(head, "\n") {
		if !strings.HasPrefix(l, "- project: ") && !strings.HasPrefix(l, "- commit: ") && !strings.HasPrefix(l, "- in full: ") {
			keep = append(keep, l)
		}
	}
	return "# The report\n\nEvery step in more detail: read_file " + path + "\n\n" +
		report.Brief(strings.Join(keep, "\n")+"\n## "+rest, fixBriefBytes)
}

// askEveryTime never lets one answer stand for the next question: this is froe
// changing froe, and the user reads each change.
type askEveryTime struct{ *perms.Gate }

func (g askEveryTime) Ask(req perms.Request) perms.Answer {
	// A new gate each time holds no standing answers.
	a := (&perms.Gate{Mode: perms.ModeAsk, In: g.In, Out: g.Out}).Ask(req)
	if a.Decision == perms.AlwaysAllow {
		a.Decision = perms.Allow
	}
	return a
}

// isFroeSource refuses any project but froe: the report is about froe, and the
// model would otherwise "fix" whatever project it is started in.
func isFroeSource(root string) error {
	data, _ := os.ReadFile(filepath.Join(root, "go.mod"))
	first, _, _ := strings.Cut(string(data), "\n")
	if strings.TrimSpace(first) != froeModule {
		return fmt.Errorf("%s is not froe's source. froe fix changes froe itself: run it in a checkout of github.com/dcoldeira/froe", root)
	}
	return nil
}

type fixBranch struct{ root, name, from string }

func (b fixBranch) git(ctx context.Context, argv ...string) (string, error) {
	out, err := git(ctx, append([]string{"-C", b.root}, argv...)...)
	return strings.TrimSpace(out), err
}

// startFixBranch makes and enters the branch. The tree has to be clean, new
// files included, so that everything on the branch afterwards is froe's doing.
func startFixBranch(ctx context.Context, root, reportName string) (fixBranch, error) {
	b := fixBranch{root: root, name: "fix/" + reportName}
	dirty, err := b.git(ctx, "status", "--porcelain")
	if err != nil {
		return b, err
	}
	if dirty != "" {
		return b, fmt.Errorf("there are uncommitted changes in %s: commit or stash them first, so the fix stands alone", root)
	}
	if b.from, err = b.git(ctx, "symbolic-ref", "--short", "HEAD"); err != nil {
		return b, errors.New("not on a branch: switch to the one the fix should start from")
	}
	if _, err := b.git(ctx, "switch", "-c", b.name); err != nil {
		return b, err
	}
	return b, nil
}

// finishFix says what the run left, and runs froe's tests on it. A branch
// nothing happened on is removed.
//
// It cleans up after Ctrl+C too, so it does not stop with ctx.
func finishFix(ctx context.Context, b fixBranch, st style) error {
	cancelled := ctx.Err() != nil
	ctx = context.WithoutCancel(ctx)

	dirty, err := b.git(ctx, "status", "--porcelain")
	if err != nil {
		return err
	}
	ahead, err := b.git(ctx, "rev-list", "--count", b.from+".."+b.name)
	if err != nil {
		return err
	}
	if dirty == "" && ahead == "0" {
		if _, err := b.git(ctx, "switch", b.from); err != nil {
			return err
		}
		if _, err := b.git(ctx, "branch", "-d", b.name); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, st.dim("  nothing was changed; back on "+b.from))
		return nil
	}

	var failed error
	if !cancelled {
		for _, argv := range [][]string{{"vet", "./..."}, {"test", "./..."}} {
			what := "go " + strings.Join(argv, " ")
			cmd := exec.CommandContext(ctx, "go", argv...)
			cmd.Dir = b.root
			if out, err := cmd.CombinedOutput(); err != nil {
				fmt.Fprintf(os.Stderr, "  %s\n%s\n", st.red("✗ "+what), indent(testFailures(string(out))))
				failed = errors.New(what + " fails on the changed code")
				break
			}
			fmt.Fprintln(os.Stderr, "  "+st.green("✓ "+what))
		}
	}
	fmt.Fprintf(os.Stderr, "  the change is on branch %s, not committed. Read it before you keep it:\n", st.bold(b.name))
	fmt.Fprintln(os.Stderr, st.dim("    git diff && git status            what changed\n"+
		"    froe commit -a                    keep it\n"+
		"    git stash -u && git switch "+b.from+"   put it aside"))
	return failed
}

// testFailures drops the lines about packages that are fine.
func testFailures(out string) string {
	var keep []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(l, "ok  ") && !strings.Contains(l, "[no test files]") {
			keep = append(keep, l)
		}
	}
	return firstLines(strings.Join(keep, "\n"), 40)
}
