package perms

import (
	"os"
	"testing"

	"golang.org/x/term"
)

// Prompt replaces only the question; an "always" answer is still remembered
// by the gate, so the next call is not asked again.
func TestPromptHookKeepsStandingGrants(t *testing.T) {
	tty, err := os.Open("/dev/tty")
	if err != nil || !term.IsTerminal(int(tty.Fd())) {
		t.Skip("needs a terminal: the gate refuses to ask without one")
	}
	defer tty.Close()

	asked := 0
	g := &Gate{Mode: ModeAsk, In: tty, Out: os.Stderr, allowed: map[string]bool{},
		Prompt: func(Request) Answer { asked++; return Answer{Decision: AlwaysAllow} }}
	g.Ask(Request{Tool: "bash"})
	if d := g.Ask(Request{Tool: "bash"}).Decision; d != Allow || asked != 1 {
		t.Fatalf("second call: %v after %d prompts, want Allow after 1", d, asked)
	}
}

// Only the four plain words allow anything. Everything else typed is a no, and
// what was typed is the reason.
func TestTypedAnswers(t *testing.T) {
	for line, want := range map[string]Answer{
		"y": {Decision: Allow}, " YES ": {Decision: Allow}, "a": {Decision: AlwaysAllow}, "always": {Decision: AlwaysAllow},
		"": {}, "n": {}, "No": {}, "x": {},
		"use edit_file":            {Why: "use edit_file"},
		"n wrong file":             {Why: "wrong file"},
		"no, keep the old name":    {Why: "keep the old name"},
		"not that one":             {Why: "not that one"},
		"yes but only in a.go":     {Why: "yes but only in a.go"},
		"always run the tests too": {Why: "always run the tests too"},
	} {
		if got := parseAnswer(line); got != want {
			t.Errorf("%q: got %+v, want %+v", line, got, want)
		}
	}
}
