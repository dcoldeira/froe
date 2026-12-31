// Package agent runs the plan → tool → observe loop.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dcoldeira/froe/internal/perms"
	"github.com/dcoldeira/froe/internal/provider"
	"github.com/dcoldeira/froe/internal/registry"
	"github.com/dcoldeira/froe/internal/tools"
)

// DefaultMaxTurns bounds the loop. A model that has not finished in this many
// tool calls is usually stuck in a cycle, and on local hardware every wasted
// turn costs real minutes.
const DefaultMaxTurns = 25

// maxIdenticalCalls is how often the same tool call may repeat before the run
// is abandoned.
//
// Grammar-constrained decoding guarantees a WELL-FORMED call, not a SENSIBLE
// one. Measured 2026-09-11: Qwen2.5-Coder-1.5B emitted valid JSON five times in
// a row for a file that did not exist, never adapting to the error. Without this
// the loop burns every remaining turn — minutes, on local hardware — repeating a
// call that has already failed.
const maxIdenticalCalls = 3

// maxExploredEntries bounds the "already explored" reminder so it stays a
// quick scan rather than becoming the thing that pushes real content out of
// the context budget. Oldest entries drop first - what got investigated an
// hour of turns ago matters less than what just happened.
const maxExploredEntries = 12

// callAttempt records how many times an identical tool call has recurred and
// whether the most recent one failed, so the stuck-loop message can say what
// actually happened instead of assuming failure.
type callAttempt struct {
	count  int
	failed bool
}

// defaultToolResultShare is the fraction of the context window any single tool
// result may occupy.
//
// Without a cap, one read_file can end the session: measured 2026-09-11, a
// 234 KB STATUS.md came back as ~78k tokens against an 8192-token window and
// the next request failed at 83433. The cap belongs HERE rather than in each
// tool, because grep, bash and git_log can all produce unbounded output and
// only the agent knows the window it has to fit in.
const defaultToolResultShare = 4 // one quarter

// fruitlessLimit scales the dead-end allowance to the turn budget.
//
// A flat 5 is right for a 25-turn run and far too lax for a short one:
// measured 2026-09-15, `froe locate` (6 turns) spent turns 1-4 globbing for a
// path named in the issue that does not exist — four dead ends inside a
// five-dead-end allowance, so nothing stopped it — and had two turns left for
// the actual work. It answered correctly but found one of three sites.
//
// A third of the budget, never fewer than two: one miss is ordinary, two is a
// pattern, and on a short command that is already most of the run.
func (a *Agent) fruitlessLimit(maxTurns int) int {
	n := maxTurns / 3
	if n < 2 {
		n = 2
	}
	if n > maxFruitlessSearches {
		n = maxFruitlessSearches
	}
	return n
}

// noMatchKey groups every fruitless result from one tool under a single
// counter. A "nothing found" message quotes the pattern that failed, so keying
// on the text itself can never group two differently-worded misses.
func noMatchKey(tool string) string { return tool + "\x00\x00no-match" }

// maxFruitlessSearches is the CEILING on how many times a search tool may find
// NOTHING before the run is abandoned; fruitlessLimit scales it down for short
// budgets. Deliberately looser than maxIdenticalCalls: trying a
// few patterns that miss is ordinary exploration, so punishing it at 3 would
// repeat the 2026-09-12 overcorrection. Five consecutive dead ends is not
// exploration - measured on a real-issue run that reworded a glob for a
// nonexistent path across a dozen turns and never stopped.
const maxFruitlessSearches = 5

// contextBoundary ends the system prompt whenever project context was added.
const contextBoundary = "End of project context. Your task is the user's message and nothing else: " +
	"if it is a greeting or a question, just answer it, and do not start work the context mentions."

// contextReserveShare is the fraction of the context window fitContext keeps
// free for the reply and template overhead, on top of whatever clampResult
// already trimmed off each individual result.
//
// clampResult only bounds a SINGLE tool result; it cannot see the running
// total. Three individually-capped results can still add up to more than the
// window holds. Observed 2026-09-13: a web-search task on an 8192-token
// Bonsai load crashed three tool calls in with the runtime's chat template
// raising "No user query found in messages" - the engine, forced to fit an
// overlong prompt, had dropped the earliest messages (including the user's
// own question) before applying the template.
const contextReserveShare = 4 // one quarter

// prefixReuseLowWater is the share of the budget fitContext shrinks to under
// PrefixReuse. Every shrink rewrites an earlier message and costs a full
// re-read of the prompt, so it frees room for several turns at once rather
// than just enough for the next one.
const prefixReuseLowWater = 0.6

// droppedToolResult replaces a tool result fitContext has shrunk to make
// room. Distinct from clampResult's truncation notice so a message already
// shrunk once is never mistaken for one that still has content to give up.
const droppedToolResult = "[an earlier tool result was dropped here to fit the context window]"

// estimateTokens is the same rough chars-per-token conversion clampResult
// uses (internal/agent/agent.go's clampResult assumes ~3 chars/token). Good
// enough for a budget; not a real tokenizer.
func estimateTokens(s string) int { return len(s) / 3 }

// EventKind discriminates the agent's output stream.
type EventKind int

const (
	KindText EventKind = iota
	KindReasoning
	KindToolStart
	KindToolResult
	KindToolDenied
	KindTurn
	// KindAsking comes before an approval question and carries nothing: see Run.
	KindAsking
	KindDone
	KindError
)

// Event is one item of agent progress.
type Event struct {
	Kind    EventKind
	Text    string
	Tool    string
	Args    string
	Result  string
	Err     error
	Turn    int
	Metrics *Metrics
}

// Metrics aggregates a whole run, not a single call.
type Metrics struct {
	Turns            int
	ToolCalls        int
	ToolErrors       int
	PromptTokens     int
	CompletionTokens int
	ReasoningTokens  int
	Elapsed          time.Duration
	// FirstTurn is how long the first model reply took. On a runtime that
	// reuses the prompt it already holds (colibri), the first turn reads the
	// whole preamble cold and the rest read only what is new, so the two
	// are reported apart: measured 2026-11-01, ~95 s for the first turn of
	// eval task 01 and ~25 s for the four after it.
	FirstTurn time.Duration

	// FilesChanged lists every path a mutating tool wrote, in the order first
	// touched. A run that aborts still leaves those edits on disk, so the
	// caller must be able to say which files it left behind - an abort that
	// reports only "stuck" reads as if nothing happened.
	FilesChanged []string
}

// Agent ties a model, a tool set and a permission gate into a loop.
type Agent struct {
	Provider provider.Provider
	Model    registry.Model
	Tools    *tools.Registry
	Gate     perms.Asker
	Env      tools.Env
	MaxTurns int
	// System is prepended to the conversation. The react protocol description
	// is appended to it automatically when that strategy is in use.
	System string
	// Context is the project map and instructions, built once per run and
	// placed in the system message so it is prefilled once rather than
	// re-sent as a user turn each iteration.
	Context string
	// History is prior conversation, replayed so a resumed session continues
	// where it left off. The system message is rebuilt each run rather than
	// stored, so a changed repo map or new memories take effect on resume.
	History []provider.Message

	// transcript accumulates everything this run added, for persistence.
	transcript []provider.Message
	// closing is the answer finalAnswer got out of a run that gave up. It is
	// not in transcript, which is replayed to the model on resume.
	closing string
	// blocked holds tools that cannot be approved in this session at all.
	blocked map[string]bool
	// MaxToolResultTokens caps a single tool result. Zero derives it from the
	// model's context window.
	MaxToolResultTokens int
	// ApplyEdits marks a run whose job is to change files (froe do). One that
	// ends having only shown the change in its answer is sent back once to
	// make it. Chat leaves it off: there a code block is often the answer.
	ApplyEdits bool
	// RequireEvidence marks a task whose answer must come from looking, not
	// recall - a count, a complete list, a name to confirm. A run that answers
	// it without one tool call is sent back once to check.
	RequireEvidence bool
	// WantsEdit marks a task that asks for files to be changed. A run that is
	// still only reading halfway through its turns is told to make the change.
	WantsEdit bool
	// ContextWindow is the window the runtime actually serves, from
	// effectiveContext. Zero falls back to the registry's CtxMax, which is
	// what the model supports, not what is loaded.
	ContextWindow int
	// PrefixReuse keeps the conversation append-only, for a runtime that
	// re-reads the whole prompt unless a request extends the one it holds
	// (registry.Runtime.PrefixReuse). Measured 2026-11-01 on colibri, a
	// 2094-token prompt: 129.5 s cold, 3.9 s as the next turn of the same
	// conversation. Notes become part of the message they are attached to
	// instead of a per-request copy, and fitContext, when it must shrink,
	// shrinks to prefixReuseLowWater of the budget so the following turns
	// are append-only again.
	PrefixReuse bool
}

