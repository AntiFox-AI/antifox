package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"antifox/engine/permission"
)

// catastrophicBash matches a small set of irreversibly destructive commands
// that are hard-denied regardless of mode (NFR-10). This is a safety floor, not
// a full sandbox — hosts should still gate Bash via CanUseTool.
var catastrophicBash = []*regexp.Regexp{
	regexp.MustCompile(`\brm\s+(-[a-zA-Z]*\s+)*-[a-zA-Z]*[rf][a-zA-Z]*\s+(-[a-zA-Z]+\s+)*/(\s|$)`), // rm -rf /
	regexp.MustCompile(`:\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;`),                               // fork bomb
	regexp.MustCompile(`\bmkfs\.\w+\s+/dev/`),                                                      // format a device
	regexp.MustCompile(`\bdd\b[^\n]*\bof=/dev/(sd|nvme|hd)`),                                       // overwrite a disk
}

// dbAccessBash matches commands that reach the platform's OWN PostgreSQL directly.
//
// 为什么必须硬拦（实测事故）：空间 6 的 worker 为了拿目标清单，直接用
//
//	export PGPASSWORD=...; psql -h 127.0.0.1 -U antifox -d antifox -c "select ... from assets ..."
//
// 查了库——那条 SQL 没有 space_id 条件，一次读到**全部空间** 12,176 条资产
// （本空间只有 5,312 条），于是把空间 3 的腾讯目标 ovm.cloud.tencent.com 当成自己的目标扫了，
// 漏洞记进了错误的空间。空间的隔离必须由平台工具（list_assets 等）保证，
// 不能让模型用 shell 绕过；平台自身的自定义工具走 RunCommand 不经过这里，不受影响。
var dbAccessBash = []*regexp.Regexp{
	// 命令位置上的数据库客户端（允许前面带 VAR=VAL 赋值，如 `PGPASSWORD=x psql ...`）。
	// 只在命令位置匹配，避免把 `grep "psql" README` 这种**提到**工具名误拦。
	regexp.MustCompile(`(^|[;&|(]|\$\(|\n)\s*([A-Za-z_][A-Za-z0-9_]*=\S*\s+)*(psql|pg_dump|pg_restore|pg_ctl)\b`),
	// 平台库口令变量与 DSN：无论出现在哪都是直连信号
	regexp.MustCompile(`\bPGPASSWORD\s*=`),
	regexp.MustCompile(`\bpostgres(ql)?://`),
}

// disallowedAutoBackground lists commands that must never be silently moved to
// the background on timeout.
var disallowedAutoBackground = []string{"sleep"}

// bashWritePatterns 命中即视为「有副作用」，不允许与其他工具并行执行。
//
// 为什么要这个判据：一轮里并行发多条 Bash 是省 token 的关键（每条命令都要把整段
// 上下文重发一遍，实测平均 7 万 token/次）。但 Bash 默认 fail-closed 是"不可并发"，
// 于是即使模型一轮发了 5 条，也只能串行——省了 token 但没省墙钟时间，而且并发配额
// 形同虚设。这里按「命令是否可能写盘/改状态」放行：纯侦察读命令（curl/dig/cat/grep…）
// 并行，任何写操作保持独占。
//
// 宁可判保守：识别不出安全的就走独占，不会出现两个命令同时写同一个文件的竞态。
var bashWritePatterns = []*regexp.Regexp{
	regexp.MustCompile(`\btee\b`), // tee 写文件
	regexp.MustCompile(`\b(rm|mv|cp|mkdir|rmdir|touch|chmod|chown|ln|dd|truncate|install)\b`),
	regexp.MustCompile(`\bsed\b[^|;]*\s-i`), // sed -i 原地改文件
	regexp.MustCompile(`\bgit\s+(add|commit|push|checkout|reset|clean|apply|merge|rebase)\b`),
	regexp.MustCompile(`\b(apt|apt-get|yum|dnf|pip3?|npm|pnpm|yarn|gem|cargo)\s+(install|add|i|update|remove|uninstall)\b`),
	regexp.MustCompile(`\bgo\s+(build|install|mod)\b`),
	regexp.MustCompile(`\b(python3?|bash|sh|zsh|node|perl|ruby)\s+[^\s|]`), // 跑脚本：脚本可能写盘
	regexp.MustCompile(`\b(kill|pkill|killall|systemctl|service|docker|podman)\b`),
	regexp.MustCompile(`\bcurl\b[^|;]*\s(-o|-O|--output)\b`), // curl 落盘
	regexp.MustCompile(`\bwget\b`),
	regexp.MustCompile(`\b(nc|ncat|socat)\b[^|;]*\s-[a-zA-Z]*[le][a-zA-Z]*`), // 起监听/反弹（-l/-e 可能夹在组合参数里）
}

