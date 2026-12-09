package server

// Human-grade .docx report: async pipeline (AI narrative + python-docx) layered
// on top of the existing Markdown quick-view. POST /generate kicks off generation,
// GET /status polls, GET /download serves the finished file. All per-task, in-memory.

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"antifox/db"
	"antifox/report"
)

type reportJob struct {
	Status    string    `json:"status"` // generating | done | failed
	Filename  string    `json:"filename,omitempty"`
	Files     []string  `json:"files,omitempty"` // 本次产出的全部文件（默认同时出 MD + JSON）
	Error     string    `json:"error,omitempty"`
	StartedAt time.Time `json:"started_at"`
	path      string    // absolute path (not serialized)
}

// POST /api/report/generate?task=&company=&client=&title= — start async docx build.
func (s *Server) generateReport(w http.ResponseWriter, r *http.Request) {
	t := s.resolveTask(r, r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "no active task")
		return
	}
	s.reportMu.Lock()
	if j := s.reportJobs[t.ID]; j != nil && j.Status == "generating" {
		snap := *j // copy under lock; the goroutine mutates *j concurrently
		s.reportMu.Unlock()
		writeJSON(w, 200, snap)
		return
	}
	job := &reportJob{Status: "generating", StartedAt: time.Now()}
	s.reportJobs[t.ID] = job
	snap := *job
	s.reportMu.Unlock()

	in, inputErr := s.buildReportInput(t, r.URL.Query())
	if inputErr != nil {
		s.reportMu.Lock()
		job.Status = "failed"
		job.Error = inputErr.Error()
		s.reportMu.Unlock()
		writeJSON(w, 500, job)
		return
	}
	taskID := t.ID
	taskDesc := t.Description
	pg := s.m.pg.ForSpace(t.SpaceID)
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format"))) // ""/docx | md
	go func() {
		// A panic in the builder must not leave the job stuck in "generating" forever.
		defer func() {
			if rec := recover(); rec != nil {
				s.reportMu.Lock()
				job.Status = "failed"
				job.Error = fmt.Sprintf("报告生成异常：%v", rec)
				s.reportMu.Unlock()
			}
		}()
		// 交付格式：默认**同时**产出 Markdown（zip：report.md + 证据图）与 JSON（机器可读）。
		// 只出 MD 的话，下游要拿数据得去解析 Markdown；只出 JSON 的话，人不方便直接看。
		// 显式传 format=md / json / docx 时才只要那一种。
		var outPath string
		var err error
		var extras []string
		dir := filepath.Join(s.dataDir, "reports")
		switch format {
		case "md", "markdown":
			outPath, err = report.GenerateMarkdownFile(s.ctx, pg, in, dir, taskID)
		case "json":
			outPath, err = report.GenerateJSONFile(s.ctx, pg, in, dir, taskID)
		case "docx", "word":
			outPath, err = report.GenerateDocx(s.ctx, pg, in, dir, taskID)
		default:
			outPath, err = report.GenerateMarkdownFile(s.ctx, pg, in, dir, taskID)
			if err == nil {
				var jp string
				if jp, err = report.GenerateJSONFile(s.ctx, pg, in, dir, taskID); err == nil {
					extras = append(extras, jp)
				}
			}
		}
		s.reportMu.Lock()
		if err != nil {
			job.Status = "failed"
			job.Error = err.Error()
			s.reportMu.Unlock()
			return
		}
		job.Status = "done"
		job.path = outPath
		job.Filename = filepath.Base(outPath)
		job.Files = append([]string{filepath.Base(outPath)}, baseNames(extras)...)
		s.reportMu.Unlock()
		// persist to the reports list (report management page)
		var size int64
		if fi, e := os.Stat(outPath); e == nil {
			size = fi.Size()
		}
		tid, _ := strconv.ParseInt(taskID, 10, 64)
		_, _ = pg.AddReport(tid, taskDesc, filepath.Base(outPath), outPath, size, in.CompanyName)
		for _, p := range extras {
			var esz int64
			if fi, e := os.Stat(p); e == nil {
				esz = fi.Size()
			}
			_, _ = pg.AddReport(tid, taskDesc, filepath.Base(p), p, esz, in.CompanyName)
		}
	}()
	writeJSON(w, 202, snap)
}

// GET /api/report/status?task= — poll async generation state.
func (s *Server) reportStatus(w http.ResponseWriter, r *http.Request) {
	t := s.resolveTask(r, r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "no active task")
		return
	}
	s.reportMu.Lock()
	job := s.reportJobs[t.ID]
	if job == nil {
		s.reportMu.Unlock()
		writeJSON(w, 200, map[string]any{"status": "idle"})
		return
	}
	snap := *job // copy under lock; the goroutine may be mutating *job
	s.reportMu.Unlock()
	writeJSON(w, 200, snap)
}

