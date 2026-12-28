package registry

import "testing"

func TestWithEffort(t *testing.T) {
	cat, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range cat.Models {
		if len(m.Efforts) == 0 {
			continue
		}
		if same, ok := m.WithEffort(m.Effort); !ok || same.ThinkBudget != m.ThinkBudget || same.ExtraTokens != 0 {
			t.Errorf("%s: its own effort %q changes it: %+v", m.ID, m.Effort, same)
		}
		high, ok := m.WithEffort("high")
		if !ok || high.Effort != "high" || high.ExtraTokens != high.ThinkBudget-m.ThinkBudget {
			t.Errorf("%s at high: %+v", m.ID, high)
		}
		if len(m.Extra) != 0 {
			t.Errorf("%s: setting an effort changed the registry's own entry: %v", m.ID, m.Extra)
		}
		// Changing back must not leave anything of the last level behind.
		back, _ := high.WithEffort(m.Effort)
		if back.ThinkBudget != m.ThinkBudget {
			t.Errorf("%s: back at %q with budget %d", m.ID, m.Effort, back.ThinkBudget)
		}
		if got, ok := m.WithEffort("nonsense"); ok || got.Effort != m.Effort {
			t.Errorf("%s accepted an unknown effort", m.ID)
		}
	}
}
