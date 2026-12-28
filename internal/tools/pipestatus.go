package tools

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// A pipe reports its last command only, so `go test ./... | tail` succeeds when
// the tests fail. Measured 2026-12-28 on eval tasks 11-14: 27 of 38 test runs
// were piped that way, so what froe took for a passing check often was not one.
// pipefail would say too much: a grep that finds nothing and a program cut off
// by head would fail too. So the command runs unchanged, bash notes the status
// of each stage as it exits, and hiddenFailure judges them.
//
// Only the last pipe of a command is seen: `go test | tail; echo done` still
// hides its failure.

// withPipeStatus makes a command write its last pipe's statuses to file. It
// stays on the command's first line, so line numbers in errors are right.
func withPipeStatus(command, file string) string {
	quoted := `'"'"'` + strings.ReplaceAll(file, "'", "") + `'"'"'`
	return `trap 'echo "${PIPESTATUS[*]}" >` + quoted + `' EXIT; ` + command
}

const sigpipe = 128 + 13 // a program whose reader, such as head, had enough

// hiddenFailure returns the first failure in a pipe that ended well, and the
// program it came from.
func hiddenFailure(command, file string) (status int, program string) {
	data, err := os.ReadFile(file)
	if err != nil {
		return 0, ""
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0, ""
	}
	names := pipePrograms(command, len(fields))
	for i, f := range fields[:len(fields)-1] {
		n, err := strconv.Atoi(f)
		if err != nil || n == 0 || n == sigpipe {
			continue
		}
		name := "an earlier command"
		if i < len(names) && names[i] != "" {
			name = names[i]
		}
		if n == 1 && answersWithStatus[name] {
			continue
		}
		return n, name
	}
	return 0, ""
}

// answersWithStatus are programs for which 1 is an answer (nothing found, files
// differ) and not a failure.
var answersWithStatus = map[string]bool{
	"grep": true, "egrep": true, "fgrep": true, "rg": true, "git grep": true, "ag": true,
	"diff": true, "cmp": true, "git diff": true, "test": true, "[": true, "pgrep": true, "which": true,
}

// pipePrograms names the programs of the last pipe in a command, n stages long.
// It returns nil when it cannot tell.
func pipePrograms(command string, n int) []string {
	var stages []string
	var cur strings.Builder
	quote := byte(0)
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' && i+1 < len(command) {
				cur.WriteByte(c)
				i++
				c = command[i]
			} else if c == quote {
				quote = 0
			}
		case c == '\\' && i+1 < len(command):
			cur.WriteByte(c)
			i++
			c = command[i]
		case c == '\'' || c == '"':
			quote = c
		case c == '|' && i+1 < len(command) && command[i+1] == '|',
			c == '&' && i+1 < len(command) && command[i+1] == '&':
			i++
			stages, c = nil, ' '
			cur.Reset()
		case c == ';' || c == '\n':
			if strings.TrimSpace(command[i+1:]) == "" {
				continue
			}
			stages, c = nil, ' '
			cur.Reset()
		case c == '|':
			if i+1 < len(command) && command[i+1] == '&' {
				i++
			}
			stages = append(stages, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	stages = append(stages, cur.String())
	if len(stages) != n {
		return nil
	}
	names := make([]string, n)
	for i, s := range stages {
		names[i] = programName(s)
	}
	return names
}

// programName is the program a simple command runs, with git's subcommand.
func programName(command string) string {
	words := strings.Fields(command)
	for i, w := range words {
		w = strings.TrimLeft(w, "({")
		if w == "" || w == "!" || w == "time" || w == "env" || (strings.Contains(w, "=") && !strings.HasPrefix(w, "=")) {
			continue
		}
		w = w[strings.LastIndexByte(w, '/')+1:]
		if (w == "git" || w == "go") && i+1 < len(words) {
			return w + " " + words[i+1]
		}
		return w
	}
	return ""
}

// hiddenFailureNote opens the result the way any failed command's does, so
// everything that looks for a failure finds it.
func hiddenFailureNote(status int, program string) string {
	return fmt.Sprintf("exit status %d from %s (the end of the pipe succeeded and hid it)\n", status, program)
}
