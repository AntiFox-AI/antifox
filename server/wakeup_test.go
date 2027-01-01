package server

import (
	"testing"
	"time"
)

func TestWakeupExponentialBackoffAndCircuitBreaker(t *testing.T) {
	cfg := defaultWakeupConfig()
	st := &wakeupState{}
	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	lastAct := base.Unix()
	idleSnap := progressSnapshot{TotalNodes: 40, IntentTotal: 15, IntentOpen: 0, IntentRunning: 0}

	// Expected exponential idle thresholds: 90s, 180s, 360s, 720s, 1440s.
	wantThresholds := []time.Duration{
		90 * time.Second,
		180 * time.Second,
		360 * time.Second,
		720 * time.Second,
		1440 * time.Second,
	}

	for i, need := range wantThresholds {
		// 1 second before threshold: must NOT fire.
		act, _, _ := st.evaluate(cfg, time.Unix(lastAct, 0).Add(need-time.Second), lastAct, 0, idleSnap)
		if act != wakeupNone {
			t.Fatalf("attempt %d before threshold (%v): got %v, want wakeupNone", i+1, need-time.Second, act)
		}
		// At threshold: MUST fire.
		act, attempt, idleFor := st.evaluate(cfg, time.Unix(lastAct, 0).Add(need), lastAct, 0, idleSnap)
		if act != wakeupTrigger || attempt != i+1 || idleFor != need {
			t.Fatalf("attempt %d at threshold (%v): got (%v, %d, %v), want (wakeupTrigger, %d, %v)",
				i+1, need, act, attempt, idleFor, i+1, need)
		}
		// Simulate e.touch() right after wakeup without any new graph progress.
		lastAct = time.Unix(lastAct, 0).Add(need).Unix()
	}

	// After 5th zero-progress attempt: settle window (BaseIdle) passes → circuit breaker trips.
	act, _, _ := st.evaluate(cfg, time.Unix(lastAct, 0).Add(cfg.BaseIdle-time.Second), lastAct, 0, idleSnap)
	if act != wakeupNone {
		t.Fatalf("before trip settle window: got %v, want wakeupNone", act)
	}
	act, attempt, _ := st.evaluate(cfg, time.Unix(lastAct, 0).Add(cfg.BaseIdle), lastAct, 0, idleSnap)
	if act != wakeupTrip || attempt != 5 {
		t.Fatalf("trip check: got (%v, %d), want (wakeupTrip, 5)", act, attempt)
	}

	// Once tripped, even hours later with zero progress it must stay silent.
	act, _, _ = st.evaluate(cfg, time.Unix(lastAct, 0).Add(6*time.Hour), lastAct, 0, idleSnap)
	if act != wakeupNone {
		t.Fatalf("while tripped: got %v, want wakeupNone", act)
	}
}

func TestWakeupResetsOnRealProgress(t *testing.T) {
	cfg := defaultWakeupConfig()
	st := &wakeupState{}
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	lastAct := t0.Unix()
	snap := progressSnapshot{TotalNodes: 40, IntentTotal: 15}

	// Trigger twice with no progress → backoff reaches 360s.
	if act, _, _ := st.evaluate(cfg, t0.Add(90*time.Second), lastAct, 0, snap); act != wakeupTrigger {
		t.Fatalf("first trigger failed: %v", act)
	}
	lastAct = t0.Add(90 * time.Second).Unix()
	if act, _, _ := st.evaluate(cfg, time.Unix(lastAct, 0).Add(180*time.Second), lastAct, 0, snap); act != wakeupTrigger {
		t.Fatalf("second trigger failed: %v", act)
	}
	lastAct = time.Unix(lastAct, 0).Add(180 * time.Second).Unix()

	// Planner spawns 1 new intent (real progress!), worker claims & finishes it.
	progressedSnap := progressSnapshot{TotalNodes: 41, IntentTotal: 16, IntentOpen: 0, IntentRunning: 1}
	if act, _, _ := st.evaluate(cfg, time.Unix(lastAct, 0).Add(5*time.Second), lastAct, 1, progressedSnap); act != wakeupNone {
		t.Fatalf("while worker running: got %v, want wakeupNone", act)
	}
	// Later task goes idle again: backoff MUST have reset to BaseIdle (90s), attempt #1.
	idleAfterProgress := progressSnapshot{TotalNodes: 42, IntentTotal: 16, IntentOpen: 0, IntentRunning: 0}
	lastAct = time.Unix(lastAct, 0).Add(60 * time.Second).Unix()
	act, attempt, _ := st.evaluate(cfg, time.Unix(lastAct, 0).Add(90*time.Second), lastAct, 0, idleAfterProgress)
	if act != wakeupTrigger || attempt != 1 {
		t.Fatalf("after progress reset: got (%v, %d), want (wakeupTrigger, 1)", act, attempt)
	}
}

func TestWakeupSkipsActiveOrInflightTasks(t *testing.T) {
	cfg := defaultWakeupConfig()
	st := &wakeupState{}
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	oldAct := t0.Unix()
	later := t0.Add(10 * time.Minute)

	cases := []struct {
		name     string
		inflight int64
		snap     progressSnapshot
	}{
		{"inflight planner/worker", 1, progressSnapshot{TotalNodes: 10, IntentTotal: 5}},
		{"open intent queued", 0, progressSnapshot{TotalNodes: 10, IntentTotal: 5, IntentOpen: 1}},
		{"running intent in db", 0, progressSnapshot{TotalNodes: 10, IntentTotal: 5, IntentRunning: 1}},
	}
	for _, tc := range cases {
		if act, _, _ := st.evaluate(cfg, later, oldAct, tc.inflight, tc.snap); act != wakeupNone {
			t.Errorf("%s: got %v, want wakeupNone", tc.name, act)
		}
	}
}

func TestWakeupManualResetClearsBreaker(t *testing.T) {
	cfg := wakeupConfig{
		PollInterval:             time.Second,
		BaseIdle:                 10 * time.Second,
		MaxBackoff:               time.Minute,
		MaxConsecutiveNoProgress: 1,
	}
	st := &wakeupState{}
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	snap := progressSnapshot{TotalNodes: 5, IntentTotal: 2}

	if act, _, _ := st.evaluate(cfg, t0.Add(10*time.Second), t0.Unix(), 0, snap); act != wakeupTrigger {
		t.Fatalf("want wakeupTrigger, got %v", act)
	}
	t1 := t0.Add(10 * time.Second)
	if act, _, _ := st.evaluate(cfg, t1.Add(10*time.Second), t1.Unix(), 0, snap); act != wakeupTrip {
		t.Fatalf("want wakeupTrip, got %v", act)
	}

	// Simulate user chat/Resume/Rerun calling ResetWakeup.
	st.reset()
	t2 := t1.Add(20 * time.Second)
	if act, attempt, _ := st.evaluate(cfg, t2.Add(10*time.Second), t2.Unix(), 0, snap); act != wakeupTrigger || attempt != 1 {
		t.Fatalf("after manual reset: got (%v, %d), want (wakeupTrigger, 1)", act, attempt)
	}
}
