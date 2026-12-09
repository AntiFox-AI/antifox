package server

import (
	"testing"

	"antifox/db"
)

// 验证：脚本输出的 ##COVERAGE## 行能被正确解析成账本写入请求。
// 这条链路是 A 方案的地基——漏了它，覆盖率就永远算不出来。
func TestParseCoverageLine(t *testing.T) {
	out := "[root] example.com 合计 7 个 host\n" +
		`##COVERAGE## {"root":"example.com","layer":"passive","status":"done","sources_ok":3,"sources_fail":0,"host_count":7,"asset_count":0}` + "\n" +
		"汇总: 1 个根域\n"
	req, ok := parseCoverageLine(out, "recon_passive_subs")
	if !ok {
		t.Fatal("未解析出账本行")
	}
	if req.RootDomain != "example.com" || req.Layer != db.CoveragePassive {
		t.Fatalf("解析结果错误: %+v", req)
	}
	if req.SourcesOK != 3 || req.HostCount != 7 || req.Status != db.CoverageDone {
		t.Fatalf("字段错误: %+v", req)
	}
}

// 验证：工具名能回退推断层；无 COVERAGE 行时不误报。
func TestParseCoverageLineFallback(t *testing.T) {
	if req, ok := parseCoverageLine("##COVERAGE## {\"root\":\"a.com\",\"status\":\"partial\"}", "recon_dns"); !ok || req.Layer != db.CoverageDNS {
		t.Fatalf("工具名回退层失败: %+v ok=%v", req, ok)
	}
	if _, ok := parseCoverageLine("普通输出，没有账本行", "recon_dns"); ok {
		t.Fatal("无账本行却解析成功")
	}
}

// 验证：状态归一化——宣布 done 但源数不足必须降级为 partial，避免假达标。
func TestCoverageStatusNormalize(t *testing.T) {
	r := db.CoverageUpsertReq{RootDomain: "a.com", Layer: db.CoveragePassive, Status: db.CoverageDone, SourcesOK: 1}
	r.NormalizeStatus()
	if r.Status != db.CoveragePartial {
		t.Fatalf("1 个源就 done 应被降级为 partial，实际 %s", r.Status)
	}
	r2 := db.CoverageUpsertReq{RootDomain: "a.com", Layer: db.CoveragePassive, Status: db.CoverageDone, SourcesOK: 5, SourcesFail: 2}
	r2.NormalizeStatus()
	if r2.Status != db.CoveragePartial {
		t.Fatalf("有失败源时 done 应降级为 partial，实际 %s", r2.Status)
	}
	r3 := db.CoverageUpsertReq{RootDomain: "a.com", Layer: db.CoveragePassive, Status: db.CoverageDone, SourcesOK: 5}
	r3.NormalizeStatus()
	if r3.Status != db.CoverageDone {
		t.Fatalf("5 源 0 失败应保持 done，实际 %s", r3.Status)
	}
}

// 验证：recon_scope 输出的根域种子行能被解析（账本的分母）。
// 没有它，账本只有"跑过什么"、没有"应该跑多少"，覆盖率永远算不出来。
func TestParseCoverageSeed(t *testing.T) {
	text := "scope 已写入 recon/scope.json\n" +
		`##COVERAGE## {"roots":["tencent.com","qq.com"],"action":"seed"}` + "\n"
	roots, ok := parseCoverageSeed(text)
	if !ok || len(roots) != 2 {
		t.Fatalf("种子行解析失败: roots=%v ok=%v", roots, ok)
	}
	if roots[0] != "tencent.com" || roots[1] != "qq.com" {
		t.Fatalf("根域内容错误: %v", roots)
	}
	// 采集结果行不应被误判成种子
	if _, ok := parseCoverageSeed(`##COVERAGE## {"root_domain":"a.com","layer":"passive"}`); ok {
		t.Fatal("采集结果行被误判为种子行")
	}
}
