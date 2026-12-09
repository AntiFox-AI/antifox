package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"antifox/db"
	actool "antifox/engine/tool"
)

// XSS 候选验证：把「扫出来的可疑反射点」变成「已确认的漏洞」或「否证」。
//
// 为什么验证要由工具做、而不是让模型自己重放后凭印象上报：
//   1. 工具输出动辄几十上百条候选，模型逐条重放既费上下文又容易漏；
//   2. 只有机械判据才稳定 —— "payload 原样出现在响应里且没被转义" 是可复现的事实，
//      而"看起来像有洞"是主观判断，正是平台明令禁止的上报依据；
//   3. 未验证的候选绝不能进漏洞列表，否则报告可信度归零。
//
// 判据（刻意保守）：发一个**只在未转义时才会以原样出现**的 payload，
// 若响应里出现完整 payload（含尖括号与事件处理器）→ 判定可注入。
// 反过来只要被转义（&lt; / &#x3C; / \\u003c）就不算 —— 宁可漏报，不可误报。

const xssCanary = "afzX9q"

// 两个上下文各一个 payload：HTML 正文（直接标签）与属性值（先闭合引号）。
var xssVerifyPayloads = []string{
	"<svg onload=" + xssCanary + "()>",
	`"><svg onload=` + xssCanary + `()>`,
}

// xssVerifyResult 是单条候选的验证结论。
type xssVerifyResult struct {
	ID       int64  `json:"id"`
	URL      string `json:"url"`
	Param    string `json:"param"`
	Verified bool   `json:"verified"`
	Reason   string `json:"reason"`
	Evidence string `json:"evidence,omitempty"`
	Finding  int64  `json:"finding_id,omitempty"`
}

