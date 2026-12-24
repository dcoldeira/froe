package tools

import (
	"regexp"
	"strings"
)

// runsText matches a command that may execute text it is handed or a file just
// written, so quoted text beside one is not inert: bash -c '...', ssh host
// '...', cat <<'EOF' | sh, cat > x <<'EOF' then chmod +x x or ./x. The trailing
// class keeps file names such as bash.go from counting, and ./ counts only where
// a command starts, not in go test ./internal/tools/. go run is not here: it
// is how a model tries out a program, and that program holding the text as a
// string is the case this file exists for.
var runsText = regexp.MustCompile(`(^|[\s;&|(/` + "`" + `])(` +
	`bash|sh|zsh|dash|ksh|fish|eval|source|\.|ssh|su|env|xargs|parallel|watch|at|crontab|chmod|` +
	`python[0-9.]*|perl|ruby|node|php|awk|gawk|make)([\s;&|)<]|$)` +
	`|(^|[;&|(\n])\s*((time|nohup|exec|nice|timeout\s+\S+)\s+)?\./`)

// executable returns command without the text the shell only passes along:
// single-quoted strings and the bodies of heredocs with a quoted delimiter.
// Neither is expanded, so nothing in them runs unless another program is told
// to run it. When one might be, or the quoting does not parse, the command
// comes back whole: refusing too much is the safe mistake here.
//
// Measured 2026-12-24: asked to extend the denylist, qwen4-35b-a3b wrote Go
// files with cat <<'EOF' whose strings held "; sudo", "shutdown" and "rm -rf",
// and froe refused to write them until its loop detector ended the run.
func executable(command string) string {
	out, ok := dropInert(command)
	if !ok || runsText.MatchString(out) {
		return command
	}
	return out
}

type heredoc struct {
	delim  string
	quoted bool // <<'EOF': the body is literal
	tabs   bool // <<-EOF: leading tabs are ignored
}

// dropInert does the removal. ok is false when a quote or heredoc never ends.
func dropInert(s string) (out string, ok bool) {
	var b strings.Builder
	var pending []heredoc
	inDouble := false
	wordStart := true

	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			b.WriteString(s[i : i+2])
			i += 2
			wordStart = false
			continue
		case c == '"':
			inDouble = !inDouble
		case inDouble:
			// $(...) runs inside double quotes, so the text stays.
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			// $'...' has its own escapes; leave it to the whole-command check.
			if end < 0 || (i > 0 && s[i-1] == '$') {
				return "", false
			}
			b.WriteString("''")
			i += end + 2
			wordStart = false
			continue
		case c == '#' && wordStart:
			// A comment. An apostrophe in it opens no string.
			end := strings.IndexByte(s[i:], '\n')
			if end < 0 {
				end = len(s) - i
			}
			b.WriteString(s[i : i+end])
			i += end
			continue
		case strings.HasPrefix(s[i:], "<<<"):
			b.WriteString("<<<")
			i += 3
			continue
		case strings.HasPrefix(s[i:], "<<"):
			h, n, parsed := parseHeredoc(s[i:])
			if !parsed {
				return "", false
			}
			pending = append(pending, h)
			b.WriteString(s[i : i+n])
			i += n
			wordStart = false
			continue
		case c == '\n' && len(pending) > 0:
			b.WriteByte('\n')
			i++
			for _, h := range pending {
				n, closed := heredocBody(s[i:], h)
				if !closed {
					return "", false
				}
				if !h.quoted {
					b.WriteString(s[i : i+n])
				}
				i += n
			}
			// What follows the closing line is a new command. Say so with a
			// separator that survives whitespace being collapsed.
			b.WriteString("; ")
			pending = nil
			wordStart = true
			continue
		}
		b.WriteByte(c)
		wordStart = strings.IndexByte(" \t\n;&|(", c) >= 0
		i++
	}
	return b.String(), !inDouble && len(pending) == 0
}

var heredocStart = regexp.MustCompile(`^<<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([A-Za-z0-9_.]+))`)

func parseHeredoc(s string) (h heredoc, n int, ok bool) {
	m := heredocStart.FindStringSubmatch(s)
	if m == nil {
		return heredoc{}, 0, false
	}
	return heredoc{
		delim:  m[2] + m[3] + m[4],
		quoted: m[4] == "" || strings.Contains(m[0], `\`),
		tabs:   m[1] == "-",
	}, len(m[0]), true
}

// heredocBody returns the length of the body, its closing line included.
func heredocBody(s string, h heredoc) (n int, closed bool) {
	for n < len(s) {
		line, _, more := strings.Cut(s[n:], "\n")
		n += len(line)
		if more {
			n++
		}
		if h.tabs {
			line = strings.TrimLeft(line, "\t")
		}
		if line == h.delim {
			return n, true
		}
	}
	return n, false
}