// GET /api/report/download?task= — stream the finished .docx.
func (s *Server) downloadReport(w http.ResponseWriter, r *http.Request) {
	t := s.resolveTask(r, r.URL.Query().Get("task"))
	if t == nil {
		writeErr(w, 404, "no active task")
		return
	}
	s.reportMu.Lock()
	job := s.reportJobs[t.ID]
	var status, path, filename string
	if job != nil {
		status, path, filename = job.Status, job.path, job.Filename
	}
	s.reportMu.Unlock()
	if job == nil || status != "done" || path == "" {
		writeErr(w, 404, "报告尚未生成")
		return
	}
	w.Header().Set("Content-Type", reportContentType(path))
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	http.ServeFile(w, r, path)
}

// reportContentType 按扩展名给出报告下载的 MIME（支持 .docx / .md / .zip[MD 交付包]）。
func reportContentType(path string) string {
	switch {
	case strings.HasSuffix(strings.ToLower(path), ".zip"):
		return "application/zip"
	case strings.HasSuffix(strings.ToLower(path), ".md"):
		return "text/markdown; charset=utf-8"
	default:
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	}
}

// buildReportInput flattens the task's confirmed findings + global asset counts
// into the report input, with optional query overrides for the cover metadata.
// filterReportFindingNodes applies the default R4 evidence gate before report enrichment.
// Empty/missing evidence_level is conservatively text_only so legacy textual claims do not
// silently become customer-deliverable verified findings. Explicit includeUnverified overrides it.
func filterReportFindingNodes(nodes []*db.Node, levels map[int64]string, includeUnverified bool, idFilter map[int64]bool) []*db.Node {
	out := make([]*db.Node, 0, len(nodes))
	for _, n := range nodes {
		if n == nil {
			continue
		}
		if idFilter != nil && !idFilter[n.ID] {
			continue
		}
		if !includeUnverified && levels[n.ID] != db.EvidenceMachineVerified {
			continue
		}
		out = append(out, n)
	}
	return out
}

