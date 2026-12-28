package machine

import (
	"path/filepath"
	"testing"
	"time"
)

func TestSettingsStorePersistenceAndAdaptiveIntervals(t *testing.T) {
	fp := filepath.Join(t.TempDir(), "settings.json")
	st := NewSettingsStore(DefaultRuntimeSettings(), fp)

	run := 120
	idle := 1500
	lvl := "debug"
	next, err := st.ApplyPatch(RuntimeSettingsPatch{
		PollRunMs:  &run,
		PollIdleMs: &idle,
		LogLevel:   &lvl,
	})
	if err != nil {
		t.Fatalf("ApplyPatch failed: %v", err)
	}
	if next.PollRunMs != 120 || next.PollIdleMs != 1500 || next.LogLevel != "debug" {
		t.Fatalf("unexpected settings: %+v", next)
	}
	if d := next.PollIntervalForState("Run"); d != 120*time.Millisecond {
		t.Fatalf("expected 120ms for Run, got %v", d)
	}
	if d := next.PollIntervalForState("Idle"); d != 1500*time.Millisecond {
		t.Fatalf("expected 1500ms for Idle, got %v", d)
	}
	if d := next.PollIntervalForState("Alarm"); d != 2000*time.Millisecond {
		t.Fatalf("expected 2000ms for Alarm, got %v", d)
	}

	reloaded := NewSettingsStore(DefaultRuntimeSettings(), fp).Get()
	if reloaded.PollRunMs != 120 || reloaded.PollIdleMs != 1500 || reloaded.LogLevel != "debug" {
		t.Fatalf("reloaded settings mismatch: %+v", reloaded)
	}

	bad := "verbose"
	if _, err := st.ApplyPatch(RuntimeSettingsPatch{LogLevel: &bad}); err == nil {
		t.Fatal("expected error for invalid logLevel")
	}
}

func TestLogRingFilteringAndCap(t *testing.T) {
	r := NewLogRing(3, "warn")
	r.Add("info", "ignored")
	r.Add("warn", "w1")
	r.Add("error", "e1")
	r.Add("warn", "w2")
	r.Add("error", "e2")

	lines := r.Recent(10)
	if len(lines) != 3 {
		t.Fatalf("expected 3 capped lines, got %d: %v", len(lines), lines)
	}
}
