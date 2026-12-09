package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"antifox/db"
	"antifox/report"
)

// XScan 候选验证：把"扫出来的可疑反射点"变成"确认的漏洞"或"否证"。
//
// 分工是刻意的：
//   - **扫描**全自动、纯工具、不经过大模型（见 xscan.go）；
//   - **验证**需要判断力，所以由大模型裁决，但**证据必须由工具先取**——
//     先把 payload 真的发出去、把响应里命中的片段截下来，再让模型基于这段客观证据判断。
//     绝不让模型凭 URL 想象"大概能注入"，那是误报的主要来源（误报会直接进客户报告）。
//
// 判定产物：
//   - verified  → 写一条空间级 finding（worker=xscan-verify），候选记 finding_id；
//   - rejected  → 记否证 + 原因，绝不生成漏洞。

// xscanVerifyProfileKey 是"XSS 验证用哪个模型"的**功能级总选项**（全局设置，非每次临时选）。
// 0/未设置 = 自动（按可用性轮换）。
const xscanVerifyProfileKey = "xscan_verify_profile_id"

const (
	xscanVerifyIdle     = "idle"
	xscanVerifyRunning  = "running"
	xscanVerifyStopped  = "stopped"
	xscanVerifyFinished = "finished"
	xscanVerifyError    = "error"
)

// xscanVerifyJob 是一次"验证若干候选"的作业状态。
type xscanVerifyJob struct {
	SpaceID    int64    `json:"space_id"`
	State      string   `json:"state"`
	StartedAt  int64    `json:"started_at"`
	FinishedAt int64    `json:"finished_at"`
	Total      int      `json:"total"`
	Done       int      `json:"done"`
	Verified   int      `json:"verified"`
	Rejected   int      `json:"rejected"`
	Inconcl    int      `json:"inconclusive"`
	Current    string   `json:"current"`
	LastLine   string   `json:"last_line"`
	Err        string   `json:"err,omitempty"`
	Logs       []string `json:"logs"`
	Model      string   `json:"model,omitempty"`
	ProfileID  int64    `json:"profile_id,omitempty"` // 用户显式挑选的验证模型（0=自动）

	cancel context.CancelFunc
}

func (j *xscanVerifyJob) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	j.Logs = append(j.Logs, line)
	if len(j.Logs) > 300 {
		j.Logs = j.Logs[len(j.Logs)-300:]
	}
	j.LastLine = line
}

// xscanVerdict 是模型返回的裁决。
type xscanVerdict struct {
	Verdict  string `json:"verdict"` // vuln | not_vuln | inconclusive
	Reason   string `json:"reason"`
	Severity string `json:"severity,omitempty"`
	PoC      string `json:"poc,omitempty"`
}

// xscanProbe 是工具侧取得的客观证据。
type xscanProbe struct {
	// Ran 必须显式打 json tag：没有 tag 时导出键是 "Ran"，而系统提示词里写的是
	// probe.ran，前端也按 ran 读——两边都对不上，表现为"模型说实测了、界面说没实测"。
	Ran        bool   `json:"ran"` // 是否真的发出了请求（cookie/header 位置等无法机械重放时为 false）
	Method     string `json:"method,omitempty"`
	ReqURL     string `json:"req_url,omitempty"`
	Payload    string `json:"payload,omitempty"`
	StatusCode int    `json:"status_code,omitempty"`
	Reflected  bool   `json:"reflected"`         // 响应里是否原样出现 payload
	Encoded    bool   `json:"encoded"`           // 是否只出现转义形式
	Snippet    string `json:"snippet,omitempty"` // 命中位置上下文
	// 以下是纯工具判定需要的事实：响应类型、CSP、payload 落点分类。
	// 它们都来自这次重放的响应本身，不含任何推断。
	ContentType string `json:"content_type,omitempty"`
	CSP         string `json:"csp,omitempty"`
	Context     string `json:"context,omitempty"`
	Err         string `json:"error,omitempty"`
}

// ---------- 作业管理（挂在 XScanManager 上，与扫描作业并列） ----------

