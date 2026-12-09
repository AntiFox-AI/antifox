package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"antifox/db"
	"antifox/engine/llm"
	actool "antifox/engine/tool"
)

func TestDeferredSystem_NoGlobal(t *testing.T) {
	// 无 global MCP 名 → 单段 system；boundary 覆盖该段（整段可缓存）。
	// 旧实现返回 0（不设缓存断点），等于放弃了本可命中的缓存，这里改为 1。
	sys, boundary := deferredSystem("SYS", DeferredInfo{})
	if len(sys) != 1 || sys[0] != "SYS" || boundary != 1 {
		t.Fatalf("expected [SYS],1 — got %v,%d", sys, boundary)
	}
}

func TestDeferredSystem_WithGlobal(t *testing.T) {
	def := DeferredInfo{
		Deferred:    []string{"mcp__browser__navigate", "mcp__browser__click"},
		GlobalNames: []string{"mcp__browser__navigate", "mcp__browser__click"},
	}
	sys, boundary := deferredSystem("SYS", def)
	if len(sys) != 2 || sys[0] != "SYS" {
		t.Fatalf("expected [SYS, block], got %v", sys)
	}
	if !strings.Contains(sys[1], "<available-deferred-tools>") ||
		!strings.Contains(sys[1], "mcp__browser__navigate") {
		t.Fatalf("block missing names:\n%s", sys[1])
	}
	if boundary != len(sys) {
		t.Fatalf("boundary=%d want %d (whole prompt cached)", boundary, len(sys))
	}
}

// 缓存前缀必须只覆盖稳定内容：易变的时间/态势/意图要落在 boundary 之后，
// 否则每轮前缀都变，缓存命中率会掉到个位数（实测 4.3%~11.8%）。
func TestDeferredSystemSplit_CacheBoundaryExcludesVolatile(t *testing.T) {
	def := DeferredInfo{Deferred: []string{"mcp__x__y"}, GlobalNames: []string{"mcp__x__y"}}
	static := "STABLE RULES"
	dynamic := "VOLATILE 2026-11-30T19:00:00 态势 JSON"

	sys, boundary := deferredSystemSplit(static, dynamic, def)
	if boundary != 2 || len(sys) != 3 {
		t.Fatalf("want 3 segments with boundary 2, got boundary=%d segs=%d (%v)", boundary, len(sys), sys)
	}
	if sys[0] != static {
		t.Fatalf("稳定段必须在最前，实际 sys[0]=%q", sys[0])
	}
	if !strings.Contains(sys[1], "<available-deferred-tools>") {
		t.Fatalf("deferred 块应在稳定段内，实际 sys[1]=%q", sys[1])
	}
	if sys[2] != dynamic {
		t.Fatalf("易变段应在断点之后，实际 sys[2]=%q", sys[2])
	}
	// 断点之前不得出现任何易变内容
	for i := 0; i < boundary; i++ {
		if strings.Contains(sys[i], "VOLATILE") {
			t.Fatalf("易变内容泄进缓存前缀（segment %d）", i)
		}
	}

	// 无 dynamic 时退化为「全部可缓存」
	sys2, b2 := deferredSystemSplit(static, "", def)
	if len(sys2) != 2 || b2 != 2 {
		t.Fatalf("无易变段时应全部缓存，got boundary=%d segs=%d", b2, len(sys2))
	}
	// 既无 dynamic 也无 deferred 块 → 单段、无断点（boundary 覆盖全部）
	sys3, b3 := deferredSystemSplit(static, "", DeferredInfo{})
	if len(sys3) != 1 || b3 != 1 {
		t.Fatalf("单段场景 boundary 应覆盖全部，got b=%d n=%d", b3, len(sys3))
	}
}

// worker/planner 的最终 system 必须满足：易变段在最后，且断点不含它。
func TestWorkerAndPlannerSystemSplitVolatileTail(t *testing.T) {
	intent := &db.Node{ID: 42, Kind: "intent", Payload: []byte(`{"summary":"IDEA"}`)}

	// worker：规则正文是稳定段，态势+意图是易变段
	w := workerSystem("", "/w")
	wdyn := renderWorkerGraphOverview(map[string]any{"findings": 1}) + renderIntentTask(intent)
	wsys, wb := deferredSystemSplit(w, wdyn, DeferredInfo{})
	if len(wsys) != 2 {
		t.Fatalf("worker: want 2 segments, got %d", len(wsys))
	}
	if strings.TrimSpace(wsys[0]) != strings.TrimSpace(w) {
		t.Fatal("worker: 稳定段必须是规则正文")
	}
	if !strings.Contains(wsys[1], "IDEA") {
		t.Fatal("worker: 意图必须落在易变段")
	}
	if wb != 1 {
		t.Fatalf("worker: boundary 应只覆盖稳定段，got %d", wb)
	}

	// planner：精确时间不得出现在稳定段
	p := plannerSystem("goal", "/w")
	psys, pb := deferredSystemSplit(p, "当前时间：2026-11-30 19:00:00 HKT", DeferredInfo{})
	if pb != 1 {
		t.Fatalf("planner: boundary 应只覆盖稳定段，got %d", pb)
	}
	if strings.Contains(psys[0], "19:00:00") {
		t.Fatal("planner: 精确时间不得进入缓存前缀")
	}
	if !strings.Contains(psys[1], "19:00:00") {
		t.Fatal("planner: 精确时间应出现在易变段")
	}
}

func TestDeferredSystem_GatedNotInBlock(t *testing.T) {
	// A skill-gated server's tools are deferred but NOT in the global block.
	def := DeferredInfo{
		Deferred:    []string{"mcp__browser__navigate", "mcp__secret__do"},
		GlobalNames: []string{"mcp__browser__navigate"}, // secret gated → excluded
	}
	sys, _ := deferredSystem("SYS", def)
	if strings.Contains(sys[1], "mcp__secret__do") {
		t.Fatalf("gated tool must not appear in global block:\n%s", sys[1])
	}
	if !strings.Contains(sys[1], "mcp__browser__navigate") {
		t.Fatal("global tool should appear in block")
	}
}

func TestSeedUnlockFromHistory(t *testing.T) {
	skillCall := func(name string) llm.ContentBlock {
		return llm.ContentBlock{Type: llm.BlockToolUse, Name: "Skill", Input: json.RawMessage(`{"name":"` + name + `"}`)}
	}
	msgs := []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{skillCall("browsing")}},
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockToolUse, Name: "Bash", Input: json.RawMessage(`{}`)}, // ignored
			skillCall("recon"),
		}},
	}
	var got []string
	seedUnlockFromHistory(msgs, func(name string) { got = append(got, name) })
	if strings.Join(got, ",") != "browsing,recon" {
		t.Fatalf("unlocked=%v want [browsing recon]", got)
	}
	seedUnlockFromHistory(msgs, nil) // nil → no-op, no panic
}

// TestUnlockGatingFlow mirrors what OnInvoke / seedUnlockFromHistory do: a gated
// tool starts locked and becomes callable only after its skill unlocks it.
func TestUnlockGatingFlow(t *testing.T) {
	serverTools := map[string][]string{"secret": {"mcp__secret__do"}}
	unlock := actool.NewUnlockSet("mcp__browser__navigate") // global only
	unlockSkill := func(name string) {
		if name == "unlock-secret" {
			unlock.Add(serverTools["secret"]...)
		}
	}
	if unlock.Has("mcp__secret__do") {
		t.Fatal("gated tool should start locked")
	}
	unlockSkill("unlock-secret")
	if !unlock.Has("mcp__secret__do") {
		t.Fatal("gated tool should be unlocked after skill load")
	}
}
