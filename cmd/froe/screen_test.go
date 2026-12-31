package main

import (
	"strings"
	"testing"
	"time"

	"github.com/dcoldeira/froe/internal/perms"
)

func TestVisibleWidthSkipsEscapesAndCountsWideRunes(t *testing.T) {
	if n := visibleWidth("\x1b[2mdim\x1b[0m text"); n != 8 {
		t.Errorf("styled text: %d, want 8", n)
	}
	if n := visibleWidth("日本"); n != 4 {
		t.Errorf("wide runes: %d, want 4", n)
	}
	if rows := visibleRows("", 10); rows != 0 {
		t.Errorf("empty line takes %d rows", rows)
	}
	if rows := visibleRows("0123456789", 10); rows != 1 {
		t.Errorf("an exactly full row is %d rows, want 1", rows)
	}
}

// Cutting a long streamed line must keep its escapes and not lose text.
func TestSplitVisibleKeepsEscapesWithTheHead(t *testing.T) {
	head, tail := splitVisible("\x1b[2mabcdef\x1b[0m", 4)
	if head != "\x1b[2mabcd" || tail != "ef\x1b[0m" {
		t.Errorf("got %q | %q", head, tail)
	}
	if visibleWidth(head) != 4 {
		t.Errorf("head is %d columns", visibleWidth(head))
	}
}

func TestApprovalKeys(t *testing.T) {
	for k, want := range map[key]perms.Decision{
		{kind: kRune, r: 'y'}: perms.Allow,
		{kind: kRune, r: 'a'}: perms.AlwaysAllow,
		{kind: kRune, r: 'n'}: perms.Deny,
		{kind: kInterrupt}:    perms.Deny,
	} {
		if d, ok := answerKey(k); !ok || d != want {
			t.Errorf("%+v: got %v %v, want %v", k, d, ok, want)
		}
	}
	if _, ok := answerKey(key{kind: kRune, r: 'x'}); ok {
		t.Error("an unrelated key answered the question")
	}
	// Enter is not an answer: it used to mean no, and a user pressed it at
	// "allow?" for an rm expecting yes (2026-11-07).
	if _, ok := answerKey(key{kind: kEnter}); ok {
		t.Error("Enter answered the question")
	}
}

// redraw counts each of these lines as one row. In a 49-column window the
// running hint (52 columns) wrapped, and every spinner tick printed a new
// "working" line under the last (2026-12-27).
func TestLiveAreaLinesFitNarrowWindows(t *testing.T) {
	for _, w := range []int{1, 4, 8, 20, 30, 49, 80, 200} {
		idle := &screen{fd: -1, st: style{on: true}}
		armed := &screen{fd: -1, st: style{on: true}}
		armed.ed.armed = true
		running := &screen{fd: -1, st: style{on: true}, running: true, started: time.Now()}
		asking := &screen{fd: -1, st: style{on: true}, asking: make(chan perms.Answer)}
		whyNot := &screen{fd: -1, st: style{on: true}, asking: make(chan perms.Answer), whyNot: true}
		for name, s := range map[string]*screen{"idle": idle, "armed": armed, "running": running, "asking": asking, "why not": whyNot} {
			s.label, s.dir = "auto · qwen4-35b-a3b", "~/development/qrl"
			lines, _ := s.box(w, 20)
			for _, l := range append(lines, s.statusLine(w)) {
				if n := visibleWidth(l); n > w {
					t.Errorf("%s at width %d: %d columns: %q", name, w, n, l)
				}
			}
		}
	}
}

// The box must fit whatever height the window leaves it, down to one row.
func TestBoxFitsShortWindows(t *testing.T) {
	for room := 1; room <= 12; room++ {
		s := &screen{fd: -1, label: "m", dir: "~"}
		s.ed.buf = []rune("one\ntwo\nthree\nfour\nfive\nsix\nseven")
		s.ed.pos = len(s.ed.buf)
		lines, cur := s.box(40, room)
		if len(lines) > room {
			t.Errorf("room %d: %d rows", room, len(lines))
		}
		if cur.row >= len(lines) || !strings.Contains(lines[cur.row], "seven") {
			t.Errorf("room %d: cursor row %d is not the line being typed: %q", room, cur.row, lines)
		}
	}
}

func TestSayingWhyNot(t *testing.T) {
	typed := func(s *screen, text string) {
		for _, r := range text {
			s.handle(key{kind: kRune, r: r})
		}
	}
	ch := make(chan perms.Answer, 1)
	s := &screen{fd: -1, asking: ch}
	s.ed.insert([]rune("my next prompt"))

	// w, then nothing: back at the question, nothing decided.
	typed(s, "w")
	s.handle(key{kind: kEnter})
	if s.asking == nil || s.whyNot || len(ch) != 0 {
		t.Fatal("an empty reason settled the question")
	}
	// Letters that answer the question are only letters in a reason.
	typed(s, "wany other way")
	s.handle(key{kind: kEnter})
	if got := <-ch; got.Decision != perms.Deny || got.Why != "any other way" {
		t.Errorf("got %+v", got)
	}
	if string(s.ed.buf) != "my next prompt" || len(s.queue) != 0 || s.whyNot {
		t.Errorf("the prompt being typed is now %q, queue %q", string(s.ed.buf), s.queue)
	}
}