func (m *XScanManager) verifySnapshot(spaceID int64) xscanVerifyJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.vjobs[spaceID]
	if !ok {
		return xscanVerifyJob{SpaceID: spaceID, State: xscanVerifyIdle}
	}
	cp := *j
	cp.Logs = append([]string(nil), j.Logs...)
	cp.cancel = nil
	return cp
}

func (m *XScanManager) verifyRunning(spaceID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.vjobs[spaceID]
	return ok && j.State == xscanVerifyRunning
}

// StartVerify 启动一次候选验证。ids 为空表示验证全部待验证候选（上限 maxN）。
func (m *XScanManager) StartVerify(spaceID int64, ids []int64, maxN int, profileID int64) (xscanVerifyJob, error) {
	if spaceID <= 0 {
		return xscanVerifyJob{}, fmt.Errorf("缺少空间 id")
	}
	m.mu.Lock()
	if j, ok := m.vjobs[spaceID]; ok && j.State == xscanVerifyRunning {
		m.mu.Unlock()
		return m.verifySnapshot(spaceID), fmt.Errorf("空间 %d 已有验证任务在运行中", spaceID)
	}
	m.mu.Unlock()

	as := m.srv.m.pg.AssetsForSpace(spaceID)
	if as == nil {
		return xscanVerifyJob{}, fmt.Errorf("资产库不可用")
	}
	var cands []*db.XSSCandidate
	var err error
	if len(ids) > 0 {
		cands, err = as.XSSCandidatesByIDs(ids)
	} else {
		// 不只看 pending：工具判据登记过、但 AI 还没裁决的（ai_unverified）也要一并交给 AI。
		// 否则用户点「一键验证」时，那批已登记成漏洞的候选会被跳过，
		// 看板上它们永远停在「AI 未验证」——看着像按钮没生效。
		cands, err = as.CandidatesNeedingAIVerification(maxN)
	}
	if err != nil {
		return xscanVerifyJob{}, err
	}
	if len(cands) == 0 {
		return xscanVerifyJob{}, fmt.Errorf("没有待 AI 验证的候选")
	}

	ctx, cancel := context.WithCancel(m.srv.ctx)
	job := &xscanVerifyJob{
		SpaceID:   spaceID,
		State:     xscanVerifyRunning,
		StartedAt: time.Now().Unix(),
		Total:     len(cands),
		ProfileID: profileID,
		cancel:    cancel,
	}
	job.logf("开始验证 %d 条候选（工具取证 + 大模型裁决）", len(cands))
	m.mu.Lock()
	m.vjobs[spaceID] = job
	m.mu.Unlock()

	go m.runVerify(ctx, job, as, cands)
	return m.verifySnapshot(spaceID), nil
}

