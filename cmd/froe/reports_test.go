package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dcoldeira/froe/internal/agent"
	"github.com/dcoldeira/froe/internal/session"
)

func TestOnlyARunFroeGaveUpOnIsReported(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FROE_DB", filepath.Join(dir, "froe.db"))
	save := func(err error) string {
		return saveReport(err, "fix it", dir, &session.Session{ID: "42-1"}, &agent.Agent{}, nil)
	}
	for _, err := range []error{nil, errors.New("connection refused")} {
		if p := save(err); p != "" {
			t.Errorf("%v was reported: %s", err, p)
		}
	}
	path := save(&agent.MaxTurnsError{Turns: 25})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"stopped after 25 turns", "fix it", "froe sessions -show 42-1"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("%q missing:\n%s", want, data)
		}
	}
}
