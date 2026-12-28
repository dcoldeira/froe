package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dcoldeira/froe/internal/provider"
)

func call(id, name, args string) reply {
	return reply{call: &provider.ToolCall{ID: id, Name: name, Arguments: args}}
}

// A verbatim repeat never reaches the tool: the model is told it has the
// result. It is warned once, and a model that keeps repeating is stopped.
func TestIdenticalCallsAreAnsweredThenWarnedThenStopped(t *testing.T) {
	read := call("r", "read_file", `{"path":"a.txt"}`)
	p := &scripted{replies: []reply{read, read, read, read, read}}
	_, err := events(t, newTestAgent(t, p), "read a.txt")
	if err == nil || !strings.Contains(err.Error(), "stuck: read_file was called 3 times") {
		t.Fatalf("err = %v, want a stuck abort after 3 identical calls", err)
	}
	var toolResults []string
	for _, m := range p.seen[len(p.seen)-1] {
		if m.Role == provider.RoleTool {
			toolResults = append(toolResults, m.Content)
		}
	}
	if len(toolResults) < 3 {
		t.Fatalf("got %d tool results", len(toolResults))
	}
	if !strings.Contains(toolResults[0], "hello") {
		t.Errorf("first call not served by the tool: %q", toolResults[0])
	}
	if !strings.Contains(toolResults[1], "identical to a call you already made") {
		t.Errorf("repeat not answered from cache: %q", toolResults[1])
	}
	if !strings.Contains(toolResults[2], "stop repeating it") {
		t.Errorf("no warning before the abort: %q", toolResults[2])
	}
}

// Differently worded calls landing on the same output are the same loop.
func TestSameResultFromRewordedCallsIsStopped(t *testing.T) {
	p := &scripted{replies: []reply{
		call("1", "read_file", `{"path":"a.txt"}`),
		call("2", "read_file", `{"path":"./a.txt"}`),
		call("3", "read_file", `{"path":"a.txt","offset":1}`),
		{text: "done"},
	}}
	_, err := events(t, newTestAgent(t, p), "read a.txt")
	if err == nil || !strings.Contains(err.Error(), "returned the same result 3 times") {
		t.Fatalf("err = %v", err)
	}
}

// Reworded searches that all find nothing share one counter, on a longer
// leash than identical calls: a third of the turn budget, capped at five.
func TestFruitlessSearchesAreStoppedAtTheLimit(t *testing.T) {
	var replies []reply
	for i, pat := range []string{"**/*.rs", "**/switch*.go", "src/qrl/**/*.cpp", "**/witness.ts", "**/*.hs", "**/*.jl"} {
		replies = append(replies, call(string(rune('a'+i)), "glob", `{"pattern":"`+pat+`"}`))
	}
	p := &scripted{replies: replies}
	_, err := events(t, newTestAgent(t, p), "find the switch")
	if err == nil || !strings.Contains(err.Error(), "found nothing 5 times") {
		t.Fatalf("err = %v, want a fruitless abort at 5", err)
	}
}

// A search that finds something forgives one miss, so misses either side of
// a hit are not read as a streak.
func TestAFindForgivesAMiss(t *testing.T) {
	var replies []reply
	pats := []string{"**/*.rs", "**/*.hs", "**/*.jl", "**/*.txt", "**/*.cpp", "**/*.ts"}
	for i, pat := range pats {
		replies = append(replies, call(string(rune('a'+i)), "glob", `{"pattern":"`+pat+`"}`))
	}
	replies = append(replies, reply{text: "done"})
	p := &scripted{replies: replies}
	if _, err := events(t, newTestAgent(t, p), "find it"); err != nil {
		t.Fatalf("5 misses around a find were treated as a streak: %v", err)
	}
}

func TestFruitlessLimitScalesWithTheTurnBudget(t *testing.T) {
	a := &Agent{}
	for _, tc := range []struct{ turns, want int }{{25, 5}, {6, 2}, {3, 2}, {12, 4}} {
		if got := a.fruitlessLimit(tc.turns); got != tc.want {
			t.Errorf("fruitlessLimit(%d) = %d, want %d", tc.turns, got, tc.want)
		}
	}
}

// Every "unchanged" rests on the files being as they were: an edit voids the
// cache and the repeat counters.
func TestAnEditResetsTheRepeatCounters(t *testing.T) {
	read := call("r", "read_file", `{"path":"a.txt"}`)
	p := &scripted{replies: []reply{read, read, {call: editCall}, read, read, {text: "done"}}}
	if _, err := events(t, newTestAgent(t, p), "change hello to bye"); err != nil {
		t.Fatalf("reads after an edit counted against reads before it: %v", err)
	}
}

