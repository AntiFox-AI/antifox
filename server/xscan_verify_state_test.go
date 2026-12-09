package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"antifox/db"
)

// 工具扫出来的漏洞默认必须是「AI 未验证」：
// 如果直接标成已确认，"扫到 4 条"就会被读成"确认 4 个漏洞"，交付时无法辩护。
func TestAutoRegisteredFindingsDefaultToAIUnverified(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xss-vstate-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM xss_candidates WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, "<html><body><code>"+r.URL.Query().Get("q")+"</code></body></html>")
	}))
	t.Cleanup(srv.Close)

	spaceDB := m.pg.ForSpace(sp.ID)
	as := spaceDB.AssetsForSpace(sp.ID)
	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{{
		URL: srv.URL + "/p?q=1", Param: "q", Position: "get_parameter",
		XSSType: "html", SuggestPayload: "<svg onload=alert(1)>",
	}}); err != nil {
		t.Fatal(err)
	}

	mgr := newXScanManager(&Server{m: m})
	if _, err := mgr.AutoRegister(sp.ID); err != nil {
		t.Fatal(err)
	}

	fs, err := spaceDB.ListFindings(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 {
		t.Fatalf("应有 1 条漏洞，实际 %d", len(fs))
	}
	if fs[0].VerifyState != db.VerifyStateAIUnverified {
		t.Fatalf("工具登记的漏洞默认应为 ai_unverified，实际 %q", fs[0].VerifyState)
	}

	// 状态机：未验证 → 确认 / 否证，且非法值必须被拒（否则看板会显示不认识的标签）
	if err := spaceDB.SetFindingVerifyState(fs[0].ID, db.VerifyStateAIConfirmed); err != nil {
		t.Fatal(err)
	}
	fs2, _ := spaceDB.ListFindings(50)
	if fs2[0].VerifyState != db.VerifyStateAIConfirmed {
		t.Fatalf("应为 ai_confirmed，实际 %q", fs2[0].VerifyState)
	}
	if err := spaceDB.SetFindingVerifyState(fs[0].ID, "maybe"); err == nil {
		t.Fatal("非法 verify_state 必须被拒")
	}

	// 统计要能反映三态，看板顶部计数依赖它
	if err := spaceDB.SetFindingVerifyState(fs[0].ID, db.VerifyStateAIRejected); err != nil {
		t.Fatal(err)
	}
	stats, err := spaceDB.VerifyStateStats()
	if err != nil {
		t.Fatal(err)
	}
	if stats[db.VerifyStateAIRejected] != 1 {
		t.Fatalf("统计应含 1 条 ai_rejected，实际 %+v", stats)
	}
}

// 智能体自己上报的漏洞不受影响：verify_state 应为空，走原有 enrichment 流程。
func TestAgentFindingsKeepEmptyVerifyState(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-agent-vstate-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	spaceDB := m.pg.ForSpace(sp.ID)
	if _, err := spaceDB.AddFinding(0, 0, "反射型 XSS", "high", "智能体上报", "e", "work#1", nil); err != nil {
		t.Fatal(err)
	}
	fs, _ := spaceDB.ListFindings(10)
	if len(fs) != 1 || fs[0].VerifyState != "" {
		t.Fatalf("智能体漏洞的 verify_state 应为空，实际 %+v", fs)
	}
}

// 「一键验证」必须覆盖"工具已登记成漏洞、但 AI 还没判"的候选。
//
// 只取 pending 会让这些候选永远停在「AI 未验证」：用户点了按钮，看板一点变化都没有，
// 这会被当成按钮坏了。这条测试就是守住这个范围。
func TestCandidatesNeedingAIVerificationIncludesToolRegistered(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xss-scope-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM xss_candidates WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	spaceDB := m.pg.ForSpace(sp.ID)
	as := spaceDB.AssetsForSpace(sp.ID)

	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{
		{URL: "https://a.test/?q=1", Param: "q", Position: "get_parameter", XSSType: "html"},
		{URL: "https://b.test/?q=1", Param: "q", Position: "get_parameter", XSSType: "html"},
		{URL: "https://c.test/?q=1", Param: "q", Position: "get_parameter", XSSType: "html"},
	}); err != nil {
		t.Fatal(err)
	}
	cands, _ := as.PendingXSSCandidates(10)
	if len(cands) != 3 {
		t.Fatalf("应有 3 条候选，实际 %d", len(cands))
	}

	// a: 工具登记且 AI 未验证 → 应被选中
	fidA, _ := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "tool", "e", "xscan-auto", nil)
	_ = spaceDB.SetFindingVerifyState(fidA, db.VerifyStateAIUnverified)
	_ = as.MarkXSSCandidate(cands[0].ID, db.XSSCandidateVerified, "工具判据", "e", fidA)

	// b: 工具登记且 AI 已确认 → 不该再被选中
	fidB, _ := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "tool", "e", "xscan-auto", nil)
	_ = spaceDB.SetFindingVerifyState(fidB, db.VerifyStateAIConfirmed)
	_ = as.MarkXSSCandidate(cands[1].ID, db.XSSCandidateVerified, "AI 确认", "e", fidB)

	// c: 保持 pending → 应被选中
	got, err := as.CandidatesNeedingAIVerification(50)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]bool{}
	for _, c := range got {
		ids[c.ID] = true
	}
	if !ids[cands[0].ID] {
		t.Fatal("工具登记但 AI 未验证的候选必须进入验证队列（否则永远停在「AI 未验证」）")
	}
	if ids[cands[1].ID] {
		t.Fatal("AI 已确认的候选不该重复验证")
	}
	if !ids[cands[2].ID] {
		t.Fatal("pending 候选必须进入验证队列")
	}
}

