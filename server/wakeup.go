package server

import (
	"context"
	"log"
	"sync"
	"time"

	"antifox/agent"
	"antifox/db"
)

// wakeupConfig bounds the active stall-wakeup watchdog so stalled tasks recover
// automatically without burning tokens indefinitely when an attack surface is
// genuinely exhausted or the upstream LLM is down for a prolonged outage.
type wakeupConfig struct {
	PollInterval             time.Duration
	BaseIdle                 time.Duration
	MaxBackoff               time.Duration
	MaxConsecutiveNoProgress int
}

func defaultWakeupConfig() wakeupConfig {
	return wakeupConfig{
		PollInterval:             15 * time.Second,
		BaseIdle:                 90 * time.Second,
		MaxBackoff:               30 * time.Minute,
		MaxConsecutiveNoProgress: 5, // 90s → 3m → 6m → 12m → 24m, then trip breaker
	}
}

type progressSnapshot struct {
	TotalNodes    int
	IntentTotal   int
	IntentOpen    int
	IntentRunning int
}

type wakeupAction int

const (
	wakeupNone wakeupAction = iota
	wakeupTrigger
	wakeupTrip
)

// wakeupState tracks per-task idle-wakeup exponential backoff and circuit-breaker
// state. All decisions are deterministic and unit-tested independently of DB/clocks.
type wakeupState struct {
	mu              sync.Mutex
	consecutive     int
	tripped         bool
	lastWakeNodes   int
	lastWakeIntents int
}

func (s *wakeupState) requiredIdleLocked(cfg wakeupConfig) time.Duration {
	if cfg.BaseIdle <= 0 {
		return 0
	}
	d := cfg.BaseIdle
	for i := 0; i < s.consecutive; i++ {
		if cfg.MaxBackoff > 0 && d >= cfg.MaxBackoff/2 {
			return cfg.MaxBackoff
		}
		d *= 2
	}
	if cfg.MaxBackoff > 0 && d > cfg.MaxBackoff {
		return cfg.MaxBackoff
	}
	return d
}

// evaluate decides whether a task should be actively woken, tripped into
// dormancy, or left alone. Progress (new nodes/intents or active execution)
// resets the backoff counter back to 0.
func (s *wakeupState) evaluate(cfg wakeupConfig, now time.Time, lastActUnix int64, inflight int64, snap progressSnapshot) (wakeupAction, int, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()

	hasProgress := (s.consecutive > 0 || s.tripped) &&
		(snap.TotalNodes > s.lastWakeNodes || snap.IntentTotal > s.lastWakeIntents)

	// Any active work or queued intent means the task is NOT stalled.
	if snap.IntentOpen > 0 || snap.IntentRunning > 0 || inflight > 0 {
		if hasProgress || snap.IntentOpen > 0 || snap.IntentRunning > 0 {
			s.consecutive = 0
			s.tripped = false
		}
		return wakeupNone, 0, 0
	}

	// Even if all work already finished again, graph growth since the previous
	// wakeup proves progress occurred (e.g. human chat or worker outputs) — reset.
	if hasProgress {
		s.consecutive = 0
		s.tripped = false
	}

	if s.tripped {
		return wakeupNone, 0, 0
	}
	if lastActUnix <= 0 {
		return wakeupNone, 0, 0
	}
	idleFor := now.Sub(time.Unix(lastActUnix, 0))
	if idleFor < 0 {
		return wakeupNone, 0, 0
	}

	// All consecutive zero-progress wakeup attempts spent; wait one BaseIdle settle
	// window after the last attempt so a slow-starting worker isn't missed, then trip.
	if cfg.MaxConsecutiveNoProgress > 0 && s.consecutive >= cfg.MaxConsecutiveNoProgress {
		if idleFor < cfg.BaseIdle {
			return wakeupNone, 0, 0
		}
		s.tripped = true
		return wakeupTrip, s.consecutive, idleFor
	}

	need := s.requiredIdleLocked(cfg)
	if idleFor < need {
		return wakeupNone, 0, 0
	}

	s.consecutive++
	s.lastWakeNodes = snap.TotalNodes
	s.lastWakeIntents = snap.IntentTotal
	return wakeupTrigger, s.consecutive, idleFor
}

