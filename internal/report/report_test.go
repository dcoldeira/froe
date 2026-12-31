package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dcoldeira/froe/internal/agent"
	"github.com/dcoldeira/froe/internal/provider"
)

func sample() Run {
	return Run{
		When:   time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC),
		Reason: "stuck: grep found nothing 5 times", Task: "fix the bug", Project: "/home/x/proj",
		Session: "42-1", Model: "qwen", Closing: "It is in a.go.",
		Metrics: &agent.Metrics{Turns: 3, FilesChanged: []string{"a.go"}},
		Steps: []provider.Message{
			{Role: provider.RoleUser, Content: "fix the bug"},
			{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{
				{ID: "same", Name: "grep", Arguments: `{"pattern":"one"}`},
				{ID: "same", Name: "grep", Arguments: `{"pattern":"two"}`}}},
			{Role: provider.RoleTool, ToolCallID: "same", Content: "result one"},
			{Role: provider.RoleTool, ToolCallID: "same", Content: "result two"},
			{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "z", Name: "bash", Arguments: `{}`}}},
		},
	}
}

func TestEachResultIsUnderItsOwnCall(t *testing.T) {
	got, at := Render(sample()), 0
	for _, want := range []string{"fix the bug", "It is in a.go.", `"one"`, "result one", `"two"`, "result two",
		"### 3. bash", "froe stopped the run here"} {
		i := strings.Index(got[at:], want)
		if i < 0 {
			t.Fatalf("%q missing or out of order:\n%s", want, got)
		}
		at += i
	}
}

// Code with a fence in it, a README for one, must not end the quote early.
func TestQuotedBackticksDoNotCloseTheBlock(t *testing.T) {
	if got := fence("a\n```\nb"); !strings.HasPrefix(got, "````\n") || !strings.HasSuffix(got, "\n````\n") {
		t.Errorf("got %q", got)
	}
}

func TestLongResultsAreCutAndSaySo(t *testing.T) {
	if got := shorten(strings.Repeat("line\n", 399) + "\n(froe's note)"); strings.Count(got, "\n") > maxResultLines ||
		!strings.Contains(got, "401 lines in all") || !strings.HasSuffix(got, "(froe's note)") {
		t.Errorf("got %q", got)
	}
	if got := cut(strings.Repeat("é", 10), 5); !strings.HasPrefix(got, "éé…") {
		t.Errorf("cut inside a character: %q", got)
	}
}

func TestSavedReportsArePrivateAndListedNewestFirst(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "reports")
	if l, err := List(dir); err != nil || len(l) != 0 {
		t.Fatalf("no directory yet: %v, %v", l, err)
	}
	first, err := Save(dir, sample())
	if err != nil {
		t.Fatal(err)
	}
	second, err := Save(dir, sample()) // the same second
	if err != nil || second == first {
		t.Fatalf("second = %q, %v", second, err)
	}
	later := sample()
	later.When = later.When.Add(time.Hour)
	later.Reason = "stopped after 25 turns\nwithout finishing"
	last, err := Save(dir, later)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(last)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	l, err := List(dir)
	if err != nil || len(l) != 3 || l[0].Path != last {
		t.Fatalf("list = %+v, %v", l, err)
	}
	if l[0].Reason != "stopped after 25 turns without finishing" || l[0].Project != "/home/x/proj" {
		t.Errorf("entry = %+v", l[0])
	}
}