// xssCandidatesTool 只读列出 XScan 模块扫出来并入库的候选。
//
// 存在的意义：基线扫描已从模型手里拿走（平台看板纯工具执行），但**扫描结果要让模型看得见**——
// planner 需要据此判断"哪些入口还没验"、worker 需要据此挑要验的候选。没有这个只读入口，
// 模型只能靠 xss_verify 的副作用了解候选，判断与分工都会失真。
//
// 刻意是只读工具：不扫、不验、不写库，只报告"扫出来什么、验没验、结论是什么"。
func (t *ToolSet) xssCandidatesTool() actool.CoreTool {
	return readTool("xss_candidates",
		"列出 XScan 模块（看板 /function/xscan）扫出来的 XSS 候选及其验证状态。\n"+
			"只读工具：不扫描、不验证、不写库。用它看「扫出来什么、哪些还没验、验过的结论是什么」，\n"+
			"再决定要不要调 xss_verify() 验证。\n"+
			"**扫描本身不由你执行**（平台看板纯工具执行，不经过大模型）。",
		obj(map[string]any{
			"status": str("pending | verified | rejected | all，默认 all（pending 排前面）"),
			"limit":  intp("最多返回多少条，默认 50"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("xss_candidates 未启用: 资产库未初始化"), nil
			}
			var a struct {
				Status string `json:"status"`
				Limit  int    `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			if a.Limit <= 0 || a.Limit > 200 {
				a.Limit = 50
			}
			cands, err := t.as.XSSCandidatesByStatus(a.Status, a.Limit)
			if err != nil {
				return actool.Errorf("读取候选失败: " + err.Error()), nil
			}
			stats, _ := t.as.XSSCandidateStats()
			// 只给判断需要的字段：完整 URL 常带几十个探测参数，原样灌给模型会白白烧上下文。
			type row struct {
				ID       int64  `json:"id"`
				URL      string `json:"url"`
				Param    string `json:"param"`
				Position string `json:"position"`
				Type     string `json:"type"`
				Status   string `json:"status"`
				Payload  string `json:"suggest_payload,omitempty"`
				Reason   string `json:"reason,omitempty"`
				Finding  int64  `json:"finding_id,omitempty"`
			}
			rows := make([]row, 0, len(cands))
			for _, c := range cands {
				u := c.URL
				if pu, perr := url.Parse(u); perr == nil && pu.Host != "" {
					u = pu.Scheme + "://" + pu.Host + pu.Path
				}
				rows = append(rows, row{
					ID: c.ID, URL: u, Param: c.Param, Position: c.Position,
					Type: c.XSSType, Status: c.Status,
					Payload: clipText(c.SuggestPayload, 120), Reason: clipText(c.Reason, 200),
					Finding: c.FindingID,
				})
			}
			return jsonResult(map[string]any{
				"stats":      stats,
				"count":      len(rows),
				"candidates": rows,
				"note":       "扫描由平台看板执行；你只负责验证（xss_verify）与手测覆盖不到的面。",
			})
		})
}

// verifyXSSTool 验证 XScan 候选，并把确认可注入的转成漏洞。
func (t *ToolSet) verifyXSSTool() actool.CoreTool {
	return writeTool("xss_verify",
		"验证 XScan 扫出来的 XSS 候选，**只有验证通过的才会登记为漏洞**。\n"+
			"工具会逐条重放：发一个只在未被转义时才会原样出现在响应里的 payload，"+
			"若响应里出现完整 payload（含尖括号与事件处理器）→ 判定可注入，自动生成 finding；"+
			"被转义（&lt; / &#x3C; / \\u003c）→ 记为否证。\n"+
			"典型用法：XScan 模块（看板 /function/xscan）扫完产生候选后，调本工具验证（不传 ids = 验证全部待验证候选）。\n"+
			"**注意：基线扫描本身不由你执行**（已剥离给平台看板，工具驱动、不经过大模型），你只负责验证与手测。\n"+
			"**不要凭印象手动上报 XSS**——先扫、再验，让工具出结论。",
		obj(map[string]any{
			"ids":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "只验证指定候选 id（可选；不传=验证全部 pending）"},
			"limit": intp("本次最多验证多少条，默认 50（避免一次跑太久）"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				IDs   []int64 `json:"ids"`
				Limit int     `json:"limit"`
			}
			_ = json.Unmarshal(in, &a)
			if t.as == nil {
				return actool.Errorf("xss_verify 未启用: 资产库未初始化"), nil
			}
			if t.ts == nil {
				return actool.Errorf("xss_verify 需要任务上下文（探索图未初始化）"), nil
			}
			if a.Limit <= 0 {
				a.Limit = 50
			}

			var cands []*db.XSSCandidate
			var err error
			if len(a.IDs) > 0 {
				cands, err = t.as.XSSCandidatesByIDs(a.IDs)
			} else {
				cands, err = t.as.PendingXSSCandidates(a.Limit)
			}
			if err != nil {
				return actool.Errorf("读取候选失败: " + err.Error()), nil
			}
			if len(cands) == 0 {
				stats, _ := t.as.XSSCandidateStats()
				return actool.Text(fmt.Sprintf("没有待验证的 XSS 候选。当前统计：%v\n"+
					"如果还没有候选，先跑 xscan_xss 扫描。", stats)), nil
			}

			client := newXSSVerifyClient(t.proxyAddr, t.proxyCACert)
			var results []xssVerifyResult
			verified := 0
			for _, c := range cands {
				res := t.verifyOne(ctx, client, c)
				if res.Verified {
					verified++
				}
				results = append(results, res)
			}

			out := map[string]any{
				"checked":  len(results),
				"verified": verified,
				"rejected": len(results) - verified,
				"results":  results,
			}
			if verified > 0 {
				out["note"] = "已验证的候选已自动登记为漏洞（finding），会出现在漏洞列表与最终报告里。"
			}
			return jsonResult(out)
		})
}

// verifyOne 对单条候选做重放验证，并把结论落库（verified 时同时生成 finding）。
func (t *ToolSet) verifyOne(ctx context.Context, client *http.Client, c *db.XSSCandidate) xssVerifyResult {
	res := xssVerifyResult{ID: c.ID, URL: c.URL, Param: c.Param}

	// 只处理 GET 查询参数。POST/body/cookie/header 需要构造报文，
	// 机械化重放容易出错，交给模型按自己的方法验——但绝不因此标成已验证。
	if c.Position != "" && c.Position != "get_parameter" {
		res.Reason = "非 GET 参数位置（" + c.Position + "），需人工/模型按原请求构造验证"
		_ = t.as.MarkXSSCandidate(c.ID, db.XSSCandidateRejected, res.Reason, "", 0)
		return res
	}
	if c.Param == "" {
		res.Reason = "候选缺少参数名"
		_ = t.as.MarkXSSCandidate(c.ID, db.XSSCandidateRejected, res.Reason, "", 0)
		return res
	}

	hit, reqURL, matchedPayload, reason, evidence, status := probeReflection(ctx, client, c.URL, c.Param)
	res.Reason = reason
	res.Evidence = evidence
	if hit {
		res.Verified = true
		fid, ferr := t.recordXSSFinding(c, reqURL, matchedPayload, status, evidence)
		if ferr != nil {
			// finding 写失败不能谎称已验证：候选留在 pending，下次还能再验。
			res.Verified = false
			res.Reason = "已确认可注入，但登记漏洞失败：" + ferr.Error()
			return res
		}
		res.Finding = fid
		_ = t.as.MarkXSSCandidate(c.ID, db.XSSCandidateVerified, res.Reason, res.Evidence, fid)
		return res
	}
	if res.Reason == "" {
		res.Reason = "重放后响应中未出现 payload（可能被过滤或参数无效）"
	}
	_ = t.as.MarkXSSCandidate(c.ID, db.XSSCandidateRejected, res.Reason, res.Evidence, 0)
	return res
}

// recordXSSFinding 把已验证的候选登记成漏洞节点（与 report_finding 同一落库路径，
// 所以它会出现在漏洞列表、覆盖统计和最终报告里）。
func (t *ToolSet) recordXSSFinding(c *db.XSSCandidate, reqURL, payload string, status int, evidence string) (int64, error) {
	summary := fmt.Sprintf("反射型 XSS：%s 参数 %s 未转义", c.URL, c.Param)
	payloadMap := map[string]any{
		"vulnclass": "反射型 XSS",
		"severity":  "medium",
		"summary":   summary,
		"evidence": map[string]any{
			"by":  t.worker,
			"poc": evidence,
			"verification": map[string]any{
				"method":  "replay",
				"payload": payload,
				"status":  status,
				"tool":    "xss_verify",
			},
		},
	}
	// 关联到该 URL 对应的资产，让资产覆盖度能反映"这里出过洞"。
	var anchors []int64
	if ids, err := t.as.IDsByURL([]string{c.URL}); err == nil {
		anchors = ids
	}

	id, err := t.ts.AddNode(db.KindFinding, payloadMap, 7, "confirmed", t.worker, anchors)
	if err != nil {
		return 0, err
	}
	repro, _ := json.Marshal(map[string]any{
		"entry_point": fmt.Sprintf("GET %s", reqURL),
		"prerequisites": []string{
			"无需认证（工具以匿名身份重放验证通过）",
		},
		"steps": []map[string]any{{
			"request":  fmt.Sprintf("GET %s HTTP/1.1\nHost: %s\nUser-Agent: Mozilla/5.0 (compatible; AntiFox-XSSVerify/1.0)", requestTarget(reqURL), hostOf(reqURL)),
			"response": evidence,
			"expected": fmt.Sprintf("HTTP %d，响应中原样出现 payload（未被转义）", status),
			"proves":   "参数值未经转义直接进入 HTML 上下文，可执行脚本",
		}},
		"provenance": "XScan 扫描发现候选 → xss_verify 重放验证确认",
	})
	_, _ = t.ts.AddStandaloneFinding(t.taskID, id, "反射型 XSS", "medium", summary, evidence, t.worker, anchors)
	if t.ts.DB() != nil {
		_ = t.ts.DB().SetFindingEvidenceLevel(id, db.EvidenceMachineVerified)
	}
	if t.resolveTraffic != nil && t.taskID > 0 {
		if r := t.resolveTraffic(t.taskID, repro); len(r) > 2 {
			repro = r
		}
	}
	_ = t.ts.SetFindingReproduction(id, repro)
	t.writes.Findings++
	return id, nil
}

// setQueryParam 把 URL 中指定参数替换成 payload（不存在则追加）。
func setQueryParam(raw, param, payload string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set(param, payload)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func clipAround(s string, idx, span int) string {
	start := idx - span
	if start < 0 {
		start = 0
	}
	end := idx + span
	if end > len(s) {
		end = len(s)
	}
	return strings.ReplaceAll(s[start:end], "\n", " ")
}

func requestTarget(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		target := u.RequestURI()
		return target
	}
	return raw
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Host
	}
	return ""
}

// newXSSVerifyClient 构造验证用 HTTP 客户端：若空间配置了记录/出口代理则自动走代理并信任其 CA，
// 使验证流量与其它工具一样留痕到 traffic、并适配空间独立出口。
func newXSSVerifyClient(proxyAddr, caCert string) *http.Client {
	c := &http.Client{Timeout: 15 * time.Second}
	if proxyAddr == "" && caCert == "" {
		return c
	}
	tr := &http.Transport{}
	if proxyAddr != "" {
		if pu, err := url.Parse(proxyAddr); err == nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	if caCert != "" {
		if pem, err := os.ReadFile(caCert); err == nil {
			pool, _ := x509.SystemCertPool()
			if pool == nil {
				pool = x509.NewCertPool()
			}
			if pool.AppendCertsFromPEM(pem) {
				tr.TLSClientConfig = &tls.Config{RootCAs: pool}
			}
		}
	}
	c.Transport = tr
	return c
}

// probeReflection 是验证的纯逻辑：无数据库依赖，无全局状态（并发安全），可独立测试。
//
// 判据刻意保守 —— 只有 payload **原样**出现在响应里（尖括号、事件处理器都在）
// 才判可注入；一旦被转义（&lt; / &#x3C; / \u003c）就判否。宁可漏报不可误报。
func probeReflection(ctx context.Context, client *http.Client, rawURL, param string) (bool, string, string, string, string, int) {
	var lastReason, lastEvidence string
	lastStatus := 0
	for _, payload := range xssVerifyPayloads {
		reqURL, err := setQueryParam(rawURL, param, payload)
		if err != nil {
			lastReason = "构造请求失败：" + err.Error()
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			lastReason = "构造请求失败：" + err.Error()
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; AntiFox-XSSVerify/1.0)")
		resp, err := client.Do(req)
		if err != nil {
			lastReason = "请求失败：" + err.Error()
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		lastStatus = resp.StatusCode
		text := string(body)

		if idx := strings.Index(text, payload); idx >= 0 {
			ev := fmt.Sprintf("GET %s -> HTTP %d\n...%s...", reqURL, resp.StatusCode, clipAround(text, idx, 160))
			return true, reqURL, payload, "payload 原样出现在响应中（未被转义），可执行", ev, resp.StatusCode
		}
		// 保留"为什么判否"的证据：canary 在但 payload 不在 = 被转义/改写。
		if idx := strings.Index(text, xssCanary); idx >= 0 {
			lastReason = "payload 被转义/改写，未形成可执行上下文"
			lastEvidence = "响应片段：" + clipAround(text, idx, 120)
		} else {
			lastReason = "重放后响应中未出现 payload（可能被过滤或参数无效）"
		}
	}
	return false, "", "", lastReason, lastEvidence, lastStatus
}
