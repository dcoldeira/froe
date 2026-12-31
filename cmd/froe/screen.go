package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dcoldeira/froe/internal/perms"
	"golang.org/x/term"
)

// screen keeps the prompt box pinned at the bottom of the terminal for the
// whole chat, with everything else printed above it - the layout Claude Code
// uses. `froe chat` only; `froe rpc` (Neovim) and `froe do` never touch it.
//
// Output is never drawn into a scroll region. Inside tmux, lines that scroll
// out of a region that stops short of the bottom row are not kept in
// history, so a long answer could not be scrolled back to. Instead the box
// and the unfinished output line above it form a "live" area at the bottom:
// each update erases it, prints whatever output is now complete as ordinary
// lines (which scroll into history as normal), and draws the live area again.
//
// To catch every write without threading a writer through the renderer,
// os.Stdout and os.Stderr point at a pipe for the duration, and the screen
// reads the other end. The terminal is in raw mode throughout, so a single
// goroutine owns the keyboard: the box takes typing while the model works
// (Enter queues the prompt), Ctrl+C stops a run, and approvals are answered
// with a key instead of a line read behind the box's back.
type screen struct {
	mu  sync.Mutex
	ed  editor
	fd  int
	tty *os.File
	st  style

	saved            *term.State
	origOut, origErr *os.File
	pw               *os.File
	drained          chan struct{}
	stopTick         chan struct{}

	w, h        int     // the window as last drawn
	partial     string  // output after the last newline, its last row in the live area
	partialDone []int   // widths of the rows of partial already printed for good
	log         []entry // what has been printed, to wrap again after a resize
	live        []int   // widths of the live area's rows
	cursor      cell    // the cursor within the live area

	// After a resize only the terminal knows how much is still on screen, so
	// it is asked, and output waits in held for the answer.
	asked        time.Time
	askedW, rows int // the width asked at, and the cursor's row from the top
	askedH       int
	held         string

	activity string // the tool call in progress
	label    string // the model, shown in the box
	dir      string

	running bool
	started time.Time
	cancel  context.CancelFunc
	asking  chan perms.Answer
	whyNot  bool   // the box takes the reason for a no; the question waits
	aside   editor // what was being typed when the reason took the box
	spin    int

	queue  []string
	wake   chan struct{}
	closed bool
	why    error
}

// entry is one logical line that has been printed, and the widths of the rows
// it took. The terminal folds those rows itself when the window narrows, so
// the widths say how far up they now reach.
type entry struct {
	text string
	rows []int
}

// maxLog is how many lines are kept. Only what is on screen is ever drawn
// again, so this only has to outnumber the rows of a tall window.
const maxLog = 500

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func newScreen(st style) (*screen, error) {
	s := &screen{
		fd: int(os.Stdin.Fd()), tty: os.Stderr, st: st,
		drained: make(chan struct{}), stopTick: make(chan struct{}),
		wake: make(chan struct{}, 1),
	}
	saved, err := term.MakeRaw(s.fd)
	if err != nil {
		return nil, err
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		term.Restore(s.fd, saved)
		return nil, err
	}
	s.saved, s.pw = saved, pw
	s.origOut, s.origErr = os.Stdout, os.Stderr
	os.Stdout, os.Stderr = pw, pw
	fmt.Fprint(s.tty, modesOn)

	go s.readOutput(pr)
	go s.readKeys()
	go s.tick()

	s.mu.Lock()
	s.redraw("")
	s.mu.Unlock()
	return s, nil
}

// close hands the terminal back as it was found, after the last output.
func (s *screen) close() {
	os.Stdout, os.Stderr = s.origOut, s.origErr
	s.pw.Close()
	<-s.drained
	close(s.stopTick)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != "" {
		s.w, s.h = s.width(), s.height() // no time to ask; keep the output
		s.redraw(s.held)
	}
	var b strings.Builder
	s.home(&b)
	if s.partial != "" {
		s.commit(&b, s.partial)
		s.partial = ""
	}
	b.WriteString(modesOff + "\x1b[?25h")
	fmt.Fprint(s.tty, b.String())
	term.Restore(s.fd, s.saved)
}

// next blocks until a prompt has been submitted.
func (s *screen) next() (string, error) {
	for {
		s.mu.Lock()
		if len(s.queue) > 0 {
			text := s.queue[0]
			s.queue = s.queue[1:]
			s.redraw("")
			s.mu.Unlock()
			return text, nil
		}
		if s.closed {
			s.mu.Unlock()
			return "", s.why
		}
		s.mu.Unlock()
		<-s.wake
	}
}

