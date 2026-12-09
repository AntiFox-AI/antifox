package db

import (
	"encoding/json"
	"strings"
	"testing"
)

// RecordCard 是 list_research 的默认返回形态：必须短，但必须带上
// "缺什么/还差什么/下一步接哪"——这三样才是决定要不要接这条线索的依据。
func TestRecordCardKeepsActionableHints(t *testing.T) {
	r := ResearchRecord{
		Title:     "shopify 订单接口越权",
		Content:   "已确认 order_id 可枚举。这条正文很长" + strings.Repeat("填充", 200),
		BlockedBy: json.RawMessage(`["需要另一个租户的 session"]`),
		Remaining: json.RawMessage(`["补齐第二条租户证据"]`),
		NextSteps: json.RawMessage(`["用 tenantB 的 cookie 重放 GET /orders/{id}"]`),
	}
	card := RecordCard(r)

	if n := len([]rune(card)); n > 221 {
		t.Fatalf("短卡过长（%d 字）：%s", n, card)
	}
	for _, want := range []string{"缺:", "差:", "下一步:", "tenantB"} {
		if !strings.Contains(card, want) {
			t.Fatalf("短卡缺少可执行提示 %q：%s", want, card)
		}
	}
	// 正文不能被整段带出来。
	if strings.Count(card, "填充") > 30 {
		t.Fatalf("正文未被压缩：%d 字", len([]rune(card)))
	}
}

// 原语查询必须只读本空间：即使调用方把别的空间的 exploration id 传进来，
// 也不能读回别人的事实节点。
func TestPrimitivesRejectForeignExploration(t *testing.T) {
	d := openIsolatedTestDB(t)
	mk := func(name string) (int64, int64) {
		sp, err := d.CreateSpace(name, "", "")
		if err != nil {
			t.Fatal(err)
		}
		task, err := d.ForSpace(sp.ID).CreateTask(name, name, "goal", "", nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		return sp.ID, task.ExplorationID
	}
	spA, expA := mk("t-prim-a")
	spB, expB := mk("t-prim-b")
	t.Cleanup(func() {
		for _, sp := range []int64{spA, spB} {
			d.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp)
			d.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp)
			d.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp)
			d.Exec(`DELETE FROM spaces WHERE id=$1`, sp)
		}
	})

	// 在 A 空间写一条原语事实
	if _, err := d.ForSpace(spA).Exploration(expA).AddNode(KindFact, map[string]any{
		"summary":   "A 的凭据",
		"primitive": map[string]any{"type": "credential", "value": "a:b", "host": "a.example.com"},
	}, 5, "confirmed", "test", nil); err != nil {
		t.Fatal(err)
	}

	// B 空间句柄 + A 的 exploration id：必须读不到
	foreign := d.ForSpace(spB).Exploration(expA)
	n, list, err := foreign.PrimitiveCount(5)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || len(list) != 0 {
		t.Fatalf("跨空间原语泄露：count=%d list=%+v", n, list)
	}
	rows, err := foreign.ListPrimitives("", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("ListPrimitives 跨空间泄露：%+v", rows)
	}

	// 本空间仍能正常读到
	n, list, err = d.ForSpace(spA).Exploration(expA).PrimitiveCount(5)
	if err != nil || n != 1 || len(list) != 1 {
		t.Fatalf("本空间原语读取异常：count=%d list=%+v err=%v", n, list, err)
	}
	_ = expB
}

// 尝试记录里的 intent_id 必须属于本任务/本空间；外来的 id 要直接拒绝。
func TestRecordAttemptRejectsForeignIntent(t *testing.T) {
	d := openIsolatedTestDB(t)
	sp, err := d.CreateSpace("t-attempt-intent", "", "")
	if err != nil {
		t.Fatal(err)
	}
	task, err := d.ForSpace(sp.ID).CreateTask("ai", "ai", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	es := d.ForSpace(sp.ID).Exploration(task.ExplorationID)
	t.Cleanup(func() {
		d.Exec(`DELETE FROM attempts WHERE space_id=$1`, sp.ID)
		d.Exec(`DELETE FROM exploration_nodes WHERE exploration_id=$1`, task.ExplorationID)
		d.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp.ID)
		d.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp.ID)
		d.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})

	intentID, err := es.AddIntent(map[string]any{"summary": "真实意图"}, 5, nil, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := es.RecordAttempts([]Attempt{{
		IntentID: intentID, Host: "a.example.com", Technique: "port_scan", Outcome: "failed",
	}}); err != nil {
		t.Fatalf("合法 intent 被拒：%v", err)
	}

	if _, err := es.RecordAttempts([]Attempt{{
		IntentID: 999999999, Host: "a.example.com", Technique: "dir_fuzz", Outcome: "failed",
	}}); err == nil {
		t.Fatal("不存在的 intent_id 应被拒绝")
	}

	// 合法尝试仍能聚合出来
	rows, err := es.ListAttempts("", "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Technique != "port_scan" {
		t.Fatalf("attempts 明细异常：%+v", rows)
	}
}