func (s *wakeupState) reset() {
	s.mu.Lock()
	s.consecutive = 0
	s.tripped = false
	s.lastWakeNodes = 0
	s.lastWakeIntents = 0
	s.mu.Unlock()
}

func (e *Engine) wakeupStateFor(taskID string) *wakeupState {
	if v, ok := e.wakeupStates.Load(taskID); ok {
		return v.(*wakeupState)
	}
	st := &wakeupState{}
	actual, _ := e.wakeupStates.LoadOrStore(taskID, st)
	return actual.(*wakeupState)
}

// ResetWakeup clears a task's active-wakeup backoff and circuit-breaker state
// (called on Resume, Rerun, or user main-agent chat).
func (e *Engine) ResetWakeup(taskID string) {
	if v, ok := e.wakeupStates.Load(taskID); ok {
		v.(*wakeupState).reset()
	}
}

func readProgressSnapshot(store *db.ExplorationStore) (progressSnapshot, bool) {
	if store == nil {
		return progressSnapshot{}, false
	}
	stats, err := store.Stats()
	if err != nil {
		return progressSnapshot{}, false
	}
	intents, err := store.ListByKind(db.KindIntent, 100000)
	if err != nil {
		return progressSnapshot{}, false
	}
	totalNodes := 0
	for _, c := range stats {
		totalNodes += c
	}
	snap := progressSnapshot{
		TotalNodes:  totalNodes,
		IntentTotal: len(intents),
	}
	for _, in := range intents {
		switch in.State {
		case "open":
			snap.IntentOpen++
		case "running":
			snap.IntentRunning++
		}
	}
	return snap, true
}

// wakeupLoop actively detects stalled non-terminal tasks (inflight==0, open==0,
// running==0 beyond exponential idle backoff) and nudges plannerLoop to re-evaluate.
// Bounded by MaxConsecutiveNoProgress so exhausted tasks never burn tokens forever.
func (e *Engine) wakeupLoop(ctx context.Context, t *Task) {
	cfg := defaultWakeupConfig()
	ticker := time.NewTicker(cfg.PollInterval)
	defer ticker.Stop()

	st := e.wakeupStateFor(t.ID)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if _, ok := e.m.Task(t.ID); !ok {
			e.wakeupStates.Delete(t.ID)
			e.pendingWake.Delete(t.ID)
			return // 任务已删除，退出守护协程释放资源
		}
		planner, _ := e.snapshotFor(t)
		if planner == nil {
			continue // idle until LLM configured
		}
		if e.IsPaused(t.ID) || e.isSettling(t.ID) || e.SandboxStarting(t.ID) || isTerminalStatus(e.m.TaskStatus(t.ID)) {
			continue
		}
		// Fast-path: zero DB queries while planner or any worker is actively running.
		if e.inflightCount(t.ID) > 0 {
			continue
		}
		snap, ok := readProgressSnapshot(t.Store)
		if !ok {
			continue
		}
		action, attempt, idleFor := st.evaluate(cfg, time.Now(), e.LastActivity(t.ID), e.inflightCount(t.ID), snap)
		switch action {
		case wakeupTrigger:
			e.pendingWake.Store(t.ID, agent.IdleWakeup{
				Attempt:     attempt,
				MaxAttempts: cfg.MaxConsecutiveNoProgress,
				IdleFor:     idleFor,
			})
			e.touch(t.ID) // prevent re-triggering before planner debounce settles
			log.Printf("[wakeup] task %s 空闲 %s（inflight=0, open=0, running=0），触发主动防停摆唤醒 (%d/%d)",
				t.ID, idleFor.Round(time.Second), attempt, cfg.MaxConsecutiveNoProgress)
			t.Notify()
		case wakeupTrip:
			log.Printf("[wakeup] task %s 连续 %d 次主动唤醒均无新进展，进入休眠退避（人工对话/恢复/重跑或图新增节点后自动重置）",
				t.ID, attempt)
		}
	}
}