func (s *screen) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// startRun shows the run as in progress; cancel stops it on Ctrl+C.
func (s *screen) startRun(cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running, s.started, s.cancel = true, time.Now(), cancel
	s.redraw("")
}

func (s *screen) endRun() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running, s.cancel = false, nil
	s.redraw("")
}

// diffLine colours an edit's removed lines red and added lines green.
func (s *screen) diffLine(tool, line string) string {
	if tool != "edit_file" {
		return line
	}
	switch {
	case strings.HasPrefix(line, "- "):
		return s.st.red(line)
	case strings.HasPrefix(line, "+ "):
		return s.st.green(line)
	}
	return line
}

// ask reads the answer to an approval request from a key typed into the
// screen. chatView has already shown what is being asked.
func (s *screen) ask() perms.Answer {
	ch := make(chan perms.Answer, 1)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return perms.Answer{Decision: perms.Deny}
	}
	s.asking = ch
	s.redraw("")
	s.mu.Unlock()

	return <-ch
}

// setActivity says what the running line shows; "" is plain "working".
func (s *screen) setActivity(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activity = what
}

// setInfo sets the model and directory shown around the box.
func (s *screen) setInfo(label, dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.label, s.dir = label, dir
	s.redraw("")
}

func (s *screen) readOutput(pr *os.File) {
	defer close(s.drained)
	buf := make([]byte, 8192)
	held := ""
	for {
		n, err := pr.Read(buf)
		if n > 0 {
			text := held + string(buf[:n])
			cut := wholeUntil(text)
			held = text[cut:]
			s.mu.Lock()
			s.redraw(text[:cut])
			s.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// wholeUntil is where s has to be cut so that it does not end inside a
// character or a colour code, which a full read buffer can split.
func wholeUntil(s string) int {
	if i := strings.LastIndexByte(s, 0x1b); i >= 0 && len(s)-i < 32 {
		rest := s[i:]
		if len(rest) < 2 || (rest[1] == '[' && !strings.ContainsFunc(rest[2:], func(r rune) bool { return r >= 0x40 && r <= 0x7e })) {
			return i
		}
	}
	for i := len(s) - 1; i >= 0 && i >= len(s)-3; i-- {
		if utf8.RuneStart(s[i]) {
			if !utf8.FullRuneInString(s[i:]) {
				return i
			}
			break
		}
	}
	return len(s)
}

func (s *screen) readKeys() {
	buf := make([]byte, 4096)
	var pending []byte
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			s.mu.Lock()
			s.leave(io.EOF)
			s.mu.Unlock()
			return
		}
		pending = append(pending, buf[:n]...)
		var keys []key
		keys, pending = decode(pending)
		s.mu.Lock()
		for _, k := range keys {
			s.handle(k)
		}
		s.redraw("")
		s.mu.Unlock()
	}
}

func (s *screen) tick() {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-s.stopTick:
			return
		case <-t.C:
			s.mu.Lock()
			// Polled, because the signal for a resize does not exist on
			// Windows and asking the terminal its size costs nothing.
			resized := s.w != s.width() || s.h != s.height()
			if s.running {
				s.spin++
			}
			if s.running || resized {
				s.redraw("")
			}
			s.mu.Unlock()
		}
	}
}

