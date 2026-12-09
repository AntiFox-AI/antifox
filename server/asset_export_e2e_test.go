package server

import (
	"archive/zip"
	"bytes"
	"maps"
	"strconv"
	"strings"
	"testing"
)

// 端到端：HTTP 导出 → 合法 xlsx（6 张表 + 表头）→ 不改动任何数据。
func TestExportAssetsHTTP(t *testing.T) {
	fixture := newSpacesHTTPFixture(t)
	fixture.h = fixture.s.Handler()
	space := fixture.space("asset export")
	// 造两类资产：一个根域名 + 一个子域名；使用独立 schema，避免启动真实任务。
	fixture.do("POST", "/api/assets", space.ID, map[string]any{
		"assets": []any{
			map[string]any{"type": "root_domain", "domain": "export-demo.test", "icp": "粤ICP备9号"},
			map[string]any{"type": "subdomain", "domain": "a.export-demo.test", "record_type": "A", "record_value": []string{"1.2.3.4"}},
		},
	}, 200, nil)
	var before map[string]int
	fixture.do("GET", "/api/assets/counts", space.ID, nil, 200, &before)

	rec := fixture.do("GET", "/api/assets/export", space.ID, nil, 200, nil)
	if rec.Code != 200 {
		t.Fatalf("export = %d (%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "spreadsheetml") {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, ".xlsx") {
		t.Fatalf("Content-Disposition = %q", cd)
	}

	raw := rec.Body.Bytes()
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(len(raw)) {
		t.Fatalf("Content-Length = %q, actual bytes = %d", cl, len(raw))
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("导出不是合法 zip: %v", err)
	}
	assertXLSXRelationships(t, zr)
	found := map[string]bool{}
	for _, f := range zr.File {
		found[f.Name] = true
	}
	sheets := 0
	for name := range found {
		if strings.HasPrefix(name, "xl/worksheets/sheet") {
			sheets++
		}
	}
	if sheets != len(assetSheetOrder) {
		t.Fatalf("工作表数 = %d, want %d", sheets, len(assetSheetOrder))
	}

	// 数据行里应能看到刚插入的域名
	saw := false
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, "xl/worksheets/sheet") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		_, _ = b.ReadFrom(rc)
		rc.Close()
		if strings.Contains(b.String(), "export-demo.test") {
			saw = true
		}
	}
	if !saw {
		t.Fatal("导出内容里找不到刚插入的资产")
	}

	// 只读：导出后资产数不变
	var after map[string]int
	fixture.do("GET", "/api/assets/counts", space.ID, nil, 200, &after)
	if !maps.Equal(before, after) {
		t.Fatalf("export changed asset counts: before=%v after=%v", before, after)
	}
}
