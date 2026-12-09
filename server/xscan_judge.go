package server

import (
	"strings"
)

// 纯工具判定：扫描命中 / 候选重放之后，由确定性规则决定"可注入 / 不可注入 / 判不了"。
//
// 为什么需要这一层：扫描器（xscan）自己已经把"注入 payload → 看响应"的因果关系跑完了，
// 它输出的命中和我们重放取证都是客观事实。把这类事实交给大模型再复述一遍，既慢又不稳定
// （网关超时、401、口径漂移），而且模型并不比规则多知道什么。
//
// 只有规则真正判不了的少数情况才留给人/模型：
//   · payload 落在 <script> 内或带引号属性值内（需要特化闭合 payload 才能证明）
//   · 落在 <textarea>/<title> 这类 RAWTEXT 元素里（标签不解析）
//   · 响应被 CSP 拦住内联脚本（能不能绕过要看具体站点的 CSP）
//   · 响应不是 HTML（JSON/纯文本里出现标签不等于可执行）
//
// 判定只对"我们实际重放过的那一个 payload"负责：判 vuln 意味着这个 payload 会执行，
// 判 not_vuln 意味着这个 payload 没进去；都不代表"这个点绝对没有 XSS"。措辞里必须体现这一点。

const (
	judgeVuln         = "vuln"
	judgeNotVuln      = "not_vuln"
	judgeInconclusive = "inconclusive"

	// payload 落点分类
	ctxAbsent      = "absent"        // 响应里根本没有 payload
	ctxEncoded     = "encoded"       // 只出现转义形式
	ctxText        = "html_text"     // HTML 文本节点：标签会被解析
	ctxAttrUnquote = "attr_unquoted" // 无引号属性值：空白处可逃逸出新属性
	ctxInTag       = "in_tag"        // 标签内部其它位置（如标签名后）
	ctxAttrQuoted  = "attr_quoted"   // 带引号属性值内：需闭合引号
	ctxScript      = "script"        // <script> 内：需 JS 字符串逃逸
	ctxComment     = "html_comment"  // 注释内：不执行
	ctxRawText     = "rawtext"       // textarea/title/xmp/noscript：标签不解析
)

// xscanToolVerdict 是一次纯工具判定（与走大模型的 xscanJudge() 区分命名）。
type xscanToolVerdict struct {
	Verdict string // vuln / not_vuln / inconclusive
	Reason  string
	Context string
}

// rawTextElements 里的内容不会被当作标签解析，payload 原样出现也不执行。
var rawTextElements = []string{"textarea", "title", "xmp", "noscript", "plaintext"}

// classifyReflection 判断 payload 落在响应 HTML 的哪种结构位置。
//
// 只看命中点之前的文本就够了：HTML 是流式解析的，决定"这个 < 会不会被当成标签"的
// 是它前面处于什么状态（注释里 / script 里 / RAWTEXT 里 / 标签属性里 / 正文里）。
func classifyReflection(body string, idx int) string {
	if idx < 0 || idx > len(body) {
		return ctxAbsent
	}
	before := body[:idx]
	if idx < len(body) && idx == 0 {
		before = ""
	}
	// 1) 注释内（未闭合）
	if strings.LastIndex(before, "<!--") > strings.LastIndex(before, "-->") {
		return ctxComment
	}
	// 2) RAWTEXT 元素内
	for _, el := range rawTextElements {
		open := strings.ToLower(before)
		if strings.LastIndex(open, "<"+el) > strings.LastIndex(open, "</"+el) {
			return ctxRawText
		}
	}
	// 3) <script> 内
	lower := strings.ToLower(before)
	if strings.LastIndex(lower, "<script") > strings.LastIndex(lower, "</script") {
		return ctxScript
	}
	// 4) 标签内部（< 之后还没遇到 >）
	if strings.LastIndex(before, "<") > strings.LastIndex(before, ">") {
		seg := before[strings.LastIndex(before, "<"):]
		if inQuotedAttrValue(seg) {
			return ctxAttrQuoted
		}
		// payload 正好从属性值的第一个字符开始（形如 `<div title=` + payload）：
		// 这时要看 payload 自己是不是引号开头的值。
		if strings.HasSuffix(strings.TrimRight(seg, " \t\r\n"), "=") {
			if idx < len(body) && (body[idx] == '"' || body[idx] == '\'') {
				return ctxAttrQuoted
			}
			return ctxAttrUnquote
		}
		if inBareAttrValue(seg) {
			return ctxAttrUnquote
		}
		return ctxInTag
	}
	// 5) 正文
	return ctxText
}

// inQuotedAttrValue 判断片段末尾是否处于 `attr="...` 或 `attr='...` 之内（引号未闭合）。
func inQuotedAttrValue(seg string) bool {
	// 从右往左找最近一个 = ，看它后面是否是一个未闭合的引号
	eq := strings.LastIndex(seg, "=")
	if eq < 0 {
		return false
	}
	rest := strings.TrimLeft(seg[eq+1:], " \t\r\n")
	if rest == "" {
		return false
	}
	q := rest[0]
	if q != '"' && q != '\'' {
		return false
	}
	return !strings.Contains(rest[1:], string(q))
}

