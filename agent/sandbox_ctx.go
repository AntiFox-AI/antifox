package agent

import (
	"context"

	actool "antifox/engine/tool"
)

// Per-task sandbox is threaded through the shared worker via the task-scoped
// context (the worker instance is process-wide; each task's workerLoop injects its
// own sandbox before calling Execute — mirrors how the task clock is carried).

type sandboxCtxKey struct{}

// TaskSandbox carries a task's disposable sandbox and the per-task scratch working
// directory (host path; also the agent's CWD inside the container via a same-path
// bind-mount) into worker.Execute.
type TaskSandbox struct {
	SB      actool.Sandbox
	WorkDir string
}

// WithSandbox returns ctx carrying the task's sandbox. nil sb = no change (the task
// runs on the host as usual).
func WithSandbox(ctx context.Context, sb actool.Sandbox, workDir string) context.Context {
	if sb == nil {
		return ctx
	}
	return context.WithValue(ctx, sandboxCtxKey{}, TaskSandbox{SB: sb, WorkDir: workDir})
}

// sandboxFrom extracts the task sandbox from ctx, if any.
func sandboxFrom(ctx context.Context) (TaskSandbox, bool) {
	v, ok := ctx.Value(sandboxCtxKey{}).(TaskSandbox)
	return v, ok && v.SB != nil
}

// SandboxFrom exposes the task sandbox carried in ctx to host-side tool assemblers
// (the server's ToolAugment), which route an anti-pot task's MCP launches into it.
// ok=false when the ctx carries no sandbox (non-anti-pot run / host execution).
func SandboxFrom(ctx context.Context) (sb actool.Sandbox, workDir string, ok bool) {
	ts, found := sandboxFrom(ctx)
	if !found {
		return nil, "", false
	}
	return ts.SB, ts.WorkDir, true
}

// AntiPotFrom exposes whether ctx belongs to an anti-pot task (host-side callers).
func AntiPotFrom(ctx context.Context) bool { return antiPotFrom(ctx) }

// --- anti-pot (deception-aware) flag ---
// Carried separately from the sandbox because the planner has no sandbox but still
// needs the deception-aware system prompt (cognitive layer).

type antiPotCtxKey struct{}

// WithAntiPot marks ctx as an anti-pot task so planner/worker inject the
// deception-aware prompt. on=false leaves ctx unchanged.
func WithAntiPot(ctx context.Context, on bool) context.Context {
	if !on {
		return ctx
	}
	return context.WithValue(ctx, antiPotCtxKey{}, true)
}

// antiPotFrom reports whether ctx is an anti-pot task.
func antiPotFrom(ctx context.Context) bool {
	v, _ := ctx.Value(antiPotCtxKey{}).(bool)
	return v
}
