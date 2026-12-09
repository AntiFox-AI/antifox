package compaction

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"antifox/engine/llm"
)

// 验证1：旧白名单里没有的查询工具（list_assets 等），现在能被 MicroCompact 清理。
func TestMicroCompactCoversReconTools(t *testing.T) {
	for _, name := range []string{"list_assets", "list_facts", "node_detail", "recon_passive_subs", "recon_dns", "recon_fofa"} {
		if !compactableTools[name] {
			t.Errorf("%s 应可压缩（信息收集主要靠这些工具，不覆盖会撑爆上下文）", name)
		}
	}
	// 写入确认类绝不能加：清掉会让模型忘记已写过 → 重复落库
	for _, name := range []string{"insert_assets", "record_fact", "report_finding", "save_research"} {
		if compactableTools[name] {
			t.Errorf("%s 不该可压缩（写入确认，清掉会导致重复写）", name)
		}
	}
}

// 验证2：AutoCompact 永久不可用时，emergencyCompact 必须兜住上下文。
func TestEmergencyCompactsWhenSummarizerTripped(t *testing.T) {
	c := New(Config{ContextWindow: 200000}, func(context.Context, []llm.Message) (string, error) {
		return "", context.Canceled // 模拟摘要始终失败
	}, )
	var msgs []llm.Message
	for i := 0; i < 40; i++ {
		id := strings.Repeat("x", 8) + string(rune('a'+i%26))
		msgs = append(msgs, llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockToolUse, ID: id, Name: "list_assets", Input: json.RawMessage(`{"dsl":"x"}`)},
		}})
		msgs = append(msgs, llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{
			{Type: llm.BlockToolResult, ToolUseID: id, Content: []llm.ContentBlock{llm.TextBlock(strings.Repeat("y", 40000))}},
		}})
	}
	out := c.Pre(context.Background(), msgs, 1_500_000) // 远超阈值
	cleared := 0
	for _, m := range out {
		for _, b := range m.Content {
			for _, cb := range b.Content {
				if cb.Text == emergencyClearedMarker || cb.Text == microClearedMessage {
					cleared++
				}
			}
		}
	}
	if cleared == 0 {
		t.Fatal("AutoCompact 不可用时 emergencyCompact 未生效：上下文仍会无限膨胀")
	}
	t.Logf("已清理 %d 条工具结果正文", cleared)
}