// Transcript returns the messages this run produced, excluding the system
// message and replayed history.
func (a *Agent) Transcript() []provider.Message { return a.transcript }

// ClosingAnswer is what the model said when asked to answer with what it had,
// after a run was stopped. Empty when the run finished by itself.
func (a *Agent) ClosingAnswer() string { return a.closing }

// unavailable records a tool that can never be approved in this session, so
// later calls are refused immediately rather than re-asking a gate that has
// already said no.
func (a *Agent) unavailable(name string) {
	if a.blocked == nil {
		a.blocked = map[string]bool{}
	}
	a.blocked[name] = true
}

// Run executes the loop until the model stops calling tools, the turn limit is
// reached, or ctx is cancelled. The returned channel closes when the run ends.
//
// images is variadic so every existing call site (Run(ctx, task)) keeps
// compiling unchanged; pass provider.ImageContent values from
// provider.LoadImageFile to attach pictures to this turn.
func (a *Agent) Run(ctx context.Context, task string, images ...provider.ImageContent) <-chan Event {
	// Unbuffered, so that sending an event waits until the last one has been
	// dealt with. The approval question is asked from this side, straight to the
	// terminal or the editor: with a buffer it could overtake the event naming
	// the call it is about. Seen 2026-12-31 in froe fix, on most questions.
	// KindAsking is the event that, once taken, says the one before it is drawn.
	out := make(chan Event)
	go a.run(ctx, task, images, out)
	return out
}

