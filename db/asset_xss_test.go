package db

import (
	"fmt"
	"testing"
)

// xssTestDB 在独立 schema 里建库并补齐 XSS 扫描所需列。
//
// 复用 assetSpaceTestDB 的隔离方式（自建 schema、不碰生产数据），
// 但它只应用 db/schema.sql，缺 spaces_schema.sql 里的 priority_score / xss_* 列，
// 这里补上——只补本测试真正用到的，避免把整套迁移耦合进来。
func xssTestDB(t *testing.T) *DB {
	t.Helper()
	d := assetSpaceTestDB(t)
	if _, err := d.Exec(`
ALTER TABLE assets ADD COLUMN IF NOT EXISTS priority TEXT;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS priority_score INTEGER;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS reviewed_at TIMESTAMPTZ;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS review_result TEXT;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS xss_scanned_at TIMESTAMPTZ;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS xss_scan_result TEXT;
CREATE TABLE IF NOT EXISTS xss_candidates (
    id BIGSERIAL PRIMARY KEY,
    space_id BIGINT NOT NULL,
    url TEXT NOT NULL,
    param TEXT NOT NULL DEFAULT '',
    position TEXT NOT NULL DEFAULT '',
    xss_type TEXT NOT NULL DEFAULT '',
    payload TEXT NOT NULL DEFAULT '',
    suggest_payload TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    hidden BOOLEAN NOT NULL DEFAULT false,
    status TEXT NOT NULL DEFAULT 'pending',
    reason TEXT NOT NULL DEFAULT '',
    evidence TEXT NOT NULL DEFAULT '',
    finding_id BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    verified_at TIMESTAMPTZ,
    UNIQUE (space_id, url, param, position, xss_type)
);`); err != nil {
		t.Fatalf("补齐 XSS 相关列失败: %v", err)
	}
	return d
}

// XSS 扫描状态必须与 reviewed_at 正交。
//
// 这是本次设计的核心约束：xscan 只覆盖反射型 + 爬虫可达面，把"扫过"写成"测过"
// 会让规划者跳过本该手测的面（存储型/DOM 型/登录后注入点），覆盖度虚高且无法发现。
// 所以 MarkXSSScanned 只能写 xss_* 两列，绝不能碰 reviewed_at / review_result。
func TestMarkXSSScannedDoesNotTouchReviewState(t *testing.T) {
	d := xssTestDB(t)
	as := d.AssetsForSpace(1)

	// 两个 HTTP 资产，同一次扫描覆盖两个域名。
	ida, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://a.example.com/login"})
	if err != nil {
		t.Fatalf("Upsert a: %v", err)
	}
	idb, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://b.example.com/x"})
	if err != nil {
		t.Fatalf("Upsert b: %v", err)
	}

	// 先让模型把 a 标成"测过"（模拟历史状态）。
	if _, err := as.MarkAssetReviewed([]int64{ida}, "", "", "clean"); err != nil {
		t.Fatalf("MarkAssetReviewed: %v", err)
	}

	// 再跑 XSS 基线，两个域名都标上。
	if _, err := as.MarkXSSScanned([]string{"a.example.com", "b.example.com"}, XSSScanClean); err != nil {
		t.Fatalf("MarkXSSScanned: %v", err)
	}

	got, err := as.GetByIDs([]int64{ida, idb})
	if err != nil {
		t.Fatalf("GetByIDs: %v", err)
	}
	byURL := map[string]*Asset{}
	for _, a := range got {
		byURL[a.URL] = a
	}

	a := byURL["https://a.example.com/login"]
	if a == nil {
		t.Fatalf("a.example.com 资产未查到，got %d 条", len(got))
	}
	if a.XSSScannedAt == "" {
		t.Fatal("a 的 xss_scanned_at 未写入")
	}
	if a.XSSScanResult != XSSScanClean {
		t.Fatalf("a 的 xss_scan_result = %q, want %q", a.XSSScanResult, XSSScanClean)
	}
	// 关键断言：模型已测状态必须原样保留，不能被扫描覆盖。
	if a.ReviewedAt == "" {
		t.Fatal("MarkXSSScanned 把 reviewed_at 清掉了（两个维度必须正交）")
	}
	if a.ReviewResult != "clean" {
		t.Fatalf("MarkXSSScanned 覆盖了 review_result: %q", a.ReviewResult)
	}

	b := byURL["https://b.example.com/x"]
	if b == nil {
		t.Fatal("b.example.com 资产未查到")
	}
	if b.XSSScannedAt == "" {
		t.Fatal("b 的 xss_scanned_at 未写入")
	}
	// b 没被测过，reviewed_at 必须保持空 —— 证明扫描不会假装"已测"。
	if b.ReviewedAt != "" {
		t.Fatal("MarkXSSScanned 把未测资产标成了已测")
	}
}

