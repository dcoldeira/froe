package agent

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/dcoldeira/froe/internal/provider"
)

// nearRepeats catches a model rewriting one throwaway script over and over.
//
// The other detectors key on identical arguments or identical results, and
// this loop has neither: each script gets a new file name and prints a little
// more. Measured 2026-12-24, qwen4-35b-a3b on a regex that lacked one \s*: 15
// scripts in a row, all printing "match: false", until the turns ran out.
//
// The limits come from the 740 sessions saved on the reference laptop that
// day. Only three held four or more such commands in a row, all on that task,
// and one of them passed after 11 - so the model is told early and stopped
// late.
type nearRepeats struct {
	last  map[string]int
	size  int
	count int
}

const (
	// nearRepeatMinLen keeps short commands out: `go test ./a` after
	// `go test ./b` is near-identical text and ordinary work.
	nearRepeatMinLen = 200
	// nearRepeatShare is how much of two commands must be the same tokens.
	nearRepeatShare = 0.6
	// nearRepeatNudge is how often in a streak the model is told.
	nearRepeatNudge = 4
	// maxNearRepeats ends the run.
	maxNearRepeats = 12
)

var commandToken = regexp.MustCompile(`\w+|[^\w\s]`)

// add records a call and returns the length of the streak it belongs to. A
// file edit ends the streak, because the next script then tests something new.
// Reads and searches do not: looking something up between two scripts is still
// the same loop.
func (n *nearRepeats) add(call provider.ToolCall) int {
	switch call.Name {
	case "edit_file", "write_file":
		*n = nearRepeats{}
		return 0
	case "bash":
	default:
		return 0
	}
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal([]byte(call.Arguments), &a) != nil {
		return 0
	}
	if len(a.Command) < nearRepeatMinLen {
		*n = nearRepeats{}
		return 0
	}
	tokens := map[string]int{}
	size := 0
	for _, t := range commandToken.FindAllString(a.Command, -1) {
		tokens[t]++
		size++
	}
	shared := 0
	for t, c := range tokens {
		shared += min(c, n.last[t])
	}
	if n.count > 0 && float64(2*shared) >= nearRepeatShare*float64(size+n.size) {
		n.count++
	} else {
		n.count = 1
	}
	n.last, n.size = tokens, size
	return n.count
}

// nearRepeatHint goes on the result of the call that extends the streak.
func nearRepeatHint(count int) string {
	return fmt.Sprintf("This is script %d in a row that is nearly the same as the one before, and no project file has "+
		"changed in between. Another variant will not tell you more. Compare the output you have with what you expected, "+
		"character by character including spaces, change the project file with edit_file, and run the project's own tests. If the task is not about "+
		"this project's files, stop and tell the user what you have found so far.", count)
}