func (a *Agent) run(ctx context.Context, task string, images []provider.ImageContent, out chan<- Event) {
	defer close(out)

	start := time.Now()
	var m Metrics

	emit := func(e Event) bool {
		select {
		case out <- e:
			return true
		case <-ctx.Done():
			return false
		}
	}
	fail := func(err error) {
		emit(Event{Kind: KindError, Err: err})
	}

	if len(images) > 0 && !a.Model.Vision {
		fail(fmt.Errorf("%s does not support images - it will not see %d attached file(s)", a.Model.ID, len(images)))
		return
	}

	maxTurns := a.MaxTurns
	if maxTurns <= 0 {
		maxTurns = DefaultMaxTurns
	}
	strategy := a.strategy()
	useReact := strategy == registry.ToolReact
	useGrammar := strategy == registry.ToolGrammar

	system := a.System
	if a.Context != "" {
		// Close with the task boundary. The context can be thousands of tokens
		// of someone else's notes, and a small model weights what it read last:
		// without this, a greeting got answered with a to-do item from CLAUDE.md.
		system += "\n\n" + a.Context + "\n\n" + contextBoundary
	}
	switch {
	case useReact:
		if system != "" {
			system += "\n\n"
		}
		system += reactPrompt(a.Tools)
	case useGrammar:
		if system != "" {
			system += "\n\n"
		}
		system += grammarPrompt(a.Tools)
	}

	// Fingerprints of calls already attempted, to catch a stuck model. Tracks
	// outcome as well as count: a repeat that keeps FAILING and a repeat that
	// keeps SUCCEEDING are both stuck (the second just means the model lost
	// track and is making no progress, e.g. re-reading a file whose content
	// cannot change), but the abort message must say which actually happened
	// rather than claiming a failure that never occurred.
	attempts := map[string]callAttempt{}
	// lastDone is the fingerprint of the last call that ran and succeeded, or
	// "" when the last one failed or was not run. See echoesLastCall.
	lastDone := ""

	// resultRepeats catches the same non-progress by a different route:
	// arguments that differ just enough to dodge the fingerprint above, but
	// whose result is byte-identical to one already seen. Observed
	// 2026-09-13: a model relisted the same directory as "CV/*", "**/CV*" and
	// "CV*" in turn - three different fingerprints, one real answer, no
	// progress - and only got caught when it finally repeated "CV/*"
	// verbatim a fourth time. Scoped to non-mutating tools only: a bash
	// command's own output ("(no output)", exit codes) repeats constantly
	// across genuinely different, useful commands and would false-positive
	// here.
	resultRepeats := map[string]int{}

	// scripts counts throwaway scripts that barely differ; see nearRepeats.
	var scripts nearRepeats

	// explored is a running, deduplicated log of successful non-mutating calls,
	// re-surfaced to the model every turn (see below) instead of relying on it
	// to notice the repeat itself by scanning its own history. The reactive
	// fingerprint/resultRepeats detectors above catch a stuck model AFTER the
	// fact; this is the proactive half - telling it what it already knows
	// before it re-asks. Keyed on the same fingerprint as `attempts` so a
	// reworded-but-identical call (different glob pattern, same directory)
	// still shows up once results land, not just once arguments match.
	var explored []exploredCall
	exploredSeen := map[string]bool{}

	// resultCache holds the real result of a non-mutating call's first
	// success, keyed by the same fingerprint. A repeat of that exact call
	// never reaches the tool (no disk/network work, and it cannot return a
	// different answer than last time) and never reaches the model as full
	// content either - measured 2026-09-15: telling the model in a SEPARATE
	// reminder message that it already made a call did not stop it repeating
	// that call verbatim. Replacing the repeat's own result with a terse
	// "nothing new" notice is a stronger signal because it arrives exactly
	// where the model is looking for new information, not off to the side.
	resultCache := map[string]string{}

	// editedSinceCheck is true while a file has been written and no command has
	// run since. A model that finishes in that state has declared the task done
	// without looking - measured 2026-09-24 on 07-multi-site: five models, five
	// failures, and not one ran the module the task said must still import. One
	// had replaced a header with "" and called it finished; a single run of the
	// module would have shown it. checkNudged keeps the push to once per run.
	editedSinceCheck, checkNudged := false, false
	// lastCheckPassed is true when the last command run after the last edit
	// exited 0. With editedSinceCheck false it means the change was checked
	// and the check passed.
	lastCheckPassed := false

	// terms is what this run is changing, for the leftover check at the end:
	// see leftovers.go. Seeded from the task's own quoted phrases.
	var terms changeTerms
	terms.fromTask(task)
	leftoverNudged := false

	// checklist is the task's numbered asks, quoted back once if a run that
	// changed files finishes without accounting for each: see checklist.go.
	checklist := checklistItems(task)
	checklistNudged := false

	// applyNudged keeps the "you only showed it" push to once per run.
	// formatRetries counts turns re-asked because the backend could not parse
	// the model's tool call, and formatHint carries the note for the re-ask.
	applyNudged := false
	// evidenceNudged keeps the "you answered without looking" push to once.
	evidenceNudged := false
	formatRetries, formatHint := 0, ""
	// leakedRetries counts turns re-asked because a tool call came back as
	// text. Its own budget: see maxLeakedRetries.
	leakedRetries := 0

	// editPushed is set once a run about to be stopped for re-reading has been
	// told to make its edit instead: see lastChanceToEdit.
	editPushed := false
	lastChanceToEdit := func(turn int) bool {
		if editPushed || !a.WantsEdit || len(m.FilesChanged) > 0 || turn >= maxTurns || !a.canRun("edit_file") {
			return false
		}
		editPushed = true
		return true
	}

	a.transcript, a.closing = nil, ""

	msgs := make([]provider.Message, 0, 4+len(a.History))
	protect := map[int]bool{}
	if system != "" {
		msgs = append(msgs, provider.Message{Role: provider.RoleSystem, Content: system})
		protect[0] = true
	}
	msgs = append(msgs, a.History...)

	taskIdx := len(msgs)
	userMsg := provider.Message{Role: provider.RoleUser, Content: task, Images: images}
	msgs = append(msgs, userMsg)
	protect[taskIdx] = true
	a.transcript = append(a.transcript, userMsg)

	// abort ends a run that is going nowhere. It asks for an answer BEFORE
	// reporting the failure, for the same reason the turn limit does: by the
	// time a loop is detectable the transcript usually holds what the user
	// asked for. Measured 2026-09-16, `froe locate` on the 09-locate-wrong-path
	// eval: two runs of three produced a complete, correct answer; the third
	// read the right file, repeated that read, and was aborted with nothing -
	// 89 seconds spent, the answer discarded.
	abort := func(err error) {
		a.finalAnswer(ctx, msgs, &m, emit)
		m.Elapsed = time.Since(start)
		emit(Event{Kind: KindError, Metrics: &m, Err: err})
	}

	for turn := 1; turn <= maxTurns; turn++ {
		if ctx.Err() != nil {
			return
		}
		m.Turns = turn
		if !emit(Event{Kind: KindTurn, Turn: turn}) {
			return
		}

		// Appended to a copy, never to msgs itself: it must stay at the tail
		// every turn (recency matters for a small model's attention) and must
		// never accumulate as permanent history the way a nudge message does.
		remind := func() []string {
			var notes []string
			// Only what the model can still see: told not to repeat a read whose
			// result fitContext has dropped, it would have to work without it.
			var held []string
			for _, e := range explored {
				if stillHeld(msgs, e.result) {
					held = append(held, e.entry)
				}
			}
			if len(held) > 0 {
				notes = append(notes, "Already explored, do not repeat unless you need a different "+
					"part of the same file/output:\n- "+strings.Join(held, "\n- "))
			}
			if a.WantsEdit && len(m.FilesChanged) == 0 && (turn == maxTurns/2+1 || turn == maxTurns*3/4) {
				notes = append(notes, editNowNote(turn, maxTurns))
			}
			if formatHint != "" {
				notes = append(notes, formatHint)
			}
			return notes
		}
		notes := remind()

		// Everything else the request carries counts against the same window:
		// the notes about to be added, and the tool definitions.
		overhead := estimateTokens(strings.Join(notes, "\n"))
		if !useReact && !useGrammar {
			overhead += toolDefTokens(a.Tools)
		}
		a.fitContext(msgs, protect, overhead)
		notes = remind() // without what was just dropped

		reqMsgs := msgs
		for _, n := range notes {
			if a.PrefixReuse {
				// Kept: the server holds the request as sent, so a note that
				// vanished from the next request would break the match there.
				msgs = withNoteKept(msgs, n)
				reqMsgs = msgs
				continue
			}
			reqMsgs = withNote(reqMsgs, n)
		}
		req := provider.RequestFor(a.Model, reqMsgs)
		req.MaxTokens = 2048 + a.Model.ExtraTokens
		req.Temperature = 0.2
		switch {
		case useGrammar:
			// Constrain the sampler so malformed tool calls are unreachable
			// rather than merely discouraged.
			if req.Extra == nil {
				req.Extra = map[string]any{}
			}
			req.Extra["response_format"] = grammarResponseFormat(a.Tools)
		case !useReact:
			req.Tools = a.Tools.Defs()
		}

		events, err := a.Provider.Chat(ctx, req)
		var formatErr *provider.ToolCallFormatError
		if errors.As(err, &formatErr) && formatRetries < maxFormatRetries && turn < maxTurns {
			// The backend lost the reply because it could not parse the tool
			// call in it. Ask again with a note rather than end the run; the
			// note also changes the prompt, so the retry is not a replay.
			formatRetries++
			m.ToolErrors++
			formatHint = formatRetryHint
			if !emit(Event{Kind: KindToolResult, Tool: "(retry)", Result: formatErr.Error()}) {
				return
			}
			continue
		}
		if err != nil {
			fail(err)
			return
		}
		formatHint = ""

		var (
			text  strings.Builder
			calls []provider.ToolCall
		)
		for ev := range events {
			switch ev.Kind {
			case provider.KindText:
				text.WriteString(ev.Text)
				// Under the grammar strategy the streamed text IS the protocol
				// envelope, not prose. Emitting it would show the user raw JSON;
				// the answer is emitted once it has been parsed.
				if !useGrammar {
					if !emit(Event{Kind: KindText, Text: ev.Text}) {
						return
					}
				}
			case provider.KindReasoning:
				if !emit(Event{Kind: KindReasoning, Text: ev.Text}) {
					return
				}
			case provider.KindToolCall:
				calls = append(calls, *ev.ToolCall)
			case provider.KindError:
				fail(ev.Err)
				return
			case provider.KindDone:
				if ev.Metrics != nil {
					m.PromptTokens += ev.Metrics.PromptTokens
					m.CompletionTokens += ev.Metrics.CompletionTokens
					m.ReasoningTokens += ev.Metrics.ReasoningTokens
				}
			}
		}
		if m.FirstTurn == 0 {
			m.FirstTurn = time.Since(start)
		}

		answer := text.String()

		// Under the grammar strategy the whole reply is one constrained object.
		if useGrammar {
			parsedAnswer, parsed, gerr := parseGrammar(answer)
			if gerr != nil {
				fail(gerr)
				return
			}
			answer, calls = parsedAnswer, parsed
			if answer != "" {
				if !emit(Event{Kind: KindText, Text: answer}) {
					return
				}
			}
		}

		// With the react strategy the calls are in the text, not the API field.
		if useReact {
			clean, parsed, perr := parseReact(answer)
			if perr != nil {
				// Feed the parse failure back. This retry loop is the whole
				// reason react is viable for a small model at all.
				m.ToolErrors++
				msgs = append(msgs,
					provider.Message{Role: provider.RoleAssistant, Content: answer},
					provider.Message{Role: provider.RoleUser, Content: "That tool block could not be parsed: " + perr.Error()})
				if !emit(Event{Kind: KindToolResult, Tool: "(parse)", Result: perr.Error()}) {
					return
				}
				continue
			}
			answer, calls = clean, parsed
		}

		if len(calls) == 0 && !useReact && !useGrammar && leakedRetries < maxLeakedRetries &&
			turn < maxTurns && leakedToolCall(answer) {
			// The call arrived as text the backend did not recognise, so
			// nothing ran and, without this, the run would end on it as if it
			// were the answer. Measured 2026-11-01 on eval task 06,
			// qwen3-coder-30b on colibri: "<function=read_file>...</tool_call>"
			// with the opening <tool_call> missing, 3 runs of 3, each ending
			// after one turn and no tool call. Both messages are appended, so
			// the history only grows (PrefixReuse).
			leakedRetries++
			m.ToolErrors++
			done := provider.Message{Role: provider.RoleAssistant, Content: answer}
			push := provider.Message{Role: provider.RoleUser, Content: leakedCallHint}
			msgs = append(msgs, done, push)
			a.transcript = append(a.transcript, done, push)
			if !emit(Event{Kind: KindToolResult, Tool: "(retry)", Result: "tool call written as text; asked again"}) {
				return
			}
			continue
		}

		if len(calls) > 0 && len(m.FilesChanged) > 0 && !editedSinceCheck &&
			lastCheckPassed && claimsDone(answer) && a.onlyRechecks(calls) {
			// It says it is finished, the change is on disk and the check that
			// ran after it passed, and all it asks for is another look. Take
			// it at its word, which the facts back, and finish below: the
			// leftover, checklist and verify passes still run. Measured
			// 2026-11-01 on eval task 01, qwen3-coder-30b on colibri: fixed,
			// tested green, then "The task is complete." with another
			// read_file or git_log every turn until the stuck detector ended
			// it, 3 runs of 3.
			if !emit(Event{Kind: KindToolResult, Tool: "(done)",
				Result: fmt.Sprintf("finished: checked and passing; %d further look(s) not run", len(calls))}) {
				return
			}
			calls = nil
		}

		if len(calls) == 1 && strings.TrimSpace(answer) != "" &&
			calls[0].Name+"\x00"+calls[0].Arguments == lastDone {
			// It reports the job done and, in the same message, makes again the
			// call that just did it. Measured 2026-11-07, qwen3-coder-30b on
			// llama.cpp: "I've created the file borrame.md" plus the same
			// write_file, turn after turn, 4 replays of 5 with the conversation
			// sent straight to llama-server; asked to delete it, the same with
			// rm. Each echo cost a turn and an approval. The call already
			// succeeded, so take the message as the answer and finish below;
			// the leftover, checklist and verify passes still run.
			if !emit(Event{Kind: KindToolResult, Tool: "(done)",
				Result: "finished: the repeated " + calls[0].Name + " already ran and succeeded; not run again"}) {
				return
			}
			calls = nil
		}

		if len(calls) == 0 && a.ApplyEdits && !applyNudged && len(m.FilesChanged) == 0 &&
			turn < maxTurns && showsCode(answer, task) && a.canRun("edit_file") {
			// The answer holds the change as a code block and no file was
			// touched: it told the user what to do instead of doing it.
			applyNudged = true
			done := provider.Message{Role: provider.RoleAssistant, Content: answer}
			push := provider.Message{Role: provider.RoleUser, Content: applyNudge}
			msgs = append(msgs, done, push)
			a.transcript = append(a.transcript, done, push)
			if !emit(Event{Kind: KindToolResult, Tool: "(apply)", Result: applyNudge}) {
				return
			}
			continue
		}

		if len(calls) == 0 && a.RequireEvidence && !evidenceNudged && m.ToolCalls == 0 &&
			turn < maxTurns && a.canRun("glob") {
			// Answered a checkable question from memory. Measured 2026-10-01:
			// bonsai-27b, asked to count the .py files in src/qrl/lang, made no
			// tool call and answered 8 (there are 9) - it listed from the
			// project map, which it misread. Routing it to the careful model
			// did not make it look; this does.
			evidenceNudged = true
			done := provider.Message{Role: provider.RoleAssistant, Content: answer}
			push := provider.Message{Role: provider.RoleUser, Content: evidenceNudge}
			msgs = append(msgs, done, push)
			a.transcript = append(a.transcript, done, push)
			if !emit(Event{Kind: KindToolResult, Tool: "(evidence)", Result: evidenceNudge}) {
				return
			}
			continue
		}

		if len(calls) == 0 && !leftoverNudged && len(m.FilesChanged) > 0 && turn < maxTurns {
			// Finished with edits: look in the edited files for what was being
			// changed, in any spelling, before accepting that it is all done.
			if ls := leftovers(ctx, a.Env, m.FilesChanged, terms.removed()); len(ls) > 0 {
				leftoverNudged = true
				nudge := leftoverNudge(ls)
				done := provider.Message{Role: provider.RoleAssistant, Content: answer}
				push := provider.Message{Role: provider.RoleUser, Content: nudge}
				msgs = append(msgs, done, push)
				a.transcript = append(a.transcript, done, push)
				if !emit(Event{Kind: KindToolResult, Tool: "(leftovers)", Result: nudge}) {
					return
				}
				continue
			}
		}

		if len(calls) == 0 && len(checklist) > 0 && !checklistNudged && len(m.FilesChanged) > 0 &&
			turn < maxTurns && !answerCoversAll(answer, len(checklist)) {
			checklistNudged = true
			nudge := checklistNudge(checklist)
			done := provider.Message{Role: provider.RoleAssistant, Content: answer}
			push := provider.Message{Role: provider.RoleUser, Content: nudge}
			msgs = append(msgs, done, push)
			a.transcript = append(a.transcript, done, push)
			if !emit(Event{Kind: KindToolResult, Tool: "(checklist)", Result: nudge}) {
				return
			}
			continue
		}

		if len(calls) == 0 && editedSinceCheck && !checkNudged && turn < maxTurns &&
			asksForCheck(task) && a.canRun("bash") {
			// Finished with edits nobody has run. Send it back once to run the
			// check the task itself asked for. Not on the last turn: that would
			// turn a finished run into an out-of-turns failure.
			checkNudged = true
			nudge := verifyNudge(m.FilesChanged, checkSentence(task))
			done := provider.Message{Role: provider.RoleAssistant, Content: answer}
			push := provider.Message{Role: provider.RoleUser, Content: nudge}
			msgs = append(msgs, done, push)
			a.transcript = append(a.transcript, done, push)
			if !emit(Event{Kind: KindToolResult, Tool: "(verify)", Result: nudge}) {
				return
			}
			continue
		}

		if len(calls) == 0 {
			a.transcript = append(a.transcript,
				provider.Message{Role: provider.RoleAssistant, Content: answer})
			m.Elapsed = time.Since(start)
			emit(Event{Kind: KindDone, Text: answer, Metrics: &m})
			return
		}

		assistantMsg := provider.Message{Role: provider.RoleAssistant, Content: answer, ToolCalls: calls}
		msgs = append(msgs, assistantMsg)
		a.transcript = append(a.transcript, assistantMsg)

		for _, call := range calls {
			repeatNote := ""
			fingerprint := call.Name + "\x00" + call.Arguments
			prior := attempts[fingerprint]

			// A repeat of a call whose result fitContext has since replaced is
			// not a loop: the model asked again because what it had is GONE.
			// Measured 2026-09-24: bonsai-27b on 07, 57k prompt tokens through
			// an 8192 window, re-ran the same grep three times and was aborted
			// as stuck. Such a repeat is served again below and not counted -
			// it is froe's eviction, not the model's loop.
			cachedResult, isCached := resultCache[fingerprint]
			evicted := isCached && prior.count > 0 && !stillHeld(msgs, cachedResult)
			if evicted {
				prior.count--
			}

			editInstead := prior.count >= maxIdenticalCalls && isCached && lastChanceToEdit(turn)
			if editInstead {
				repeatNote = editInsteadNote
			} else if prior.count >= maxIdenticalCalls {
				outcome := "made no progress - each call succeeded but nothing changed"
				if prior.failed {
					outcome = "kept failing"
				}
				abort(stuckf("%s was called %d times with identical arguments and %s",
					call.Name, prior.count, outcome))
				return
			} else if prior.count == 2 {
				// One nudge before giving up. Naming the repetition explicitly
				// is far more actionable than repeating the same error text,
				// and the wording must match what actually happened last time
				// - claiming a failure that did not occur just confuses a
				// model already struggling to track its own history.
				hint := fmt.Sprintf(
					"You already called %s with exactly these arguments and it succeeded. "+
						"The result will not change - stop repeating it and use what you already have.", call.Name)
				if prior.failed {
					hint = fmt.Sprintf(
						"You already called %s with exactly these arguments and it failed. "+
							"Do not repeat it. Use glob to discover the real paths first.", call.Name)
					if call.Name == "bash" {
						hint = "You already ran exactly this command and it failed. It will fail the same way again. " +
							"Read the error, then change the command, take another approach, or stop and say what you found."
					}
				}
				// Carried on this call's own result: a user message between a
				// tool call and its result is refused by strict templates.
				repeatNote = hint
			}

			if n := scripts.add(call); n >= maxNearRepeats {
				abort(stuckf("%d nearly identical scripts in a row without changing a project file", n))
				return
			} else if n > 0 && n%nearRepeatNudge == 0 && repeatNote == "" {
				repeatNote = nearRepeatHint(n)
			}

			var result string
			var denied bool
			if evicted || editInstead {
				emit(Event{Kind: KindToolStart, Tool: call.Name, Args: call.Arguments})
				result = cachedResult
				emit(Event{Kind: KindToolResult, Tool: call.Name, Result: result})
			} else if _, ok := resultCache[fingerprint]; ok && prior.count > 0 {
				emit(Event{Kind: KindToolStart, Tool: call.Name, Args: call.Arguments})
				result = fmt.Sprintf(
					"(identical to a call you already made to %s - the result is unchanged and is "+
						"not repeated here. Use what you already have, or change the arguments if you "+
						"need something different.)", call.Name)
				emit(Event{Kind: KindToolResult, Tool: call.Name, Result: result})
			} else {
				result, denied = a.runTool(ctx, call, emit)
				if ctx.Err() != nil {
					return
				}
			}
			m.ToolCalls++
			// A command that exits non-zero did run, so it is not denied, but it
			// did fail. Seen 2026-12-28: a script with a bug was run three times,
			// and the model was told each time that it had succeeded.
			failed := denied || (call.Name == "bash" && strings.HasPrefix(result, "exit status "))
			if failed {
				m.ToolErrors++
			}
			attempts[fingerprint] = callAttempt{count: prior.count + 1, failed: failed}
			lastDone = ""
			if !failed && !strings.HasPrefix(result, "(identical to a call") {
				lastDone = fingerprint
			}

			if !denied {
				if t, ok := a.Tools.Get(call.Name); ok && t.Mutating() {
					m.recordChange(callPath(call.Arguments))
					// What the run has read may be what it just changed. Every
					// "you already made this call, the result is unchanged" rests
					// on the files being as they were, so a change voids them all.
					// Measured 2026-09-24: bonsai-27b edited a file, re-read it to
					// see the result, was told it was unchanged, re-read it again,
					// and was aborted as stuck - on 06 three runs of three.
					resultCache = map[string]string{}
					resultRepeats = map[string]int{}
					explored, exploredSeen = nil, map[string]bool{}
					// A command counts afresh once a file has been edited: running
					// the same tests after each fix is how the work is done.
					// Measured 2026-12-24: qwen4-35b-a3b, edit then `go test`
					// each turn, was aborted as stuck at the fourth test run, on
					// two eval runs of three. A repeated EDIT still counts, so
					// flipping one line back and forth is still caught.
					edited := call.Name != "bash" && callPath(call.Arguments) != ""
					for fp := range attempts {
						name, _, _ := strings.Cut(fp, "\x00")
						if t, ok := a.Tools.Get(name); ok && (!t.Mutating() || (edited && name == "bash")) {
							delete(attempts, fp)
						}
					}
				}
				terms.fromCall(call.Name, call.Arguments, result)
				// Any command that ran counts as a check: a failing test is a
				// non-zero exit, which bash reports as output, not as denial.
				if call.Name == "bash" {
					editedSinceCheck = false
					// A repeat is answered with a note, not a run: the earlier
					// result still stands.
					if !strings.HasPrefix(result, "(identical to a call") {
						lastCheckPassed = !strings.HasPrefix(result, "exit status ")
					}
				} else if callPath(call.Arguments) != "" {
					if t, ok := a.Tools.Get(call.Name); ok && t.Mutating() {
						editedSinceCheck = true
						lastCheckPassed = false
					}
				}
			}

			// Only the first time this exact fingerprint is seen counts toward
			// resultRepeats - repeats of it are already handled by the cache
			// short-circuit above (with its own "identical call" wording).
			// This one exists purely for the gap that leaves: differently-
			// worded calls landing on the same output.
			if !denied && prior.count == 0 {
				if t, ok := a.Tools.Get(call.Name); ok && !t.Mutating() {
					resultCache[fingerprint] = result

					if !exploredSeen[fingerprint] {
						exploredSeen[fingerprint] = true
						explored = append(explored, exploredCall{exploredEntry(call), result})
						if len(explored) > maxExploredEntries {
							explored = explored[len(explored)-maxExploredEntries:]
						}
					}

					// A "nothing found" result quotes the pattern that failed,
					// so every reworded miss is a different string and keying
					// on the text alone can never group them. Collapse them to
					// one key, on a longer leash: probing a few wrong patterns
					// is ordinary exploration, hunting for a path that does not
					// exist is not.
					//
					// This composes with the cache short-circuit above rather
					// than overlapping it: a VERBATIM repeat never reaches the
					// tool at all now, so what still arrives here is only the
					// differently-worded miss this key was written for.
					key, limit := result, maxIdenticalCalls
					fruitless := tools.IsNoMatch(result)
					if fruitless {
						key, limit = noMatchKey(call.Name), a.fruitlessLimit(maxTurns)
					} else if n := resultRepeats[noMatchKey(call.Name)]; n > 0 {
						// A search that FOUND something breaks the streak.
						//
						// The counter spans the whole run, so without this a
						// miss either side of a hit reads as two consecutive
						// dead ends. Measured live 2026-09-16, froe locate on
						// a real production issue: glob missed, glob found seven
						// files, glob missed - and the run aborted at turn 4 of
						// 6 saying "no new information is being found", which
						// was plainly untrue.
						//
						// Forgiveness is one per find, not a reset: a model
						// genuinely lost among reworded misses still converges
						// on the limit, while one that is finding things as it
						// goes is left alone and bounded by the turn budget
						// instead.
						resultRepeats[noMatchKey(call.Name)] = n - 1
					}
					rk := key
					if !fruitless {
						rk = call.Name + "\x00" + key
					}
					// The same result again is no loop if fitContext dropped the
					// last copy: the model needs it back. Measured 2026-12-28,
					// eval task 15: qwen4-35b-a3b was stopped here on 4 runs of
					// 6, with the cause found and the fix described, for
					// re-reading files froe had dropped.
					if fruitless || resultRepeats[rk] == 0 || stillHeld(msgs, result) {
						resultRepeats[rk]++
					} else if repeatNote == "" {
						repeatNote = droppedAndBack
					}
					if n := resultRepeats[rk]; n >= limit && !fruitless && lastChanceToEdit(turn) {
						repeatNote = editInsteadNote
					} else if n >= limit {
						err := stuckf(
							"%s returned the same result %d times despite differently worded arguments - no new information is being found",
							call.Name, n)
						if fruitless {
							err = stuckf(
								"%s found nothing %d times with differently worded arguments - "+
									"what you are looking for does not exist under that name. "+
									"Work from what you have already found",
								call.Name, n)
						}
						abort(err)
						return
					}
				}
			}

			// Plain code finds a missing import faster than a turn of the model.
			if t, ok := a.Tools.Get(call.Name); ok && !failed && t.Mutating() && callPath(call.Arguments) != "" {
				if errs := tools.CompileCheck(ctx, a.Env, callPath(call.Arguments)); errs != "" {
					note := compileNote + errs
					if !emit(Event{Kind: KindToolResult, Tool: "(compile)", Result: errs}) {
						return
					}
					result += "\n\n" + note
				}
			}

			if repeatNote != "" {
				result += "\n\n" + repeatNote
			}
			toolMsg := provider.Message{Role: provider.RoleTool, ToolCallID: call.ID, Content: result}
			msgs = append(msgs, toolMsg)
			a.transcript = append(a.transcript, toolMsg)
		}
	}

	// Out of turns, but the transcript usually HOLDS the answer by now.
	//
	// Measured 2026-09-15: `froe locate` on a real production issue found all
	// three edit sites and the lookalike in a single grep on turn 4, then spent
	// turns 5-8 re-running searches it had already done and exited with
	// nothing. Throwing that away is the worst of both worlds - the user waited
	// for the work and got none of it.
	//
	// So spend one final call with NO tools offered, asking for an answer from
	// what is already known. The run is still reported as unfinished, because
	// it is; the difference is that whatever was found comes back with it.
	a.finalAnswer(ctx, msgs, &m, emit)

	m.Elapsed = time.Since(start)
	emit(Event{Kind: KindError, Err: &MaxTurnsError{Turns: maxTurns}, Metrics: &m})
}