// 队列只返回未扫域名，扫过的不再出现；失败重试开关要生效。
func TestUnscannedXSSDomains(t *testing.T) {
	d := xssTestDB(t)
	as := d.AssetsForSpace(1)

	for _, u := range []string{
		"https://q1.example.com/a",
		"https://q2.example.com/b",
		"https://q3.example.com/c",
	} {
		if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: u}); err != nil {
			t.Fatalf("Upsert %s: %v", u, err)
		}
	}
	// 非 http 资产不该进队列（没有网页可扫）。
	if _, err := as.UpsertSubdomain(UpsertSubdomainReq{Domain: "q4.example.com", RecordType: "A", RecordValue: []string{"192.0.2.9"}}); err != nil {
		t.Fatalf("UpsertSubdomain: %v", err)
	}

	got, err := as.UnscannedXSSDomains(0, false)
	if err != nil {
		t.Fatalf("UnscannedXSSDomains: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("未扫域名数 = %d (%v), want 3（非 http 资产不应入队）", len(got), got)
	}

	// 标掉两个，队列应只剩一个。
	if _, err := as.MarkXSSScanned([]string{"q1.example.com", "q2.example.com"}, XSSScanClean); err != nil {
		t.Fatalf("MarkXSSScanned: %v", err)
	}
	got, err = as.UnscannedXSSDomains(0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "q3.example.com" {
		t.Fatalf("剩余未扫 = %v, want [q3.example.com]", got)
	}

	// 标成 failed 的默认不重试，includeFailed 才回到队列。
	if _, err := as.MarkXSSScanned([]string{"q3.example.com"}, XSSScanFailed); err != nil {
		t.Fatal(err)
	}
	got, _ = as.UnscannedXSSDomains(0, false)
	if len(got) != 0 {
		t.Fatalf("failed 不应默认重试，got %v", got)
	}
	got, _ = as.UnscannedXSSDomains(0, true)
	if len(got) != 1 || got[0] != "q3.example.com" {
		t.Fatalf("includeFailed 应取回 q3，got %v", got)
	}

	// 非法结果值必须报错，不能静默写入脏状态。
	if _, err := as.MarkXSSScanned([]string{"q1.example.com"}, "bogus"); err == nil {
		t.Fatal("非法 xss_scan_result 应报错")
	}
}

// 两个状态维度必须能分开组合查询。
//
// 最有业务价值的组合是 reviewed=no + xss=yes：「扫过了但没人验证」——
// 这类资产最该派意图去验，而合成一个字段就永远查不出来。
func TestQueryDSLFilteredCombinesReviewAndXSS(t *testing.T) {
	d := xssTestDB(t)
	as := d.AssetsForSpace(1)

	mk := func(u string) int64 {
		id, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: u})
		if err != nil {
			t.Fatalf("Upsert %s: %v", u, err)
		}
		return id
	}
	// four 种组合各一个资产
	idNone := mk("https://none.example.com/")             // 没扫没测
	idScannedOnly := mk("https://scanned.example.com/")   // 扫了没测  ← 目标组合
	idReviewedOnly := mk("https://reviewed.example.com/") // 测了没扫
	idBoth := mk("https://both.example.com/")             // 扫了也测了

	if _, err := as.MarkXSSScanned([]string{"scanned.example.com", "both.example.com"}, XSSScanClean); err != nil {
		t.Fatal(err)
	}
	if _, err := as.MarkAssetReviewed([]int64{idReviewedOnly, idBoth}, "", "", "clean"); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		reviewed string
		xss      string
		want     int64
	}{
		{"扫过但未测（最关键）", "no", "yes", idScannedOnly},
		{"完全没碰过", "no", "no", idNone},
		{"测过但没扫", "yes", "no", idReviewedOnly},
		{"都做过", "yes", "yes", idBoth},
	}
	for _, c := range cases {
		got, err := as.QueryDSLFiltered("url=/", "", c.reviewed, c.xss, 50, 0)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(got) != 1 || got[0].ID != c.want {
			ids := make([]int64, 0, len(got))
			for _, a := range got {
				ids = append(ids, a.ID)
			}
			// 失败时把四个资产的真实状态打出来，便于定位是哪一步没落库
			allNow, _ := as.QueryDSLFiltered("url=/", "", "", "", 50, 0)
			state := ""
			for _, a := range allNow {
				state += fmt.Sprintf("\n  id=%d url=%s reviewed=%q xss=%q", a.ID, a.URL, a.ReviewedAt, a.XSSScannedAt)
			}
			t.Fatalf("%s: got %v, want [%d]\n实际状态:%s", c.name, ids, c.want, state)
		}
	}

	// 不传过滤时四个都在
	all, err := as.QueryDSLFiltered("url=/", "", "", "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("无过滤应返回 4 条，got %d", len(all))
	}
}