// StopVerify 停止验证作业（已完成的候选不受影响，结论已落库）。
func (m *XScanManager) StopVerify(spaceID int64) error {
	m.mu.Lock()
	j, ok := m.vjobs[spaceID]
	if !ok || j.State != xscanVerifyRunning {
		m.mu.Unlock()
		return fmt.Errorf("该空间没有正在运行的验证任务")
	}
	j.State = xscanVerifyStopped
	j.FinishedAt = time.Now().Unix()
	cancel := j.cancel
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// judgeWithChain 按模型链依次尝试，第一个成功的即采用。
//
// 单条候选有独立超时：某个网关挂住时不能让整批验证卡死（实测网关偶发长时间无响应）。
func (m *XScanManager) judgeWithChain(ctx context.Context, job *xscanVerifyJob, c *db.XSSCandidate, probe xscanProbe) (xscanVerdict, *db.LLMProfile, error) {
	// 用户显式挑选了模型：只用它，不做回退——"选了却偷偷换一个"会让结论归因错乱。
	if pid := job.ProfileID; pid > 0 {
		prof, err := m.srv.m.pg.ProfileByID(pid)
		if err != nil || prof == nil || strings.TrimSpace(prof.APIKey) == "" {
			return xscanVerdict{}, nil, fmt.Errorf("指定的验证模型不可用（id=%d）", pid)
		}
		cctx, cancel := context.WithTimeout(ctx, 180*time.Second)
		defer cancel()
		v, jerr := xscanJudge(cctx, prof, c, probe)
		if jerr != nil {
			return xscanVerdict{}, nil, fmt.Errorf("指定的验证模型 %s 调用失败：%w", prof.Model, jerr)
		}
		return v, prof, nil
	}
	profs := m.srv.xscanVerifyProfiles()
	if len(profs) == 0 {
		return xscanVerdict{}, nil, fmt.Errorf("没有可用的 LLM 配置：请先在「系统 → LLM」里启用一个模型（或绑定报告角色）")
	}
	// 上一次成功的模型优先：网关可用性差异很大（实测一个 4s 成功、另一个长时间无响应），
	// 粘住可用模型能把每条候选的等待从"先超时一次"降到"直接成功"。
	m.mu.Lock()
	pref := m.prefProfile
	m.mu.Unlock()
	if pref > 0 {
		for i, prof := range profs {
			if prof.ID == pref && i > 0 {
				profs[0], profs[i] = profs[i], profs[0]
				break
			}
		}
	}
	var lastErr error
	for _, prof := range profs {
		cctx, cancel := context.WithTimeout(ctx, 100*time.Second)
		v, err := xscanJudge(cctx, prof, c, probe)
		cancel()
		if err == nil {
			m.mu.Lock()
			m.prefProfile = prof.ID
			m.mu.Unlock()
			return v, prof, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
		// 换下一个模型前留痕：用户要能看出"是模型不可用，不是候选有问题"。
		m.mu.Lock()
		if j := m.vjobs[job.SpaceID]; j != nil {
			j.logf("候选 #%d 用 %s 裁决失败，换下一个模型：%v", c.ID, prof.Model, clip(err.Error(), 140))
		}
		m.mu.Unlock()
	}
	return xscanVerdict{}, nil, lastErr
}

func (m *XScanManager) runVerify(ctx context.Context, job *xscanVerifyJob, as *db.AssetStore, cands []*db.XSSCandidate) {
	var mu sync.Mutex
	upd := func(fn func()) {
		mu.Lock()
		defer mu.Unlock()
		fn()
	}
	client := newXScanVerifyClient()

	for _, c := range cands {
		if ctx.Err() != nil {
			break
		}
		upd(func() { job.Current = shortURL(c.URL) })
		probe := xscanProbeCandidate(ctx, client, c)
		upd(func() {
			if probe.Ran {
				job.logf("候选 #%d 取证：%s %d｜原样反射=%v｜被转义=%v",
					c.ID, probe.Method, probe.StatusCode, probe.Reflected, probe.Encoded)
			} else {
				job.logf("候选 #%d 取证：位置 %s 无法机械重放，交由模型按文本判断", c.ID, c.Position)
			}
		})
		verdict, prof, err := m.judgeWithChain(ctx, job, c, probe)
		if err != nil {
			upd(func() {
				job.Done++
				job.Inconcl++
				job.logf("候选 #%d 模型裁决失败（保留 pending 待重试）：%v", c.ID, err)
			})
			continue
		}
		upd(func() {
			if prof != nil {
				job.Model = prof.Model
			}
		})

		switch verdict.Verdict {
		case "vuln":
			fid, ferr := m.persistXSSFindingReuse(as, c, probe, verdict, c.FindingID)
			reason := verdict.Reason
			if ferr != nil {
				// 结论可信但落库失败：不标 verified，避免"漏洞列表空但候选已消费"的错位。
				upd(func() {
					job.Done++
					job.Inconcl++
					job.logf("候选 #%d 判定有洞但落库失败：%v", c.ID, ferr)
				})
				continue
			}
			// AI 下过结论了：看板上从「AI 未验证」升级为「AI 确认漏洞」。
			_ = as.DB().SetFindingVerifyState(fid, db.VerifyStateAIConfirmed)
			_ = as.MarkXSSCandidate(c.ID, db.XSSCandidateVerified, reason, probeEvidence(probe, verdict), fid)
			upd(func() {
				job.Done++
				job.Verified++
				job.logf("候选 #%d → 已确认漏洞（finding #%d）：%s", c.ID, fid, clip(reason, 120))
			})
		case "not_vuln":
			// AI 判否的**不写入发现**：发现列表只放"确认过的"和"还没判的"，
			// 否证的混在里面会让人误以为还有一堆待处理漏洞。
			// 判否的依据不丢——存在候选表的 reason/evidence 里，看板每行点「判断依据」能看全文。
			note := ""
			if c.FindingID > 0 {
				// 工具判据曾登记过一条 → 撤回，避免发现页留着一条已被 AI 否证的可疑项。
				if n, derr := as.DB().DeleteStandaloneFinding(c.FindingID); derr != nil {
					note = fmt.Sprintf("（撤回此前登记的漏洞 #%d 失败：%v）", c.FindingID, derr)
				} else if n > 0 {
					note = fmt.Sprintf("（已撤回工具登记的可疑项 #%d，不写入发现）", c.FindingID)
				}
			}
			_ = as.MarkXSSCandidate(c.ID, db.XSSCandidateRejected, verdict.Reason+note, probeEvidence(probe, verdict), 0)
			upd(func() {
				job.Done++
				job.Rejected++
				job.logf("候选 #%d → 否证：%s", c.ID, clip(verdict.Reason, 120))
			})
		default: // inconclusive：保留 pending，等人工或更强模型复验
			upd(func() {
				job.Done++
				job.Inconcl++
				job.logf("候选 #%d → 无法判定（保留 pending）：%s", c.ID, clip(verdict.Reason, 120))
			})
		}
	}

	m.mu.Lock()
	j := m.vjobs[job.SpaceID]
	state := xscanVerifyFinished
	if j != nil && j.State == xscanVerifyStopped {
		state = xscanVerifyStopped
	} else if ctx.Err() != nil {
		state = xscanVerifyStopped
	}
	if j != nil {
		j.State = state
		j.FinishedAt = time.Now().Unix()
		j.Current = ""
		if j.cancel != nil {
			j.cancel()
			j.cancel = nil
		}
	}
	m.mu.Unlock()
	log.Printf("[xscan] 空间 %d 候选验证结束: %s（通过 %d / 否证 %d / 无法判定 %d）",
		job.SpaceID, state, job.Verified, job.Rejected, job.Inconcl)
}

// persistXSSFinding 把"已验证的候选"写成空间级漏洞记录。
//
// 用 DB.AddFinding（node_id/task_id 可空）而不是探索图节点：候选验证不依附于某个任务的
// 探索图，漏洞本身是空间级事实；这样即便任务被删除，漏洞仍然留在漏洞列表里。
func (m *XScanManager) persistXSSFinding(as *db.AssetStore, c *db.XSSCandidate, probe xscanProbe, v xscanVerdict) (int64, error) {
	return m.persistXSSFindingReuse(as, c, probe, v, 0)
}

// persistXSSFindingReuse 在"重验"时复用已有漏洞记录（reuse>0），避免同一处堆出多条重复漏洞。
func (m *XScanManager) persistXSSFindingReuse(as *db.AssetStore, c *db.XSSCandidate, probe xscanProbe, v xscanVerdict, reuse int64) (int64, error) {
	severity := strings.ToLower(strings.TrimSpace(v.Severity))
	switch severity {
	case "critical", "high", "medium", "low":
	default:
		severity = "medium"
	}
	summary := fmt.Sprintf("反射型 XSS：%s 参数 %s 未做输出转义", shortURL(c.URL), c.Param)
	poc := strings.TrimSpace(v.PoC)
	if poc == "" {
		poc = strings.TrimSpace(probe.Snippet)
	}
	evidence, _ := json.Marshal(map[string]any{
		"by":        "xscan-verify",
		"verdict":   v.Verdict,
		"reason":    v.Reason,
		"poc":       poc,
		"payload":   probe.Payload,
		"reflected": probe.Reflected,
		"status":    probe.StatusCode,
		"request":   probe.ReqURL,
		"source":    "XScan 基线扫描 → 大模型裁决验证",
	})
	anchors, _ := as.AssetIDsForURL(c.URL)
	// 必须用**该空间的** DB 句柄：AddFinding 的守卫会校验 space_id 归属，
	// 用未作用域的全局句柄会写错空间（或被守卫直接拒绝）。
	spaceDB := as.DB()
	if spaceDB == nil {
		return 0, fmt.Errorf("空间数据库句柄不可用")
	}
	var fid int64
	if reuse > 0 {
		if err := spaceDB.UpdateStandaloneFinding(reuse, "反射型 XSS", severity, summary, string(evidence), anchors); err != nil {
			return 0, err
		}
		fid = reuse
	} else {
		var err error
		fid, err = spaceDB.AddFinding(0, 0, "反射型 XSS", severity, summary, string(evidence), "xscan-verify", anchors)
		if err != nil {
			return 0, err
		}
	}
	// 证据等级：工具真的重放命中 → machine_verified；仅凭文本判断 → text_only。
	// 这个区分直接决定报告默认是否收录（text_only 默认被过滤），不能含糊。
	level := db.EvidenceTextOnly
	if probe.Ran && probe.Reflected {
		level = db.EvidenceMachineVerified
	}
	_ = spaceDB.SetFindingEvidenceLevelByID(fid, level)
	return fid, nil
}

// ---------- 工具取证 ----------

func newXScanVerifyClient() *http.Client {
	return &http.Client{
		Timeout: 25 * time.Second,
		// 渗透验证目标常见自签/过期证书：验证的是"参数是否被转义"，不是证书链。
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

// xscanProbeCandidate 用候选里的 payload 真发一次请求，把响应里的命中片段抓下来。
//
// 只支持 GET 查询参数与 POST 表单：cookie/header/URI 位置无法可靠机械重放，
// 标 Ran=false 交给模型基于文本判断（并明确告知"未实测"）。
func xscanProbeCandidate(ctx context.Context, client *http.Client, c *db.XSSCandidate) xscanProbe {
	payload := strings.TrimSpace(c.SuggestPayload)
	if payload == "" {
		payload = strings.TrimSpace(c.Payload)
	}
	if payload == "" || strings.TrimSpace(c.Param) == "" {
		return xscanProbe{}
	}
	pos := strings.ToLower(c.Position)
	var req *http.Request
	var err error
	switch {
	case strings.HasPrefix(pos, "get"), strings.Contains(pos, "uri"):
		u, perr := setQueryParamForProbe(c.URL, c.Param, payload)
		if perr != nil {
			return xscanProbe{Err: perr.Error(), Payload: payload}
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	case strings.HasPrefix(pos, "post"):
		form := url.Values{}
		form.Set(c.Param, payload)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.URL, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	default:
		return xscanProbe{Payload: payload}
	}
	if err != nil {
		return xscanProbe{Err: err.Error(), Payload: payload}
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; AntiFox-XScanVerify/1.0)")
	resp, err := client.Do(req)
	if err != nil {
		return xscanProbe{Ran: true, Method: req.Method, ReqURL: req.URL.String(), Payload: payload, Err: err.Error()}
	}
	defer resp.Body.Close()
	// 只读前 512KB：足够判断反射，避免被超大页面拖死。
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	text := string(body)
	p := xscanProbe{Ran: true, Method: req.Method, ReqURL: req.URL.String(), Payload: payload, StatusCode: resp.StatusCode}
	p.ContentType = resp.Header.Get("Content-Type")
	p.CSP = resp.Header.Get("Content-Security-Policy")
	if i := strings.Index(text, payload); i >= 0 {
		p.Reflected = true
		p.Snippet = snippet(text, i, len(payload))
		// 落点分类：决定这个 payload 到底会不会被当作标签解析。
		p.Context = classifyReflection(text, i)
	} else if enc := htmlEscaped(payload); enc != "" && strings.Contains(text, enc) {
		p.Encoded = true
		p.Context = ctxEncoded
		if i := strings.Index(text, enc); i >= 0 {
			p.Snippet = snippet(text, i, len(enc))
		}
	} else {
		p.Context = ctxAbsent
	}
	return p
}

// setQueryParamForProbe 把 URL 中指定参数替换为 payload（不存在则追加）。
func setQueryParamForProbe(raw, param, payload string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set(param, payload)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func htmlEscaped(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return r.Replace(s)
}

// snippet 截取命中点附近的上下文，去掉换行以便单行展示。
func snippet(text string, idx, span int) string {
	const pad = 120
	start := idx - pad
	if start < 0 {
		start = 0
	}
	end := idx + span + pad
	if end > len(text) {
		end = len(text)
	}
	s := strings.ReplaceAll(text[start:end], "\n", " ")
	return clip(s, 400)
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func shortURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return clip(raw, 80)
	}
	s := u.Scheme + "://" + u.Host + u.Path
	return clip(s, 80)
}

func probeEvidence(p xscanProbe, v xscanVerdict) string {
	b, _ := json.Marshal(map[string]any{"probe": p, "verdict": v})
	return string(b)
}

// ---------- 大模型裁决 ----------

const xscanVerifySystem = `你是严格的 Web 安全验证专家，负责判定一个"反射点候选"是否构成真实的反射型 XSS。

铁律：
1. 只依据给出的事实判定，不得臆测。工具实测证据（是否重放、payload 是否原样出现在响应里）优先于你的经验判断。
2. 如果工具没有实测（probe.ran=false），只能基于响应片段/参数上下文判断，无法确证时必须返回 inconclusive。
3. 反射不等于可利用：payload 出现在 HTML 文本、属性值、JS 字符串、JSON 里，可利用性不同；被引号/尖括号转义、被 JSON 转义、被 CSP 严格限制都要在 reason 里说明。
4. 宁可漏报，不可误报——误报会直接进入客户交付报告。

按以下判据依次核对（reason 里要能对上其中关键几条）：
A. 上下文：payload 落在 HTML 文本 / 标签属性（是否在引号内、是否事件属性）/ <script> 内 / JS 字符串 / JSON / 注释 / 其它。只有能形成可执行脚本的上下文才算 vuln 的候选。
B. 编码与转义：响应里是**原样**出现，还是被 < > " ' 转义、被 URL 编码、被 JSON 转义、被 HTML 实体化？被转义即不可执行。
C. CSP：响应头若有 Content-Security-Policy，看是否真的能拦住（无 unsafe-inline 且无可用 nonce 时才算缓解；只有 report-only 不算）。
D. 触发条件：需要用户交互（点击/悬停/键盘）才触发，且工具没能自动触发的，判 inconclusive，不要判 vuln。
E. 可构造性：能否给出一条最小、可直接复现的请求/payload（写进 poc）；构造不出来的，判 inconclusive。
F. 若工具证据与你的经验冲突，以工具证据为准，并在 reason 里写明冲突点。

严重程度：能直接执行任意 JS 且无需登录/交互 → high；需要登录或需要用户交互才触发 → medium；仅有限上下文（如只能在 JSON 里出现且前端不执行）→ low；判 not_vuln 时 severity 填 low。

只输出 JSON，不要 markdown 代码块：
{"verdict":"vuln|not_vuln|inconclusive","severity":"high|medium|low","reason":"判定理由（中文，含关键证据，并指出命中的判据字母）","poc":"可直接复现的最小请求或 payload 上下文"}`

// parseXScanVerdict 解析模型裁决并做**白名单校验**。
//
// 模型偶尔会返回 markdown 代码块、额外解释或自造枚举值。这里只认三个终态，
// 其余一律当失败（保留候选 pending 待复验）——绝不把"看不懂的输出"当成结论，
// 更不会因此生成漏洞。
func parseXScanVerdict(raw string) (xscanVerdict, error) {
	var v xscanVerdict
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	if i := strings.Index(s, "{"); i >= 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			s = s[i : j+1]
		}
	}
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return xscanVerdict{}, fmt.Errorf("模型返回不是合法 JSON：%s", clip(raw, 200))
	}
	switch strings.ToLower(strings.TrimSpace(v.Verdict)) {
	case "vuln", "not_vuln", "inconclusive":
		v.Verdict = strings.ToLower(strings.TrimSpace(v.Verdict))
	default:
		return xscanVerdict{}, fmt.Errorf("模型返回非法 verdict：%q", v.Verdict)
	}
	return v, nil
}

// xscanVerifyProfiles 返回"可用于验证的模型链"（按优先级去重）。
//
// 为什么是链而不是单个：平台允许每个任务各绑一个模型，因此可能压根没有全局默认模型；
// 而且某个网关临时不可用时，整批验证不该一起失败。顺序：
// 报告角色绑定 → 全局默认 → 该空间最近任务绑定的 profile → 其余带 Key 的 profile。
func (s *Server) xscanVerifyProfiles() []*db.LLMProfile {
	var out []*db.LLMProfile
	seen := map[int64]bool{}
	add := func(p *db.LLMProfile) {
		if p == nil || strings.TrimSpace(p.APIKey) == "" || seen[p.ID] {
			return
		}
		seen[p.ID] = true
		out = append(out, p)
	}
	if p, _ := s.m.pg.ReportRoleProfile(); p != nil {
		add(p)
	}
	if p, _ := s.m.pg.ActiveProfile(); p != nil {
		add(p)
	}
	// 该空间最近几个绑定了 profile 的任务：最贴近"这个空间正在用的模型"。
	if rows, err := s.m.pg.Query(`SELECT llm_profile_id FROM tasks
		WHERE llm_profile_id IS NOT NULL AND deleted_at IS NULL
		ORDER BY id DESC LIMIT 5`); err == nil {
		var ids []int64
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		for _, id := range ids {
			if p, _ := s.m.pg.ProfileByID(id); p != nil {
				add(p)
			}
		}
	}
	// 其余可用 profile（按 id 倒序 = 最新配置优先）。
	if rows, err := s.m.pg.Query(`SELECT id FROM llm_profiles WHERE api_key <> '' ORDER BY id DESC`); err == nil {
		var ids []int64
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		for _, id := range ids {
			if p, _ := s.m.pg.ProfileByID(id); p != nil {
				add(p)
			}
		}
	}
	return out
}

func xscanJudge(ctx context.Context, prof *db.LLMProfile, c *db.XSSCandidate, probe xscanProbe) (xscanVerdict, error) {
	facts, _ := json.MarshalIndent(map[string]any{
		"url":             c.URL,
		"param":           c.Param,
		"position":        c.Position,
		"xss_type":        c.XSSType,
		"payload":         c.Payload,
		"suggest_payload": c.SuggestPayload,
		"description":     c.Description,
		"probe":           probe,
	}, "", "  ")
	user := "待验证候选（扫描器产出）与工具实测证据：\n" + string(facts) +
		"\n\n请判定该反射点是否构成真实的反射型 XSS。"

	out, err := report.CompleteWithProfile(ctx, prof, xscanVerifySystem, user, 700)
	if err != nil {
		return xscanVerdict{}, err
	}
	return parseXScanVerdict(out)
}

// ---------- HTTP 端点 ----------

// xscanCandidates 返回候选列表（默认全部，pending 优先）。
func (s *Server) xscanCandidates(w http.ResponseWriter, r *http.Request) {
	spaceID := requestSpaceID(r)
	if spaceID <= 0 {
		writeErr(w, 400, "缺少空间 id（X-Space-ID）")
		return
	}
	as := s.m.pg.AssetsForSpace(spaceID)
	if as == nil {
		writeErr(w, 500, "资产库不可用")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	cands, err := as.XSSCandidatesByStatus(r.URL.Query().Get("status"), limit)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	stats, _ := as.XSSCandidateStats()
	writeJSON(w, 200, map[string]any{
		"candidates": cands,
		"stats":      stats,
		"space_id":   spaceID,
	})
}

// xscanVerifyStart 启动验证：{"ids":[..]} 指定候选，或 {"all":true} 全部待验证。
func (s *Server) xscanVerifyStart(w http.ResponseWriter, r *http.Request) {
	spaceID := requestSpaceID(r)
	if spaceID <= 0 {
		writeErr(w, 400, "缺少空间 id（X-Space-ID）")
		return
	}
	var req struct {
		IDs       []int64 `json:"ids"`
		All       bool    `json:"all"`
		Max       int     `json:"max"`
		ProfileID int64   `json:"profile_id"` // 验证用模型；0=自动选择
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, 400, err.Error())
			return
		}
	}
	if len(req.IDs) == 0 && !req.All {
		writeErr(w, 400, "请指定 ids 或 all=true")
		return
	}
	// 未显式指定就用功能级总选项——保证"界面上选的模型"和"实际用的模型"一致。
	if req.ProfileID <= 0 {
		req.ProfileID = s.xscanVerifyProfileSetting()
	}
	job, err := s.xscan.StartVerify(spaceID, req.IDs, req.Max, req.ProfileID)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"job": job})
}

