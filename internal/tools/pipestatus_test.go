package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func runBash(t *testing.T, command string) string {
	t.Helper()
	args, _ := json.Marshal(map[string]string{"command": command})
	out, err := Bash{}.Run(context.Background(), args, Env{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("%q: %v", command, err)
	}
	return out
}

func TestAFailureInAPipeIsReported(t *testing.T) {
	for command, want := range map[string]string{
		"sh -c 'echo FAIL; exit 1' 2>&1 | tail -5":             "exit status 1 from sh ",
		"cd / && sh -c 'exit 3' | cat | tail -1":               "exit status 3 from sh ",
		"X=1 /bin/sh -c 'echo \"a | b\"; exit 2' | head -3\n":  "exit status 2 from sh ",
		"grep x /no/such/file 2>&1 | tail -1":                  "exit status 2 from grep ",
		"cat <<'EOF' >/dev/null\nit's | odd\nEOF\nfalse | cat": "exit status 1 from ",
	} {
		if got := runBash(t, command); !strings.HasPrefix(got, want) {
			t.Errorf("%q gave %q, want it to start with %q", command, got, want)
		}
	}
	if got := runBash(t, "sh -c 'echo FAIL; exit 1' | tail -5"); !strings.HasSuffix(got, "\nFAIL") {
		t.Errorf("the output is gone: %q", got)
	}
}

func TestAHarmlessPipeIsNotAFailure(t *testing.T) {
	for command, want := range map[string]string{
		"yes | head -1":                       "y",
		"echo a | grep zzz | wc -l":           "0",
		"echo hi | grep -v hi | cat":          "(no output)",
		"echo 'false | x' | cat":              "false | x",
		"echo one; echo two | cat":            "one\ntwo",
		"trap 'echo bye' EXIT; echo hi | cat": "hi\nbye",
		"echo ok":                             "ok",
	} {
		if got := runBash(t, command); got != want {
			t.Errorf("%q gave %q, want %q", command, got, want)
		}
	}
}

// The note must not change what a command that fails by itself reports.
func TestAPlainFailureIsAsBefore(t *testing.T) {
	if got := runBash(t, "echo no; exit 4"); got != "exit status 4\nno" {
		t.Errorf("got %q", got)
	}
	if got := runBash(t, "echo one\nnosuchprogram"); !strings.Contains(got, "line 2: nosuchprogram") {
		t.Errorf("line numbers moved: %q", got)
	}
}
