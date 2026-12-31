package agent

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dcoldeira/froe/internal/perms"
	"github.com/dcoldeira/froe/internal/provider"
)

type askFunc func(perms.Request) perms.Answer

func (f askFunc) Ask(r perms.Request) perms.Answer { return f(r) }

func TestTheReasonForANoReachesTheModel(t *testing.T) {
	refused := func(why string) string {
		p := &scripted{replies: []reply{{call: editCall}, {text: "ok"}}}
		a := newTestAgent(t, p)
		a.Gate = askFunc(func(perms.Request) perms.Answer { return perms.Answer{Decision: perms.Deny, Why: why} })
		shown := ""
		for ev := range a.Run(context.Background(), "change a.txt") {
			if ev.Kind == KindToolDenied {
				shown = ev.Text
			}
		}
		if shown != why {
			t.Errorf("shown %q, want %q", shown, why)
		}
		last := p.seen[1][len(p.seen[1])-1]
		if last.Role != provider.RoleTool {
			t.Fatalf("last message is %q", last.Role)
		}
		return last.Content
	}
	if got := refused("keep the greeting, change the name"); !strings.Contains(got, "Their reason: keep the greeting, change the name") ||
		strings.Contains(got, "Ask the user") {
		t.Errorf("with a reason: %q", got)
	}
	if got := refused(""); strings.Contains(got, "reason") || !strings.Contains(got, "Ask the user") {
		t.Errorf("a plain no: %q", got)
	}
}

// The question is asked from the agent's side, past the event stream. It must
// not come before the call it is about has been drawn, however slow that is.
func TestTheQuestionComesAfterTheCallIsDrawn(t *testing.T) {
	var mu sync.Mutex
	drawn := false
	a := newTestAgent(t, &scripted{replies: []reply{{text: "I will edit it.", call: editCall}, {text: "ok"}}})
	a.Gate = askFunc(func(perms.Request) perms.Answer {
		mu.Lock()
		defer mu.Unlock()
		if !drawn {
			t.Error("asked before the call was drawn")
		}
		return perms.Answer{Decision: perms.Allow}
	})
	for ev := range a.Run(context.Background(), "change a.txt") {
		time.Sleep(5 * time.Millisecond)
		if ev.Kind == KindToolStart {
			mu.Lock()
			drawn = true
			mu.Unlock()
		}
	}
}