// hasWriteRedirect 判断命令里是否存在「写向磁盘」的输出重定向。
//
// 单独写成函数而不是正则：Go 的 regexp 不支持负向前瞻 (?!)，无法用一条正则表达
// 「有 > 但不是 >/dev/null」。而 2>/dev/null 是侦察命令里极常见的写法，
// 简单地把所有 > 都判成写操作会让绝大多数 curl/dig 命令失去并行能力。
func hasWriteRedirect(cmd string) bool {
	for i := 0; i < len(cmd); i++ {
		if cmd[i] != '>' {
			continue
		}
		j := i
		for j < len(cmd) && cmd[j] == '>' {
			j++
		}
		tail := strings.TrimLeft(cmd[j:], " \t")
		if strings.HasPrefix(tail, "/dev/null") {
			i = j // 丢弃到 /dev/null（常见于 2>/dev/null），继续找下一个
			continue
		}
		return true
	}
	return false
}

// bashConcurrent 决定一条 Bash 命令能否与其他工具并行。
// 未解析出 command 时按不可并发处理（fail-closed）。
func bashConcurrent(in json.RawMessage) bool {
	var a struct {
		Command         string `json:"command"`
		RunInBackground bool   `json:"run_in_background"`
	}
	if err := json.Unmarshal(in, &a); err != nil {
		return false
	}
	cmd := strings.TrimSpace(a.Command)
	if cmd == "" || a.RunInBackground {
		return false // 后台任务会长期占用，不给并发
	}
	if hasWriteRedirect(cmd) {
		return false
	}
	for _, re := range bashWritePatterns {
		if re.MatchString(cmd) {
			return false
		}
	}
	return true
}

// NewBash builds the Bash tool: run a shell command with a timeout, optionally in
// the background.
func NewBash() CoreTool {
	props := map[string]any{
		"command":    map[string]any{"type": "string", "description": "The shell command to execute."},
		"timeout_ms": map[string]any{"type": "integer", "description": "Timeout in ms (default 120000, max 600000)."},
	}
	desc := "Executes a shell command in the working directory and returns combined stdout and stderr. Use for running tests, builds, package managers, and git. Prefer the dedicated file tools for file work."
	prompt := "The command runs through the shell, so you are not limited to one command: chain steps with && or ;, use pipes, and pass multi-line scripts or heredocs. For anything beyond a simple one-liner — loops, parsing, string/JSON handling, HTTP logic, computation — prefer writing a short script (Python, Node, shell, etc.) and executing it (e.g. via a heredoc or by writing a file then running it) rather than forcing everything into a single command. A timeout (default 120s, max 600s) applies. Avoid commands needing interactive input. " +
		"**Independent commands: issue them as MULTIPLE Bash tool calls in the SAME turn (they run in parallel) instead of one call per turn.** Every extra turn re-sends the entire conversation, so one-command-per-turn is the single biggest waste. Only split across turns when a later command needs an earlier result; otherwise batch all of them now."
	if !BackgroundTasksDisabled() {
		props["run_in_background"] = map[string]any{
			"type":        "boolean",
			"description": "Run in the background and return immediately; read its output later with TaskOutput or Read, and you are notified when it completes. A foreground command that exceeds its timeout is also moved to the background automatically.",
		}
		desc += " Set run_in_background to return immediately and read the output later."
	}
	return Build(Spec{
		Name:        "Bash",
		Description: desc,
		Prompt:      prompt,
		Schema: map[string]any{
			"type":       "object",
			"properties": props,
			"required":   []any{"command"},
		},
		Permissions: bashPermissions,
		Concurrent:  bashConcurrent, // 只读命令可并行；写操作独占（见 bashWritePatterns）
		Run:         runBash,
	})
}

