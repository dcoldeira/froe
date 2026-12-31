package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dcoldeira/froe/internal/perms"
)

// fixRepo is a small module under git, on branch main.
func fixRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	write(t, dir, "go.mod", froeModule+"\n\ngo 1.21\n")
	write(t, dir, "a.go", "package a\n")
	for _, argv := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "one"}} {
		cmd := exec.Command("git", argv...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", argv, err, out)
		}
	}
	return dir
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAFixThatChangesNothingLeavesNoBranch(t *testing.T) {
	ctx, dir := context.Background(), fixRepo(t)
	b, err := startFixBranch(ctx, dir, "one")
	if err != nil {
		t.Fatal(err)
	}
	if on, _ := b.git(ctx, "branch", "--show-current"); on != "fix/one" {
		t.Fatalf("on %q", on)
	}
	// Ctrl+C cancels the run; the cleaning up still happens.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := finishFix(cancelled, b, style{}); err != nil {
		t.Fatal(err)
	}
	if all, _ := b.git(ctx, "branch", "--format=%(refname:short)"); all != "main" {
		t.Errorf("branches left: %q", all)
	}
}

func TestAFixIsTestedAndStaysOnItsBranch(t *testing.T) {
	ctx, dir := context.Background(), fixRepo(t)
	b, err := startFixBranch(ctx, dir, "one")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { t.Fatal(\"broken\") }\n")
	if err := finishFix(ctx, b, style{}); err == nil || !strings.Contains(err.Error(), "go test") {
		t.Errorf("failing tests not reported: %v", err)
	}
	write(t, dir, "a_test.go", "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n")
	if err := finishFix(ctx, b, style{}); err != nil {
		t.Error(err)
	}
	if on, _ := b.git(ctx, "branch", "--show-current"); on != "fix/one" {
		t.Errorf("on %q, the change is on fix/one", on)
	}
	if _, err := os.Stat(filepath.Join(dir, "a_test.go")); err != nil {
		t.Error("the change is gone")
	}
}

// Work in progress must not end up mixed into the fix, untracked files included.
func TestAFixNeedsACleanTree(t *testing.T) {
	ctx, dir := context.Background(), fixRepo(t)
	write(t, dir, "mine.go", "package a\n")
	if _, err := startFixBranch(ctx, dir, "one"); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Errorf("err = %v", err)
	}
}

func TestOnlyFroeItselfIsFixed(t *testing.T) {
	dir := fixRepo(t)
	if err := isFroeSource(dir); err != nil {
		t.Error(err)
	}
	write(t, dir, "go.mod", "module github.com/someone/froe-like\n")
	if isFroeSource(dir) == nil || isFroeSource(t.TempDir()) == nil {
		t.Error("another project was accepted")
	}
}

func TestTheReportsProjectIsNotTakenForFroes(t *testing.T) {
	got := fixReport("/r/one.md", "# froe gave up: stuck\n\n- project: /tmp/other\n- model: qwen\n- in full: `x`\n\n## Task\n\n```\n- project: kept, it is the task\n```\n\n## Steps\n")
	if strings.Contains(got, "/tmp/other") || strings.Contains(got, "in full") {
		t.Errorf("says where the run was:\n%s", got)
	}
	for _, want := range []string{"/r/one.md", "froe gave up: stuck", "- model: qwen", "kept, it is the task"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing:\n%s", want, got)
		}
	}
}

// The guide is written by hand, so it can fall behind the code.
func TestTheGuideNamesWhatExists(t *testing.T) {
	for file, name := range map[string]string{
		"agent.go": "func (a *Agent) run(", "verify_test.go": "type scripted struct", "testhelpers_test.go": "func newTestAgent(",
		"apply_test.go": "func events(", "stuck_test.go": "func Test"} {
		if !strings.Contains(fixGuide, "internal/agent/"+file) {
			t.Errorf("%s is not in the guide", file)
		}
		data, err := os.ReadFile(filepath.Join("../../internal/agent", file))
		if err != nil || !strings.Contains(string(data), name) {
			t.Errorf("%s: no %q (%v)", file, name, err)
		}
	}
}

// With a terminal, "always" would be remembered by a normal gate. Here the gate
// has none, so what is pinned is that a grant already given does not count and
// that the answer never comes back as a standing one.
func TestFixNeverRemembersAnApproval(t *testing.T) {
	asked := 0
	inner := perms.NewGate(perms.ModeAsk)
	inner.In, inner.Out = strings.NewReader(""), io.Discard
	inner.Prompt = func(perms.Request) perms.Answer { asked++; return perms.Answer{Decision: perms.AlwaysAllow} }
	g := askEveryTime{inner}
	for range 2 {
		if d := g.Ask(perms.Request{Tool: "edit_file"}).Decision; d == perms.AlwaysAllow || d == perms.Allow {
			t.Errorf("decision %v without a terminal to ask on", d)
		}
	}
	if asked != 0 {
		t.Error("the inner gate, which remembers, was used")
	}
}
