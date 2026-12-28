package main

import (
	"math/rand"
	"strings"
	"testing"
)

const longLine = "  • The \x1b[1mquick brown\x1b[0m fox jumps over \x1b[36mthe/very/long/path/to/a/lazy_dog.go\x1b[0m and 日本 again"

func TestWrapFitsEveryWidthAndLosesNothing(t *testing.T) {
	squash := func(s string) string { return strings.ReplaceAll(stripEscapes(s), " ", "") }
	for w := 2; w <= 130; w++ {
		rows := expand(longLine, w)
		for _, r := range rows {
			if n := visibleWidth(r); n > w {
				t.Errorf("width %d: row of %d: %q", w, n, r)
			}
		}
		if got := squash(strings.Join(rows, "")); got != squash(longLine) {
			t.Errorf("width %d: text changed: %q", w, got)
		}
	}
}

// Rows before the last are printed for good while the line still streams.
func TestWrapSettlesAllButTheLastRow(t *testing.T) {
	for w := 6; w <= 60; w++ {
		var before []string
		for i := 1; i <= len(longLine); i++ {
			if i < len(longLine) && (longLine[i]&0xC0 == 0x80 || strings.HasSuffix(longLine[:i], "\x1b") || strings.HasSuffix(longLine[:i], "\x1b[") || longLine[i] == 'm' && longLine[i-1] < 'A') {
				continue
			}
			rows := expand(longLine[:i], w)
			for j := 0; j < len(before)-1; j++ {
				if stripEscapes(rows[j]) != stripEscapes(before[j]) {
					t.Fatalf("width %d: row %d changed from %q to %q", w, j, before[j], rows[j])
				}
			}
			before = rows
		}
	}
}

func TestWrapHangsUnderTheText(t *testing.T) {
	rows := expand("  1. alpha beta gamma", 12)
	if strings.Join(rows, "|") != "  1. alpha|     beta|     gamma" {
		t.Errorf("%q", rows)
	}
	rows = expand("┃ alpha beta", 8)
	if strings.Join(rows, "|") != "┃ alpha|┃ beta" {
		t.Errorf("%q", rows)
	}
}

func TestTablesFitTheWidth(t *testing.T) {
	packed := tableMark + strings.Join([]string{
		"Name" + tableCell + "What it does",
		"alpha" + tableCell + "a fairly long description of alpha that needs to wrap",
		"b" + tableCell + "short",
	}, tableRow)
	for _, w := range []int{5, 12, 20, 40, 100} {
		for _, r := range expand(packed, w) {
			if n := visibleWidth(r); n > w {
				t.Errorf("width %d: row of %d: %q", w, n, r)
			}
		}
	}
	if got := expand(packed, 100)[3]; got != "  b      short" {
		t.Errorf("got %q", got)
	}
}

// term replays what the screen writes, folding on resize as tmux does.
type fakeTerm struct {
	rows    [][]rune
	r, c, w int
}

func (f *fakeTerm) write(s string) {
	for i := 0; i < len(s); {
		if n := escapeLen(s[i:]); n > 0 {
			e := s[i : i+n]
			arg := 0
			for _, d := range e[2 : n-1] {
				if d >= '0' && d <= '9' {
					arg = arg*10 + int(d-'0')
				}
			}
			switch e[n-1] {
			case 'A':
				f.r = max(0, f.r-max(1, arg))
			case 'C':
				f.c += arg
			case 'K':
				f.rows[f.r] = f.rows[f.r][:min(f.c, len(f.rows[f.r]))]
			case 'J':
				f.rows = f.rows[:f.r+1]
				f.rows[f.r] = f.rows[f.r][:min(f.c, len(f.rows[f.r]))]
			}
			i += n
			continue
		}
		r := []rune(s[i:])[0]
		i += len(string(r))
		switch r {
		case '\r':
			f.c = 0
		case '\n':
			f.r++
			for len(f.rows) <= f.r {
				f.rows = append(f.rows, nil)
			}
		default:
			for len(f.rows[f.r]) <= f.c {
				f.rows[f.r] = append(f.rows[f.r], ' ')
			}
			f.rows[f.r][f.c] = r
			f.c++
		}
	}
}

func (f *fakeTerm) fold(w int) {
	var out [][]rune
	r, c := 0, 0
	for i, row := range f.rows {
		if i == f.r {
			r, c = len(out)+f.c/w, f.c%w
		}
		for len(row) > w {
			out = append(out, append([]rune(nil), row[:w]...))
			row = row[w:]
		}
		out = append(out, append([]rune(nil), row...))
	}
	f.rows, f.r, f.c, f.w = out, r, c, w
}

func (f *fakeTerm) text() string {
	var b strings.Builder
	for _, r := range f.rows {
		b.WriteString(strings.TrimRight(string(r), " ") + "\n")
	}
	return b.String()
}

// After any resize the text must read as if it had been printed at that width.
func TestRefitRedrawsForTheNewWidth(t *testing.T) {
	log := []string{"  froe", "", "┃ a question that is long enough to need wrapping", "",
		"  An answer with quite a few words in it, so that it folds in narrow windows.", "  • item one goes on for a while too"}
	r := rand.New(rand.NewSource(1))
	s := &screen{fd: -1, w: 60, h: 200}
	f := &fakeTerm{rows: [][]rune{[]rune("shell$ froe"), nil}, r: 1, w: 60}
	var b strings.Builder
	for _, l := range log {
		s.commit(&b, l)
	}
	f.write(b.String())
	for i := 0; i < 300; i++ {
		w := 11 + r.Intn(110)
		f.fold(w)
		b.Reset()
		s.refit(&b, w, 200, 199)
		f.write(b.String())
		var want strings.Builder
		want.WriteString("shell$ froe\n")
		for _, l := range log {
			for _, row := range expand(l, w) {
				want.WriteString(strings.TrimRight(row, " ") + "\n")
			}
		}
		if got := strings.TrimRight(f.text(), "\n"); got != strings.TrimRight(want.String(), "\n") {
			t.Fatalf("step %d, width %d:\n%s\nwant:\n%s", i, w, got, want.String())
		}
	}
}
