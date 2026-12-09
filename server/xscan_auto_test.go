package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"antifox/db"
)

// 自动登记：把工具命中的候选直接写成看板上的漏洞，全程不调用任何大模型。
//
// 这条测试守住"结果必须真的进看板"这件事：判 vuln 要落库、判否证要把候选标 rejected、
// 判不了的必须留在 pending（否则模型/人工就再也看不到它了）。
func TestAutoRegisterWritesFindingsAndKeepsInconclusive(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xscan-auto-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM xss_candidates WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})

	// 三个目标：
	//   /echo   → 原样回显在 HTML 正文（→ 应登记漏洞）
	//   /safe   → 转义输出（→ 应否证）
	//   /js     → 回显进 <script> 字符串（→ 判不了，留 pending）
	var echoSrv *httptest.Server
	echoSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		switch r.URL.Path {
		case "/js":
			fmt.Fprintf(w, `<html><body><script>var a = %q;</script></body></html>`, q)
		case "/safe":
			fmt.Fprint(w, "<html><body>"+htmlEscaped(q)+"</body></html>")
		default:
			fmt.Fprint(w, "<html><body><code>"+q+"</code></body></html>")
		}
	}))
	t.Cleanup(echoSrv.Close)

	spaceDB := m.pg.ForSpace(sp.ID)
	as := spaceDB.AssetsForSpace(sp.ID)
	p := "<svg onload=alert(1)>"
	cands := []db.XSSCandidate{
		{URL: echoSrv.URL + "/echo?q=1", Param: "q", Position: "get_parameter", XSSType: "html", SuggestPayload: p},
		{URL: echoSrv.URL + "/safe?q=1", Param: "q", Position: "get_parameter", XSSType: "html", SuggestPayload: p},
		{URL: echoSrv.URL + "/js?q=1", Param: "q", Position: "get_parameter", XSSType: "html", SuggestPayload: p},
	}
	if _, err := as.InsertXSSCandidates(cands); err != nil {
		t.Fatal(err)
	}

	mgr := newXScanManager(&Server{m: m})
	res, err := mgr.AutoRegister(sp.ID)
	if err != nil {
		t.Fatalf("AutoRegister: %v", err)
	}
	if res.Total != 3 || res.Registered != 1 || res.Rejected != 1 || res.Inconclusive != 1 {
		t.Fatalf("统计不对: %+v", res)
	}

	// 1) 漏洞必须出现在空间的漏洞列表里，来源标成 xscan-auto，证据等级 machine_verified
	fs, err := spaceDB.ListFindings(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 {
		t.Fatalf("应登记 1 条漏洞，实际 %d: %+v", len(fs), fs)
	}
	if fs[0].Worker != "xscan-auto" {
		t.Fatalf("来源应为 xscan-auto（便于和模型裁决区分），实际 %q", fs[0].Worker)
	}
	if fs[0].EvidenceLevel != db.EvidenceMachineVerified {
		t.Fatalf("工具实测命中应为 machine_verified，实际 %q", fs[0].EvidenceLevel)
	}

	// 2) 候选状态：verified / rejected / 仍 pending
	byStatus, err := as.XSSCandidateStats()
	if err != nil {
		t.Fatal(err)
	}
	if byStatus["verified"] != 1 || byStatus["rejected"] != 1 || byStatus["pending"] != 1 {
		t.Fatalf("候选状态不对: %+v", byStatus)
	}

	// 3) 再跑一次：不能重复堆漏洞（复扫复用同一条）
	if _, err := mgr.AutoRegister(sp.ID); err != nil {
		t.Fatal(err)
	}
	fs2, _ := spaceDB.ListFindings(50)
	if len(fs2) != 1 {
		t.Fatalf("重复登记产生了重复漏洞: %d 条", len(fs2))
	}
}

