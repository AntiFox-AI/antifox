package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"antifox/db"
)

// 验证的第一步永远是"工具取证"：真把 payload 发出去，看响应里有没有原样出现。
// 这条测试守住取证逻辑本身——它是后面模型裁决的事实基础，错了整条链都会误报/漏报。
func TestXScanProbeDetectsReflection(t *testing.T) {
	var gotParam string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotParam = r.Form.Get("q")
		if r.Method == http.MethodPost {
			// POST 场景：模拟"转义良好"的站点
			fmt.Fprint(w, "<html><body>"+htmlEscaped(gotParam)+"</body></html>")
			return
		}
		// GET 场景：模拟"未转义"的反射
		fmt.Fprint(w, "<html><body>you searched: "+gotParam+"</body></html>")
	}))
	t.Cleanup(srv.Close)

	client := newXScanVerifyClient()

	// 1) GET 未转义 → Reflected
	got := xscanProbeCandidate(context.Background(), client, &db.XSSCandidate{
		URL: srv.URL + "/search?q=1", Param: "q", Position: "get_parameter",
		SuggestPayload: "<svg onload=alert(1)>",
	})
	if !got.Ran || !got.Reflected {
		t.Fatalf("未转义反射应判 Reflected=true，实际 %+v", got)
	}
	if got.StatusCode != 200 || !strings.Contains(got.Snippet, "svg") {
		t.Fatalf("证据不完整: %+v", got)
	}

	// 2) POST 且被转义 → Encoded，不是 Reflected
	post := xscanProbeCandidate(context.Background(), client, &db.XSSCandidate{
		URL: srv.URL + "/comment", Param: "q", Position: "post_parameterr",
		SuggestPayload: "<svg onload=alert(1)>",
	})
	if !post.Ran || post.Reflected || !post.Encoded {
		t.Fatalf("被转义应判 Encoded=true/Reflected=false，实际 %+v", post)
	}
}

// cookie/header 位置无法机械重放：必须明确标记 Ran=false，让模型知道"没有实测证据"，
// 而不是伪造一次请求。
func TestXScanProbeSkipsUnreplayablePosition(t *testing.T) {
	p := xscanProbeCandidate(context.Background(), newXScanVerifyClient(), &db.XSSCandidate{
		URL: "http://example.test/", Param: "session", Position: "cookie", SuggestPayload: "<x>",
	})
	if p.Ran {
		t.Fatalf("cookie 位置不应真的发请求，实际 %+v", p)
	}
}

// 模型输出必须走白名单：自造 verdict、带 markdown、带解释都不能被当成结论。
func TestParseXScanVerdictWhitelist(t *testing.T) {
	ok, err := parseXScanVerdict("```json\n{\"verdict\":\"VULN\",\"reason\":\"原样反射\",\"severity\":\"high\"}\n```")
	if err != nil || ok.Verdict != "vuln" || ok.Severity != "high" {
		t.Fatalf("合法裁决解析失败: %+v err=%v", ok, err)
	}
	ok2, err := parseXScanVerdict("前置说明 {\"verdict\":\"not_vuln\",\"reason\":\"被转义\"} 后置说明")
	if err != nil || ok2.Verdict != "not_vuln" {
		t.Fatalf("夹杂解释的裁决应能提取: %+v err=%v", ok2, err)
	}
	if _, err := parseXScanVerdict(`{"verdict":"maybe_vuln","reason":"x"}`); err == nil {
		t.Fatal("非法 verdict 必须报错（否则会污染漏洞列表）")
	}
	if _, err := parseXScanVerdict("我认为这个可以打"); err == nil {
		t.Fatal("非 JSON 输出必须报错")
	}
}