// leave records that the user is going, stopping any run and question.
func (s *screen) leave(why error) {
	if s.closed {
		return
	}
	s.closed, s.why = true, why
	if s.asking != nil {
		s.answer(perms.Answer{Decision: perms.Deny})
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.signal()
}

// handle applies one key. Called with mu held.
func (s *screen) handle(k key) {
	if k.kind == kCursor {
		if !s.asked.IsZero() && s.rows < 0 {
			s.rows = max(0, int(k.r)-1)
		}
		return
	}
	if s.asking != nil && !s.whyNot {
		if k.kind == kRune && (k.r == 'w' || k.r == 'W') {
			s.whyNot, s.aside, s.ed = true, s.ed, editor{}
		} else if d, ok := answerKey(k); ok {
			s.answer(perms.Answer{Decision: d})
		}
		return
	}
	if s.whyNot {
		// Leaving it empty goes back to the question: nothing is refused by
		// accident, and nothing is allowed.
		if k.kind == kInterrupt || k.kind == kEOF || (k.kind == kEnter && strings.TrimSpace(string(s.ed.buf)) == "") {
			s.whyNot, s.ed = false, s.aside
			return
		}
		if submit, _ := s.ed.apply(k); submit {
			s.answer(perms.Answer{Decision: perms.Deny, Why: s.ed.take()})
		}
		return
	}
	switch k.kind {
	case kUp:
		s.ed.vertical(-1, s.textWidth())
		return
	case kDown:
		s.ed.vertical(1, s.textWidth())
		return
	case kInterrupt:
		if s.running && len(s.ed.buf) == 0 {
			s.cancel()
			return
		}
	case kEOF:
		if s.running && len(s.ed.buf) == 0 {
			return // leaving mid-run would drop the run's output
		}
	}
	submit, err := s.ed.apply(k)
	if err != nil {
		s.leave(err)
		return
	}
	if submit {
		s.queue = append(s.queue, s.ed.take())
		s.signal()
	}
}

// answer settles the question and gives the box back to what was in it.
func (s *screen) answer(a perms.Answer) {
	s.asking <- a
	s.asking = nil
	if s.whyNot {
		s.whyNot, s.ed = false, s.aside
	}
}

func answerKey(k key) (perms.Decision, bool) {
	switch k.kind {
	case kRune:
		switch k.r {
		case 'y', 'Y':
			return perms.Allow, true
		case 'a', 'A':
			return perms.AlwaysAllow, true
		case 'n', 'N':
			return perms.Deny, true
		}
	case kInterrupt:
		return perms.Deny, true
	case kEnter:
		// Not an answer. Enter used to mean no, and on 2026-11-07 a user who
		// pressed it at "allow?" for an rm got "→ no" without meaning it.
		return perms.Deny, false
	}
	return perms.Deny, false
}

func (s *screen) width() int {
	w, _, err := term.GetSize(s.fd)
	if err != nil || w < 1 {
		return 80
	}
	return w
}

func (s *screen) height() int {
	_, h, err := term.GetSize(s.fd)
	if err != nil || h < 1 {
		return 24
	}
	return h
}

// textWidth leaves room for the bar before the text and the cursor after it.
func (s *screen) textWidth() int { return max(1, s.width()-3) }

// home moves to the top of the live area and erases it.
func (s *screen) home(b *strings.Builder) {
	b.WriteString("\x1b[?25l")
	if s.cursor.row > 0 {
		fmt.Fprintf(b, "\x1b[%dA", s.cursor.row)
	}
	eraseBelow(b, s.h)
	s.cursor, s.live = cell{}, nil
}

// eraseBelow clears from the start of the cursor's row to the end of the
// screen. The first row goes separately: tmux takes a clear from the top left
// corner to mean "clear" and saves the whole screen to its history, which
// left a stale copy of the conversation there on each resize (2026-12-28).
func eraseBelow(b *strings.Builder, h int) {
	if h < 2 {
		b.WriteString("\r\x1b[K")
		return
	}
	b.WriteString("\r\x1b[K\n\x1b[J\x1b[A")
}

const askCursor = "\x1b[6n"

// cursorRow is how many rows are above the cursor on screen, or not ok while
// the terminal has yet to say. A terminal that does not answer soon is taken
// to have the cursor at the bottom.
func (s *screen) cursorRow(w, h int) (int, bool) {
	if s.asked.IsZero() || s.askedW != w || s.askedH != h {
		s.asked, s.askedW, s.askedH, s.rows = time.Now(), w, h, -1
		fmt.Fprint(s.tty, askCursor)
		return 0, false
	}
	if s.rows < 0 {
		if !s.closed && time.Since(s.asked) < 300*time.Millisecond {
			return 0, false
		}
		s.rows = h - 1
	}
	s.asked = time.Time{}
	return s.rows, true
}

// refit runs when the window has changed size. The terminal has already folded
// what was on screen at the new width, so this works out how far up the last
// lines now start, erases from there, and prints them again wrapped to fit.
// Lines further up have left the screen and stay as they were.
func (s *screen) refit(b *strings.Builder, w, h, above int) {
	folded := func(widths []int) int {
		n := 0
		for _, c := range widths {
			n += max(1, (c+w-1)/w)
		}
		return n
	}
	up := s.cursor.col / w
	if s.cursor.row <= len(s.live) {
		up += folded(s.live[:s.cursor.row])
	}
	up += folded(s.partialDone)
	from := len(s.log)
	for from > 0 {
		n := folded(s.log[from-1].rows)
		if up+n > above {
			break
		}
		up += n
		from--
	}
	up = max(0, min(up, above))

	b.WriteString("\x1b[?25l")
	if up > 0 {
		fmt.Fprintf(b, "\x1b[%dA", up)
	}
	eraseBelow(b, h)
	s.cursor, s.live, s.partialDone = cell{}, nil, nil
	s.w, s.h = w, h
	for i := from; i < len(s.log); i++ {
		s.log[i].rows = printRows(b, expand(s.log[i].text, w))
	}
}

// printRows writes rows for good and returns their widths.
func printRows(b *strings.Builder, rows []string) []int {
	widths := make([]int, len(rows))
	for i, r := range rows {
		b.WriteString(r + "\r\n")
		widths[i] = visibleWidth(r)
	}
	return widths
}

// commit prints the rest of a finished line and remembers it.
func (s *screen) commit(b *strings.Builder, line string) {
	rows := expand(line, s.w)
	done := min(len(s.partialDone), len(rows))
	widths := append(s.partialDone[:done:done], printRows(b, rows[done:])...)
	s.partialDone = nil
	s.log = append(s.log, entry{line, widths})
	if len(s.log) > maxLog {
		s.log = append([]entry(nil), s.log[len(s.log)-maxLog:]...)
	}
}

// redraw prints out (new output, possibly empty) above the box and draws the
// live area again. Called with mu held.
func (s *screen) redraw(out string) {
	w, h := s.width(), s.height()
	var b strings.Builder
	if s.w != 0 && (w != s.w || h != s.h) {
		s.held += out
		row, ok := s.cursorRow(w, h)
		if !ok {
			return
		}
		out, s.held = s.held, ""
		s.refit(&b, w, h, row)
	} else {
		s.w, s.h = w, h
		s.home(&b)
	}

	text := s.partial + strings.ReplaceAll(strings.ReplaceAll(out, "\r", ""), "\t", "    ")
	for {
		line, rest, ok := strings.Cut(text, "\n")
		if !ok {
			break
		}
		s.commit(&b, line)
		text = rest
	}
	s.partial = text

	// An unfinished line keeps growing as the model streams a paragraph. All
	// its rows but the last are settled, so they are printed for good and the
	// live area cannot outgrow the screen.
	var lines []string // each fits in one row
	if s.partial != "" && !strings.Contains(s.partial, tableMark) {
		rows := expand(s.partial, w)
		if done := len(s.partialDone); done < len(rows)-1 {
			s.partialDone = append(s.partialDone, printRows(&b, rows[done:len(rows)-1])...)
		}
		lines = append(lines, fitWidth(rows[len(rows)-1], w))
	}

	// What does not fit in a small window goes, least useful first.
	if h > 8 {
		lines = append(lines, "")
	}
	if l := s.statusLine(w); l != "" {
		lines = append(lines, l)
	}
	for i, q := range s.queue {
		if len(lines) >= h/2 {
			lines[len(lines)-1] = s.st.dim(fitWidth(fmt.Sprintf("  … %d more queued", len(s.queue)-i+1), w-1))
			break
		}
		first, _, _ := strings.Cut(q, "\n")
		lines = append(lines, s.st.dim(fitWidth("  ↳ queued: "+first, w-1)))
	}
	if n := h - 1; len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	above := len(lines)
	box, cur := s.box(w, h-above)
	lines = append(lines, box...)

	for i, l := range lines {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(l)
		s.live = append(s.live, visibleWidth(l))
	}
	s.cursor = cell{above + cur.row, min(cur.col, w-1)}
	if up := len(lines) - 1 - s.cursor.row; up > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", up)
	}
	b.WriteString("\r")
	if s.cursor.col > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", s.cursor.col)
	}
	if s.asking == nil || s.whyNot {
		b.WriteString("\x1b[?25h")
	}
	fmt.Fprint(s.tty, b.String())
}

