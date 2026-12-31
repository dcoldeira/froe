package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dcoldeira/froe/internal/provider"
)

// toldToEdit runs a script and returns the requests that carried the note.
func toldToEdit(t *testing.T, wants bool, replies []reply) []int {
	t.Helper()
	p := &scripted{replies: append(replies, reply{text: "done"})}
	a := newTestAgent(t, p)
	a.WantsEdit, a.MaxTurns = wants, 12
	for i := 0; i < 12; i++ {
		if err := os.WriteFile(filepath.Join(a.Env.Root, fmt.Sprintf("f%d.txt", i)), []byte(fmt.Sprintf("file %d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := events(t, a, "fix it"); err != nil {
		t.Fatal(err)
	}
	var at []int
	for i, msgs := range p.seen {
		if strings.Contains(msgs[len(msgs)-1].Content, "no file has been changed yet") {
			at = append(at, i+1)
		}
	}
	return at
}

func reads(n int) (out []reply) {
	for i := 0; i < n; i++ {
		out = append(out, call(fmt.Sprint(i), "read_file", fmt.Sprintf(`{"path":"f%d.txt"}`, i)))
	}
	return out
}

func TestARunThatOnlyReadsIsToldToEdit(t *testing.T) {
	if at := toldToEdit(t, true, reads(10)); fmt.Sprint(at) != "[7 9]" {
		t.Errorf("told at turns %v, want 7 and 9 of 12", at)
	}
	if at := toldToEdit(t, false, reads(10)); len(at) != 0 {
		t.Errorf("a question was told to edit, at %v", at)
	}
	edited := append([]reply{{call: editCall}}, reads(9)...)
	if at := toldToEdit(t, true, edited); len(at) != 0 {
		t.Errorf("told to edit after an edit, at %v", at)
	}
}

func TestAnEditThatDoesNotCompileSaysSo(t *testing.T) {
	p := &scripted{replies: []reply{
		call("m", "write_file", `{"path":"go.mod","content":"module x\n\ngo 1.21\n"}`),
		call("1", "write_file", `{"path":"a.go","content":"package x\n\nvar C = context.Background()\n"}`),
		call("2", "write_file", `{"path":"a.go","content":"package x\n\nimport \"context\"\n\nvar C = context.Background()\n"}`),
		{text: "done"},
	}}
	if _, err := events(t, newTestAgent(t, p), "write it"); err != nil {
		t.Fatal(err)
	}
	var results []string
	for _, m := range p.seen[3] {
		if m.Role == provider.RoleTool {
			results = append(results, m.Content)
		}
	}
	if len(results) != 3 || !strings.Contains(results[1], "undefined: context") || !strings.HasPrefix(results[1], "wrote a.go") {
		t.Errorf("the model was not told: %q", results)
	}
	if strings.Contains(results[2], "froe compiled") {
		t.Errorf("told of errors that are gone: %q", results[2])
	}
}

// A run asked for a change that keeps asking for the same lines gets them once
// more with the order to edit. It is stopped only if it asks yet again.
func TestReReadingBeforeAnEditGetsTheTextAndOneMoreChance(t *testing.T) {
	read := call("r", "read_file", `{"path":"a.txt"}`)
	run := func(wants bool, replies ...reply) (*Agent, *scripted, error) {
		p := &scripted{replies: replies}
		a := newTestAgent(t, p)
		a.WantsEdit = wants
		_, err := events(t, a, "fix a.txt")
		return a, p, err
	}

	a, p, err := run(true, read, read, read, read, reply{call: editCall}, reply{text: "done"})
	if err != nil {
		t.Fatalf("stopped instead of being told to edit: %v", err)
	}
	last := p.seen[4][len(p.seen[4])-1].Content
	if !strings.Contains(last, "hello") || !strings.Contains(last, editInsteadNote) {
		t.Errorf("the text and the push should come together: %q", last)
	}
	if data, _ := os.ReadFile(filepath.Join(a.Env.Root, "a.txt")); string(data) != "bye\n" {
		t.Errorf("a.txt = %q", data)
	}

	if _, _, err := run(true, read, read, read, read, read, read); !GaveUp(err) {
		t.Errorf("asked again after the push and was not stopped: %v", err)
	}
	if _, p, err := run(false, read, read, read, read, read); !GaveUp(err) || len(p.seen) != 5 {
		t.Errorf("a question should be stopped as before: %v after %d requests", err, len(p.seen))
	}

	// The same lines under different arguments.
	if _, _, err := run(true, read, call("2", "read_file", `{"path":"./a.txt"}`), call("3", "read_file", `{"path":"a.txt","offset":1}`),
		reply{call: editCall}, reply{text: "done"}); err != nil {
		t.Errorf("reworded reads: %v", err)
	}
}