// inBareAttrValue 判断片段末尾是否处于 `attr=value` 的无引号值里（空白尚未出现）。
func inBareAttrValue(seg string) bool {
	eq := strings.LastIndexAny(seg, "= ")
	if eq < 0 {
		return false
	}
	if seg[eq] != '=' {
		return false // 最近的空白说明值已经结束了
	}
	rest := seg[eq+1:]
	if rest == "" {
		return false
	}
	if rest[0] == '"' || rest[0] == '\'' {
		return false
	}
	return !strings.ContainsAny(rest, " \t\r\n>")
}

// cspBlocksInline 判断 CSP 是否明确禁止内联事件处理器/内联脚本。
//
// 只在能看懂时才给结论：有 script-src 且既没有 'unsafe-inline' 也没有 nonce/hash
// 才算拦住；没有 CSP、或 script-src 缺失（回退 default-src）时不轻易下结论。
func cspBlocksInline(csp string) bool {
	if strings.TrimSpace(csp) == "" {
		return false
	}
	low := strings.ToLower(csp)
	if !strings.Contains(low, "script-src") && !strings.Contains(low, "default-src") {
		return false
	}
	if strings.Contains(low, "'unsafe-inline'") {
		return false
	}
	if strings.Contains(low, "'nonce-") || strings.Contains(low, "'sha256-") ||
		strings.Contains(low, "'sha384-") || strings.Contains(low, "'sha512-") {
		// 带 nonce/hash 的 inline 策略只允许特定脚本，随机注入的标签跑不起来
		return true
	}
	return true
}

// isHTMLContentType 判断响应会不会被浏览器当作 HTML 解析。
func isHTMLContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if ct == "" {
		return true // 没给 Content-Type 时浏览器按嗅探处理，可能当 HTML
	}
	if i := strings.Index(ct, ";"); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	switch ct {
	case "text/html", "application/xhtml+xml":
		return true
	}
	return false
}

// judgeProbe 把一次重放取证翻译成确定性结论。
func judgeProbe(p xscanProbe) xscanToolVerdict {
	ctx := p.Context
	if !p.Ran {
		if p.Err != "" {
			return xscanToolVerdict{judgeInconclusive, "无法机械重放这个注入位置：" + p.Err, ctx}
		}
		return xscanToolVerdict{judgeInconclusive, "该注入位置（cookie/header 等）无法自动重放，需人工或模型分析", ctx}
	}
	if p.Err != "" {
		return xscanToolVerdict{judgeInconclusive, "重放请求失败：" + p.Err, ctx}
	}
	switch ctx {
	case ctxAbsent:
		return xscanToolVerdict{judgeNotVuln, "重放后响应中未出现 payload（被过滤或参数无效）", ctx}
	case ctxEncoded:
		return xscanToolVerdict{judgeNotVuln, "payload 被转义/改写（" + clip(p.Snippet, 120) + "），未形成可执行上下文", ctx}
	}
	if !isHTMLContentType(p.ContentType) {
		// JSON/REST 里出现标签不会被解析执行；标记为判不了而不是否证：
		// 某些接口会把值落到前端 innerHTML 里，那属于 DOM 型，得另测。
		return xscanToolVerdict{judgeInconclusive,
			"响应类型是 " + p.ContentType + "，标签在响应里不会被解析执行（DOM 型需另测）", ctx}
	}
	switch ctx {
	case ctxText:
		if cspBlocksInline(p.CSP) {
			return xscanToolVerdict{judgeInconclusive,
				"payload 落在 HTML 文本节点，但该站 CSP 限制内联脚本：" + clip(p.CSP, 100), ctx}
		}
		return xscanToolVerdict{judgeVuln, "payload 原样落在 HTML 文本节点（" + clip(p.Snippet, 140) + "），标签会被浏览器解析执行", ctx}
	case ctxAttrUnquote:
		if cspBlocksInline(p.CSP) {
			return xscanToolVerdict{judgeInconclusive,
				"payload 落在无引号属性值，但该站 CSP 限制内联脚本：" + clip(p.CSP, 100), ctx}
		}
		return xscanToolVerdict{judgeVuln, "payload 落在无引号属性值（" + clip(p.Snippet, 140) + "），空白处可逃逸成新属性/事件处理器", ctx}
	case ctxInTag:
		return xscanToolVerdict{judgeInconclusive, "payload 落在标签内部但未形成明确可执行位置（" + clip(p.Snippet, 140) + "）", ctx}
	case ctxAttrQuoted:
		return xscanToolVerdict{judgeInconclusive, "payload 落在带引号属性值内，需用闭合引号的变体 payload 才能证明", ctx}
	case ctxScript:
		return xscanToolVerdict{judgeInconclusive, "payload 落在 <script> 内，需用逃逸 JS 字符串的变体 payload 才能证明", ctx}
	case ctxComment:
		return xscanToolVerdict{judgeNotVuln, "payload 落在 HTML 注释里，不会执行", ctx}
	case ctxRawText:
		return xscanToolVerdict{judgeInconclusive, "payload 落在 <textarea>/<title> 这类不解析标签的元素里，需闭合标签的变体 payload", ctx}
	}
	return xscanToolVerdict{judgeInconclusive, "无法判定 payload 落点（" + clip(p.Snippet, 140) + "）", ctx}
}