// 非标准端口 (:8080/:8443) 与无斜杠直跟 ?query 的 URL 必须取队列和回写一致，
// 否则这几条资产永远标不上 xss_scanned_at，每次 xscan_xss 都会重复扫它们。
func TestXSSNonStandardPortsAndQueryURLs(t *testing.T) {
	d := xssTestDB(t)
	as := d.AssetsForSpace(1)

	for _, u := range []string{
		"http://23.227.39.20:8080",
		"http://23.227.39.20:8880",
		"https://jamfpro.shopifycloud.com:8443",
		"https://q.example.com?a=1",
	} {
		if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: u}); err != nil {
			t.Fatalf("Upsert %s: %v", u, err)
		}
	}

	got, err := as.UnscannedXSSDomains(0, false)
	if err != nil {
		t.Fatalf("UnscannedXSSDomains: %v", err)
	}
	wantSet := map[string]bool{
		"23.227.39.20:8080":             true,
		"23.227.39.20:8880":             true,
		"jamfpro.shopifycloud.com:8443": true,
		"q.example.com":                 true,
	}
	if len(got) != len(wantSet) {
		t.Fatalf("UnscannedXSSDomains = %v, want %d 项", got, len(wantSet))
	}
	for _, h := range got {
		if !wantSet[h] {
			t.Fatalf("意外的队列项 %q (all=%v)", h, got)
		}
	}

	// 只标其中一个端口，另一个端口不能被误标，也不能残留
	n, err := as.MarkXSSScanned([]string{"23.227.39.20:8080"}, XSSScanClean)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("MarkXSSScanned 应恰好更新 1 行，got %d", n)
	}

	// 标掉其余三项，队列必须彻底清零
	n2, err := as.MarkXSSScanned([]string{"23.227.39.20:8880", "jamfpro.shopifycloud.com:8443", "q.example.com"}, XSSScanClean)
	if err != nil {
		t.Fatal(err)
	}
	if n2 != 3 {
		t.Fatalf("MarkXSSScanned 应更新 3 行，got %d", n2)
	}

	left, err := as.UnscannedXSSDomains(0, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("全部标完后队列应为空，got %v", left)
	}
}

// ForeignIDs 是跨空间污染的最后一道拦截：锚点里出现别的空间的资产，说明这条发现
// 不属于当前空间（实测：空间 6 用 psql 读到全库资产，把空间 3 的腾讯目标记成了自己的漏洞）。
func TestForeignIDs(t *testing.T) {
	// 用完整 schema 的隔离库：本测试要建真实 spaces（xssTestDB 只建资产相关表）
	d := openIsolatedTestDB(t)

	spA, err := d.CreateSpace("t-foreign-a", "", "")
	if err != nil {
		t.Fatalf("CreateSpace A: %v", err)
	}
	spB, err := d.CreateSpace("t-foreign-b", "", "")
	if err != nil {
		t.Fatalf("CreateSpace B: %v", err)
	}
	t.Cleanup(func() {
		for _, id := range []int64{spA.ID, spB.ID} {
			_, _ = d.Exec(`DELETE FROM assets WHERE space_id=$1`, id)
			_, _ = d.Exec(`DELETE FROM spaces WHERE id=$1`, id)
		}
	})

	asA, asB := d.ForSpace(spA.ID).AssetsForSpace(spA.ID), d.ForSpace(spB.ID).AssetsForSpace(spB.ID)
	mine, err := asA.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://mine.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := asB.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://other.example.com/"})
	if err != nil {
		t.Fatal(err)
	}

	// 只有本空间资产 → 不算越界
	got, err := asA.ForeignIDs([]int64{mine})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("本空间资产不应被判为外部，got %v", got)
	}

	// 混入别的空间资产 → 必须识别出来
	got, err = asA.ForeignIDs([]int64{mine, other})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != other {
		t.Fatalf("应识别出外部资产 %d，got %v", other, got)
	}

	// 空输入不报错
	if got, err := asA.ForeignIDs(nil); err != nil || len(got) != 0 {
		t.Fatalf("空输入应返回空，got %v err=%v", got, err)
	}
}