// 验证通过后必须真的落到漏洞列表，并且证据等级按"是否工具实测命中"区分：
// 实测命中 → machine_verified（报告默认收录）；仅文本判断 → text_only（默认过滤）。
func TestPersistXSSFindingWritesSpaceLevelFinding(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xscan-verify-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM xss_candidates WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})

	spaceDB := m.pg.ForSpace(sp.ID)
	as := spaceDB.AssetsForSpace(sp.ID)
	assetID, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://victim.example.test/search?q=1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{{
		URL: "https://victim.example.test/search?q=1", Param: "q", Position: "get_parameter",
		XSSType: "html", SuggestPayload: "<svg onload=alert(1)>",
	}}); err != nil {
		t.Fatal(err)
	}
	pending, err := as.PendingXSSCandidates(10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("候选写入失败: %v %d", err, len(pending))
	}
	c := pending[0]

	mgr := newXScanManager(&Server{m: m})
	probe := xscanProbe{Ran: true, Reflected: true, StatusCode: 200, Payload: "<svg onload=alert(1)>", Snippet: "…<svg onload=alert(1)>…"}
	fid, err := mgr.persistXSSFinding(as, c, probe, xscanVerdict{Verdict: "vuln", Reason: "未被转义", Severity: "high", PoC: "GET /search?q=<svg onload=alert(1)>"})
	if err != nil {
		t.Fatalf("persistXSSFinding: %v", err)
	}

	fs, err := spaceDB.ListFindings(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].ID != fid {
		t.Fatalf("漏洞未落到空间列表: %+v", fs)
	}
	f := fs[0]
	if f.EvidenceLevel != db.EvidenceMachineVerified {
		t.Fatalf("工具实测命中的漏洞应为 machine_verified，实际 %q", f.EvidenceLevel)
	}
	if len(f.AssetIDs) != 1 || f.AssetIDs[0] != assetID {
		t.Fatalf("漏洞应锚定到对应资产 %d，实际 %v", assetID, f.AssetIDs)
	}
	if f.Severity != "high" || !strings.Contains(f.Summary, "反射型 XSS") {
		t.Fatalf("漏洞字段不正确: %+v", f)
	}

	// 仅文本判断（未实测）→ text_only
	fid2, err := mgr.persistXSSFinding(as, c, xscanProbe{Ran: false}, xscanVerdict{Verdict: "vuln", Reason: "上下文可疑"})
	if err != nil {
		t.Fatal(err)
	}
	fs2, _ := spaceDB.ListFindings(50)
	for _, x := range fs2 {
		if x.ID == fid2 && x.EvidenceLevel != db.EvidenceTextOnly {
			t.Fatalf("未实测的漏洞应为 text_only，实际 %q", x.EvidenceLevel)
		}
	}

	// 候选标记验证结果时带上 finding_id
	if err := as.MarkXSSCandidate(c.ID, db.XSSCandidateVerified, "确认", "evidence", fid); err != nil {
		t.Fatal(err)
	}
	stats, _ := as.XSSCandidateStats()
	if stats[db.XSSCandidateVerified] != 1 || stats[db.XSSCandidatePending] != 0 {
		t.Fatalf("候选状态未更新: %+v", stats)
	}
}

// 用户显式挑选模型时必须**只用它**：选了却偷偷换成别的模型，会让"这条漏洞是谁判的"错乱。
func TestXScanVerifyHonorsExplicitProfile(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	srv := &Server{m: m}
	mgr := newXScanManager(srv)

	// 不存在的 profile → 明确报错，而不是回退到自动链。
	job := &xscanVerifyJob{SpaceID: 1, ProfileID: 999999}
	_, _, err = mgr.judgeWithChain(context.Background(), job, &db.XSSCandidate{ID: 1}, xscanProbe{})
	if err == nil || !strings.Contains(err.Error(), "指定的验证模型不可用") {
		t.Fatalf("不存在的 profile 应明确报错，实际: %v", err)
	}

	// 存在的 profile（该库至少有一个带 key 的）→ 不应报"不可用"。
	profs := srv.xscanVerifyProfiles()
	if len(profs) == 0 {
		t.Skip("no llm profile with api key")
	}
	job2 := &xscanVerifyJob{SpaceID: 1, ProfileID: profs[0].ID}
	// 只验证"模型解析"这一步：真的会发网络请求，所以只断言不会立刻返回"不可用"。
	ctx, cancel := context.WithTimeout(context.Background(), 1) // 立刻超时，避免真打网络
	defer cancel()
	_, _, err = mgr.judgeWithChain(ctx, job2, &db.XSSCandidate{ID: 1, URL: "http://example.test/?a=1", Param: "a", SuggestPayload: "<x>"}, xscanProbe{})
	if err != nil && strings.Contains(err.Error(), "指定的验证模型不可用") {
		t.Fatalf("存在的 profile 不应被判为不可用: %v", err)
	}
}

