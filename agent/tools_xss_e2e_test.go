package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"antifox/db"
)

// 端到端：候选 → 验证 → 自动生成漏洞。
//
// 这是"扫描结果必须验证、有效漏洞展示到系统"的完整闭环：
//  1. 扫描把候选写进 xss_candidates（pending）；
//  2. xss_verify 重放验证；
//  3. 通过 → 候选变 verified 且**自动生成 finding**（进漏洞列表/报告）；
//  4. 不通过 → 候选变 rejected，绝不进漏洞列表。
func TestXSSVerifyCreatesFindingForRealVuln(t *testing.T) {
	d := testDB(t)
	// 用 t.Cleanup 而不是 defer：Cleanup 是 LIFO，先注册 Close、后注册删数据，
	// 执行时删数据在前、Close 在后；否则 defer Close 会先跑，删数据时报 database is closed。
	t.Cleanup(func() { _ = d.Close() })

	// 一个真的会原样回显参数的靶场
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><div>" + r.URL.Query().Get("q") + "</div></body></html>"))
	}))
	defer srv.Close()

	// 一个把尖括号转义的安全站
	safe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(r.URL.Query().Get("q"))
		_, _ = w.Write([]byte("<html><body><div>" + q + "</div></body></html>"))
	}))
	defer safe.Close()

	sp, err := d.CreateSpace("t-xss-verify", "", "")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	// 按外键依赖顺序清理。直接 DELETE spaces 会因 tasks/explorations/findings
	// 的外键失败（错误还被 defer 吞掉），结果每次跑测试都在库里留一个垃圾空间。
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM findings WHERE space_id=$1`,
			`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`,
			`DELETE FROM tasks WHERE space_id=$1`,
			`DELETE FROM explorations WHERE space_id=$1`,
			`DELETE FROM xss_candidates WHERE space_id=$1`,
			`DELETE FROM assets WHERE space_id=$1`,
			`DELETE FROM spaces WHERE id=$1`,
		} {
			if _, e := d.Exec(q, sp.ID); e != nil {
				t.Errorf("清理失败 %s: %v", q, e)
			}
		}
	})
	sd := d.ForSpace(sp.ID)
	as := sd.AssetsForSpace(sp.ID)

	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: srv.URL + "/search"}); err != nil {
		t.Fatalf("UpsertHTTPService: %v", err)
	}

	task, err := sd.CreateTask("t", "t", "goal", "", nil, 0)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	ts := NewToolSet(sd.Exploration(task.ExplorationID), "tester")
	ts.SetAssetStore(as, sd.Companies())
	ts.SetTaskID(task.ID)

	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{
		{URL: srv.URL + "/search?q=1", Param: "q", Position: "get_parameter", XSSType: "html", Payload: "q=<x>"},
		{URL: safe.URL + "/search?q=1", Param: "q", Position: "get_parameter", XSSType: "html", Payload: "q=<x>"},
	}); err != nil {
		t.Fatalf("InsertXSSCandidates: %v", err)
	}

	res, err := ts.verifyXSSTool().Call(context.Background(), json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("verify tool: %v", err)
	}
	out := res.Content[0].Text
	if !strings.Contains(out, `"verified":1`) {
		t.Fatalf("应恰好验证通过 1 条，实际输出：%s", out)
	}

	// 通过的那条必须是 verified 且带 finding id
	cands, err := as.PendingXSSCandidates(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 0 {
		t.Fatalf("验证后不应再有 pending 候选，got %d", len(cands))
	}

	stats, err := as.XSSCandidateStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats[db.XSSCandidateVerified] != 1 || stats[db.XSSCandidateRejected] != 1 {
		t.Fatalf("候选状态统计 = %v, want verified:1 rejected:1", stats)
	}

	// 漏洞必须真的进系统（能在 findings 里查到），否则"展示到系统中"就是空话
	findings, err := sd.Exploration(task.ExplorationID).ListByKind(db.KindFinding, 10)
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if len(findings) != 1 {
		t.Fatalf("应生成 1 条漏洞，got %d", len(findings))
	}
	if !strings.Contains(string(findings[0].Payload), "反射型 XSS") {
		t.Fatalf("漏洞类型不对: %s", string(findings[0].Payload))
	}
	// 复现过程必须带上真实 payload，否则报告里没法复现
	if !strings.Contains(string(findings[0].Payload), xssCanary) {
		t.Fatalf("漏洞证据缺少 canary payload: %s", string(findings[0].Payload))
	}
}

// 扫描已从模型手里剥离，但**扫描结果必须让模型看得见**：planner 据此判断"哪些入口还没验"、
// worker 据此挑候选。这个只读工具是两者之间唯一的桥——它不能扫、不能验、不能写库。
func TestXSSCandidatesToolIsReadOnlyListing(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { _ = d.Close() })

	sp, err := d.CreateSpace("t-xss-cands", "", "")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM findings WHERE space_id=$1`,
			`DELETE FROM tasks WHERE space_id=$1`,
			`DELETE FROM explorations WHERE space_id=$1`,
			`DELETE FROM xss_candidates WHERE space_id=$1`,
			`DELETE FROM assets WHERE space_id=$1`,
			`DELETE FROM spaces WHERE id=$1`,
		} {
			_, _ = d.Exec(q, sp.ID)
		}
	})
	sd := d.ForSpace(sp.ID)
	as := sd.AssetsForSpace(sp.ID)
	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{
		// 带一长串探测参数的 URL：工具输出必须裁掉查询串，否则几十个参数会白烧上下文。
		{URL: "https://a.example.test/p?x=1&y=2&z=3", Param: "x", Position: "get_parameter", XSSType: "html", SuggestPayload: "<svg onload=alert(1)>"},
		{URL: "https://b.example.test/q?k=v", Param: "k", Position: "post_parameter", XSSType: "html"},
	}); err != nil {
		t.Fatalf("InsertXSSCandidates: %v", err)
	}

	ts := NewToolSet(nil, "tester")
	ts.SetAssetStore(as, sd.Companies())
	tool := ts.xssCandidatesTool()
	if !tool.IsReadOnly(json.RawMessage(`{}`)) {
		t.Fatal("xss_candidates 必须是只读工具（它绝不能写库）")
	}
	res, err := tool.Call(context.Background(), json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	out := res.Content[0].Text
	if !strings.Contains(out, `"count":2`) {
		t.Fatalf("应列出 2 条候选，实际: %s", out)
	}
	if !strings.Contains(out, "https://a.example.test/p") || strings.Contains(out, "x=1&y=2") {
		t.Fatalf("URL 应裁成 scheme://host/path，实际: %s", out)
	}
	if !strings.Contains(out, `"status":"pending"`) {
		t.Fatalf("应带候选状态供模型判断该不该验: %s", out)
	}
}