// 看板的进度必须以 host 为单位、且能区分四态，否则进度条与列计数都会失真。
//
// 实测场景：一个域名下有 20 条资产，若按资产行数当分母，扫完这个域名进度只涨 1/20，
// 用户看到"扫了 20 条资产但进度几乎没动"。
func TestXScanProgressCountsByHost(t *testing.T) {
	d := xssTestDB(t)
	as := d.AssetsForSpace(1)

	// 同一域名 3 条资产（都会被一次扫描覆盖）：只应算 1 个 host。
	for _, u := range []string{"https://multi.example.com/", "https://multi.example.com/a", "https://multi.example.com/b"} {
		if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: u}); err != nil {
			t.Fatalf("Upsert %s: %v", u, err)
		}
	}
	// 另外两个域名，分别扫成 clean / failed。
	if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://clean.example.com/"}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://dead.example.com/"}); err != nil {
		t.Fatal(err)
	}
	// 一个还没扫的域名。
	if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://pending.example.com/"}); err != nil {
		t.Fatal(err)
	}

	p0, err := as.XScanProgress()
	if err != nil {
		t.Fatalf("XScanProgress: %v", err)
	}
	if p0.TotalHosts != 4 || p0.UnscannedHosts != 4 || p0.ScannedHosts != 0 {
		t.Fatalf("初始进度不对: %+v（期望 4 个 host 全未扫）", p0)
	}

	if _, err := as.MarkXSSScanned([]string{"multi.example.com", "clean.example.com"}, XSSScanClean); err != nil {
		t.Fatalf("MarkXSSScanned clean: %v", err)
	}
	if _, err := as.MarkXSSScanned([]string{"dead.example.com"}, XSSScanFailed); err != nil {
		t.Fatalf("MarkXSSScanned failed: %v", err)
	}

	p, err := as.XScanProgress()
	if err != nil {
		t.Fatalf("XScanProgress: %v", err)
	}
	if p.TotalHosts != 4 || p.ScannedHosts != 3 || p.UnscannedHosts != 1 {
		t.Fatalf("扫完后计数不对: %+v（期望 4 总 / 3 已扫 / 1 未扫）", p)
	}
	if p.Clean != 2 || p.Failed != 1 || p.Found != 0 {
		t.Fatalf("三态分布不对: %+v（期望 clean=2 failed=1 found=0）", p)
	}

	// 看板列筛选：未扫列必须只返回待扫 host，且带资产条数（用户要能判断值不值得扫）。
	unscanned, err := as.XScanHosts("unscanned", 50)
	if err != nil {
		t.Fatalf("XScanHosts unscanned: %v", err)
	}
	if len(unscanned) != 1 || unscanned[0].Host != "pending.example.com" {
		t.Fatalf("未扫列内容不对: %+v", unscanned)
	}
	clean, err := as.XScanHosts("clean", 50)
	if err != nil {
		t.Fatalf("XScanHosts clean: %v", err)
	}
	if len(clean) != 2 {
		t.Fatalf("无候选列应为 2 个 host，实际 %+v", clean)
	}
	for _, h := range clean {
		if h.Host == "multi.example.com" && h.Assets != 3 {
			t.Fatalf("多资产域名条数应为 3，实际 %d", h.Assets)
		}
	}
	if _, err := as.XScanHosts("bogus", 10); err == nil {
		t.Fatal("非法 status 应报错")
	}
}

// 扫描器产出的候选 URL 带着它自己拼的查询串，和资产表里登记的干净 URL 不相等；
// 只做精确匹配会让"确认的漏洞"挂不到资产上（资产覆盖度统计不到它）。
func TestAssetIDsForURLFallsBackToHost(t *testing.T) {
	d := xssTestDB(t)
	as := d.AssetsForSpace(1)
	id, err := as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://anchor.example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	// 精确匹配
	if ids, err := as.AssetIDsForURL("https://anchor.example.com/"); err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("精确匹配失败: %v %v", ids, err)
	}
	// host 回退：带长查询串的候选 URL
	ids, err := as.AssetIDsForURL("https://anchor.example.com/payload/x.php?a=1&b=%3Csvg%3E&id=zz")
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("应按 host 回退锚定到资产 %d，实际 %v err=%v", id, ids, err)
	}
	// 不同 host 不能误锚定
	if ids, _ := as.AssetIDsForURL("https://other.example.com/x"); len(ids) != 0 {
		t.Fatalf("跨 host 不应锚定: %v", ids)
	}
}