// 重扫必须连自动登记产生的漏洞一起清掉，否则重扫后看板还留着旧结果。
func TestXSSResetClearsAutoRegisteredFindings(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xss-auto-reset-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	spaceDB := m.pg.ForSpace(sp.ID)
	as := spaceDB.AssetsForSpace(sp.ID)

	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{{
		URL: "https://a.example.test/?q=1", Param: "q", Position: "get_parameter", XSSType: "html",
	}}); err != nil {
		t.Fatal(err)
	}
	// 手动写一条 auto 来源的漏洞 + 一条智能体上报的漏洞
	if _, err := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "auto", "e", "xscan-auto", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", "agent", "e", "work#1", nil); err != nil {
		t.Fatal(err)
	}
	got, err := as.ResetXSSState()
	if err != nil {
		t.Fatal(err)
	}
	if got.Findings != 1 {
		t.Fatalf("应清掉 1 条本功能漏洞，实际 %+v", got)
	}
	fs, _ := spaceDB.ListFindings(50)
	if len(fs) != 1 || fs[0].Worker != "work#1" {
		t.Fatalf("智能体漏洞必须保留: %+v", fs)
	}
}

// 目标响应常是 GBK 或含二进制字节：非法 UTF-8 直接写 PG 会被拒，
// 以前错误被静默忽略，表现是"漏洞建了、候选还 pending"，重跑还会再建一条重复漏洞。
func TestSanitizeUTF8ForEvidence(t *testing.T) {
	bad := "命中片段：\xff\xfe<svg onload=alert(1)>\x80"
	got := sanitizeUTF8(bad)
	if !utf8.ValidString(got) {
		t.Fatalf("清洗后仍非法: %q", got)
	}
	if !strings.Contains(got, "<svg onload=alert(1)>") {
		t.Fatalf("清洗不能吃掉证据正文: %q", got)
	}
	if sanitizeUTF8("正常中文 payload") != "正常中文 payload" {
		t.Fatal("合法 UTF-8 必须原样返回")
	}
}

// 增量登记：扫描途中就要把命中变成漏洞，不能等整个扫描收尾。
// 这里直接验证 AutoRegister 可被反复调用且幂等（增量逻辑依赖这一点）。
func TestAutoRegisterIsIdempotentForIncrementalUse(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { m.Close() })

	sp, err := m.pg.CreateSpace("t-xss-incr-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM xss_candidates WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		fmt.Fprint(w, "<html><body><code>"+r.URL.Query().Get("q")+"</code></body></html>")
	}))
	t.Cleanup(srv.Close)

	spaceDB := m.pg.ForSpace(sp.ID)
	as := spaceDB.AssetsForSpace(sp.ID)
	mgr := newXScanManager(&Server{m: m})

	p := "<svg onload=alert(1)>"
	// 模拟"第一批扫出 1 条"→ 增量登记
	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{{
		URL: srv.URL + "/a?q=1", Param: "q", Position: "get_parameter", XSSType: "html", SuggestPayload: p,
	}}); err != nil {
		t.Fatal(err)
	}
	r1, err := mgr.AutoRegister(sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Registered != 1 {
		t.Fatalf("增量登记应登记 1 条，实际 %+v", r1)
	}

	// 模拟"第二批又扫出 1 条"→ 再登一次，只应处理新的那条
	if _, err := as.InsertXSSCandidates([]db.XSSCandidate{{
		URL: srv.URL + "/b?q=1", Param: "q", Position: "get_parameter", XSSType: "html", SuggestPayload: p,
	}}); err != nil {
		t.Fatal(err)
	}
	r2, err := mgr.AutoRegister(sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Registered != 1 {
		t.Fatalf("第二次只应登记新增的 1 条，实际 %+v", r2)
	}

	fs, _ := spaceDB.ListFindings(50)
	if len(fs) != 2 {
		t.Fatalf("两次增量登记应产生 2 条漏洞（不重不漏），实际 %d", len(fs))
	}

	// 收尾登记再跑一次：不该再产生任何漏洞
	r3, err := mgr.AutoRegister(sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r3.Registered != 0 {
		t.Fatalf("收尾重复登记产生了重复漏洞: %+v", r3)
	}
	fs2, _ := spaceDB.ListFindings(50)
	if len(fs2) != 2 {
		t.Fatalf("漏洞数应保持 2，实际 %d", len(fs2))
	}
}