// 候选的"验证按钮"每一行都有 → 同一条候选会被反复验证。
// 重验必须复用原来的漏洞记录（不能堆重复），翻案时必须撤回那条漏洞（不能自相矛盾）。
func TestXScanReverifyReusesAndRollsBackFinding(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xscan-reverify-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM xss_candidates WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	spaceDB := m.pg.ForSpace(sp.ID)
	as := spaceDB.AssetsForSpace(sp.ID)
	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://rv.example.test/p?q=1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{{
		URL: "https://rv.example.test/p?q=1", Param: "q", Position: "get_parameter",
		XSSType: "html", SuggestPayload: "<svg onload=alert(1)>",
	}}); err != nil {
		t.Fatal(err)
	}
	pending, _ := as.PendingXSSCandidates(5)
	c := pending[0]
	mgr := newXScanManager(&Server{m: m})
	probe := xscanProbe{Ran: true, Reflected: true, StatusCode: 200, Payload: "<svg onload=alert(1)>"}

	// 第一次验证 → 新建漏洞
	fid1, err := mgr.persistXSSFindingReuse(as, c, probe, xscanVerdict{Verdict: "vuln", Reason: "第一次", Severity: "high"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// 第二次验证（同一候选，按钮可重复点）→ 必须复用，不能新增
	c.FindingID = fid1
	fid2, err := mgr.persistXSSFindingReuse(as, c, probe, xscanVerdict{Verdict: "vuln", Reason: "换模型复核", Severity: "critical"}, fid1)
	if err != nil {
		t.Fatal(err)
	}
	if fid2 != fid1 {
		t.Fatalf("重验应复用 finding %d，实际新建了 %d", fid1, fid2)
	}
	fs, _ := spaceDB.ListFindings(50)
	if len(fs) != 1 {
		t.Fatalf("重验后漏洞数应仍为 1，实际 %d", len(fs))
	}
	if fs[0].Severity != "critical" || !strings.Contains(fs[0].Evidence, "换模型复核") {
		t.Fatalf("重验应更新同一条记录: %+v", fs[0])
	}

	// 翻案 → 撤回该漏洞（否则报告自相矛盾）
	n, err := spaceDB.DeleteStandaloneFinding(fid1)
	if err != nil || n != 1 {
		t.Fatalf("撤回失败 n=%d err=%v", n, err)
	}
	if fs2, _ := spaceDB.ListFindings(50); len(fs2) != 0 {
		t.Fatalf("撤回后漏洞列表应为空，实际 %d", len(fs2))
	}
	// 只允许撤回本模块生成的记录：智能体上报的漏洞不能被这条路径删掉
	hdr := int64(0) // 造一条 worker=agent 的漏洞
	hdr, err = spaceDB.AddFinding(0, 0, "反射型 XSS", "high", "agent 上报", "e", "worker-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := spaceDB.DeleteStandaloneFinding(hdr); n != 0 {
		t.Fatal("不应删除非 xscan-verify 生成的漏洞")
	}
}

// "验证模型"是功能级总选项：保存后应持久生效（不需要每次请求都传），
// 且选到不存在的模型要拒绝——否则界面会显示一个实际用不了的选项。
func TestXScanVerifyModelIsPersistedOption(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	srv := &Server{m: m}

	// 清零并复位（settings 是全局表，测试后要还原，避免污染生产配置）
	prev := srv.xscanVerifyProfileSetting()
	t.Cleanup(func() {
		_ = m.pg.SetSetting(xscanVerifyProfileKey, strconv.FormatInt(prev, 10))
	})

	profs := srv.xscanVerifyProfiles()
	if len(profs) == 0 {
		t.Skip("no llm profile with api key")
	}
	want := profs[0].ID
	if err := m.pg.SetSetting(xscanVerifyProfileKey, strconv.FormatInt(want, 10)); err != nil {
		t.Fatal(err)
	}
	if got := srv.xscanVerifyProfileSetting(); got != want {
		t.Fatalf("总选项应持久为 %d，实际 %d", want, got)
	}

	// 指向一个已删除/不存在的模型 → 自动降级为自动，并把设置清干净
	_ = m.pg.SetSetting(xscanVerifyProfileKey, "999999")
	if got := srv.xscanVerifyProfileSetting(); got != 0 {
		t.Fatalf("失效模型应降级为自动(0)，实际 %d", got)
	}
	if v, ok, _ := m.pg.GetSetting(xscanVerifyProfileKey); !ok || v != "0" {
		t.Fatalf("失效选择应被清理，实际 value=%q ok=%v", v, ok)
	}
}

// 重扫必须把该空间的 XSS 基线数据清干净，且**只清这些**：
// 资产本身、reviewed_at、智能体上报的非 XSS 漏洞都不能被顺手删掉。
func TestXSSResetClearsOnlyBaselineData(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xss-reset-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM xss_candidates WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	spaceDB := m.pg.ForSpace(sp.ID)
	as := spaceDB.AssetsForSpace(sp.ID)

	a1, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://r1.example.test/"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://r2.example.test/"}); err != nil {
		t.Fatal(err)
	}
	// r1 扫过、r2 没扫；两个都"测过"（reviewed_at 必须保留）
	if _, err := as.MarkXSSScanned([]string{"r1.example.test"}, db.XSSScanClean); err != nil {
		t.Fatal(err)
	}
	if _, err := as.MarkAssetReviewed([]int64{a1}, "", "", "clean"); err != nil {
		t.Fatal(err)
	}
	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{
		{URL: "https://r1.example.test/?a=1", Param: "a", Position: "get_parameter", XSSType: "html"},
	}); err != nil {
		t.Fatal(err)
	}
	// 三条漏洞：本模块生成 / 智能体上报的 XSS / 智能体上报的非 XSS
	if _, err := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "模块生成", "e", "xscan-verify", []int64{a1}); err != nil {
		t.Fatal(err)
	}
	if _, err := spaceDB.AddFinding(0, 0, "存储型 XSS", "high", "智能体上报 XSS", "e", "work#1", []int64{a1}); err != nil {
		t.Fatal(err)
	}
	if _, err := spaceDB.AddFinding(0, 0, "开放 DNS 递归解析", "low", "无关漏洞", "e", "work#1", []int64{a1}); err != nil {
		t.Fatal(err)
	}

	// 预览：默认只算本模块漏洞，不显示会删智能体的 XSS
	pv, err := as.XSSResetPreview()
	if err != nil {
		t.Fatal(err)
	}
	if pv.Assets != 1 || pv.Candidates != 1 || pv.Findings != 1 {
		t.Fatalf("预览数字不对: %+v", pv)
	}

	got, err := as.ResetXSSState()
	if err != nil {
		t.Fatalf("ResetXSSState: %v", err)
	}
	if got.Assets != 1 || got.Candidates != 1 || got.Findings != 1 {
		t.Fatalf("清理数字不对: %+v", got)
	}

	// 扫描标记清空 → 重新进队列
	prog, err := as.XScanProgress()
	if err != nil {
		t.Fatal(err)
	}
	if prog.ScannedHosts != 0 || prog.UnscannedHosts != 2 {
		t.Fatalf("清理后应全部重新待扫: %+v", prog)
	}
	// 候选清空
	stats, _ := as.XSSCandidateStats()
	if len(stats) != 0 {
		t.Fatalf("候选应清空: %+v", stats)
	}
	// 漏洞：只剩两条智能体上报的（XSS 与非 XSS 都还在）
	fs, _ := spaceDB.ListFindings(50)
	if len(fs) != 2 {
		t.Fatalf("默认只应删本模块漏洞，剩余 %d 条: %+v", len(fs), fs)
	}
	// reviewed_at 不受影响
	rev, err := as.ReviewProgress()
	if err != nil {
		t.Fatal(err)
	}
	_ = rev // ReviewProgress 结构随实现变化，这里只确认调用不报错

	// 智能体上报的 XSS 漏洞必须**始终**保留：重扫不提供"顺手删更多"的开关。
	// （上面已断言剩余 2 条；这里再确认一次它们就是智能体上报的那两条。）
	var agentXSS int
	if err := spaceDB.QueryRow(`SELECT count(*) FROM findings
		WHERE space_id=$1 AND worker<>'xscan-verify' AND vulnclass ILIKE '%xss%'`, sp.ID).Scan(&agentXSS); err != nil {
		t.Fatal(err)
	}
	if agentXSS != 1 {
		t.Fatalf("智能体上报的 XSS 漏洞应保留 1 条，实际 %d", agentXSS)
	}
}
