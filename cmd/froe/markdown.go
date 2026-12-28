package main

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// markdown turns a model's streamed Markdown into styled logical lines for the
// chat screen. Text is passed on as soon as it is unambiguous, so an answer
// still appears word by word; only tables and code lines wait for their end.
type markdown struct {
	st  style
	out func(string)

	buf     string // input not yet understood
	inLine  bool   // the start of this line has been written
	base    string // the line's own style (a heading's)
	bold    bool
	italic  bool
	code    bool
	prev    rune // last character written on this line
	fence   string
	lang    string
	table   []string
	written bool // anything at all has been written
	blank   bool // the last line written was empty
}

const mdIndent = "  "

func (m *markdown) feed(text string) {
	m.buf += clean(text)
	for m.step(false) {
	}
}

// flush ends the answer: whatever is held is written, and the line closed.
func (m *markdown) flush() {
	if m.buf != "" && !strings.HasSuffix(m.buf, "\n") {
		m.buf += "\n"
	}
	for m.step(true) {
	}
	m.endTable()
	if m.inLine {
		m.endLine()
	}
	m.fence, m.lang = "", ""
}

// step consumes some of buf and reports whether to go on.
func (m *markdown) step(final bool) bool {
	if m.buf == "" {
		return false
	}
	if m.inLine {
		return m.inlineText()
	}
	line, _, whole := strings.Cut(m.buf, "\n")
	trimmed := strings.TrimSpace(line)

	if m.fence != "" {
		if !whole {
			return false
		}
		m.buf = m.buf[len(line)+1:]
		if strings.HasPrefix(trimmed, m.fence) && strings.Trim(trimmed, m.fence[:1]) == "" {
			m.fence, m.lang = "", ""
			return true
		}
		m.writeLine(mdIndent + "  " + m.codeLine(line))
		return true
	}

	// These are only known once the line is complete.
	if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") || strings.HasPrefix(trimmed, "|") {
		if !whole {
			return false
		}
		m.buf = m.buf[len(line)+1:]
		if trimmed[0] == '|' {
			m.table = append(m.table, trimmed)
			return true
		}
		m.endTable()
		m.fence, m.lang = trimmed[:3], strings.TrimSpace(trimmed[3:])
		return true
	}
	if !whole && (trimmed == "" || (!strings.Contains(strings.TrimLeft(line, " "), " ") && mayBeMarker(trimmed))) {
		return false
	}
	m.endTable()

	if whole && trimmed == "" {
		m.buf = m.buf[len(line)+1:]
		m.blankLine()
		return true
	}
	if whole && len(trimmed) >= 3 && (strings.Trim(trimmed, "-") == "" || strings.Trim(trimmed, "*") == "" || strings.Trim(trimmed, "_") == "") {
		m.buf = m.buf[len(line)+1:]
		m.writeLine(mdIndent + m.st.dim("───"))
		return true
	}

	indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
	rest := line[len(indent):]
	marker, _, spaced := strings.Cut(rest, " ")
	m.bold, m.italic, m.code, m.base, m.prev = false, false, false, "", 0
	used := len(indent)
	lead := mdIndent + indent
	switch {
	case spaced && len(marker) <= 6 && strings.Trim(marker, "#") == "" && marker != "":
		m.base = "1;33"
		used += len(marker) + 1
	case spaced && (marker == "-" || marker == "*" || marker == "+"):
		lead += "• "
		used += len(marker) + 1
	case spaced && isNumbered(marker):
		lead += marker + " "
		used += len(marker) + 1
	case strings.HasPrefix(marker, ">"):
		lead += m.st.dim("│") + " "
		used++
		if strings.HasPrefix(rest[1:], " ") {
			used++
		}
	}
	m.inLine, m.written, m.blank = true, true, false
	m.out(lead + m.sgr())
	m.buf = m.buf[used:]
	return true
}

// mayBeMarker reports whether a first word could still turn out to be a
// heading, bullet, number, quote, fence or rule.
func mayBeMarker(s string) bool {
	return strings.ContainsRune("#-*+>`~_|", rune(s[0])) || (len(s) <= 4 && s[0] >= '0' && s[0] <= '9')
}