// maxFormatRetries bounds re-asks after the backend fails to parse a tool
// call. A model that keeps emitting unparseable calls will not be rescued by a
// third try, and each one is a full turn of a local model.
const maxFormatRetries = 2

const formatRetryHint = "Your last reply could not be read: the tool call in it was not valid JSON. " +
	"Send it again as one tool call whose arguments are a single complete JSON object."

// maxLeakedRetries bounds re-asks after a tool call comes back as text. It is
// larger than maxFormatRetries because the re-ask is cheap and works: the
// history only grows, so a runtime with prefix reuse reads just the new turn,
// and the next call is usually a real one. Measured 2026-11-01, eval task 06,
// qwen3-coder-30b on colibri: each re-ask was followed by a real call, but one
// run wrote calls as text three times and ended at the old shared limit of 2.
// Reading the leaked call instead would make the history differ from what the
// model generated, and colibri would then read the whole prompt again.
const maxLeakedRetries = 5

// doneClaims are what a model writes when it considers the task finished.
// Deliberately narrow: "fixed" or "tests pass" can describe one step of many.
var doneClaims = []string{"task is complete", "task is now complete", "task has been completed",
	"task is done", "task is finished", "task has been finished"}

// claimsDone reports whether text declares the whole task finished.
func claimsDone(text string) bool {
	t := strings.ToLower(text)
	for _, c := range doneClaims {
		if strings.Contains(t, c) {
			return true
		}
	}
	return false
}