// xscanVerifyProfileSetting 读取验证模型总选项（0 = 自动）。
func (s *Server) xscanVerifyProfileSetting() int64 {
	id := s.m.pg.GetInt(xscanVerifyProfileKey, 0)
	if id <= 0 {
		return 0
	}
	// 设置里存的模型可能已被删除/停用：失效就当自动，避免"选过就永远错"。
	if p, _ := s.m.pg.ProfileByID(int64(id)); p == nil || strings.TrimSpace(p.APIKey) == "" {
		_ = s.m.pg.SetSetting(xscanVerifyProfileKey, "0")
		return 0
	}
	return int64(id)
}

// xscanVerifyModels 列出"可用于验证的模型"（用户可挑选，而不是只能用默认）。
//
// 复用 /xscan 前缀的权限（asset:read）：能看资产的人就能选验证模型，
// 不需要额外给 llm 权限，也不需要暴露 api_key。
func (s *Server) xscanVerifyModels(w http.ResponseWriter, r *http.Request) {
	type modelOpt struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		Model  string `json:"model"`
		Format string `json:"format"`
	}
	out := []modelOpt{}
	rows, err := s.m.pg.Query(`SELECT id, name, model, format FROM llm_profiles
		WHERE api_key <> '' ORDER BY id`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var o modelOpt
			if rows.Scan(&o.ID, &o.Name, &o.Model, &o.Format) == nil {
				out = append(out, o)
			}
		}
	}
	// 自动模式会选谁：告诉前端，用户才知道"自动"意味着什么。
	auto := ""
	if p, _ := s.m.pg.ReportRoleProfile(); p != nil && p.APIKey != "" {
		auto = p.Model
	}
	writeJSON(w, 200, map[string]any{
		"models":              out,
		"auto_model":          auto,
		"selected_profile_id": s.xscanVerifyProfileSetting(),
	})
}