// statusLine is the approval question or the spinner, cut to one row: a line
// that wrapped would leave the cursor a row short, and every tick would then
// print another copy instead of replacing the last one.
func (s *screen) statusLine(w int) string {
	switch {
	case s.whyNot:
		return s.st.yellow(fitWidth("  no, because…", w-1))
	case s.asking != nil:
		return s.st.yellow(fitWidth("  allow? [y]es / [n]o / [w]hy not / [a]lways this tool", w-1))
	case s.running:
		what := s.activity
		if what == "" {
			what = "working"
		}
		tail := fmt.Sprintf(" · %s · ctrl+c to stop", clock(time.Since(s.started)))
		if room := w - 5 - visibleWidth(tail); room >= 8 {
			what = fitWidth(what, room)
		}
		return fitWidth("  "+s.st.yellow(spinFrames[s.spin%len(spinFrames)])+" "+s.st.dim(what+tail), w-1)
	}
	return ""
}

// box draws the prompt in at most room rows - a bar down the left, the text,
// the model under it, then directory and keys - and says where the cursor goes
// within it. In a small window the text is kept and the rest dropped.
func (s *screen) box(w, room int) ([]string, cell) {
	rows, at := layout(s.ed.buf, max(1, w-3))
	cur := at[s.ed.pos]

	pad, label, hint := room >= 8, room >= 5 && s.label != "", room >= 3
	extra := 0
	for _, on := range []bool{pad, pad, label, hint} {
		if on {
			extra++
		}
	}
	first, last := 0, len(rows)
	if most := max(1, room-extra); len(rows) > most {
		first = max(0, cur.row-most+1)
		last = first + most
	}

	colour := s.st.blue
	if s.asking != nil && !s.whyNot {
		colour = s.st.dim
	}
	bar := colour("┃")
	var lines []string
	if pad {
		lines = append(lines, bar)
	}
	top := len(lines)
	for i := first; i < last; i++ {
		text := string(s.ed.buf[rows[i].start:rows[i].end])
		if len(s.ed.buf) == 0 {
			placeholder := "Ask anything…"
			if s.whyNot {
				placeholder = "What should froe do instead?"
			}
			text = s.st.dim(fitWidth(placeholder, max(1, w-3)))
		}
		lines = append(lines, fitWidth(bar+" "+text, w))
	}
	if pad {
		lines = append(lines, bar)
	}
	if label {
		lines = append(lines, fitWidth(bar+" "+s.st.dim(s.label), w))
	}
	if hint {
		lines = append(lines, s.hint(w))
	}
	return lines, cell{top + cur.row - first, 2 + cur.col}
}

