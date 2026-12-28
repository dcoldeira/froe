package doctor

import (
	"strings"
	"testing"

	"github.com/dcoldeira/froe/internal/probe"
)

// The short report hides what cannot run here, but never the default model:
// on a new machine that is the one that is missing.
func TestRenderShowsUsableModelsAndAlwaysTheDefault(t *testing.T) {
	r := &Report{
		Runtimes: []probe.Report{{Name: "up", OK: true}, {Name: "down"}, {Name: "defaults"}},
		Models: []ModelReport{
			{ID: "works", Runtime: "up", Fit: FitServing},
			{ID: "absent", Runtime: "down", Fit: FitBlocked, Reason: "no runtime"},
			{ID: "chosen", Runtime: "defaults", Fit: FitBlocked, Reason: "runtime defaults unavailable", Roles: []string{"default"}},
		},
	}
	var short, full strings.Builder
	Render(&short, r, false)
	Render(&full, r, true)
	for _, want := range []string{"works", "chosen", "runtime defaults unavailable", "1 models, 1 runtimes"} {
		if !strings.Contains(short.String(), want) {
			t.Errorf("short report lacks %q:\n%s", want, short.String())
		}
	}
	if strings.Contains(short.String(), "absent") {
		t.Errorf("short report lists a model that cannot run:\n%s", short.String())
	}
	if !strings.Contains(full.String(), "absent") || strings.Contains(full.String(), "--all") {
		t.Errorf("full report:\n%s", full.String())
	}
}