// inlineText writes the rest of the current line as far as it is known.
func (m *markdown) inlineText() bool {
	var b strings.Builder
	defer func() {
		if b.Len() > 0 {
			m.out(b.String())
		}
	}()
	toggle := func(flag *bool, marker string) {
		*flag = !*flag
		if m.st.on {
			b.WriteString("\x1b[0m" + m.sgr())
		} else {
			b.WriteString(marker)
		}
	}
	for m.buf != "" {
		r, size := utf8.DecodeRuneInString(m.buf)
		if r == utf8.RuneError && !utf8.FullRuneInString(m.buf) {
			return false // the rest of the character is still to come
		}
		switch {
		case r == '\n':
			m.buf = m.buf[1:]
			if b.Len() > 0 {
				m.out(b.String())
				b.Reset()
			}
			m.endLine()
			return true
		case r == '`':
			m.buf = m.buf[1:]
			toggle(&m.code, "`")
			continue
		case r == '*' && !m.code:
			stars := len(m.buf) - len(strings.TrimLeft(m.buf, "*"))
			if !utf8.FullRuneInString(m.buf[stars:]) {
				return false // what follows decides
			}
			next, _ := utf8.DecodeRuneInString(m.buf[stars:])
			// Opening needs a word right after, so 2 * 3 and **/x stay as
			// they are; closing needs one right before.
			opens := !wordRune(m.prev) && (wordRune(next) || strings.ContainsRune("`\"'([_$", next))
			closes := m.prev != 0 && !unicode.IsSpace(m.prev)
			strong, em := stars == 2 || stars == 3, stars == 1 || stars == 3
			ok := stars <= 3 &&
				(!strong || (m.bold && closes) || (!m.bold && opens)) &&
				(!em || (m.italic && closes) || (!m.italic && opens))
			m.buf = m.buf[stars:]
			if !ok {
				b.WriteString(strings.Repeat("*", stars))
				m.prev = '*'
				continue
			}
			if strong {
				toggle(&m.bold, "**")
			}
			if em {
				toggle(&m.italic, "*")
			}
			continue
		}
		b.WriteString(m.buf[:size])
		m.prev = r
		m.buf = m.buf[size:]
	}
	return false
}

func wordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// sgr opens the styles in force.
func (m *markdown) sgr() string {
	if !m.st.on {
		return ""
	}
	var codes []string
	if m.base != "" {
		codes = append(codes, m.base)
	}
	if m.bold {
		codes = append(codes, "1")
	}
	if m.italic {
		codes = append(codes, "3")
	}
	if m.code {
		codes = append(codes, "36")
	}
	if len(codes) == 0 {
		return ""
	}
	return "\x1b[" + strings.Join(codes, ";") + "m"
}

func (m *markdown) endLine() {
	if m.sgr() != "" {
		m.out("\x1b[0m")
	}
	m.out("\n")
	m.inLine = false
}

func (m *markdown) writeLine(s string) {
	m.out(s + "\n")
	m.written, m.blank = true, false
}

// blankLine writes one empty line, never two and never at the start.
func (m *markdown) blankLine() {
	if m.written && !m.blank {
		m.out("\n")
		m.blank = true
	}
}

func (m *markdown) codeLine(line string) string {
	if m.lang == "diff" {
		switch {
		case strings.HasPrefix(line, "+"):
			return m.st.green(line)
		case strings.HasPrefix(line, "-"):
			return m.st.red(line)
		}
		return line
	}
	return m.st.cyan(line)
}

// endTable writes the table collected so far as one logical line.
func (m *markdown) endTable() {
	if len(m.table) == 0 {
		return
	}
	var rows []string
	for i, line := range m.table {
		cells := splitCells(line)
		if i == 1 && strings.Trim(strings.Join(cells, ""), "-: ") == "" {
			continue
		}
		for c := range cells {
			cells[c] = m.inlineCell(cells[c], i == 0)
		}
		rows = append(rows, strings.Join(cells, tableCell))
	}
	m.table = nil
	m.writeLine(tableMark + strings.Join(rows, tableRow))
}

// splitCells splits a table row at its pipes, except escaped ones and ones in
// code.
func splitCells(line string) []string {
	line = strings.TrimPrefix(strings.TrimSpace(line), "|")
	var cells []string
	var b strings.Builder
	code := false
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line) && line[i+1] == '|':
			b.WriteByte('|')
			i++
		case line[i] == '|' && !code:
			cells = append(cells, strings.TrimSpace(b.String()))
			b.Reset()
		default:
			if line[i] == '`' {
				code = !code
			}
			b.WriteByte(line[i])
		}
	}
	if rest := strings.TrimSpace(b.String()); rest != "" {
		cells = append(cells, rest)
	}
	return cells
}

func (m *markdown) inlineCell(text string, header bool) string {
	var b strings.Builder
	c := &markdown{st: m.st, out: func(s string) { b.WriteString(s) }, inLine: true, buf: text + "\n"}
	if header {
		c.base = "1"
		b.WriteString(c.sgr())
	}
	c.inlineText()
	return strings.TrimSuffix(b.String(), "\n")
}

// clean drops control characters from text froe did not write. An escape
// sequence in a file or a model's answer could otherwise move the cursor or
// hide part of a command waiting for approval.
func clean(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		// An invalid byte may be half of a character whose other half comes
		// with the next piece, so it is kept.
		if (r >= 0x20 && r < 0x7f) || r >= 0xa0 || r == '\n' || r == '\t' {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}