// isDBAccessBash reports whether the command tries to talk to the platform DB directly.
func isDBAccessBash(command string) bool {
	for _, re := range dbAccessBash {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

func isCatastrophicBash(command string) bool {
	for _, re := range catastrophicBash {
		if re.MatchString(command) {
			return true
		}
	}
	return false
}

func bashPermissions(_ context.Context, input json.RawMessage, _ permission.Context) permission.Decision {
	var in struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(input, &in)
	if isCatastrophicBash(in.Command) {
		return permission.Denied("denied: command appears irreversibly destructive and is blocked by the safety floor")
	}
	if isDBAccessBash(in.Command) {
		return permission.Denied("denied: 直接访问平台数据库被禁止（会绕过空间隔离，读到其它空间的数据）。" +
			"要查资产/事实/漏洞请用 list_assets / list_facts / list_findings 等工具，它们会自动限定在当前空间。")
	}
	return permission.AskUser("run shell command: " + in.Command)
}

// RunCommand executes a shell command synchronously up to timeout, inheriting
// safety floor checks, WorkingDir, proxy Env, and output spill without Bash's
// 120s auto-backgrounding or 600s interactive ceiling. Custom `command` tools
// rely on this so their configured exec.timeout_ms actually governs execution.
func RunCommand(ctx context.Context, tc *ToolContext, command string, timeout time.Duration) (Result, error) {
	if strings.TrimSpace(command) == "" {
		return Errorf("Error: command is required"), nil
	}
	if isCatastrophicBash(command) {
		return Errorf("denied: command appears irreversibly destructive and is blocked by the safety floor"), nil
	}
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	return runBashSync(ctx, tc, command, timeout)
}

func runBash(ctx context.Context, input json.RawMessage, tc *ToolContext) (Result, error) {
	var in struct {
		Command         string `json:"command"`
		TimeoutMS       int    `json:"timeout_ms"`
		RunInBackground bool   `json:"run_in_background"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(in.Command) == "" {
		return Errorf("Error: command is required"), nil
	}
	timeout := 120 * time.Second
	if in.TimeoutMS > 0 {
		timeout = time.Duration(in.TimeoutMS) * time.Millisecond
		if timeout > 600*time.Second {
			timeout = 600 * time.Second
		}
	}

	// Background-capable path: requires a task manager on the context.
	if tc != nil && tc.Tasks != nil && !BackgroundTasksDisabled() {
		return runBashManaged(ctx, tc, in.Command, timeout, in.RunInBackground)
	}
	// Fallback: synchronous execution (unchanged legacy behavior).
	return runBashSync(ctx, tc, in.Command, timeout)
}

// runBashManaged runs the command through the task manager, supporting explicit
// background launch and timeout auto-backgrounding.
func runBashManaged(ctx context.Context, tc *ToolContext, command string, timeout time.Duration, explicitBG bool) (Result, error) {
	spec := SpawnSpec{Command: command, Kind: KindBash, WorkingDir: tc.WorkingDir, Description: short(command), Env: tc.Env}

	if explicitBG {
		t, err := tc.Tasks.Spawn(spec)
		if err != nil {
			return Errorf("Error: failed to start background command: " + err.Error()), nil
		}
		tc.Tasks.Background(t.ID)
		return Text(fmt.Sprintf(
			"Running in background as %s. Output file: %s\nUse TaskOutput{task_id:%q} or Read to read its output; you are notified when it completes.",
			t.ID, t.OutputPath, t.ID)), nil
	}

	t, finished, output, err := tc.Tasks.RunForeground(ctx, spec, timeout)
	if err != nil {
		if t != nil {
			tc.Tasks.Forget(t.ID)
		}
		return Errorf("Error: " + err.Error()), nil
	}
	if finished {
		info, _ := tc.Tasks.Get(t.ID)
		tc.Tasks.Forget(t.ID)
		if info.Status == TaskFailed {
			if strings.TrimSpace(output) == "" {
				output = "(no output)"
			}
			return Errorf(fmt.Sprintf("%s\n\n[exit code %d]", Capture(tc, output), info.ExitCode)), nil
		}
		if strings.TrimSpace(output) == "" {
			output = "(command produced no output)"
		}
		return Text(Capture(tc, output)), nil
	}

	// Timed out while still running.
	if autoBackgroundAllowed(command) {
		tc.Tasks.Background(t.ID)
		return Text(fmt.Sprintf(
			"Command still running after %s; moved to background as %s. Output file: %s\nUse TaskOutput{task_id:%q} to read its output; you are notified when it completes.",
			timeout, t.ID, t.OutputPath, t.ID)), nil
	}
	out, _ := tc.Tasks.Output(t.ID, 0)
	tc.Tasks.Kill(t.ID)
	tc.Tasks.Forget(t.ID)
	return Errorf(Capture(tc, out) + fmt.Sprintf("\n\n[command timed out after %s]", timeout)), nil
}

// runBashSync is the original blocking implementation, used when no task manager
// is available (background execution disabled).
func runBashSync(ctx context.Context, tc *ToolContext, command string, timeout time.Duration) (Result, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	shell, flags := shellCmd()
	cmd := exec.CommandContext(cctx, shell, append(flags, command)...)
	if tc != nil {
		cmd.Dir = tc.WorkingDir
		if env := withEnv(tc.Env); env != nil {
			cmd.Env = env
		}
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()

	out := Capture(tc, buf.String())
	if cctx.Err() == context.DeadlineExceeded {
		return Errorf(out + fmt.Sprintf("\n\n[command timed out after %s]", timeout)), nil
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if out == "" {
				out = "(no output)"
			}
			return Errorf(fmt.Sprintf("%s\n\n[exit code %d]", out, ee.ExitCode())), nil
		}
		return Errorf(fmt.Sprintf("%s\n\n[failed to run: %v]", out, err)), nil
	}
	if strings.TrimSpace(out) == "" {
		out = "(command produced no output)"
	}
	return Text(out), nil
}

// autoBackgroundAllowed reports whether a timed-out command may be moved to the
// background instead of being killed.
func autoBackgroundAllowed(command string) bool {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return false
	}
	base := fields[0]
	if i := strings.LastIndexAny(base, "/\\"); i >= 0 {
		base = base[i+1:]
	}
	for _, d := range disallowedAutoBackground {
		if base == d {
			return false
		}
	}
	return true
}
