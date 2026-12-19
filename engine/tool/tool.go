// Package tool defines the CoreTool contract and the built-in file/shell tools
// that give the agent its hands. Every tool is self-describing: a name and
// description for the model, a JSON-Schema input, behavioral flags used by the
// scheduler (read-only / concurrency-safe), a permission self-check, and a Call
// method. New tools are built through Build, which applies fail-closed defaults.
package tool

import (
	"context"
	"encoding/json"
	"os/exec"

	"antifox/engine/llm"
	"antifox/engine/permission"
)

// ProgressInfo is an incremental progress update emitted during a long tool run.
type ProgressInfo struct {
	Message string
}

// ToolContext carries per-call execution state into a tool.
type ToolContext struct {
	WorkingDir     string
	AgentID        string
	MaxOutputChars int
	// OutputDir, when set, makes oversized tool output spill to a file there
	// (full content preserved) instead of being discarded by truncation; the
	// tool returns a head + a pointer to the file. Empty disables spilling.
	OutputDir string
	// Emit reports progress; may be nil. Safe to call from the tool goroutine.
	Emit func(ProgressInfo)
	// Tasks is the background-task manager for this session; may be nil (background
	// execution disabled). Tools use it to spawn, read, and stop background work.
	Tasks *Manager
	// Env holds extra "KEY=VALUE" entries injected into the environment of Bash
	// subprocesses (both foreground and background). Applied on top of the parent
	// process environment, so these override inherited values. Empty = inherit
	// unchanged. Used e.g. to route child-command HTTP through a proxy + trust a
	// CA, without affecting the agent's own process.
	Env []string
	// Sandbox, when set, reroutes command execution (Bash) into an isolated
	// environment — e.g. a disposable container — instead of running on the host,
	// so a target that detonates code cannot touch the host. nil = run on the host.
	Sandbox Sandbox
}

// Sandbox isolates command execution away from the host. When set on a ToolContext
// it replaces the direct host exec with an equivalent that runs inside the sandbox
// (e.g. `docker exec` into a disposable container with sealed egress). The returned
// *exec.Cmd has Dir/Env configured; the caller sets Stdin/Stdout/Stderr and runs it.
type Sandbox interface {
	// Command builds an *exec.Cmd that runs `command` via `shell`+`flags` inside the
	// sandbox, honoring the (logical) working directory and extra "KEY=VALUE" env.
	Command(ctx context.Context, shell string, flags []string, command, workdir string, extraEnv []string) *exec.Cmd
}

// hostCmd builds the normal on-host command (shell -c command) with workdir + env.
func hostCmd(ctx context.Context, shell string, flags []string, command, workdir string, extraEnv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, shell, append(flags, command)...)
	if workdir != "" {
		cmd.Dir = workdir
	}
	if env := withEnv(extraEnv); env != nil {
		cmd.Env = env
	}
	return cmd
}

// execCmd builds a command either on the host or inside sb when non-nil. Single
// chokepoint so every exec site gets sandbox routing consistently.
func execCmd(ctx context.Context, sb Sandbox, shell string, flags []string, command, workdir string, extraEnv []string) *exec.Cmd {
	if sb != nil {
		return sb.Command(ctx, shell, flags, command, workdir, extraEnv)
	}
	return hostCmd(ctx, shell, flags, command, workdir, extraEnv)
}

func (tc *ToolContext) progress(msg string) {
	if tc != nil && tc.Emit != nil {
		tc.Emit(ProgressInfo{Message: msg})
	}
}

// Result is the outcome of a tool call. Content is the tool_result payload fed
// back to the model.
type Result struct {
	Content []llm.ContentBlock
	IsError bool
	// Extra holds additional messages the tool injects into the conversation
	// right after its tool_result (e.g. the Skill tool emits the invoked skill's
	// instructions as an independent user message rather than burying them in the
	// tool_result). Appended in order; nil for ordinary tools.
	Extra []llm.Message
}

// Text builds a successful text result.
func Text(s string) Result { return Result{Content: []llm.ContentBlock{llm.TextBlock(s)}} }

// Errorf builds an error result.
func Errorf(s string) Result {
	return Result{Content: []llm.ContentBlock{llm.TextBlock(s)}, IsError: true}
}

// Flatten concatenates the text of a result's content blocks.
func (r Result) Flatten() string {
	var s string
	for _, b := range r.Content {
		if b.Type == llm.BlockText {
			s += b.Text
		}
	}
	return s
}

// CoreTool is a capability the agent can invoke (FR-04.1).
type CoreTool interface {
	Name() string
	Description() string
	Prompt() string
	InputSchema() map[string]any
	IsReadOnly(input json.RawMessage) bool
	IsConcurrencySafe(input json.RawMessage) bool
	CheckPermissions(ctx context.Context, input json.RawMessage, pc permission.Context) permission.Decision
	Call(ctx context.Context, input json.RawMessage, tc *ToolContext) (Result, error)
}

// Spec declares a tool. Build fills unset behavioral fields with fail-closed
// defaults (FR-04.2): not read-only, not concurrency-safe, requires approval.
type Spec struct {
	Name        string
	Description string
	Prompt      string
	Schema      map[string]any
	ReadOnly    func(json.RawMessage) bool
	Concurrent  func(json.RawMessage) bool
	Permissions func(ctx context.Context, input json.RawMessage, pc permission.Context) permission.Decision
	Run         func(ctx context.Context, input json.RawMessage, tc *ToolContext) (Result, error)
}

// Build constructs a CoreTool from a Spec, applying fail-closed defaults.
func Build(s Spec) CoreTool { return &builtTool{spec: s} }

type builtTool struct{ spec Spec }

func (t *builtTool) Name() string                { return t.spec.Name }
func (t *builtTool) Description() string         { return t.spec.Description }
func (t *builtTool) Prompt() string              { return t.spec.Prompt }
func (t *builtTool) InputSchema() map[string]any { return t.spec.Schema }

func (t *builtTool) IsReadOnly(in json.RawMessage) bool {
	if t.spec.ReadOnly == nil {
		return false
	}
	return t.spec.ReadOnly(in)
}

func (t *builtTool) IsConcurrencySafe(in json.RawMessage) bool {
	if t.spec.Concurrent == nil {
		return false
	}
	return t.spec.Concurrent(in)
}

func (t *builtTool) CheckPermissions(ctx context.Context, in json.RawMessage, pc permission.Context) permission.Decision {
	if t.spec.Permissions == nil {
		return permission.AskUser("approve " + t.spec.Name + "?")
	}
	return t.spec.Permissions(ctx, in, pc)
}

func (t *builtTool) Call(ctx context.Context, in json.RawMessage, tc *ToolContext) (Result, error) {
	return t.spec.Run(ctx, in, tc)
}

// readOnlyTrue / concurrentTrue are shared helpers for read tools.
func always(json.RawMessage) bool { return true }

// allowReadOnly is a permission self-check that auto-allows (used by read tools;
// the pipeline also auto-allows read-only, this makes intent explicit).
func allowReadOnly(context.Context, json.RawMessage, permission.Context) permission.Decision {
	return permission.Allowed()
}
