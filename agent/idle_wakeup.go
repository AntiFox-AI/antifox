package agent

import (
	"context"
	"time"
)

type idleWakeupKey struct{}

// IdleWakeup carries watchdog metadata when a planning round is triggered by
// the server's active stall-wakeup loop (open=0, running=0, inflight=0).
type IdleWakeup struct {
	Attempt     int
	MaxAttempts int
	IdleFor     time.Duration
}

// WithIdleWakeup attaches active-wakeup metadata to a planner execution ctx.
func WithIdleWakeup(ctx context.Context, attempt, maxAttempts int, idleFor time.Duration) context.Context {
	return context.WithValue(ctx, idleWakeupKey{}, IdleWakeup{
		Attempt:     attempt,
		MaxAttempts: maxAttempts,
		IdleFor:     idleFor,
	})
}

func idleWakeupFrom(ctx context.Context) (IdleWakeup, bool) {
	w, ok := ctx.Value(idleWakeupKey{}).(IdleWakeup)
	return w, ok && w.Attempt > 0
}
