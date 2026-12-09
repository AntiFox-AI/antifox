package compaction

import (
	"context"
	"regexp"
	"strings"

	"antifox/engine/llm"
)

// Summary generation constants (== claude-code).
const (
	compactMaxOutputTokens = 20000                                                   // COMPACT_MAX_OUTPUT_TOKENS
	maxPTLRetries          = 3                                                       // MAX_PTL_RETRIES
	maxStreamingRetries    = 2                                                       // MAX_COMPACT_STREAMING_RETRIES
	ptlRetryMarker         = "[earlier conversation truncated for compaction retry]" // PTL_RETRY_MARKER
)

// summarySystemPrompt is the summarizer's system prompt (== claude-code
// streamCompactSummary fallback path). Thinking is disabled and no tools are
// offered; the no-tools guardrails live in the user prompt (§7).
const summarySystemPrompt = "你是对话摘要助手：把冗长的作业过程压缩成可继续执行的摘要，只依据对话事实，不做推测。"

// ProviderSummarizer builds a Summarizer backed by an llm.Provider. It replays
// the real conversation messages (not a rendered text transcript) followed by the
// summary-request user message, with thinking disabled and output capped at
// min(20000, maxOutputTokens). It retries transient stream failures
// (MAX_COMPACT_STREAMING_RETRIES) and, if the summary request itself overflows,
// drops the oldest API-round groups and retries (MAX_PTL_RETRIES).
func ProviderSummarizer(p llm.Provider, maxOutputTokens int, nonStreaming bool) Summarizer {
	maxOut := compactMaxOutputTokens
	if maxOutputTokens > 0 && maxOutputTokens < maxOut {
		maxOut = maxOutputTokens
	}
	return func(ctx context.Context, msgs []llm.Message) (string, error) {
		work := pairForReplay(msgs)
		var lastErr error
		for attempt := 0; attempt <= maxPTLRetries; attempt++ {
			raw, err := streamSummary(ctx, p, maxOut, work, nonStreaming)
			if err == nil {
				return formatCompactSummary(raw), nil
			}
			if !IsOverflow(err) {
				return "", err
			}
			lastErr = err
			truncated, ok := truncateHeadForPTLRetry(work)
			if !ok {
				break
			}
			work = truncated
		}
		return "", lastErr
	}
}

// streamSummary issues one summary request (head + summary-request message),
// retrying transient (non-overflow) stream failures. Overflow is returned
// immediately so the caller can truncate and retry at a coarser granularity.
func streamSummary(ctx context.Context, p llm.Provider, maxOut int, head []llm.Message, nonStreaming bool) (string, error) {
	reqMsgs := make([]llm.Message, 0, len(head)+1)
	reqMsgs = append(reqMsgs, head...)
	reqMsgs = append(reqMsgs, llm.UserText(compactPrompt))
	req := llm.CompletionRequest{
		System:    []string{summarySystemPrompt},
		Messages:  reqMsgs,
		MaxTokens: maxOut,
		Thinking:  "disabled",
	}
	var lastErr error
	for range maxStreamingRetries {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var text string
		var callErr error
		if nonStreaming {
			msg, _, _, err := p.Complete(ctx, req)
			text, callErr = msg.Text(), err
		} else {
			acc := llm.NewAccumulator()
			for ev, err := range p.Stream(ctx, req) {
				if err != nil {
					callErr = err
					break
				}
				acc.Add(ev)
			}
			if callErr == nil {
				text = acc.Message().Text()
			}
		}
		if callErr == nil {
			return text, nil
		}
		if IsOverflow(callErr) {
			return "", callErr // PTL — let the caller truncate, don't burn streaming retries
		}
		lastErr = callErr // transient — retry
	}
	return "", lastErr
}

// pairForReplay drops dangling tool_use / tool_result blocks so the replayed head
// is a valid request (the working-set boundary may split a tool_use from its
// result). Mirrors claude-code's ensureToolResultPairing intent (drop, not
// synthesize — summarization only needs the surrounding text). Messages left
// empty are removed.
func pairForReplay(msgs []llm.Message) []llm.Message {
	useIDs := map[string]bool{}
	resIDs := map[string]bool{}
	for _, m := range msgs {
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockToolUse:
				useIDs[b.ID] = true
			case llm.BlockToolResult:
				resIDs[b.ToolUseID] = true
			}
		}
	}
	out := make([]llm.Message, 0, len(msgs))
	for _, m := range msgs {
		nc := make([]llm.ContentBlock, 0, len(m.Content))
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockToolUse:
				if !resIDs[b.ID] {
					continue
				}
			case llm.BlockToolResult:
				if !useIDs[b.ToolUseID] {
					continue
				}
			}
			nc = append(nc, b)
		}
		if len(nc) > 0 {
			out = append(out, llm.Message{Role: m.Role, Content: nc})
		}
	}
	return out
}

// truncateHeadForPTLRetry drops the oldest API-round groups when the summary
// request itself overflows (== claude-code truncateHeadForPTLRetry, 20% fallback
// branch — Norma cannot read a precise token gap from the provider error). It
// strips a leading retry marker, groups by API round, drops floor(20%) of the
// oldest groups (≥1, keeping ≥1), and re-prepends the marker if the result would
// start with an assistant message (the API requires a user-first message).
func truncateHeadForPTLRetry(msgs []llm.Message) ([]llm.Message, bool) {
	input := msgs
	if len(input) > 0 && isPTLMarker(input[0]) {
		input = input[1:]
	}
	groups := groupByAPIRound(input)
	if len(groups) < 2 {
		return nil, false
	}
	dropCount := len(groups) / 5 // floor(len * 0.2)
	dropCount = max(dropCount, 1)
	dropCount = min(dropCount, len(groups)-1)
	var sliced []llm.Message
	for _, g := range groups[dropCount:] {
		sliced = append(sliced, g...)
	}
	if len(sliced) == 0 {
		return nil, false
	}
	if sliced[0].Role == llm.RoleAssistant {
		sliced = append([]llm.Message{llm.UserText(ptlRetryMarker)}, sliced...)
	}
	return sliced, true
}