// hint is the row under the box: the directory, and the keys at the right if
// both fit.
func (s *screen) hint(w int) string {
	keys := "enter send · shift+enter newline · ctrl+d exit"
	switch {
	case s.whyNot:
		keys = "enter tells froe · empty goes back to the question"
	case s.ed.armed:
		return s.st.yellow(fitWidth("  press ctrl+c again to exit", w-1))
	case s.running:
		keys = "enter queues the next prompt · shift+enter newline"
	}
	dir := "  " + s.dir
	if gap := w - 2 - visibleWidth(dir) - visibleWidth(keys); s.dir != "" && gap >= 2 {
		return s.st.dim(dir + strings.Repeat(" ", gap) + keys)
	}
	return s.st.dim(fitWidth("  "+keys, w-1))
}

// visibleRows is how many screen rows s takes at width w; 0 for "".
func visibleRows(s string, w int) int {
	n := visibleWidth(s)
	if n == 0 {
		return 0
	}
	return (n + w - 1) / w
}

func visibleWidth(s string) int {
	n := 0
	for i := 0; i < len(s); {
		if l := escapeLen(s[i:]); l > 0 {
			i += l
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		n += runeWidth(r)
		i += size
	}
	return n
}

// splitVisible cuts s after cols visible columns, keeping escapes with the
// head.
func splitVisible(s string, cols int) (string, string) {
	n := 0
	for i := 0; i < len(s); {
		if l := escapeLen(s[i:]); l > 0 {
			i += l
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if n+runeWidth(r) > cols {
			return s[:i], s[i:]
		}
		n += runeWidth(r)
		i += size
	}
	return s, ""
}

// escapeLen is the length of the ANSI escape sequence at the start of s, or 0.
func escapeLen(s string) int {
	if len(s) < 2 || s[0] != 0x1b {
		return 0
	}
	if s[1] != '[' {
		return 2
	}
	for i := 2; i < len(s); i++ {
		if s[i] >= 0x40 && s[i] <= 0x7e {
			return i + 1
		}
	}
	return len(s)
}

// runeWidth counts East Asian wide characters and emoji as two columns, and
// control characters as none.
func runeWidth(r rune) int {
	switch {
	case r < 0x20 || r == 0x7f:
		return 0
	case r >= 0x1100 && r <= 0x115f, r >= 0x2e80 && r <= 0xa4cf, r >= 0xac00 && r <= 0xd7a3,
		r >= 0xf900 && r <= 0xfaff, r >= 0xfe30 && r <= 0xfe4f, r >= 0xff00 && r <= 0xff60,
		r >= 0xffe0 && r <= 0xffe6, r >= 0x1f300 && r <= 0x1f64f, r >= 0x1f900 && r <= 0x1f9ff,
		r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}

// fitWidth cuts s to w columns, marking the cut and closing any colour.
func fitWidth(s string, w int) string {
	if visibleWidth(s) <= w {
		return s
	}
	if w < 1 {
		return ""
	}
	head, _ := splitVisible(s, w-1)
	if strings.Contains(head, "\x1b[") {
		return head + "…\x1b[0m"
	}
	return head + "…"
}
