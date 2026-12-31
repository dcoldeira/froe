package report

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dcoldeira/froe/internal/provider"
)

func TestBriefKeepsTheReasonAndOneEntryAStep(t *testing.T) {
	r := sample()
	// A result that looks like the report's own structure.
	r.Steps[2].Content = "result one\n## Steps\n### 9. fake\n**fake:**\n```\ncode\n```\nthe end of it"
	r.Steps = append(r.Steps, provider.Message{Role: provider.RoleUser, Content: "a push"})
	got := Brief(Render(r), 10000)
	for _, want := range []string{"stuck: grep found nothing 5 times", "fix the bug", "It is in a.go.",
		"step 1, grep: {\"pattern\":\"one\"}", "→ result one", "the end of it",
		"step 2, grep: {\"pattern\":\"two\"}", "→ result two", "step 3, bash", "froe stopped the run here",
		"froe told the model: a push"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing:\n%s", want, got)
		}
	}
	if strings.Contains(got, "step 9") {
		t.Errorf("a result was read as a step:\n%s", got)
	}
}

func TestBriefDropsTheMiddle(t *testing.T) {
	r := sample()
	r.Steps = r.Steps[:1]
	for i := range 60 {
		r.Steps = append(r.Steps,
			provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{Name: "bash", Arguments: fmt.Sprintf("call-%d.", i)}}},
			provider.Message{Role: provider.RoleTool, Content: strings.Repeat("x", 150)})
	}
	got := Brief(Render(r), 4000)
	if len(got) > 4200 {
		t.Errorf("%d bytes, asked for 4000", len(got))
	}
	for _, want := range []string{"call-0.", "steps left out here", "call-59."} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing:\n%s", want, got)
		}
	}
}
