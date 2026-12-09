package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"antifox/db"
)

// 扫描结束后的自动登记：用纯工具判据把候选写成漏洞，不经过任何大模型。
//
// 为什么要有这一步：扫描器已经把"发 payload → 看响应"这一步跑完了，命中是客观事实；
// 让模型再复述一遍既慢又不稳（网关超时/401/口径漂移）。所以默认在批量扫描跑完后，
// 直接用确定性规则把"确定会执行"的候选登记成漏洞，看板上立刻能看到结果。
//
// 判不了的（<script> 内、带引号属性值内、CSP 拦截、非 HTML 响应）保持 pending，
// 留给看板上的「验证」按钮走大模型/人工——那里才是模型真正有价值的地方。

const xscanAutoRegisterKey = "xscan_auto_register"

// AutoRegisterEnabled 读空间级开关，默认开启。
func (s *Server) xscanAutoRegisterEnabled() bool {
	v, ok, err := s.m.pg.GetSetting(xscanAutoRegisterKey)
	if err != nil || !ok || strings.TrimSpace(v) == "" {
		return true
	}
	return strings.TrimSpace(v) != "false" && strings.TrimSpace(v) != "0"
}

// XScanAutoResult 是一次自动登记的统计，用于回写到看板日志。
type XScanAutoResult struct {
	Total        int      `json:"total"`
	Registered   int      `json:"registered"`
	Rejected     int      `json:"rejected"`
	Inconclusive int      `json:"inconclusive"`
	Errors       []string `json:"errors,omitempty"`
}

// sanitizeUTF8 把任意字节串修成合法 UTF-8。
//
// 目标响应可能是 GBK/含二进制字节；Postgres 的 text 列会直接拒绝非法 UTF-8
// （invalid byte sequence for encoding "UTF8"）。这类错误以前会被静默忽略，
// 表现就是"漏洞建了、候选还 pending"，重跑还会再建一条重复漏洞。
func sanitizeUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

// AutoRegister 对该空间所有待验证候选跑一遍纯工具判据。
//
// 幂等：只处理 status='pending' 的候选，已登记过的不会被重复处理。
// 加锁是因为"增量登记"（扫描途中定时跑）和"收尾登记"（扫完跑）可能同时触发，
// 两边同时处理同一条候选会各建一条漏洞。
func (m *XScanManager) AutoRegister(spaceID int64) (XScanAutoResult, error) {
	m.autoMu.Lock()
	defer m.autoMu.Unlock()
	var res XScanAutoResult
	as := m.srv.m.pg.AssetsForSpace(spaceID)
	if as == nil {
		return res, fmt.Errorf("资产库不可用")
	}
	cands, err := as.PendingXSSCandidates(500)
	if err != nil {
		return res, err
	}
	if len(cands) == 0 {
		return res, nil
	}
	res.Total = len(cands)
	client := newXScanVerifyClient()
	ctx := context.Background()
	for _, c := range cands {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		probe := xscanProbeCandidate(ctx, client, c)
		j := judgeProbe(probe)
		j.Reason = sanitizeUTF8(j.Reason)
		evidence := sanitizeUTF8(fmt.Sprintf("%s\n重放：%s %s\n响应：HTTP %d\n命中片段：%s",
			j.Reason, probe.Method, probe.ReqURL, probe.StatusCode, clip(probe.Snippet, 300)))

		switch j.Verdict {
		case judgeVuln:
			fid, ferr := m.persistToolXSSFinding(as, c, probe, j, evidence)
			if ferr != nil {
				// 写失败不能谎称已登记：候选留在 pending，下次扫描/验证还能再来一次。
				res.Inconclusive++
				continue
			}
			if merr := as.MarkXSSCandidate(c.ID, db.XSSCandidateVerified, "工具判据："+j.Reason, evidence, fid); merr != nil {
				// 漏洞已建但状态没回写：下次会重复登记，所以这里必须如实记一笔。
				res.Errors = append(res.Errors, fmt.Sprintf("候选 #%d 状态回写失败：%v", c.ID, merr))
			}
			res.Registered++
		case judgeNotVuln:
			// 之前自动登记过、这次判否 → 收回那条漏洞，避免列表里留着已被否证的条目。
			if c.FindingID > 0 {
				_, _ = as.DB().DeleteStandaloneFinding(c.FindingID)
			}
			if merr := as.MarkXSSCandidate(c.ID, db.XSSCandidateRejected, "工具判据："+j.Reason, evidence, 0); merr != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("候选 #%d 状态回写失败：%v", c.ID, merr))
			}
			res.Rejected++
		default:
			// 判不了：保持 pending，等看板「验证」（模型/人工）。
			res.Inconclusive++
		}
	}
	return res, nil
}

