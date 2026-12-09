package db

import (
	"encoding/json"
	"testing"
)

// 覆盖 R1/R2/R4 的数据层：失败记录能聚合、原语可检索、phase 计数读取实际存储字段。
func TestAttemptDigestPrimitiveAndPhase(t *testing.T) {
	d := openIsolatedTestDB(t)
	sp, err := d.CreateSpace("t-r1-r2-r4", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM attempts WHERE space_id=$1`, sp.ID)
		_, _ = d.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = d.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp.ID)
		_, _ = d.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	ss := d.ForSpace(sp.ID)
	task, err := ss.CreateTask("test", "test", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	es := ss.Exploration(task.ExplorationID)

	// R1: 同 host×technique 两次尝试应聚合为一行，保留次数与最近 outcome。
	if _, err := es.RecordAttempts([]Attempt{
		{Host: "api.example.com", Technique: "sqli_probe", Outcome: "failed", Note: "参数被参数化"},
		{Host: "api.example.com", Technique: "sqli_probe", Outcome: "negative", Note: "重放仍无注入"},
	}); err != nil {
		t.Fatal(err)
	}
	digest, err := es.AttemptDigest(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(digest) != 1 || digest[0].Times != 2 || digest[0].Outcome != "negative" {
		t.Fatalf("unexpected attempt digest: %+v", digest)
	}
	stats, err := es.AttemptStats()
	if err != nil || stats["failed"] != 1 || stats["negative"] != 1 {
		t.Fatalf("attempt stats=%v err=%v", stats, err)
	}

	// R2: fact 上 primitive_type/value/host 能被检索；非 primitive fact 不出现。
	payload := map[string]any{
		"summary":   "观察到部署 API 凭据",
		"primitive": map[string]any{"type": "credential", "value": "user:secret", "host": "api.example.com"},
	}
	nodeID, err := es.AddNode(KindFact, payload, 5, "confirmed", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := es.AddNode(KindFact, map[string]any{"summary": "普通观察"}, 5, "confirmed", "test", nil); err != nil {
		t.Fatal(err)
	}
	count, prims, err := es.PrimitiveCount(5)
	if err != nil || count != 1 || len(prims) != 1 || prims[0].NodeID != nodeID || prims[0].Type != "credential" {
		t.Fatalf("primitive count=%d rows=%+v err=%v", count, prims, err)
	}
	byType, err := es.ListPrimitives("credential", 10)
	if err != nil || len(byType) != 1 || byType[0].Host != "api.example.com" {
		t.Fatalf("filtered primitives=%+v err=%v", byType, err)
	}

	// R4: phase 聚合必须读 payload.phase。
	for _, phase := range []string{"recon", "recon", "attack", "verify"} {
		if _, err := es.AddIntent(map[string]any{"summary": "phase test", "phase": phase}, 5, nil, "test"); err != nil {
			t.Fatal(err)
		}
	}
	phases, err := es.IntentPhaseCounts()
	if err != nil || phases["recon"] != 2 || phases["attack"] != 1 || phases["verify"] != 1 {
		t.Fatalf("phase counts=%v err=%v", phases, err)
	}

	// schema keys remain JSON objects (guard accidental Go-only field tags).
	b, _ := json.Marshal(prims[0])
	if !json.Valid(b) {
		t.Fatalf("primitive row invalid JSON: %s", b)
	}
}
