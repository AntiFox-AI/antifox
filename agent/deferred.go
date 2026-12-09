package agent

import (
	"encoding/json"
	"strings"

	"antifox/engine/llm"
	actool "antifox/engine/tool"
)

// deferredSystem builds an agent's system-prompt segments and cache boundary from
// its DeferredInfo. When globally-available MCP tools are present, their names + a
// "prefer core tools" instruction render into a <available-deferred-tools> block
// placed as the LAST system-prompt segment, with DynamicBoundary set so the whole
// (session-fixed) system prompt — including the block — is cached (design doc
// §2.1 / C1). Skill-gated MCP names are NOT in this block; they surface when their
// skill loads. Returns a single plain segment + boundary 0 when there is no global
// block to add.
func deferredSystem(sysText string, def DeferredInfo) (system []string, boundary int) {
	return deferredSystemSplit(sysText, "", def)
}

// deferredSystemSplit is deferredSystem with an explicit volatile tail.
//
// 为什么必须把「易变内容」和「稳定规则」拆开：缓存是按前缀命中的。把每秒变化的时间戳、
// 每轮重建的全局态势 JSON、每条意图的具体文案拼进同一段 system 里，会让**整段前缀**
// 每次都不同——实测任务 #8 缓存命中率仅 11.8%、任务 #16 仅 4.3%，等于每轮都按原价重发
// 4~7 万 token。这里把稳定的规则/工具说明放前面（可缓存），易变的 dynamic 放后面，
// boundary 只覆盖稳定段，provider 才能在稳定段上打 cache 断点。
func deferredSystemSplit(static, dynamic string, def DeferredInfo) (system []string, boundary int) {
	block := actool.RenderDeferredToolsBlock(def.GlobalNames)
	// 稳定段：规则正文 + deferred 工具块（会话内固定）
	if s := strings.TrimSpace(static); s != "" {
		system = append(system, s)
	}
	if block != "" {
		system = append(system, block)
	}
	boundary = len(system) // 稳定段结束位置：此前的全部可缓存
	// 易变段：时间、态势、本次意图 —— 排在断点之后，不进缓存前缀
	if d := strings.TrimSpace(dynamic); d != "" {
		system = append(system, d)
	}
	return system, boundary
}

// seedUnlockFromHistory replays prior Skill() invocations in the conversation so
// their skill-gated MCPs are re-unlocked on a resumed session (design doc C2). The
// main agent builds a fresh session each turn; its in-memory unlock set would
// otherwise reset, leaving the model able to see a skill-revealed tool name yet
// unable to call it. No-op when unlockSkill is nil (no deferred tools).
func seedUnlockFromHistory(msgs []llm.Message, unlockSkill func(string)) {
	if unlockSkill == nil {
		return
	}
	for _, m := range msgs {
		for _, b := range m.ToolUses() {
			if b.Name != "Skill" {
				continue
			}
			var in struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(b.Input, &in) == nil && in.Name != "" {
				unlockSkill(in.Name)
			}
		}
	}
}
