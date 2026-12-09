package agent

import (
	"bytes"
	"strings"
	"text/template"
	"time"
)

// PromptOverride, if set, returns the stored system-prompt template for an agent
// key and whether one exists. The server wires it to the PG agent_prompts table.
// When nil or no override exists, agents use their built-in default prompt — so
// behavior is identical until a user edits a prompt in the UI.
var PromptOverride func(agentKey string) (string, bool)

// Prompt-variable structs — fields mirror each agent's catalog (docs §5a) so a
// user template referencing a catalog variable renders; referencing anything else
// fails template execution and falls back to the built-in default.
type PlannerVars struct{ Goal, Scope, AssetSummary, Now string }
type WorkerVars struct{ ProxyAddr, WorkerName string }
type MainVars struct{ Goal, AssetSummary, FindingsSummary string }
type GoalsVars struct{ EngagementDescription, Now string }

// promptParts 组装某 agent 的完整系统提示词并**拆成两段**：
// body = 可编辑正文（段 [A]），tail = 代码固定追加段（流量/产物规约/XSS/批量/知识库…）。
// 运行期与后台"生效预览"共用这一个函数，避免预览与实际下发的内容漂移。
func promptParts(agentKey, workDir, proxyAddr, goal string) (body, tail string) {
	switch agentKey {
	case "worker":
		body = renderSystem("worker", workerDefaultTmpl, WorkerVars{ProxyAddr: proxyAddr})
		tail = workerTrafficBlock(proxyAddr) + artifactSpec(workDir) + workerArtifactSubdir +
			workerXSSBlock + workerBatchBlock + workerKnowledgeBlock
	case "planner":
		// Now 只放日期：模板若引用 {{.Now}} 也不应因为"秒级时间"破坏缓存前缀。
		body = renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: goal, Now: time.Now().Format("2006-01-02")})
		tail = artifactSpec(workDir) + plannerXSSBlock + plannerGoalBlock
	case "mainagent":
		body = renderSystem("mainagent", mainAgentDefaultTmpl, MainVars{Goal: goal})
		tail = artifactSpec(workDir)
	default:
		body = renderSystem(agentKey, DefaultAssistantPrompt, chatVars{})
		tail = chatWorkDirSpec(workDir)
	}
	return body, tail
}

// PreviewSystemPrompt 是后台"生效预览"的入口：返回该 agent 会真正下发的正文与固定段。
// 与运行期完全一致（同一个 promptParts），区别只是变量用占位值渲染。
func PreviewSystemPrompt(agentKey, workDir, proxyAddr, goal string) (body, tail string) {
	if strings.TrimSpace(goal) == "" {
		goal = "（示例）对目标 example.com 做一次授权渗透测试"
	}
	if strings.TrimSpace(workDir) == "" {
		workDir = "<工作目录>"
	}
	return promptParts(agentKey, workDir, proxyAddr, goal)
}

// renderSystem returns the rendered system-prompt BODY (段 [A]) for agentKey.
// Precedence: the DB-stored template (if any) over the built-in default template
// (def). BOTH are Go templates now — the built-in default is seeded into the DB
// verbatim, so the two paths render identically until a user edits the prompt.
// Rendering always runs (def used to be pre-substituted plain text; it is now a
// {{.Var}} template like the DB one). On any render error we fall back to the
// default template, then to the raw default string — an agent never starts with a
// half-rendered prompt. Callers append the code-owned tail (trafficTool / 中间产物
// 输出规约) AFTER this, so those can't be edited away via the DB body.
func renderSystem(agentKey, def string, vars any) string {
	tmpl := def
	if PromptOverride != nil {
		if t, ok := PromptOverride(agentKey); ok && t != "" {
			tmpl = t
		}
	}
	if out, err := renderTmpl(tmpl, vars); err == nil {
		return out
	}
	// DB template broke (e.g. references an out-of-catalog var) → code default.
	if out, err := renderTmpl(def, vars); err == nil {
		return out
	}
	return def
}

func renderTmpl(tmpl string, vars any) (string, error) {
	t, err := template.New("p").Option("missingkey=error").Parse(tmpl)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, vars); err != nil {
		return "", err
	}
	return b.String(), nil
}