func isPTLMarker(m llm.Message) bool {
	return m.Role == llm.RoleUser && len(m.Content) == 1 &&
		m.Content[0].Type == llm.BlockText && m.Content[0].Text == ptlRetryMarker
}

// groupByAPIRound partitions messages into one group per API round-trip: a new
// group begins at each assistant message. Mirrors claude-code
// groupMessagesByApiRound (Norma has one assistant message per round, so role
// boundaries == message-id boundaries). Group 0 holds any leading preamble.
func groupByAPIRound(msgs []llm.Message) [][]llm.Message {
	var groups [][]llm.Message
	var cur []llm.Message
	for _, m := range msgs {
		if m.Role == llm.RoleAssistant && len(cur) > 0 {
			groups = append(groups, cur)
			cur = nil
		}
		cur = append(cur, m)
	}
	if len(cur) > 0 {
		groups = append(groups, cur)
	}
	return groups
}

var (
	analysisRe = regexp.MustCompile(`(?s)<analysis>.*?</analysis>`)
	summaryRe  = regexp.MustCompile(`(?s)<summary>(.*?)</summary>`)
	blankRe    = regexp.MustCompile(`\n{2,}`)
)

// formatCompactSummary post-processes the model's raw output (== claude-code
// formatCompactSummary): strip the <analysis> scratchpad, unwrap <summary> into a
// "Summary:" header, and collapse blank-line runs.
func formatCompactSummary(raw string) string {
	s := analysisRe.ReplaceAllString(raw, "")
	if m := summaryRe.FindStringSubmatch(s); m != nil {
		s = "Summary:\n" + strings.TrimSpace(m[1])
	}
	s = blankRe.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// compactPrompt is the full summary-request user message:
// NO_TOOLS_PREAMBLE + BASE_COMPACT_PROMPT + NO_TOOLS_TRAILER (§7).
var compactPrompt = noToolsPreamble + baseCompactPrompt + noToolsTrailer

// noToolsPreamble == claude-code NO_TOOLS_PREAMBLE (prompt.ts:19-26).
const noToolsPreamble = `CRITICAL: Respond with TEXT ONLY. Do NOT call any tools.

- Do NOT use Read, Bash, Grep, Glob, Edit, Write, or ANY other tool.
- You already have all the context you need in the conversation above.
- Tool calls will be REJECTED and will waste your only turn — you will fail the task.
- Your entire response must be plain text: an <analysis> block followed by a <summary> block.

`

// noToolsTrailer == claude-code NO_TOOLS_TRAILER (prompt.ts:269-272).
const noToolsTrailer = `

REMINDER: Do NOT call any tools. Respond with plain text only — an <analysis> block followed by a <summary> block. Tool calls will be rejected and you will fail the task.`

// baseCompactPrompt == claude-code BASE_COMPACT_PROMPT (prompt.ts:61-143), verbatim
// (including the DETAILED_ANALYSIS_INSTRUCTION_BASE it interpolates and the source
// trailing spaces on the "All user messages:" and "...in your response. " lines).
const baseCompactPrompt = `你的任务是把到目前为止的对话压缩成一份**可继续作业**的详细摘要。这份摘要会取代原始对话继续参与后续推理，所以必须写全、写准——丢掉的状态不会自己回来。

先把梳理过程放进 <analysis> 标签，再把正式摘要放进 <summary> 标签。

分析时逐段核对，不要跳读：
- 【目标与约束】用户/任务给出的目标、授权范围、明确禁止的动作；
- 【已做与所见】真正执行过的动作与观察到的结果（命令、请求、响应关键片段），不是"我打算做"；
- 【已确认事实】有实测支撑的结论，逐条列出依据；
- 【待验证线索】怀疑但没证实的，必须与上一条分开，不能混；
- 【已封锁方向】判定走不通的路，以及为什么（哪种手段、什么现象）；
- 【资产与入口】host/端口/URL/端点/参数/凭据/账号，能复用的都留下；
- 【漏洞】已提交的漏洞（id、一句话、PoC 在哪）；
- 【错误与纠正】踩过的坑、失败原因、之后换了什么做法；
- 【用户特别交代】用户明确要求或纠正过的地方（最容易在压缩后丢）。

<summary> 里按下面固定小标题输出。没有内容的写"无"，**不要省略标题**：

## 任务目标与约束
## 已确认事实（observed，可直接依赖）
## 待验证线索（inferred，不可当结论）
## 已封锁的方向与原因
## 资产与入口（host/端口/URL/端点/参数/凭据）
## 已提交的漏洞（id + 一句话 + PoC 位置）
## 进行中的操作与下一步

写法要求：
- 只写对话里真实出现过的内容，**不补全、不推测、不美化**；
- 原文照抄：URL、命令、payload、错误信息、文件路径、返回状态码，不要改写或概括；
- 每个结论都要能追溯到一个具体观察；
- 用中文输出，专有名词（产品名、工具名、CVE、字段名）保留原文；
- 宁可条目多、句子短，也不要含糊的长段落。`
