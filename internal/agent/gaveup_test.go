package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A report is written for a run froe stopped, not for a runtime that failed or
// a run the user cancelled. The model's last words are kept for it, and stay
// out of the transcript, which is replayed on resume.
func TestGivingUpIsToldApartAndKeepsTheClosingAnswer(t *testing.T) {
	read := call("r", "read_file", `{"path":"a.txt"}`)
	a := newTestAgent(t, &scripted{replies: []reply{read, read, read, read, {text: "it says hello"}}})
	if _, err := events(t, a, "read a.txt"); !GaveUp(err) {
		t.Fatalf("a stuck run is not GaveUp: %v", err)
	}
	if a.ClosingAnswer() != "it says hello" {
		t.Errorf("closing answer = %q", a.ClosingAnswer())
	}
	for _, m := range a.Transcript() {
		if strings.Contains(m.Content, "it says hello") {
			t.Error("the closing answer went into the transcript")
		}
	}

	a = newTestAgent(t, &scripted{replies: []reply{read, {text: "cut short"}}})
	a.MaxTurns = 1
	if _, err := events(t, a, "read a.txt"); !GaveUp(err) || a.ClosingAnswer() != "cut short" {
		t.Errorf("out of turns: %v, closing %q", err, a.ClosingAnswer())
	}
	for _, err := range []error{nil, context.Canceled, errors.New("HTTP 500")} {
		if GaveUp(err) {
			t.Errorf("GaveUp(%v)", err)
		}
	}
}
