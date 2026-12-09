package agent

import (
	"testing"

	"antifox/db"
)

// 验证：意图类型判定——侦察类收紧到 8 步，利用类保持不限（绝不拖累漏洞挖掘）。
func TestIntentMaxTurns(t *testing.T) {
	mk := func(payload string) *db.Node {
		return &db.Node{Kind: "intent", Payload: []byte(payload)}
	}
	// 侦察类 → 8
	if got := intentMaxTurns(mk(`{"summary":"ICP 长尾根域子域枚举第7批"}`), 0); got != reconIntentMaxTurns {
		t.Errorf("侦察类应为 %d，实际 %d", reconIntentMaxTurns, got)
	}
	// 利用类 → 保持 0（不限）
	if got := intentMaxTurns(mk(`{"summary":"对上传接口做 RCE 利用与越权测试"}`), 0); got != 0 {
		t.Errorf("利用类应保持 0（不限），实际 %d", got)
	}
	// 混合（含利用词）→ 保守走不限
	if got := intentMaxTurns(mk(`{"summary":"子域枚举后尝试 SSRF 利用"}`), 0); got != 0 {
		t.Errorf("含利用关键词应保守不限，实际 %d", got)
	}
	// 无关意图 → 保持配置
	if got := intentMaxTurns(mk(`{"summary":"整理报告"}`), 0); got != 0 {
		t.Errorf("无关意图应保持配置值，实际 %d", got)
	}
	// 用户已配更小上限 → 尊重
	if got := intentMaxTurns(mk(`{"summary":"子域枚举"}`), 5); got != 5 {
		t.Errorf("应尊重更小的配置值 5，实际 %d", got)
	}
	// 否定词里的 "不爆破" / "无需利用" 不能解除侦察步数上限（实测 #2335 因此烧到 62 轮）
	if got := intentMaxTurns(mk(`{"summary":"分页枚举 P2 资产，只做快测定性、不深挖、不爆破"}`), 0); got != reconIntentMaxTurns {
		t.Errorf("含否定词「不爆破」的侦察任务应压到 %d，实际 %d", reconIntentMaxTurns, got)
	}
	// 英文词里的 "export"/"expired"/"expected" 不能误触发 "exp"
	if got := intentMaxTurns(mk(`{"summary":"域名枚举 export expired check"}`), 0); got != reconIntentMaxTurns {
		t.Errorf("export/expired 不应误触发 exp 利用词，期望 %d，实际 %d", reconIntentMaxTurns, got)
	}
	// 纯端口/服务扫描与清理类意图应受限
	if got := intentMaxTurns(mk(`{"summary":"端口/服务扫描 GCP 段未测 P3 IP"}`), 0); got != reconIntentMaxTurns {
		t.Errorf("端口/服务扫描应压到 %d，实际 %d", reconIntentMaxTurns, got)
	}
	// 中英文紧挨着真实利用词（如 "做XSS测试"）仍不限
	if got := intentMaxTurns(mk(`{"summary":"域名收集后做XSS测试"}`), 0); got != 0 {
		t.Errorf("中文紧挨 XSS 仍应保持 0，实际 %d", got)
	}
}
