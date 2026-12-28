package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// bashTimeout bounds a command. A hung command otherwise blocks the agent loop
// indefinitely with no way for the model to recover.
const bashTimeout = 2 * time.Minute

// maxBashOutput bounds captured output in bytes.
const maxBashOutput = 32 * 1024

// deniedPatterns are refused regardless of configuration.
//
// This is the hard denylist from docs/ARCHITECTURE.md §6. It is deliberately
// short: it covers commands that are catastrophic and irreversible, not
// commands that are merely risky. Everything else is the permission layer's
// job. A long denylist creates false confidence — this one exists so that a
// confused model cannot destroy the machine in a single call.
var deniedPatterns = []struct {
	re     *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`\brm\s+(-[a-zA-Z]*\s+)*-?[a-zA-Z]*[rf][a-zA-Z]*\s+(-[a-zA-Z]+\s+)*/(\s|$)`),
		"recursive delete of /"},
	{regexp.MustCompile(`\brm\s+-[a-zA-Z]*r[a-zA-Z]*f|\brm\s+-[a-zA-Z]*f[a-zA-Z]*r`),
		"rm -rf (use a specific path with write_file or edit_file instead)"},
	{regexp.MustCompile(`\bgit\s+push\b.*(--force|-f)\b.*\b(main|master)\b|\bgit\s+push\b.*\b(main|master)\b.*(--force|-f)\b`),
		"force-push to a default branch"},
	{regexp.MustCompile(`\bmkfs\b|\bdd\s+.*of=/dev/|>\s*/dev/[sh]d[a-z]`),
		"raw device write"},
	{regexp.MustCompile(`\b(shutdown|reboot|halt|poweroff)\b`),
		"shutting down the machine"},
	{regexp.MustCompile(`:\(\)\s*\{.*\|.*&.*\}\s*;`),
		"fork bomb"},
	{regexp.MustCompile(`\bcurl\b[^|]*\|\s*(ba)?sh|\bwget\b[^|]*\|\s*(ba)?sh`),
		"piping a download straight into a shell"},
	// Privilege escalation reaches outside the project root, which everything
	// else froe does is confined to. Measured 2026-09-24 under -yolo:
	// qwen3-nothink:8b, asked to check an import, ran `sudo apt-get install`
	// on three runs of three. It failed only because no terminal could supply
	// a password - with cached sudo credentials it would have run. Matched in
	// command position only, so `grep sudo notes.txt` is still allowed.
	{regexp.MustCompile(`(^|[;&|(` + "`" + `]|\$\(|\b(xargs|env|exec|nohup|time)\s)\s*(sudo|doas)\b`),
		"privilege escalation (sudo) - froe works inside the project; ask the user to run it"},
}

// Bash runs a shell command in the project root.
type Bash struct{}

func (Bash) Name() string   { return "bash" }
func (Bash) Mutating() bool { return true }
func (Bash) Description() string {
	return "Run a shell command in the project root. Use for builds, tests, git and other tooling. " +
		"Prefer grep and glob for searching - they are faster and cheaper than shelling out."
}

func (Bash) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "Shell command to run"}
  },
  "required": ["command"]
}`)
}

// Denied reports whether a command is refused outright, and why. Text the shell
// would only pass along, such as a file being written, does not count: see
// executable.
// Exported so the permission layer can explain a refusal before prompting.
func Denied(command string) (string, bool) {
	normalised := strings.Join(strings.Fields(executable(command)), " ")
	for _, d := range deniedPatterns {
		if d.re.MatchString(normalised) {
			return d.reason, true
		}
	}
	return "", false
}

// shellArgv is how a command is started. On Linux it goes through setpriv, which
// sets the kernel's no_new_privs flag: sudo, doas and any other setuid program
// then cannot raise privileges, however the command or a script it runs spells
// them. The denylist above reads text and can miss one; this cannot. Without
// setpriv (macOS, a minimal container) the denylist is all there is.
func shellArgv(command string) []string {
	argv := []string{"bash", "-c", command}
	if runtime.GOOS == "linux" {
		if path, err := exec.LookPath("setpriv"); err == nil {
			return append([]string{path, "--no-new-privs", "--"}, argv...)
		}
	}
	return argv
}

func (Bash) Run(ctx context.Context, args json.RawMessage, env Env) (string, error) {
	var a struct {
		Command string `json:"command"`
	}
	if err := decode(args, &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Command) == "" {
		return "", fmt.Errorf("command is required")
	}
	if reason, denied := Denied(a.Command); denied {
		return "", fmt.Errorf("refused: %s. If you are only writing a file that contains this text, use write_file instead of bash", reason)
	}

	root, err := resolve(env, ".")
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, bashTimeout)
	defer cancel()

	command, statuses := a.Command, ""
	if f, err := os.CreateTemp("", "froe-pipe-*"); err == nil {
		f.Close()
		statuses = f.Name()
		defer os.Remove(statuses)
		command = withPipeStatus(a.Command, statuses)
	}
	argv := shellArgv(command)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = root

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	runErr := cmd.Run()

	text := out.String()
	if len(text) > maxBashOutput {
		text = text[:maxBashOutput] + fmt.Sprintf("\n(output truncated at %d bytes)", maxBashOutput)
	}
	text = strings.TrimRight(text, "\n")

	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("command timed out after %s\n%s", bashTimeout, text)
	}
	if runErr != nil {
		// A non-zero exit is information the model needs, not a tool failure:
		// returning it as output lets the agent react to a failing test.
		if ee, ok := runErr.(*exec.ExitError); ok {
			if text == "" {
				text = "(no output)"
			}
			return fmt.Sprintf("exit status %d\n%s", ee.ExitCode(), text), nil
		}
		return "", runErr
	}
	if text == "" {
		text = "(no output)"
	}
	if statuses != "" {
		if status, program := hiddenFailure(a.Command, statuses); status != 0 {
			return hiddenFailureNote(status, program) + text, nil
		}
	}
	return text, nil
}