// xscanVerifySetModel 保存"验证用哪个模型"这一功能级总选项。
//
// 为什么是设置而不是每次请求参数：这是**整个 XSS 功能**的选项，换一次就一直生效，
// 下次打开页面、下次扫描、换空间都用同一个模型；否则每次都要重选，验证结论的
// 归因也会跟着漂移。
func (s *Server) xscanVerifySetModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProfileID int64 `json:"profile_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, 400, err.Error())
		return
	}
	if req.ProfileID > 0 {
		p, err := s.m.pg.ProfileByID(req.ProfileID)
		if err != nil || p == nil || strings.TrimSpace(p.APIKey) == "" {
			writeErr(w, 400, fmt.Sprintf("模型 %d 不存在或未配置 API Key", req.ProfileID))
			return
		}
	}
	if err := s.m.pg.SetSetting(xscanVerifyProfileKey, strconv.FormatInt(req.ProfileID, 10)); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "selected_profile_id": req.ProfileID})
}

// xscanVerifyStop 停止验证。
func (s *Server) xscanVerifyStop(w http.ResponseWriter, r *http.Request) {
	spaceID := requestSpaceID(r)
	if spaceID <= 0 {
		writeErr(w, 400, "缺少空间 id（X-Space-ID）")
		return
	}
	if err := s.xscan.StopVerify(spaceID); err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"job": s.xscan.verifySnapshot(spaceID)})
}

// xscanVerifyStatus 返回验证作业进度。
func (s *Server) xscanVerifyStatus(w http.ResponseWriter, r *http.Request) {
	spaceID := requestSpaceID(r)
	if spaceID <= 0 {
		writeErr(w, 400, "缺少空间 id（X-Space-ID）")
		return
	}
	writeJSON(w, 200, map[string]any{
		"job":     s.xscan.verifySnapshot(spaceID),
		"running": s.xscan.verifyRunning(spaceID),
	})
}
