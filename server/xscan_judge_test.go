package server

import (
	"encoding/json"
	"testing"
)

// 纯工具判定必须能区分"真的会执行"和"看着像但不会执行"。
// 这些用例就是按浏览器解析规则构造的：注释/RAWTEXT/script/属性值内都不会执行标签。
func TestJudgeProbeContexts(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		payload string
		ct      string
		csp     string
		want    string
	}{
		{
			name: "HTML 文本节点：标签被解析 → 可注入",
			body: `<code>select * from admins where id = <svg onload=alert(1)>//</code>`,
			ct:   "text/html; charset=UTF-8", want: judgeVuln,
		},
		{
			name: "无引号属性值：空白逃逸 → 可注入",
			body: `<div title=<svg onload=alert(1)>>x</div>`,
			ct:   "text/html", want: judgeVuln,
		},
		{
			name: "textarea 内：标签不解析 → 判不了",
			body: `<textarea><svg onload=alert(1)></textarea>`,
			ct:   "text/html", want: judgeInconclusive,
		},
		{
			name: "script 内：需 JS 逃逸 → 判不了",
			body: `<script>var a = "<svg onload=alert(1)>";</script>`,
			ct:   "text/html", want: judgeInconclusive,
		},
		{
			name: "带引号属性值内：需闭合引号 → 判不了",
			body: `<input type="text" value="<svg onload=alert(1)>">`,
			ct:   "text/html", want: judgeInconclusive,
		},
		{
			name: "注释内：不执行 → 否证",
			body: `<!-- <svg onload=alert(1)> -->`,
			ct:   "text/html", want: judgeNotVuln,
		},
		{
			name: "JSON 响应：标签不解析 → 判不了",
			body: `{"msg":"<svg onload=alert(1)>"}`,
			ct:   "application/json", want: judgeInconclusive,
		},
		{
			name: "CSP 禁内联：判不了（需看能否绕过）",
			body: `<body><svg onload=alert(1)></body>`,
			ct:   "text/html", csp: "script-src 'self'; object-src 'none'", want: judgeInconclusive,
		},
		{
			name: "CSP 允许 unsafe-inline：照样可注入",
			body: `<body><svg onload=alert(1)></body>`,
			ct:   "text/html", csp: "script-src 'self' 'unsafe-inline'", want: judgeVuln,
		},
		{
			name: "被转义：否证",
			body: `&lt;svg onload=alert(1)&gt;`,
			ct:   "text/html", want: judgeNotVuln,
		},
		{
			name: "完全没有 payload：否证",
			body: `<html><body>nothing here</body></html>`,
			ct:   "text/html", want: judgeNotVuln,
		},
	}

	const payload = "<svg onload=alert(1)>"
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := xscanProbe{
				Ran: true, Payload: payload, ContentType: tc.ct, CSP: tc.csp,
				StatusCode: 200,
			}
			body := tc.body
			if i := indexOf(body, payload); i >= 0 {
				p.Reflected = true
				p.Snippet = body
				p.Context = classifyReflection(body, i)
			} else if j := indexOf(body, htmlEscaped(payload)); j >= 0 {
				p.Encoded = true
				p.Context = ctxEncoded
				p.Snippet = body
			} else {
				p.Context = ctxAbsent
			}
			got := judgeProbe(p)
			if got.Verdict != tc.want {
				t.Fatalf("verdict = %s（%s）, want %s", got.Verdict, got.Reason, tc.want)
			}
			if got.Reason == "" {
				t.Fatal("判据必须给出理由，否则看板上用户看不懂为什么")
			}
		})
	}
}

func TestClassifyReflectionEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		html string
		want string
	}{
		{"正文", `<p>P</p>`, ctxText},
		{"标签属性（引号已闭合）", `<a href="x">P</a>`, ctxText},
		{"未闭合的引号属性", `<a href="P`, ctxAttrQuoted},
		{"无引号属性", `<a href=P`, ctxAttrUnquote},
		{"标签内部但不是属性值", `<div class=x P`, ctxInTag},
		{"注释已闭合后", `<!-- x -->P`, ctxText},
		{"script 未闭合", `<script>P`, ctxScript},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idx := indexOf(tc.html, "P")
			if got := classifyReflection(tc.html, idx); got != tc.want {
				t.Fatalf("classify = %s, want %s", got, tc.want)
			}
		})
	}
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// 取证 JSON 的字段名必须稳定：系统提示词写 probe.ran、前端按 ran 读，
// 一旦导出成 "Ran" 就会出现"模型说实测了、界面说没实测"的自相矛盾。
func TestProbeJSONFieldNames(t *testing.T) {
	b, err := json.Marshal(xscanProbe{
		Ran: true, Method: "GET", ReqURL: "http://x.test/?a=1", Payload: "<svg>",
		StatusCode: 200, Reflected: true, Encoded: false, Snippet: "…",
		ContentType: "text/html", CSP: "", Context: ctxText,
	})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ran", "method", "req_url", "payload", "status_code", "reflected", "context", "content_type"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("取证 JSON 缺少字段 %q（实际键: %v）", k, m)
		}
	}
	if _, bad := m["Ran"]; bad {
		t.Fatal(`导出成了 "Ran"：提示词与前端都按 ran 读，会取不到值`)
	}
}
