package server

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"path"
	"strings"
	"testing"
	"unicode/utf8"

	"antifox/db"
)

// 导出的 xlsx 必须是合法的 zip，且包含 Excel 必需的四类部件。
func TestBuildXLSXProducesValidPackage(t *testing.T) {
	port := 443
	score := 80
	assets := []*db.Asset{
		{ID: 1, Type: "root_domain", Domain: "tencent.com", ICP: "粤ICP备0001号", Priority: "P1"},
		{ID: 2, Type: "service", URL: "https://a.tencent.com/", Domain: "a.tencent.com", Port: &port, Technologies: []string{"nginx", "vue"}, PriorityScore: &score},
		{ID: 3, Type: "endpoint", URL: "https://a.tencent.com/api", Method: "POST", Params: []map[string]any{{"name": "id", "location": "body"}}},
	}
	sheets := buildAssetExport(assets, map[int64]string{})

	data, err := buildXLSX(sheets)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("不是合法 zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	for _, want := range []string{"[Content_Types].xml", "_rels/.rels", "xl/workbook.xml", "xl/_rels/workbook.xml.rels", "xl/styles.xml", "xl/worksheets/sheet1.xml"} {
		if !names[want] {
			t.Fatalf("缺少部件 %s（现有 %v）", want, names)
		}
	}
	assertXLSXRelationships(t, zr)
	// 每类资产一张表：6 类 + 空表也保留（表头仍在，方便用户看到"这一类为空"）。
	if len(sheets) != len(assetSheetOrder) {
		t.Fatalf("sheets = %d, want %d", len(sheets), len(assetSheetOrder))
	}
	for _, sh := range sheets {
		if len(sh.Columns) == 0 {
			t.Fatalf("工作表 %s 没有列定义", sh.Name)
		}
	}
}

// assertXLSXRelationships 验证 OPC 关系部件的根元素、命名空间与目标。
// 仅检查 ZIP 或用宽松解析器读取，无法发现 <rels> 这样的非标准根元素；
// Microsoft Excel 会因此拒绝整个工作簿。
func assertXLSXRelationships(t *testing.T, zr *zip.Reader) {
	t.Helper()
	const relationshipNS = "http://schemas.openxmlformats.org/package/2006/relationships"
	parts := make(map[string]bool, len(zr.File))
	for _, f := range zr.File {
		parts[f.Name] = true
	}
	for _, f := range zr.File {
		if !strings.HasSuffix(f.Name, ".rels") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		var rels struct {
			XMLName xml.Name `xml:"http://schemas.openxmlformats.org/package/2006/relationships Relationships"`
			Items   []struct {
				ID         string `xml:"Id,attr"`
				Type       string `xml:"Type,attr"`
				Target     string `xml:"Target,attr"`
				TargetMode string `xml:"TargetMode,attr"`
			} `xml:"http://schemas.openxmlformats.org/package/2006/relationships Relationship"`
		}
		if err := xml.Unmarshal(data, &rels); err != nil {
			t.Errorf("%s: invalid OPC relationship part: %v", f.Name, err)
			continue
		}
		if rels.XMLName.Space != relationshipNS || len(rels.Items) == 0 {
			t.Errorf("%s: missing package relationships", f.Name)
		}
		// _rels/.rels 相对包根；xl/_rels/workbook.xml.rels 相对 xl/。
		base := path.Dir(path.Dir(f.Name))
		ids := make(map[string]bool, len(rels.Items))
		for _, rel := range rels.Items {
			if rel.ID == "" || ids[rel.ID] || rel.Type == "" || rel.Target == "" {
				t.Errorf("%s: incomplete or duplicate relationship %q", f.Name, rel.ID)
			}
			ids[rel.ID] = true
			if rel.TargetMode == "External" {
				continue
			}
			target := path.Join(base, rel.Target)
			if strings.HasPrefix(rel.Target, "/") {
				target = strings.TrimPrefix(rel.Target, "/")
			}
			if !parts[target] {
				t.Errorf("%s: relationship %s references missing part %s", f.Name, rel.ID, target)
			}
		}
	}
}

// 控制字符会让 Excel 报"文件损坏"，必须在写入前过滤。
func TestXMLGatewayStripsControlChars(t *testing.T) {
	s := sheetXML(xlsxSheet{
		Name:    "t",
		Columns: []xlsxColumn{{Header: "A", Width: 8}},
		Rows:    [][]any{{"bad\x00\x01\x0btext"}},
	})
	if strings.ContainsAny(s, "\x00\x01\x0b") {
		t.Fatal("控制字符没有被剔除")
	}
}

// 列名换算跨 26 进制（AA/AB 之后仍正确）。
func TestColName(t *testing.T) {
	cases := map[int]string{1: "A", 26: "Z", 27: "AA", 28: "AB", 52: "AZ", 53: "BA", 702: "ZZ", 703: "AAA"}
	for n, want := range cases {
		if got := colName(n); got != want {
			t.Errorf("colName(%d) = %s, want %s", n, got, want)
		}
	}
}

// 长中文标题会被 Excel 限制到 31 字符，且非法字符被替换。
func TestSheetNameSanitised(t *testing.T) {
	in := "企业/根域名: 腾讯集团 [全部] ?* 超出长度限制的补充说明文字"
	out := sheetName(in)
	if utf8.RuneCountInString(out) > 31 {
		t.Fatalf("工作表名过长: %d", utf8.RuneCountInString(out))
	}
	if strings.ContainsAny(out, `:\/?*[]`) {
		t.Fatalf("工作表名含非法字符: %s", out)
	}
}
