package main

import (
	"math/rand"
	"strings"
	"testing"
)

func renderMD(text string, st style, chunk func() int) string {
	var b strings.Builder
	m := &markdown{st: st, out: func(s string) { b.WriteString(s) }}
	for len(text) > 0 {
		n := min(chunk(), len(text))
		m.feed(text[:n])
		text = text[n:]
	}
	m.flush()
	return b.String()
}

const mdSample = "# Title\n\nSome **bold**, *soft* and `co*de` text.\n\n\n- one\n  - two **x**\n1. first\n> quoted\n\n" +
	"```go\nx := a ** b\n\tif y {}\n```\n| A | B |\n|---|:-:|\n| `a|b` | **c** |\n\n---\n2 * 3 * 4, **/*.go and f(**kw)\nend"

func TestMarkdown(t *testing.T) {
	got := stripEscapes(renderMD(mdSample, style{on: true}, func() int { return 1 << 20 }))
	want := "  Title\n\n  Some bold, soft and co*de text.\n\n  • one\n    • two x\n  1. first\n  │ quoted\n\n" +
		"    x := a ** b\n    \tif y {}\n" + tableMark + "A" + tableCell + "B" + tableRow + "a|b" + tableCell + "c\n\n  ───\n" +
		"  2 * 3 * 4, **/*.go and f(**kw)\n  end\n"
	// f(**kw) opens bold: "(" is not a word character before the stars.
	want = strings.Replace(want, "f(**kw)", "f(kw)", 1)
	if got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
}

// A model's answer arrives in arbitrary pieces, down to single bytes.
func TestMarkdownIsTheSameHoweverItArrives(t *testing.T) {
	text := mdSample + "\n\nnaïve café 日本 — **ünï** done"
	whole := renderMD(text, style{on: true}, func() int { return 1 << 20 })
	for seed := int64(0); seed < 200; seed++ {
		r := rand.New(rand.NewSource(seed))
		if got := renderMD(text, style{on: true}, func() int { return 1 + r.Intn(7) }); got != whole {
			t.Fatalf("seed %d:\n%q\nwant:\n%q", seed, got, whole)
		}
	}
}

func TestCleanDropsControlCharacters(t *testing.T) {
	if got := clean("ls\x1b[2K\r\x07 -la\n\tok"); got != "ls[2K -la\n\tok" {
		t.Errorf("got %q", got)
	}
}