// Edit, test, edit, test is the work itself, not a loop, however many times the
// same test command comes round.
func TestTheSameTestAfterEachEditIsNotStuck(t *testing.T) {
	check := call("t", "bash", `{"command":"cat a.txt"}`)
	var replies []reply
	for i := 0; i < 6; i++ {
		args := fmt.Sprintf(`{"path":"a.txt","content":"try %d\\n"}`, i)
		replies = append(replies, call(fmt.Sprintf("w%d", i), "write_file", args), check)
	}
	replies = append(replies, reply{text: "done"})
	p := &scripted{replies: replies}
	if _, err := events(t, newTestAgent(t, p), "make it work"); err != nil {
		t.Fatalf("testing after each edit was called stuck: %v", err)
	}
}

// Without an edit between them, the same command is still a loop.
func TestTheSameCommandWithoutAnEditIsStuck(t *testing.T) {
	check := call("t", "bash", `{"command":"cat a.txt"}`)
	p := &scripted{replies: []reply{check, check, check, check, check}}
	_, err := events(t, newTestAgent(t, p), "make it work")
	if err == nil || !strings.Contains(err.Error(), "stuck: bash was called 3 times") {
		t.Fatalf("err = %v, want a stuck abort", err)
	}
}

// A command that ran and exited non-zero failed. The model must be told so, and
// the run's numbers must say so (2026-12-28: neither did).
func TestARepeatedFailingCommandIsCalledAFailure(t *testing.T) {
	bad := call("t", "bash", `{"command":"echo broken; exit 3"}`)
	p := &scripted{replies: []reply{bad, bad, bad, bad, bad}}
	var m Metrics
	var err error
	for ev := range newTestAgent(t, p).Run(context.Background(), "make it work") {
		if ev.Metrics != nil {
			m, err = *ev.Metrics, ev.Err
		}
	}
	if err == nil || !strings.Contains(err.Error(), "kept failing") {
		t.Fatalf("err = %v, want a stuck abort that says it kept failing", err)
	}
	for _, msg := range p.seen[len(p.seen)-1] {
		if msg.Role == provider.RoleTool && strings.Contains(msg.Content, "it succeeded") {
			t.Errorf("a failing command was reported as a success: %q", msg.Content)
		}
	}
	if m.ToolCalls == 0 || m.ToolErrors != m.ToolCalls {
		t.Errorf("%d of %d failing calls counted as failed", m.ToolErrors, m.ToolCalls)
	}
}

// bigFiles gives an agent files that cannot both stay in its window.
func bigFiles(t *testing.T, p provider.Provider) *Agent {
	t.Helper()
	a := newTestAgent(t, p)
	for _, f := range []string{"one.txt", "two.txt"} {
		text := strings.Repeat(f+" has a line like this\n", 420)
		if err := os.WriteFile(filepath.Join(a.Env.Root, f), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	a.ContextWindow, a.MaxToolResultTokens = 8192, 4096
	return a
}

// A file read again because froe dropped it is not a loop, however often froe
// drops it. The model is told why it had to, and to edit if it can.
func TestReadingADroppedFileAgainIsNotStuck(t *testing.T) {
	one, two := call("1", "read_file", `{"path":"one.txt"}`), call("2", "read_file", `{"path":"two.txt"}`)
	p := &scripted{replies: []reply{one, two, one, two, one, two, one, two, {text: "done"}}}
	if _, err := events(t, bigFiles(t, p), "compare the files"); err != nil {
		t.Fatalf("re-reading what froe had dropped was called stuck: %v", err)
	}
	dropped, told := false, false
	for _, msgs := range p.seen {
		for _, m := range msgs {
			dropped = dropped || m.Content == droppedToolResult
			told = told || strings.Contains(m.Content, droppedAndBack)
		}
	}
	if !dropped {
		t.Fatal("nothing was dropped, so this tested nothing")
	}
	if !told {
		t.Error("the model was not told that the file had been dropped")
	}
}

// "Already explored" must not name what the model can no longer see.
func TestTheExploredReminderLeavesOutDroppedResults(t *testing.T) {
	p := &scripted{replies: []reply{call("1", "read_file", `{"path":"one.txt"}`), call("2", "read_file", `{"path":"two.txt"}`), {text: "done"}}}
	if _, err := events(t, bigFiles(t, p), "compare the files"); err != nil {
		t.Fatal(err)
	}
	last := p.seen[len(p.seen)-1]
	for _, f := range []string{"one.txt", "two.txt"} {
		held, reminded := false, false
		for _, m := range last {
			held = held || (m.Role == provider.RoleTool && strings.Contains(m.Content, f+" has a line"))
			if i := strings.Index(m.Content, "Already explored"); i >= 0 {
				reminded = reminded || strings.Contains(m.Content[i:], f)
			}
		}
		if held != reminded {
			t.Errorf("%s: in view %v, in the reminder %v", f, held, reminded)
		}
	}
}