// onlyRechecks reports whether every call only looks or re-runs a command:
// read-only tools, or bash. An edit means the model has more to change.
func (a *Agent) onlyRechecks(calls []provider.ToolCall) bool {
	for _, c := range calls {
		if c.Name == "bash" {
			continue
		}
		t, ok := a.Tools.Get(c.Name)
		if !ok || t.Mutating() {
			return false
		}
	}
	return true
}

// leakedCallHint answers a reply whose tool call came through as plain text.
const leakedCallHint = "Your last reply wrote a tool call as text, so it was not run and nothing happened. " +
	"Make the call again as a real tool call, in the tool-call format, with nothing else around it."

// leakedCallMarkers are the pieces of a native tool call that never belong in a
// plain answer. A reply that has one and no parsed call holds a call the
// backend failed to recognise.
var leakedCallMarkers = []string{"<tool_call>", "</tool_call>", "<function=", "[TOOL_CALLS]"}

// leakedToolCall reports whether text carries tool-call markup.
func leakedToolCall(text string) bool {
	for _, m := range leakedCallMarkers {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// applyNudge is sent when a run that must change files ends having only shown
// the change. Measured 2026-09-25: ministral-3:8b answered 03-add-function
// three runs of three with a correct function in a code block and "Run tests
// to confirm", having never called edit_file.
const applyNudge = "You showed the change but did not make it - no file has been modified. " +
	"Apply it now with edit_file (or write_file for a new file), then check it as the task asks."

// showsCode reports whether an answer contains a fenced code block that is
// not a quote of the task.
//
// A block the task already holds is the model quoting, not proposing a
// change. Measured 2026-09-28 in Neovim, ministral-3-8b: asked "can you see
// what I highlighted?", it quoted the selection back in a block, was sent the
// apply push three runs of three, and ended by apologising that it could not
// edit an unsaved buffer - an edit nobody had asked for.
func showsCode(answer, task string) bool {
	parts := strings.Split(answer, "```")
	for i := 1; i+1 < len(parts); i += 2 {
		body := parts[i]
		// Drop the info string on the opening fence ("python\n...").
		if nl := strings.IndexByte(body, '\n'); nl >= 0 {
			body = body[nl+1:]
		}
		body = strings.TrimSpace(body)
		if body != "" && !quotesLines(task, body) {
			return true
		}
	}
	return false
}

// quotesLines reports whether block's lines appear, whole and in order, as
// consecutive lines of text. Whole lines, so "bye" in a block is not a quote
// of the task "change hello to bye".
func quotesLines(text, block string) bool {
	tl := strings.Split(text, "\n")
	bl := strings.Split(block, "\n")
	for i := 0; i+len(bl) <= len(tl); i++ {
		match := true
		for k, b := range bl {
			if strings.TrimSpace(tl[i+k]) != strings.TrimSpace(b) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// checkWords are what a task says when it expects its result to be checked:
// "run the tests", "must still build", "import cleanly". The verify push is
// gated on them because it costs a whole turn - on a slow local model, tens of
// seconds - and a task that asked for no check should not pay for one.
var checkWords = []string{"test", "build", "compile", "import", "lint", "verify", "confirm"}

// asksForCheck reports whether a task asks for its result to be checked.
func asksForCheck(task string) bool { return checkSentence(task) != "" }

// checkSentence returns the task's own sentence asking for a check, or "".
//
// The push quotes it back rather than suggesting checks in general. Measured
// 2026-09-24 on 07-multi-site: told to run "the tests, the build, or importing
// the module", qwen3-nothink:8b ran unittest discovery, then a package build,
// then pip, then sudo apt-get - three runs of three - and never once imported
// the module the task named.
func checkSentence(task string) string {
	for _, line := range strings.Split(task, "\n") {
		for _, sent := range strings.SplitAfter(line, ". ") {
			l := strings.ToLower(sent)
			for _, w := range checkWords {
				if strings.Contains(l, w) {
					return strings.TrimSpace(sent)
				}
			}
		}
	}
	return ""
}

// canRun reports whether a tool exists in this run and has not been refused
// for the session - pushing a model to run a check it cannot run wastes a turn.
func (a *Agent) canRun(name string) bool {
	_, ok := a.Tools.Get(name)
	return ok && !a.blocked[name]
}

// evidenceNudge sends back an answer to a checkable question that no tool
// call stands behind.
const evidenceNudge = "You answered without checking anything. This question has a " +
	"checkable answer, so check it now with a tool (glob, grep or read_file) - " +
	"do not count or recall from the project map. Then give your final answer, " +
	"using the numbers and names the tools report."

// verifyNudge is sent when a run finishes with edits that were never run.
func verifyNudge(changed []string, check string) string {
	what := "files"
	if len(changed) > 0 {
		what = strings.Join(changed, ", ")
	}
	return fmt.Sprintf("You changed %s but ran nothing afterwards. The task says: %q "+
		"Run the one command that checks exactly that, now, with bash, and fix anything "+
		"it reports. Then give your final answer.", what, check)
}

// withNote returns a copy of msgs with froe's note added. After a tool result
// it is folded into that result rather than sent as a user message: Mistral's
// chat template refuses a user turn straight after a tool result. Measured
// 2026-09-25, ministral-3-8b: 25 of 30 eval runs ended on turn 2
// with "conversation roles must alternate user and assistant roles except for
// tool calls and results".
// withNoteKept is withNote written into msgs itself, for PrefixReuse: the note
// stays in the history every later request repeats.
func withNoteKept(msgs []provider.Message, note string) []provider.Message {
	if n := len(msgs); n > 0 && msgs[n-1].Role == provider.RoleTool {
		msgs[n-1].Content += "\n\n" + note
		return msgs
	}
	return append(msgs, provider.Message{Role: provider.RoleUser, Content: note})
}

func withNote(msgs []provider.Message, note string) []provider.Message {
	out := append([]provider.Message(nil), msgs...)
	if n := len(out); n > 0 && out[n-1].Role == provider.RoleTool {
		out[n-1].Content += "\n\n" + note
		return out
	}
	return append(out, provider.Message{Role: provider.RoleUser, Content: note})
}

// editNowNote is for a run that has only read so far. Measured 2026-12-28, eval
// task 15, nine runs at low effort: five wrote the fix, most of them so late that
// no turns were left to get the test right, and the others were still reading.
func editNowNote(turn, maxTurns int) string {
	return fmt.Sprintf("This is turn %d of %d and no file has been changed yet. If you know what to change, make "+
		"that edit now, then run the tests: you can look up the rest afterwards. If you do not, look up only the "+
		"one thing you are missing.", turn, maxTurns)
}

// editInsteadNote goes with a result the model keeps asking for, in place of
// ending the run. Seen 2026-12-31, outside task 05: qwen4-35b-a3b had the cause
// and the fix, asked four times for the lines it was about to change, was
// refused them, and was stopped at turn 17 of 25 without an edit. An edit needs
// the exact text, so it gets the text once more and is told what it is for.
// Four runs with it the same day: needed in one, where the next step was the
// first edit, and the edit was wrong. It gets an edit made, not a bug understood.
const editInsteadNote = "(You have now asked for this several times and no file has been changed. Here it is once more. " +
	"Do not read it again: make the change now with edit_file, copying old_string from the text above. " +
	"If something is still unclear, make the smallest edit you believe is right and run the tests to find out.)"

// compileNote goes with the errors tools.CompileCheck found after an edit. A
// change across several files does not compile until the last one, so it is a
// report and not a failure.
const compileNote = "The edit was made. froe compiled the result and it has errors " +
	"(fix them now, unless your next edit does):\n"

// exploredCall is one entry of the "already explored" reminder and the result
// it stands for.
type exploredCall struct{ entry, result string }

// droppedAndBack goes with a result served again because it had been dropped.
// Reading everything once more before each step is how a run spends its turns
// without an edit, so it asks for the edit when the model is ready for one.
const droppedAndBack = "(You had this before; it was dropped to make room, and may be again. " +
	"If you already know what to change, make that edit now, before reading anything else.)"

// stillHeld reports whether a tool result is still in the conversation as it
// was returned, rather than replaced by fitContext. A kept note may follow it
// (withNoteKept), so the result only has to open the message.
func stillHeld(msgs []provider.Message, result string) bool {
	for _, m := range msgs {
		if m.Role == provider.RoleTool && strings.HasPrefix(m.Content, result) {
			return true
		}
	}
	return false
}

// MaxTurnsError ends a run that spent its whole turn budget.
//
// It is a type rather than a formatted string because running out of turns is
// not always a failure: finalAnswer has already run by the time it is emitted,
// so the answer usually comes back with it. A caller that can judge its own
// output - froe locate verifies that the places it cites exist - should be
// able to exit on the quality of the answer rather than on the reason the loop
// stopped.
type MaxTurnsError struct{ Turns int }

func (e *MaxTurnsError) Error() string {
	return fmt.Sprintf("stopped after %d turns without finishing", e.Turns)
}

// StuckError ends a run that was repeating itself without getting anywhere.
type StuckError struct{ Reason string }

func (e *StuckError) Error() string { return "stuck: " + e.Reason }

func stuckf(format string, args ...any) error {
	return &StuckError{Reason: fmt.Sprintf(format, args...)}
}

// GaveUp reports whether err means froe stopped a run that was not getting
// there, as opposed to a runtime that failed or a user who cancelled.
func GaveUp(err error) bool {
	var stuck *StuckError
	var turns *MaxTurnsError
	return errors.As(err, &stuck) || errors.As(err, &turns)
}

// finalAnswer asks for a summary with no tools available, so the model cannot
// start another search it has no budget for.
func (a *Agent) finalAnswer(ctx context.Context, msgs []provider.Message, m *Metrics, emit func(Event) bool) {
	if ctx.Err() != nil {
		return
	}
	msgs = trimDanglingToolCalls(msgs)
	// withNote, not a user message: this usually follows a tool result, and
	// Mistral's template refuses a user turn there. Measured 2026-09-28 on
	// 07-multi-site: a run that had already fixed the file hit its turn limit
	// and lost the final answer to HTTP 500.
	const outOfTurns = "You are out of tool calls. Do not ask for any more. " +
		"Answer now, in the required format, using only what you have already found. " +
		"If something is still unknown, say which part is unknown rather than guessing."
	msgs = append([]provider.Message(nil), msgs...)
	a.fitContext(msgs, nil, estimateTokens(outOfTurns))
	msgs = withNote(msgs, outOfTurns)

	req := provider.RequestFor(a.Model, msgs)
	req.MaxTokens = 1024 + a.Model.ExtraTokens
	req.Temperature = 0.2
	// No req.Tools and no grammar: the only thing it can produce is prose.

	events, err := a.Provider.Chat(ctx, req)
	if err != nil {
		return
	}
	for ev := range events {
		switch ev.Kind {
		case provider.KindText:
			a.closing += ev.Text
			if !emit(Event{Kind: KindText, Text: ev.Text}) {
				return
			}
		case provider.KindDone:
			if ev.Metrics != nil {
				m.PromptTokens += ev.Metrics.PromptTokens
				m.CompletionTokens += ev.Metrics.CompletionTokens
			}
		}
	}
}

// trimDanglingToolCalls drops a trailing assistant message whose tool calls
// never got their results.
//
// A run abandoned mid-turn leaves exactly that, and an OpenAI-compatible
// backend rejects a request where a tool_call has no matching tool message -
// which would turn the last-chance answer into a second failure. The findings
// worth answering from are in the tool results BEFORE this point anyway.
func trimDanglingToolCalls(msgs []provider.Message) []provider.Message {
	answered := map[string]bool{}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == provider.RoleTool {
			answered[msgs[i].ToolCallID] = true
			continue
		}
		if msgs[i].Role != provider.RoleAssistant || len(msgs[i].ToolCalls) == 0 {
			return msgs
		}
		for _, c := range msgs[i].ToolCalls {
			if !answered[c.ID] {
				return msgs[:i]
			}
		}
		return msgs
	}
	return msgs
}

// runTool gates and executes one call, returning the text to feed back.
//
// Errors are returned as tool output rather than aborting the run: the model
// needs to see what went wrong in order to correct itself, and a failed tool
// call is a normal part of the loop rather than an exceptional condition.
// recordChange notes a written path once, preserving first-touched order.
func (m *Metrics) recordChange(path string) {
	if path == "" {
		return
	}
	for _, p := range m.FilesChanged {
		if p == path {
			return
		}
	}
	m.FilesChanged = append(m.FilesChanged, path)
}

// callPath pulls the "path" argument out of a tool call. Every mutating tool
// names its target that way; anything else is reported as an unnamed change
// rather than guessed at.
func callPath(args string) string {
	var a struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return ""
	}
	return a.Path
}

func (a *Agent) runTool(ctx context.Context, call provider.ToolCall, emit func(Event) bool) (string, bool) {
	t, ok := a.Tools.Get(call.Name)
	if !ok {
		msg := fmt.Sprintf("no such tool %q. Available: %s", call.Name, strings.Join(a.Tools.Names(), ", "))
		emit(Event{Kind: KindToolResult, Tool: call.Name, Result: msg})
		return msg, true
	}

	if a.blocked[call.Name] {
		msg := call.Name + " is unavailable for this session, as already reported. Do not call it again."
		emit(Event{Kind: KindToolDenied, Tool: call.Name, Result: msg})
		return msg, true
	}

	emit(Event{Kind: KindToolStart, Tool: call.Name, Args: call.Arguments})

	if t.Mutating() {
		if !emit(Event{Kind: KindAsking, Tool: call.Name}) {
			return "", true // cancelled: the caller looks at ctx
		}
		answer := a.Gate.Ask(perms.Request{
			Tool:    call.Name,
			Summary: summarise(call),
			Detail:  detail(call),
		})
		switch answer.Decision {
		case perms.Deny:
			// Say that it was a choice, this once, and not a lack of ability.
			// Measured 2026-11-07, qwen3-coder-30b: told only "the user
			// declined this action" for an rm, it answered "I don't have the
			// ability to delete files" and repeated that when asked again.
			msg := "The user said no to this call, this time, so nothing ran. You are still " +
				"able to make it: do not say you cannot. Ask the user what they want instead, " +
				"and if they ask for it again, make the call again."
			if answer.Why != "" {
				// Nothing to ask: they have said what they want.
				msg = "The user said no to this call, so nothing ran. Their reason: " + answer.Why +
					"\nDo what the reason asks for and go on with the task. You are still able to make " +
					"calls like this one."
			}
			emit(Event{Kind: KindToolDenied, Tool: call.Name, Text: answer.Why, Result: msg})
			return msg, true
		case perms.DenyPermanently:
			// Say plainly that retrying is futile. A refusal that sounds
			// transient invites the model to try again, every turn, forever.
			msg := fmt.Sprintf("%s is UNAVAILABLE for this whole session and will never succeed. "+
				"Do not call it again. Complete the task without it, or explain what you cannot verify.", call.Name)
			emit(Event{Kind: KindToolDenied, Tool: call.Name, Result: msg})
			a.unavailable(call.Name)
			return msg, true
		}
	}

	result, err := t.Run(ctx, json.RawMessage(call.Arguments), a.Env)
	if err != nil {
		msg := "error: " + err.Error()
		emit(Event{Kind: KindToolResult, Tool: call.Name, Result: msg})
		return msg, true
	}
	result = a.clampResult(call.Name, result)
	emit(Event{Kind: KindToolResult, Tool: call.Name, Result: result})
	return result, false
}

// fitContext keeps msgs under the model's context window by shrinking the
// oldest tool results first, in place, until the total fits or nothing is
// left that can be shrunk. protect names indices that must never be touched -
// the system message and the run's own task message. Losing either is what
// broke the chat template in the first place (see contextReserveShare),
// so no budget overage is worth risking them, even a small one.
//
// overhead is what else the request carries: tool definitions and froe's
// notes. Measured 2026-09-28, ministral-3-8b at 8192: the
// messages' text fitted the budget, but ~1.8k tokens of tool definitions and
// the tool calls' own arguments (whole old_string blocks) did not count, the
// real prompt overflowed, the runtime cut the middle of the conversation to
// fit, and the cut broke Mistral's role order - HTTP 500 on 2 of 7 runs.
func (a *Agent) fitContext(msgs []provider.Message, protect map[int]bool, overhead int) {
	ctxMax := a.window()
	// Overhead can leave nothing for the conversation. Then every result
	// that may be dropped is dropped: sending it anyway is what overflows.
	budget := max(ctxMax-ctxMax/contextReserveShare-overhead, 0)

	total := 0
	for _, m := range msgs {
		total += messageTokens(m)
	}

	// What the model asked for in its last turn, it has not read yet. Dropping
	// that makes it ask again, for the same result: measured 2026-12-28, eval
	// task 15, a loop that ended 4 runs of 6. It goes only when nothing else can.
	fresh := len(msgs)
	for i := len(msgs) - 1; i >= 0 && msgs[i].Role == provider.RoleTool; i-- {
		fresh = i
	}

	target := budget
	if a.PrefixReuse && total > budget {
		target = int(float64(budget) * prefixReuseLowWater)
	}
	for total > target {
		// Drop the BIGGEST droppable tool result, not the oldest.
		//
		// Oldest-first looks fair and is actively harmful: findings arrive
		// small and early, bulk arrives large and late. Measured 2026-09-15 on
		// `froe locate` against a real production issue — a ~100-token grep on
		// turn 4 held the whole answer (the real path and both line numbers),
		// then turns 5 and 6 read 100 and 200 lines of code. Oldest-first
		// evicted the grep to save 100 tokens while keeping thousands of tokens
		// of surrounding code, so the final answer was written without it and
		// fell back to the path in the issue — which does not exist — with an
		// invented line number.
		//
		// Results the model has not read yet come last (fresh, above).
		//
		// Biggest-first frees the most space per drop AND keeps the dense,
		// high-value results. It also needs fewer drops, so fewer rewrites of
		// the prompt prefix.
		shrink, largest := -1, 0
		for i, m := range msgs {
			if protect[i] || m.Role != provider.RoleTool || m.Content == droppedToolResult {
				continue
			}
			if i >= fresh && shrink != -1 {
				break
			}
			if n := estimateTokens(m.Content); n > largest {
				shrink, largest = i, n
			}
		}
		if shrink == -1 {
			return // nothing left to give up without breaking the invariant
		}
		total -= estimateTokens(msgs[shrink].Content) - estimateTokens(droppedToolResult)
		msgs[shrink].Content = droppedToolResult
	}
}

// window is the context the runtime serves: ContextWindow when the caller
// probed it, else the registry's CtxMax, else 8192.
func (a *Agent) window() int {
	if a.ContextWindow > 0 {
		return a.ContextWindow
	}
	if a.Model.CtxMax > 0 {
		return a.Model.CtxMax
	}
	return 8192
}

// messageTokens estimates a message's text plus its tool calls.
func messageTokens(m provider.Message) int {
	n := estimateTokens(m.Content)
	for _, c := range m.ToolCalls {
		n += estimateTokens(c.Name) + estimateTokens(c.Arguments)
	}
	return n
}

// toolDefTokens estimates what the tool definitions add to every request.
func toolDefTokens(r *tools.Registry) int {
	if r == nil {
		return 0
	}
	b, err := json.Marshal(r.Defs())
	if err != nil {
		return 0
	}
	return estimateTokens(string(b))
}

// exploredEntry formats a tool call for the "already explored" reminder.
// Raw JSON args are shown as-is - condensed enough for a path or a glob
// pattern, the common case, without a bespoke pretty-printer per tool.
func exploredEntry(call provider.ToolCall) string {
	args := strings.TrimSpace(call.Arguments)
	if args == "" || args == "{}" {
		return call.Name
	}
	const maxArgsLen = 120
	if len(args) > maxArgsLen {
		args = args[:maxArgsLen] + "…"
	}
	return call.Name + " " + args
}

// clampResult bounds a tool result to the context window.
//
// The truncation is REPORTED to the model, and says how to get the rest. A
// silently shortened file is worse than a refused one: the model believes it
// has read the whole thing and reasons from a fragment.
func (a *Agent) clampResult(tool, result string) string {
	limit := a.MaxToolResultTokens
	if limit <= 0 {
		limit = a.window() / defaultToolResultShare
	}

	maxChars := limit * 3
	if len(result) <= maxChars {
		return result
	}

	// Cut on a line boundary so the model never sees half a line of code.
	cut := strings.LastIndex(result[:maxChars], "\n")
	if cut < maxChars/2 {
		cut = maxChars
	}
	return result[:cut] + fmt.Sprintf(
		"\n\n[%s output truncated: %d of %d bytes shown, the rest exceeds the context window. "+
			"Narrow the request - use offset/limit on read_file, a tighter grep pattern, or a smaller range.]",
		tool, cut, len(result))
}

// strategy returns the tool-calling strategy for this model, falling back to
// react when the registry says nothing — the assumption that costs the least
// when wrong.
func (a *Agent) strategy() registry.ToolStrategy {
	switch a.Model.ToolStrategy {
	case registry.ToolNative, registry.ToolGrammar:
		return a.Model.ToolStrategy
	default:
		return registry.ToolReact
	}
}

// summarise renders a one-line description of a pending call for the prompt.
func summarise(call provider.ToolCall) string {
	var a map[string]any
	_ = json.Unmarshal([]byte(call.Arguments), &a)
	switch call.Name {
	case "bash":
		return fmt.Sprintf("run: %v", a["command"])
	case "write_file":
		return fmt.Sprintf("write %v", a["path"])
	case "edit_file":
		return fmt.Sprintf("edit %v", a["path"])
	default:
		return call.Name
	}
}

// detail renders what will actually happen, so approval is informed.
func detail(call provider.ToolCall) string {
	var a map[string]any
	_ = json.Unmarshal([]byte(call.Arguments), &a)
	switch call.Name {
	case "bash":
		if c, ok := a["command"].(string); ok {
			return c
		}
	case "edit_file":
		old, _ := a["old_string"].(string)
		neu, _ := a["new_string"].(string)
		return diff(old, neu)
	case "write_file":
		if c, ok := a["content"].(string); ok {
			return preview(c, 20)
		}
	}
	return ""
}

// diff renders the edit as a line diff: changed lines marked - and +, with
// up to diffContext unchanged lines around each change, so the approval shows
// the fix rather than the whole replaced block.
func diff(old, neu string) string {
	a, b := strings.Split(old, "\n"), strings.Split(neu, "\n")
	if len(a)*len(b) > maxDiffCells {
		// Too big to align cheaply; both sides, clipped, still say what changes.
		return prefixLines("- ", preview(old, 10)) + "\n" + prefixLines("+ ", preview(neu, 10))
	}
	ops := lineDiff(a, b)

	// Keep a line if a change lies within diffContext of it.
	near := make([]bool, len(ops))
	for i, op := range ops {
		if op.kind == ' ' {
			continue
		}
		for j := max(0, i-diffContext); j <= min(len(ops)-1, i+diffContext); j++ {
			near[j] = true
		}
	}

	var out []string
	skipped := false
	for i, op := range ops {
		if !near[i] {
			skipped = true
			continue
		}
		if skipped && len(out) > 0 {
			out = append(out, "  …")
		}
		skipped = false
		out = append(out, string(op.kind)+" "+op.line)
	}
	return preview(strings.Join(out, "\n"), maxDiffLines)
}

const (
	diffContext  = 2
	maxDiffLines = 30
	maxDiffCells = 250_000 // 500 x 500 lines
)

type diffOp struct {
	kind byte // ' ' unchanged, '-' removed, '+' added
	line string
}

// lineDiff aligns a and b on their longest common subsequence of lines.
func lineDiff(a, b []string) []diffOp {
	// lcs[i][j] = length of the LCS of a[i:] and b[j:].
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var ops []diffOp
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < len(a); i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < len(b); j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	return ops
}

func prefixLines(p, s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = p + lines[i]
	}
	return strings.Join(lines, "\n")
}

func preview(s string, maxLines int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= maxLines {
		return s
	}
	n := len(lines) - maxLines
	more := "more lines"
	if n == 1 {
		more = "more line"
	}
	return strings.Join(lines[:maxLines], "\n") + fmt.Sprintf("\n… %d %s", n, more)
}
