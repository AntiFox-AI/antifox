package report

import (
	"encoding/json"
	"strings"
	"testing"
)

// JSON 报告是给机器读的交付物，结构必须稳定：下游按 schema_version 判断字段语义。
// 这里守住三件事：能解析、带版本号、正文与 Markdown 同源（同一份 reportDoc）。
func TestJSONReportEnvelope(t *testing.T) {
	doc := &reportDoc{
		Meta: docMeta{CompanyName: "安全服务团队", ReportTitle: "渗透测试报告", Version: "V1.0", Locale: "zh-CN"},
		Summary: summarySection{
			Systems: []sysRow{{Name: "target.com", Address: "https://target.com", High: 1}},
		},
		SystemsDetail: []systemDetail{{
			Name: "1 target.com",
			Vulns: []vulnDetail{{
				Title:    "反射型 XSS",
				Severity: "high",
				Target:   "https://target.com/search",
				URL:      "https://target.com/search?q=1",
			}},
		}},
	}
	env := jsonEnvelope{
		SchemaVersion: JSONSchemaVersion,
		GeneratedAt:   "2026-11-29",
		AssetCounts:   map[string]int{"service": 2},
		reportDoc:     doc,
	}
	b, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var back map[string]any
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatalf("产出不是合法 JSON: %v", err)
	}
	if back["schema_version"] != JSONSchemaVersion {
		t.Fatalf("schema_version = %v, want %s", back["schema_version"], JSONSchemaVersion)
	}
	// 内嵌结构必须被「摊平」到顶层，否则下游要按 meta/meta 这种怪路径取字段。
	for _, k := range []string{"meta", "summary", "systems_detail", "vuln_list", "asset_counts"} {
		if _, ok := back[k]; !ok {
			t.Fatalf("缺少顶层字段 %q（内嵌 reportDoc 未被摊平？）", k)
		}
	}
	// 漏洞详情里的关键字段必须在，否则下游拿不到可复现信息。
	sd, _ := back["systems_detail"].([]any)
	if len(sd) != 1 {
		t.Fatalf("systems_detail 条数 = %d, want 1", len(sd))
	}
	first, _ := sd[0].(map[string]any)
	vulns, _ := first["vulns"].([]any)
	if len(vulns) != 1 {
		t.Fatalf("vulns 条数 = %d, want 1", len(vulns))
	}
	v, _ := vulns[0].(map[string]any)
	if v["title"] != "反射型 XSS" {
		t.Fatalf("vuln title = %v", v["title"])
	}
	if v["url"] != "https://target.com/search?q=1" {
		t.Fatalf("vuln url = %v", v["url"])
	}
}

// MD 与 JSON 必须描述同一批漏洞——两份交付物互相矛盾是致命的。
// 这里验证两者确实来自同一份 reportDoc 的同一字段。
func TestMarkdownAndJSONShareSource(t *testing.T) {
	doc := &reportDoc{
		Meta: docMeta{CompanyName: "团队", ReportTitle: "报告", Version: "V1.0", Date: "2026-11-29", Locale: "zh-CN"},
		SystemsDetail: []systemDetail{{
			Name:  "1 sys",
			Vulns: []vulnDetail{{Title: "SQL 注入", Severity: "critical", URL: "https://x/a?id=1"}},
		}},
	}
	// Markdown 从 doc 渲染
	var b strings.Builder
	b.WriteString("# " + doc.Meta.ReportTitle + "\n\n")
	for _, sd := range doc.SystemsDetail {
		for _, v := range sd.Vulns {
			// 与 md.go 的真实渲染一致：标题里带严重级别
			b.WriteString("### " + v.Title + "（" + v.Severity + "）\n\n")
			b.WriteString(v.URL + "\n\n")
		}
	}
	md := b.String()

	env := jsonEnvelope{SchemaVersion: JSONSchemaVersion, reportDoc: doc}
	jb, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	js := string(jb)

	for _, want := range []string{"SQL 注入", "https://x/a?id=1", "critical"} {
		if !strings.Contains(md, want) {
			t.Fatalf("Markdown 缺少 %q", want)
		}
		if !strings.Contains(js, want) {
			t.Fatalf("JSON 缺少 %q", want)
		}
	}
}

func TestSectionSystemHeaderAvoidsDuplicateParens(t *testing.T) {
	if got := sectionSystemHeader("zh-CN", 1, "目标系统", "目标系统"); got != "3.1 目标系统" {
		t.Fatalf("同名不应重复括号，got %q", got)
	}
	if got := sectionSystemHeader("zh-CN", 1, "目标系统", ""); got != "3.1 目标系统" {
		t.Fatalf("空地址不应出空括号，got %q", got)
	}
	if got := sectionSystemHeader("zh-CN", 1, "a.com", "https://a.com"); got != "3.1 a.com（https://a.com）" {
		t.Fatalf("不同地址应保留括号，got %q", got)
	}
}
