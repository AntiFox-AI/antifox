package agent

import (
	"context"
	"encoding/json"
	"testing"

	"antifox/db"
)

func testExploration(t *testing.T, name string) (*db.DB, int64) {
	t.Helper()
	d := testDB(t)
	t.Cleanup(func() { _ = d.Close() })
	sp, err := d.CreateSpace("t-agent-"+name, "", "")
	if err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	expID, err := d.ForSpace(sp.ID).CreateExploration(name, "test")
	if err != nil {
		_ = d.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`DELETE FROM attempts WHERE space_id=$1`, []any{sp.ID}},
			{`DELETE FROM exploration_nodes WHERE exploration_id=$1`, []any{expID}},
			{`DELETE FROM tasks WHERE space_id=$1`, []any{sp.ID}},
			{`DELETE FROM explorations WHERE id=$1`, []any{expID}},
			{`DELETE FROM spaces WHERE id=$1`, []any{sp.ID}},
		} {
			if _, e := d.Exec(q.sql, q.args...); e != nil {
				t.Errorf("test cleanup %q: %v", q.sql, e)
			}
		}
	})
	return d.ForSpace(sp.ID), expID
}

func TestRecordAttemptToolWritesStructuredAttempt(t *testing.T) {
	d, expID := testExploration(t, "attempt")
	ts := NewToolSet(d.Exploration(expID), "test-worker")

	in := json.RawMessage(`{"host":"api.example.com","technique":"sqli_probe","target":"GET /search?q=1","outcome":"negative","note":"q 被 HTML 实体转义","evidence":"GET /search?q=1 -> &lt;script&gt;","intent_id":0}`)
	res, err := ts.recordAttempt().Call(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("record_attempt error: %v", res.Content)
	}
	rows, err := d.Exploration(expID).ListAttempts("api.example.com", "sqli_probe", "negative", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Target != "GET /search?q=1" || rows[0].Note != "q 被 HTML 实体转义" {
		t.Fatalf("attempt not stored correctly: %+v", rows)
	}
}

// 传了不属于本任务的 intent_id 时：引用被丢弃，但失败记录必须仍然落库。
// （失败账本的价值是"别再重复烧同一条线"，不能因为可选字段写错就丢数据。）
func TestRecordAttemptKeepsRecordWithBadIntentID(t *testing.T) {
	d, expID := testExploration(t, "badintent")
	ts := NewToolSet(d.Exploration(expID), "test-worker")

	in := json.RawMessage(`{"host":"b.example.com","technique":"dir_fuzz","outcome":"failed","intent_id":987654321}`)
	res, err := ts.recordAttempt().Call(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("坏 intent_id 不应让记录失败：%v", res.Content)
	}
	rows, err := d.Exploration(expID).ListAttempts("b.example.com", "", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Technique != "dir_fuzz" {
		t.Fatalf("记录未落库：%+v", rows)
	}
	if rows[0].IntentID != 0 {
		t.Fatalf("非法 intent_id 应被清空，got %d", rows[0].IntentID)
	}
}

func TestRecordFactStoresPrimitive(t *testing.T) {
	d, expID := testExploration(t, "primitive")
	ts := NewToolSet(d.Exploration(expID), "test-worker")
	ts.SetTaskID(0)

	in := json.RawMessage(`{"summary":"发现公开部署凭据","detail":"只读 deploy 用户","confidence":"observed","primitive_type":"credential","primitive_host":"api.example.com","intent_id":0}`)
	res, err := ts.recordFact().Call(context.Background(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("record_fact error: %v", res.Content)
	}
	rows, err := d.Exploration(expID).ListPrimitives("credential", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Host != "api.example.com" || rows[0].Fact != "发现公开部署凭据" {
		t.Fatalf("primitive not retrievable: %+v", rows)
	}
}

func TestAddIntentPhaseValidation(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { _ = d.Close() })
	sp, err := d.CreateSpace("t-phase", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = d.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp.ID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp.ID)
		_, _ = d.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	sd := d.ForSpace(sp.ID)
	task, err := sd.CreateTask("phase", "phase", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ts := NewToolSet(sd.Exploration(task.ExplorationID), "planner")

	for _, ph := range []string{"recon", "attack", "verify", "bypass", "consolidate"} {
		raw, _ := json.Marshal(map[string]any{"summary": "phase " + ph, "phase": ph})
		res, err := ts.addIntent().Call(context.Background(), raw, nil)
		if err != nil || res.IsError {
			t.Fatalf("phase %s rejected: err=%v result=%+v", ph, err, res)
		}
	}
	bad, _ := json.Marshal(map[string]any{"summary": "bad phase", "phase": "magic"})
	res, err := ts.addIntent().Call(context.Background(), bad, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Fatal("非法 phase 应被拒绝")
	}

	counts, err := sd.Exploration(task.ExplorationID).IntentPhaseCounts()
	if err != nil {
		t.Fatal(err)
	}
	for _, ph := range []string{"recon", "attack", "verify", "bypass", "consolidate"} {
		if counts[ph] != 1 {
			t.Fatalf("phase %s count=%d want 1; all=%v", ph, counts[ph], counts)
		}
	}
}

func TestClassifyEvidence(t *testing.T) {
	cases := []struct {
		evidence string
		repro    string
		want     string
	}{
		{"仅写‘疑似可利用’", "", db.EvidenceTextOnly},
		{"GET /x?id=1 HTTP/1.1\nHTTP/1.1 200 OK", "", db.EvidenceMachineVerified},
		{"", `{"steps":[{"request":"GET / HTTP/1.1","response":"HTTP/1.1 200 OK"}]}`, db.EvidenceMachineVerified},
		{"", `{"steps":[{"request":"curl -s https://x","response":"看起来有问题"}]}`, db.EvidenceTextOnly},
		// 回归：只有请求没有响应状态行 → 不可机器复核（旧实现会误判 verified）
		{"GET /admin HTTP/1.1", "", db.EvidenceTextOnly},
		{"我试了 GET /admin，返回 403", "", db.EvidenceTextOnly},
		// 回归：只有响应没有请求 → 同样不算
		{"HTTP/1.1 200 OK\n\n<script>alert(1)</script>", "", db.EvidenceTextOnly},
		// 回归：repro 里请求有了但 response 写的是叙述 → 不能算 verified
		{"", `{"steps":[{"request":"GET /a HTTP/1.1","response":"页面返回了输入"}]}`, db.EvidenceTextOnly},
	}
	for _, c := range cases {
		if got := classifyEvidence(c.evidence, json.RawMessage(c.repro)); got != c.want {
			t.Errorf("classifyEvidence(%q,%q)=%q want %q", c.evidence, c.repro, got, c.want)
		}
	}
}
