package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/dcoldeira/froe/internal/provider"
)

// scratch is a bash call shaped like the ones that looped: the same program
// under a new name, printing one thing more each time.
func scratch(i int) reply {
	cmd := fmt.Sprintf("cat > re%d.txt <<'EOF'\npackage main\n\nimport (\n\t\"fmt\"\n\t\"regexp\"\n)\n\nfunc main() {\n"+
		"\tre := regexp.MustCompile(`(^|[;&|])(foo|bar)`)\n\tfmt.Println(re.MatchString(\"echo hi; foo\"))\n\tfmt.Println(re.MatchString(\"cat file | foo -x\"))\n%s}\nEOF\necho match: false %d",
		i, strings.Repeat("\tfmt.Println(re)\n", i%5), i)
	args, _ := json.Marshal(map[string]string{"command": cmd})
	return call(fmt.Sprintf("s%d", i), "bash", string(args))
}

func toolResults(p *scripted) []string {
	var out []string
	for _, m := range p.seen[len(p.seen)-1] {
		if m.Role == provider.RoleTool {
			out = append(out, m.Content)
		}
	}
	return out
}

func TestNearlyIdenticalScriptsAreNudgedThenStopped(t *testing.T) {
	var replies []reply
	for i := 0; i < 20; i++ {
		replies = append(replies, scratch(i))
	}
	p := &scripted{replies: replies}
	_, err := events(t, newTestAgent(t, p), "fix the pattern")
	if err == nil || !strings.Contains(err.Error(), "stuck: 12 nearly identical scripts") {
		t.Fatalf("err = %v, want a stuck abort at 12", err)
	}
	for i, r := range toolResults(p) {
		nudged := strings.Contains(r, "nearly the same as the one before")
		if want := (i+1)%nearRepeatNudge == 0; nudged != want {
			t.Errorf("result %d nudged = %v, want %v", i+1, nudged, want)
		}
	}
}

func TestAnEditEndsAScriptStreak(t *testing.T) {
	var n nearRepeats
	for i := 0; i < 3; i++ {
		n.add(*scratch(i).call)
	}
	n.add(provider.ToolCall{Name: "read_file", Arguments: `{"path":"a.txt"}`})
	if got := n.add(*scratch(3).call); got != 4 {
		t.Errorf("streak after a read = %d, want 4: reading does not end it", got)
	}
	n.add(provider.ToolCall{Name: "edit_file", Arguments: `{"path":"a.txt"}`})
	if got := n.add(*scratch(4).call); got != 1 {
		t.Errorf("streak after an edit = %d, want 1", got)
	}
}

func TestOrdinaryCommandsAreNotAStreak(t *testing.T) {
	var n nearRepeats
	for i := 0; i < 15; i++ {
		args := fmt.Sprintf(`{"command":"go test ./internal/pkg%d/"}`, i)
		if got := n.add(provider.ToolCall{Name: "bash", Arguments: args}); got != 0 {
			t.Fatalf("short command %d counted: %d", i, got)
		}
	}
	other, _ := json.Marshal(map[string]string{"command": "python3 - <<'EOF'\n" + strings.Repeat("rows = load('sales.csv').group_by('region')\n", 8) + "EOF"})
	n.add(*scratch(0).call)
	if got := n.add(provider.ToolCall{Name: "bash", Arguments: string(other)}); got != 1 {
		t.Errorf("a different script continued the streak: %d", got)
	}
}
