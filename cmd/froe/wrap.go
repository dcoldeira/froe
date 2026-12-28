package main

import (
	"strings"
	"unicode/utf8"
)

// The chat screen is handed whole logical lines - a paragraph is one line,
// however long - and wraps them here at the width the window has now. It keeps
// the lines, so a resize wraps them again instead of leaving text folded for
// the old width.

// maxProse is the widest a wrapped line gets. Longer lines are hard to read,
// so a wide window leaves the rest empty.
const maxProse = 110

// A table travels as one logical line: tableMark, then rows separated by
// tableRow and cells by tableCell. Its columns depend on the width, so it can
// only be laid out when it is drawn.
const (
	tableMark = "\x1c"
	tableRow  = "\x1d"
	tableCell = "\x1e"
)

// expand lays out one logical line as screen rows of at most w columns.
func expand(line string, w int) []string {
	if w < 1 {
		w = 1
	}
	if i := strings.Index(line, tableMark); i >= 0 {
		return tableRows(line[i+len(tableMark):], w)
	}
	return wrapLine(line, min(w, maxProse))
}

// wrapLine breaks a line at spaces, and inside a word only when the word alone
// is wider than a row. Rows after the first repeat the line's indent, and
// colours carry over the break.
//
// It is stable while a line streams: appending text never changes any row but
// the last, so finished rows can be printed for good.
func wrapLine(line string, w int) []string {
	lead := hangingIndent(line)
	leadW := visibleWidth(lead)
	if leadW > w/2 {
		lead, leadW = "", 0
	}

	var (
		rows   []string
		row    strings.Builder
		col    int
		sgr    string // colours in force, to reopen on the next row
		spaces int    // held until a word follows, so rows have no loose ends
	)
	breakRow := func() {
		if sgr != "" {
			row.WriteString("\x1b[0m")
		}
		rows = append(rows, row.String())
		row.Reset()
		row.WriteString(lead + sgr)
		col, spaces = leadW, 0
	}

	for i := 0; i < len(line); {
		if n := escapeLen(line[i:]); n > 0 {
			esc := line[i : i+n]
			if esc == "\x1b[0m" {
				sgr = ""
			} else {
				sgr += esc
			}
			row.WriteString(esc)
			i += n
			continue
		}
		if line[i] == ' ' {
			spaces++
			i++
			continue
		}
		// The word, with any colour changes inside it.
		end, wordW := i, 0
		for end < len(line) && line[end] != ' ' {
			if n := escapeLen(line[end:]); n > 0 {
				end += n
				continue
			}
			r, size := utf8.DecodeRuneInString(line[end:])
			wordW += runeWidth(r)
			end += size
		}
		if col+spaces+wordW > w && col > leadW {
			breakRow()
		} else {
			spaces = min(spaces, max(0, w-col-1))
			row.WriteString(strings.Repeat(" ", spaces))
			col += spaces
			spaces = 0
		}
		for i < end {
			if n := escapeLen(line[i:]); n > 0 {
				esc := line[i : i+n]
				if esc == "\x1b[0m" {
					sgr = ""
				} else {
					sgr += esc
				}
				row.WriteString(esc)
				i += n
				continue
			}
			r, size := utf8.DecodeRuneInString(line[i:])
			if col+runeWidth(r) > w && col > leadW {
				breakRow()
			}
			row.WriteString(line[i : i+size])
			col += runeWidth(r)
			i += size
		}
	}
	return append(rows, row.String())
}

// hangingIndent is what the rows after the first start with: the line's own
// indent, plus the width of a list marker, or the bar of a quoted block again.
func hangingIndent(line string) string {
	var lead strings.Builder
	i := 0
	for i < len(line) && line[i] == ' ' {
		lead.WriteByte(' ')
		i++
	}
	start := i
	for n := escapeLen(line[i:]); n > 0; n = escapeLen(line[i:]) {
		i += n
	}
	word, _, ok := strings.Cut(line[i:], " ")
	if !ok {
		return lead.String()
	}
	plain := stripEscapes(word)
	switch {
	case plain == "┃" || plain == "│":
		return lead.String() + line[start:i] + word + " "
	case plain == "•" || plain == "$" || plain == "→" || plain == "←" || plain == "✱" || plain == "✗" || isNumbered(plain):
		return lead.String() + strings.Repeat(" ", visibleWidth(word)+1)
	}
	return lead.String()
}

func isNumbered(s string) bool {
	n := len(s) - 1
	if n < 1 || n > 3 || (s[n] != '.' && s[n] != ')') {
		return false
	}
	return strings.Trim(s[:n], "0123456789") == ""
}

func stripEscapes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if n := escapeLen(s[i:]); n > 0 {
			i += n
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// tableRows lays a table out in w columns. When it does not fit, the widest
// columns give way first and their cells wrap.
func tableRows(packed string, w int) []string {
	var cells [][]string
	cols := 0
	for _, r := range strings.Split(packed, tableRow) {
		row := strings.Split(r, tableCell)
		cells = append(cells, row)
		cols = max(cols, len(row))
	}
	const indent, gap = 2, 2
	width := make([]int, cols)
	total := indent + gap*(cols-1)
	for c := range width {
		width[c] = 1
		for _, r := range cells {
			if c < len(r) {
				width[c] = max(width[c], visibleWidth(r[c]))
			}
		}
		total += width[c]
	}
	for total > w {
		widest := 0
		for c := range width {
			if width[c] > width[widest] {
				widest = c
			}
		}
		if width[widest] <= 4 {
			break
		}
		width[widest]--
		total--
	}
	if total > w {
		// Too narrow for columns at all: one cell under another.
		var out []string
		for _, r := range cells {
			for _, c := range r {
				out = append(out, wrapLine("  "+c, w)...)
			}
			out = append(out, "")
		}
		return out[:len(out)-1]
	}

	var out []string
	for i, r := range cells {
		wrapped := make([][]string, cols)
		height := 1
		for c := range wrapped {
			if c < len(r) {
				wrapped[c] = wrapLine(r[c], width[c])
			}
			height = max(height, len(wrapped[c]))
		}
		for h := 0; h < height; h++ {
			var b strings.Builder
			b.WriteString(strings.Repeat(" ", indent))
			for c := range wrapped {
				cell := ""
				if h < len(wrapped[c]) {
					cell = wrapped[c][h]
				}
				b.WriteString(cell)
				if c < cols-1 {
					b.WriteString(strings.Repeat(" ", max(0, width[c]-visibleWidth(cell))+gap))
				}
			}
			out = append(out, strings.TrimRight(b.String(), " "))
		}
		if i == 0 {
			var rule []string
			for _, n := range width {
				rule = append(rule, strings.Repeat("─", n))
			}
			out = append(out, strings.Repeat(" ", indent)+strings.Join(rule, strings.Repeat(" ", gap)))
		}
	}
	return out
}
