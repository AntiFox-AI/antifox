package server

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"antifox/agent"
	"antifox/db"
)

func TestMarkIntentsAssetsRequiresExplicitTestType(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-review-gate-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM activity WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_anchors WHERE node_id IN (SELECT n.id FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE e.space_id=$1)`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_edges WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})

	task, err := m.CreateTaskInSpace(sp.ID, "review gate", "review gate", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	as := m.pg.AssetsForSpace(sp.ID)
	assetID, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: fmt.Sprintf("https://review-gate-%d.example.test/", time.Now().UnixNano()), TaskID: mustTaskID(t, task.ID)})
	if err != nil {
		t.Fatal(err)
	}

	es := task.Store
	mkIntent := func(typ string) int64 {
		t.Helper()
		payload := map[string]any{"summary": "collect and test", "asset_ids": []int64{assetID}}
		if typ != "" {
			payload["intent_type"] = typ
		}
		id, err := es.AddNode(db.KindIntent, payload, 5, "open", "test", []int64{assetID})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	engine := NewEngine(m)
	collectionID := mkIntent("collection")
	legacyID := mkIntent("") // legacy/untyped must fail closed
	testID := mkIntent("test")

	engine.markIntentsAssets(task, collectionID, "done", agent.WriteCounts{})
	engine.markIntentsAssets(task, legacyID, "done", agent.WriteCounts{})
	assertReview := func(want bool) {
		t.Helper()
		assets, err := as.GetByIDs([]int64{assetID})
		if err != nil || len(assets) != 1 {
			t.Fatalf("GetByIDs: len=%d err=%v", len(assets), err)
		}
		asset := assets[0]
		got := asset.ReviewedAt != ""
		if got != want {
			t.Fatalf("reviewed_at present=%v want %v (asset=%+v)", got, want, asset)
		}
	}
	assertReview(false)

	// 仅明确的 test 类型可以在正常完成后写 clean。
	engine.markIntentsAssets(task, testID, "done", agent.WriteCounts{})
	assertReview(true)

	// 失败的 test 也不能因意图终态写 reviewed。
	// 为此使用另一个新资产，避免覆盖上面的验证。
	asset2, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: fmt.Sprintf("https://review-gate-fail-%d.example.test/", time.Now().UnixNano()), TaskID: mustTaskID(t, task.ID)})
	if err != nil {
		t.Fatal(err)
	}
	failID, err := es.AddNode(db.KindIntent, map[string]any{"summary": "failed test", "intent_type": "test"}, 5, "open", "test", []int64{asset2})
	if err != nil {
		t.Fatal(err)
	}
	engine.markIntentsAssets(task, failID, "blocked", agent.WriteCounts{})
	brows, err := as.GetByIDs([]int64{asset2})
	if err != nil || len(brows) != 1 {
		t.Fatalf("GetByIDs asset2: len=%d err=%v", len(brows), err)
	}
	if brows[0].ReviewedAt != "" {
		t.Fatalf("blocked test incorrectly marked reviewed: %+v", brows[0])
	}

	// 清理由此测试创建的任务/空间及图节点、资产。
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM activity WHERE exploration_id=$1`, task.ExpID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_anchors WHERE node_id IN (SELECT id FROM exploration_nodes WHERE exploration_id=$1)`, task.ExpID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_edges WHERE exploration_id=$1`, task.ExpID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_nodes WHERE exploration_id=$1`, task.ExpID)
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
}

func mustTaskID(t *testing.T, raw string) int64 {
	t.Helper()
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