// 扫完自动验证的开关：默认开启，显式关闭后不得启动任何验证作业。
func TestAutoVerifySettingGate(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	srv := &Server{m: m}
	if !srv.xscanAutoVerifyEnabled() {
		t.Fatal("扫完自动验证默认应为开启")
	}
	prev, hadPrev, _ := m.pg.GetSetting(xscanAutoVerifyKey)
	t.Cleanup(func() {
		if hadPrev {
			_ = m.pg.SetSetting(xscanAutoVerifyKey, prev)
		} else {
			_ = m.pg.SetSetting(xscanAutoVerifyKey, "")
		}
	})

	if err := m.pg.SetSetting(xscanAutoVerifyKey, "false"); err != nil {
		t.Fatal(err)
	}
	if srv.xscanAutoVerifyEnabled() {
		t.Fatal("设为 false 后应判定为关闭")
	}
	if err := m.pg.SetSetting(xscanAutoVerifyKey, "true"); err != nil {
		t.Fatal(err)
	}
	if !srv.xscanAutoVerifyEnabled() {
		t.Fatal("设为 true 后应判定为开启")
	}
}

// 关闭自动验证时，扫描结束后不得留下运行中的验证作业；
// 同时不能因为"没有候选"而报错——大多数扫描本来就扫不出东西。
func TestAutoVerifySkipsWhenDisabledOrNoCandidates(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xss-autoverify-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM xss_candidates WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})

	mgr := newXScanManager(&Server{m: m})

	// 没有任何候选 → 直接返回，不产生作业
	mgr.autoVerifyAfterScan(sp.ID)
	if j := mgr.verifySnapshot(sp.ID); j.State == xscanVerifyRunning {
		t.Fatalf("没有候选时不该启动验证，实际 %+v", j)
	}

	// 有候选但开关关掉 → 也不启动
	prev, hadPrev, _ := m.pg.GetSetting(xscanAutoVerifyKey)
	t.Cleanup(func() {
		if hadPrev {
			_ = m.pg.SetSetting(xscanAutoVerifyKey, prev)
		} else {
			_ = m.pg.SetSetting(xscanAutoVerifyKey, "")
		}
	})
	if err := m.pg.SetSetting(xscanAutoVerifyKey, "false"); err != nil {
		t.Fatal(err)
	}
	as := m.pg.ForSpace(sp.ID).AssetsForSpace(sp.ID)
	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{{
		URL: "https://x.test/?q=1", Param: "q", Position: "get_parameter", XSSType: "html",
	}}); err != nil {
		t.Fatal(err)
	}
	mgr.autoVerifyAfterScan(sp.ID)
	if j := mgr.verifySnapshot(sp.ID); j.State == xscanVerifyRunning {
		t.Fatalf("开关关闭时不该启动验证，实际 %+v", j)
	}
}

// AI 判否的漏洞必须**不出现在发现列表**里：
// 列表代表"确认的 + 待判的"，否证混进去会被误读成还有一堆待处理漏洞。
func TestRejectedFindingsExcludedFromList(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xss-reject-list-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	spaceDB := m.pg.ForSpace(sp.ID)

	// 三条：确认 / 未验证 / 否证
	fidOK, err := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "确认", "e", "xscan-verify", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = spaceDB.SetFindingVerifyState(fidOK, db.VerifyStateAIConfirmed)
	fidPending, _ := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "待判", "e", "xscan-auto", nil)
	_ = spaceDB.SetFindingVerifyState(fidPending, db.VerifyStateAIUnverified)
	fidBad, _ := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "否证", "e", "xscan-verify", nil)
	_ = spaceDB.SetFindingVerifyState(fidBad, db.VerifyStateAIRejected)

	fs, err := spaceDB.ListFindings(50)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]bool{}
	for _, f := range fs {
		got[f.ID] = true
	}
	if !got[fidOK] {
		t.Fatal("AI 确认的漏洞必须出现在发现列表")
	}
	if !got[fidPending] {
		t.Fatal("AI 未验证的漏洞必须出现在发现列表（否则用户看不到待办）")
	}
	if got[fidBad] {
		t.Fatal("AI 判否的漏洞不该出现在发现列表")
	}
}

// 撤回时必须能删掉两类 worker 的记录：AI 裁决生成的 xscan-verify，
// 和工具判据自动登记的 xscan-auto。
//
// 只放行前者会让后者的删除静默失败（0 行、不报错），
// 表现就是"AI 判了否证，可疑项却还留在发现列表里"。
func TestDeleteStandaloneFindingCoversBothWorkers(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xss-del-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	spaceDB := m.pg.ForSpace(sp.ID)

	for _, worker := range []string{"xscan-verify", "xscan-auto"} {
		fid, err := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "w="+worker, "e", worker, nil)
		if err != nil {
			t.Fatal(err)
		}
		n, err := spaceDB.DeleteStandaloneFinding(fid)
		if err != nil {
			t.Fatalf("%s: 删除报错 %v", worker, err)
		}
		if n != 1 {
			t.Fatalf("%s: 应删除 1 行，实际 %d（守卫把这个 worker 挡住了）", worker, n)
		}
	}

	// 别的 worker（智能体上报）必须依然受保护，不能被这条路径删掉
	agentFid, _ := spaceDB.AddFinding(0, 0, "SQL 注入", "high", "agent", "e", "work#1", nil)
	if n, err := spaceDB.DeleteStandaloneFinding(agentFid); err != nil || n != 0 {
		t.Fatalf("智能体上报的漏洞不该被本路径删除: n=%d err=%v", n, err)
	}
}