// persistToolXSSFinding 把工具判定的命中写成空间级漏洞（worker=xscan-auto，可区分来源）。
func (m *XScanManager) persistToolXSSFinding(as *db.AssetStore, c *db.XSSCandidate, probe xscanProbe, j xscanToolVerdict, evidenceText string) (int64, error) {
	summary := fmt.Sprintf("反射型 XSS：%s 参数 %s 未做输出转义（工具判据确认）", shortURL(c.URL), c.Param)
	ev, _ := json.Marshal(map[string]any{
		"by":        "xscan-auto",
		"verdict":   j.Verdict,
		"reason":    j.Reason,
		"context":   j.Context,
		"detail":    sanitizeUTF8(evidenceText),
		"payload":   probe.Payload,
		"reflected": probe.Reflected,
		"status":    probe.StatusCode,
		"request":   probe.ReqURL,
		"csp":       probe.CSP,
		"source":    "XScan 基线扫描 → 工具判据自动登记（未使用大模型）",
	})
	anchors, _ := as.AssetIDsForURL(c.URL)
	spaceDB := as.DB()
	if spaceDB == nil {
		return 0, fmt.Errorf("空间数据库句柄不可用")
	}
	var fid int64
	if c.FindingID > 0 {
		// 复扫/重跑复用同一条漏洞，避免同一处堆出多条。
		if err := spaceDB.UpdateStandaloneFinding(c.FindingID, "反射型 XSS", "medium", summary, string(ev), anchors); err != nil {
			return 0, err
		}
		fid = c.FindingID
	} else {
		var err error
		fid, err = spaceDB.AddFinding(0, 0, "反射型 XSS", "medium", summary, string(ev), "xscan-auto", anchors)
		if err != nil {
			return 0, err
		}
	}
	level := db.EvidenceTextOnly
	if probe.Ran && probe.Reflected {
		level = db.EvidenceMachineVerified
	}
	_ = spaceDB.SetFindingEvidenceLevelByID(fid, level)
	// 工具判据只是"机器复核过反射"，**不是 AI 结论**：默认标成「AI 未验证」，
	// 等用户在看板上点「验证」由模型裁决后，才升级成 ai_confirmed / ai_rejected。
	_ = spaceDB.SetFindingVerifyState(fid, db.VerifyStateAIUnverified)
	return fid, nil
}

// ---------- HTTP ----------

// xscanAutoGet 读取"扫完自动登记"开关。
func (s *Server) xscanAutoGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"enabled": s.xscanAutoRegisterEnabled()})
}

// xscanAutoSet 保存开关。关掉后扫描结束不再自动登记，候选留在列表里等「验证」。
func (s *Server) xscanAutoSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	v := "false"
	if req.Enabled {
		v = "true"
	}
	if err := s.m.pg.SetSetting(xscanAutoRegisterKey, v); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": req.Enabled})
}

// xscanAutoRun 立即对现有待验证候选跑一遍工具判据。
//
// 存在的意义：已经扫过的空间不必为了"结果进看板"再扫一遍——
// 候选就在库里，直接判定+登记即可（也不调用任何模型）。
func (s *Server) xscanAutoRun(w http.ResponseWriter, r *http.Request) {
	spaceID := requestSpaceID(r)
	if spaceID <= 0 {
		writeErr(w, 400, "缺少空间 id（X-Space-ID）")
		return
	}
	if s.xscan.Running(spaceID) {
		writeErr(w, 409, "扫描进行中，等扫完再登记")
		return
	}
	res, err := s.xscan.AutoRegister(spaceID)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"result": res})
}