func (s *Server) buildReportInput(t *Task, q map[string][]string) (*report.GenInput, error) {
	pg := s.m.pg.ForSpace(t.SpaceID)
	get := func(k string) string {
		if v := q[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	// Optional named template: preset cover/org metadata + default language.
	var tmpl *db.ReportTemplate
	if tid, _ := strconv.ParseInt(get("template_id"), 10, 64); tid > 0 {
		tmpl, _ = pg.GetReportTemplate(tid)
	}
	locale := get("locale") // "" | zh-CN | zh-TW | en-US
	if locale == "" && tmpl != nil {
		locale = tmpl.Locale
	}
	// Only reuse the persisted (Chinese) enrichment for zh-CN reports; for zh-TW/
	// en-US we regenerate per-finding so the whole report is in the target language.
	reuseEnrichment := locale == "" || strings.EqualFold(locale, "zh-CN")
	// Optional subset: ?finding_ids=12,15,18 selects specific findings (node IDs).
	idFilter := parseInt64Set(get("finding_ids"))

	nodes, _ := t.Store.ListByKind(db.KindFinding, 500)
	// R4：仅默认收录 evidence_level=machine_verified 的 finding。
	// 历史 finding 的 evidence_level 为空时保守视为 text_only（须显式 include_unverified 才导出），
	// 防止旧的纯文字误报在升级后悄悄进入客户报告。
	includeUnverified := strings.EqualFold(get("include_unverified"), "true")
	levels := map[int64]string{}
	if !includeUnverified {
		var levelErr error
		levels, levelErr = pg.FindingEvidenceLevels()
		if levelErr != nil {
			// Fail closed：不能查询证据等级时，不应静默造一份空报告或绕过验证门槛。
			log.Printf("[report] evidence level 查询失败，拒绝生成报告: %v", levelErr)
			return nil, fmt.Errorf("读取漏洞证据等级失败，拒绝生成未经核验的报告：%w", levelErr)
		}
	}
	nodes = filterReportFindingNodes(nodes, levels, includeUnverified, idFilter)
	findings := make([]report.FindingInput, 0, len(nodes))
	for _, n := range nodes {
		var p struct {
			VulnClass string `json:"vulnclass"`
			Severity  string `json:"severity"`
			Summary   string `json:"summary"`
			Evidence  struct {
				PoC string `json:"poc"`
			} `json:"evidence"`
			Reproduction json.RawMessage `json:"reproduction"` // 就地记录的结构化复现过程(可空)
		}
		_ = json.Unmarshal(n.Payload, &p)
		fi := report.FindingInput{
			NodeID:    n.ID,
			VulnClass: p.VulnClass, Severity: p.Severity, Summary: p.Summary,
			PoC: p.Evidence.PoC, CreatedAt: n.CreatedAt,
			Reproduction: p.Reproduction, // authoritative test_process — rendered verbatim, AI skips rebuild
		}
		// Reuse persisted enrichment (from the findings page "AI 分析") so the report
		// is consistent with what the user reviewed and skips a redundant LLM call.
		if enr, _ := pg.GetFindingEnrichment(n.ID); enr != nil {
			if reuseEnrichment {
				fi.Enrichment = reportEnrichmentFromDB(enr)
			}
			if strings.TrimSpace(enr.Severity) != "" {
				fi.Severity = enr.Severity // honor human severity override (language-agnostic)
			}
		}
		// No persisted enrichment to reuse (fresh finding, or zh-TW/en-US
		// regeneration) → ground the on-the-fly narrative in the real work
		// transcript, same as the findings-page "AI 分析".
		if fi.Enrichment == nil {
			fi.Transcript = pg.FindingSourceTranscript(n.ID, 40000)
		}
		findings = append(findings, fi)
	}
	counts := map[string]int{}
	if a := pg.AssetsForSpace(t.SpaceID); a != nil {
		if c, err := a.CountsByType(); err == nil {
			counts = c
		}
	}
	// 项目名(封面/标题)用【短任务名】，绝不用整段描述——否则用户把目标系统清单写进
	// 描述时会被灌进封面"项目名称"、撑爆封面(整段描述当标题会很乱)。完整描述另经 Scope 喂 AI。
	project := defaultStrSrv(t.Name, "渗透测试项目")
	if len([]rune(project)) > 40 { // 名称异常长(误填清单)→ 回退,别撑爆封面
		project = "渗透测试项目"
	}

	// Resolve org-level cover metadata. Precedence: explicit query param >
	// selected template > singleton report settings > built-in default.
	rs, _ := pg.GetReportSettings()
	var personnel []report.PersonInput
	companyName, companyEn, cvss, logoRel := "", "", "3.1", ""
	if rs != nil {
		_ = json.Unmarshal(rs.Personnel, &personnel)
		companyName, companyEn = rs.CompanyName, rs.CompanyNameEn
		cvss = defaultStrSrv(rs.CVSSVersion, "3.1")
		logoRel = rs.LogoPath
	}
	if tmpl != nil {
		if strings.TrimSpace(tmpl.CompanyName) != "" {
			companyName = tmpl.CompanyName
		}
		if strings.TrimSpace(tmpl.CompanyNameEn) != "" {
			companyEn = tmpl.CompanyNameEn
		}
		cvss = defaultStrSrv(tmpl.CVSSVersion, cvss)
		if strings.TrimSpace(tmpl.LogoPath) != "" {
			logoRel = tmpl.LogoPath
		}
		var tp []report.PersonInput
		if json.Unmarshal(tmpl.Personnel, &tp) == nil && len(tp) > 0 {
			personnel = tp
		}
	}
	logoPath := ""
	if strings.TrimSpace(logoRel) != "" {
		logoPath = filepath.Join(s.dataDir, logoRel) // stored relative → absolute for python
	}
	return &report.GenInput{
		CompanyName:   defaultStrSrv(get("company"), companyName),
		CompanyNameEn: companyEn,
		ClientName:    get("client"),
		ProjectName:   defaultStrSrv(get("project"), project),
		Scope:         strings.TrimSpace(t.Description), // 完整目标系统清单/范围→喂 AI 叙述,不上封面

		ReportTitle:       get("title"), // empty → BuildDoc applies locale-aware "<project> <报告词>"
		Version:           defaultStrSrv(get("version"), "V1.0"),
		Locale:            defaultStrSrv(locale, "zh-CN"),
		CVSSVersion:       cvss,
		LogoPath:          logoPath,
		Personnel:         personnel,
		Findings:          findings,
		IncludeUnverified: includeUnverified,
		AssetCounts:       counts,
		SkillDir:          s.skillDir,
		DataDir:           s.dataDir, // 用于客户报告脱敏内部 scratch 路径
	}, nil
}

func defaultStrSrv(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return v
}

// parseInt64Set parses "12,15,18" into a set. Returns nil when empty so callers
// treat "no filter" as "all findings".
func parseInt64Set(csv string) map[int64]bool {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return nil
	}
	set := map[int64]bool{}
	for _, p := range strings.Split(csv, ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil {
			set[id] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// baseNames 取一批路径的文件名（报告列表/接口只暴露文件名，不暴露服务器绝对路径）。
func baseNames(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, filepath.Base(p))
	}
	return out
}