// runIncrementalRegister 在扫描途中周期性把"新扫出来的候选"登记成漏洞。
//
// 为什么需要它：收尾登记要等整个扫描进程退出，而真实站点上 100 个站点可能跑几小时——
// 前几批明明已经扫出反射点，看板「发现」却一直空着，看上去像没扫到东西。
// 这里每 20 秒登记一次，命中在 20 秒内就会出现在看板上。
//
// 注意：**AI 验证不在增量里跑**（那是要花 token 的），仍留在收尾统一执行；
// 用户想提前验证某一条，可以用候选列表里每行的「AI验证」按钮。
func (m *XScanManager) runIncrementalRegister(ctx context.Context, spaceID int64) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 开关每个 tick 都重新读：在扫描途中打开/关闭开关应当立刻生效，
			// 而不是"改完要重启扫描才算数"（那种行为会让用户以为开关坏了）。
			if !m.srv.xscanAutoRegisterEnabled() {
				continue
			}
			// 没候选时这次调用会在查询后立刻返回，开销很小。
			if r, err := m.AutoRegister(spaceID); err == nil && r.Registered > 0 {
				m.appendLog(spaceID, fmt.Sprintf("- 增量登记：新增漏洞 %d 条（AI 验证仍在扫完后统一执行）", r.Registered))
			}
		}
	}
}

// ---------- 扫完自动接 AI 验证 ----------

// xscanAutoVerifyKey 控制"扫描完成后是否自动开始 AI 验证"。
// 默认开启：扫完一批就自动判一批，用户不用盯着进度条等 100% 再手动点一次。
const xscanAutoVerifyKey = "xscan_auto_verify"

// autoVerifyEnabled 读开关，默认开启。
func (s *Server) xscanAutoVerifyEnabled() bool {
	v, ok, err := s.m.pg.GetSetting(xscanAutoVerifyKey)
	if err != nil || !ok || strings.TrimSpace(v) == "" {
		return true
	}
	return strings.TrimSpace(v) != "false" && strings.TrimSpace(v) != "0"
}

// autoVerifyAfterScan 在扫描**正常跑完**之后自动开始 AI 验证。
//
// 触发条件刻意写严：
//   - 只认正常结束（用户点停止、进程异常退出都不算）——半途的数据去判，结论不可靠；
//   - 必须有"待 AI 验证"的候选（pending 或工具登记但 AI 未判的），否则白跑一趟；
//   - 必须没有正在跑的验证任务（避免两个作业抢同一批候选）。
//
// 用已保存的"验证模型"（功能级总选项），与手动点「验证」走同一条链路，
// 所以自动跑出来的结论和手动跑完全一致，不存在两套口径。
func (m *XScanManager) autoVerifyAfterScan(spaceID int64) {
	if !m.srv.xscanAutoVerifyEnabled() {
		return
	}
	as := m.srv.m.pg.AssetsForSpace(spaceID)
	if as == nil {
		return
	}
	cands, err := as.CandidatesNeedingAIVerification(0)
	if err != nil {
		m.appendLog(spaceID, "- 自动 AI 验证跳过：读取候选失败 "+err.Error())
		return
	}
	if len(cands) == 0 {
		return
	}
	// 验证模型：用看板上保存的总选项；没设过就让链路自己挑（judgeWithChain 的兜底）。
	profileID := int64(m.srv.m.pg.GetInt(xscanVerifyProfileKey, 0))
	job, verr := m.StartVerify(spaceID, nil, 0, profileID)
	if verr != nil {
		// 常见原因：已有验证在跑、没有可用模型。如实写进扫描日志，别静默吞掉。
		m.appendLog(spaceID, "- 自动 AI 验证未启动："+verr.Error())
		return
	}
	m.appendLog(spaceID, fmt.Sprintf(
		"- 扫描完成，已自动开始 AI 验证：%d 条候选（模型 profile=%d）", job.Total, profileID))
}

// xscanAutoVerifyGet 读取"扫描完成是否自动接 AI 验证"开关。
func (s *Server) xscanAutoVerifyGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"enabled": s.xscanAutoVerifyEnabled()})
}

// xscanAutoVerifySet 保存该开关。
//
// 为什么要在界面上留入口：这两个开关（自动登记 / 自动 AI 验证）一旦只存在于数据库里、
// 界面上看不见，用户就再也没有办法把它改回来——真实踩过这个坑：
// 旧版界面上被关掉之后，自动登记就永久失效，看板上表现为"扫出候选但永远不生成漏洞"。
func (s *Server) xscanAutoVerifySet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	v := "false"
	if req.Enabled {
		v = "true"
	}
	if err := s.m.pg.SetSetting(xscanAutoVerifyKey, v); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": req.Enabled})
}
