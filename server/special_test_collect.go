package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"antifox/db"
)

// 专项测试：订阅式资产收集器。
//
// 复用资产订阅的插件运行时（collectSubscriptionAssets / subscription_plugins/*.js）
// 与规范化逻辑，但结果只写入专项的候选暂存/资产表，不创建订阅记录、不写研究空间资产库。
// 根域作为查询变量：collector_query_template 里的 {{root_domain}} 会被逐个根域替换。

type specialCollectJob struct {
	TestID     int64    `json:"test_id"`
	RunID      int64    `json:"run_id"`
	State      string   `json:"state"` // idle|running|finished|stopped|error
	StartedAt  int64    `json:"started_at"`
	FinishedAt int64    `json:"finished_at"`
	RootsTotal int      `json:"roots_total"`
	RootsDone  int      `json:"roots_done"`
	Found      int      `json:"found"`
	New        int      `json:"new"`
	Duplicate  int      `json:"duplicate"`
	Excluded   int      `json:"excluded"`
	Invalid    int      `json:"invalid"`
	Failed     int      `json:"failed"`
	LastLine   string   `json:"last_line"`
	Err        string   `json:"err,omitempty"`
	Logs       []string `json:"logs"`

	cancel context.CancelFunc
}

func (m *SpecialTestManager) collectSnapshot(testID int64) specialCollectJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.collectJobs[testID]
	if !ok {
		return specialCollectJob{TestID: testID, State: "idle", Logs: []string{}}
	}
	cp := *j
	cp.Logs = append([]string(nil), j.Logs...)
	cp.cancel = nil
	return cp
}

func (m *SpecialTestManager) collectLog(testID int64, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.collectJobs[testID]
	if j == nil {
		return
	}
	j.Logs = append(j.Logs, line)
	if len(j.Logs) > 400 {
		j.Logs = j.Logs[len(j.Logs)-400:]
	}
	j.LastLine = line
}

func (m *SpecialTestManager) updateCollect(testID int64, fn func(*specialCollectJob)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.collectJobs[testID]; j != nil {
		fn(j)
	}
}

// StartCollect 启动一次根域收集。返回初始快照。
func (m *SpecialTestManager) StartCollect(testID int64) (specialCollectJob, error) {
	m.mu.Lock()
	if j, ok := m.collectJobs[testID]; ok && j.State == "running" {
		m.mu.Unlock()
		return m.collectSnapshot(testID), fmt.Errorf("该专项已有收集任务在运行")
	}
	if j, ok := m.scanJobs[testID]; ok && j.State == "running" {
		m.mu.Unlock()
		return specialCollectJob{}, fmt.Errorf("该专项正在检测，请先停止检测再收集")
	}
	m.mu.Unlock()

	pg := m.srv.m.pg
	test, err := pg.GetSpecialTest(testID)
	if err != nil {
		return specialCollectJob{}, err
	}
	if test == nil {
		return specialCollectJob{}, fmt.Errorf("专项不存在")
	}
	collectors := effectiveSpecialCollectors(test)
	if len(collectors) == 0 {
		return specialCollectJob{}, fmt.Errorf("请至少配置并启用一个数据源")
	}
	for i := range collectors {
		if strings.TrimSpace(collectors[i].Plugin) == "" {
			return specialCollectJob{}, fmt.Errorf("数据源 #%d 缺少插件", i+1)
		}
		if strings.TrimSpace(collectors[i].QueryTemplate) == "" {
			return specialCollectJob{}, fmt.Errorf("数据源 #%d（%s）缺少根域查询模板（需包含 {{root_domain}}）", i+1, collectors[i].Plugin)
		}
	}
	rules := parseSpecialScope(test.ScopeSyntax)
	roots := specialScopeBases(rules, false)
	excludes := specialScopeBases(rules, true)
	if len(roots) == 0 {
		return specialCollectJob{}, fmt.Errorf("根域语法为空：请先填写根域/通配符")
	}

	run, err := pg.CreateSpecialRun(testID, "collect", "manual", len(roots))
	if err != nil {
		return specialCollectJob{}, err
	}
	if err := pg.ClearSpecialCandidates(testID); err != nil {
		return specialCollectJob{}, err
	}
	ctx, cancel := context.WithCancel(m.srv.ctx)
	job := &specialCollectJob{
		TestID: testID, RunID: run.ID, State: "running", StartedAt: time.Now().Unix(),
		RootsTotal: len(roots), Logs: []string{}, cancel: cancel,
	}
	m.mu.Lock()
	m.collectJobs[testID] = job
	m.mu.Unlock()
	_ = pg.SetSpecialTestStatus(testID, "collecting")

	go m.runCollect(ctx, testID, run.ID, test, roots, excludes, collectors)
	return m.collectSnapshot(testID), nil
}

func (m *SpecialTestManager) StopCollect(testID int64) error {
	m.mu.Lock()
	j, ok := m.collectJobs[testID]
	if ok && j.State == "running" && j.cancel != nil {
		j.cancel()
	}
	m.mu.Unlock()
	return nil
}

// effectiveSpecialCollectors 返回启用中的数据源；无 collectors 时回退到旧单数据源字段。
func effectiveSpecialCollectors(test *db.SpecialTest) []db.SpecialTestCollector {
	if test == nil {
		return nil
	}
	out := make([]db.SpecialTestCollector, 0, len(test.Collectors)+1)
	if len(test.Collectors) > 0 {
		for _, c := range test.Collectors {
			if !c.Enabled {
				continue
			}
			c.Plugin = strings.ToLower(strings.TrimSpace(c.Plugin))
			c.QueryTemplate = strings.TrimSpace(c.QueryTemplate)
			if c.Config == nil {
				c.Config = map[string]any{}
			}
			if c.QueryTemplate == "" {
				if q, ok := c.Config["query"].(string); ok {
					c.QueryTemplate = strings.TrimSpace(q)
				}
			}
			out = append(out, c)
		}
		return out
	}
	if strings.TrimSpace(test.CollectorPlugin) != "" {
		cfg := test.CollectorConfig
		if cfg == nil {
			cfg = map[string]any{}
		}
		tmpl := strings.TrimSpace(test.CollectorQueryTemplate)
		if tmpl == "" {
			if q, ok := cfg["query"].(string); ok {
				tmpl = strings.TrimSpace(q)
			}
		}
		out = append(out, db.SpecialTestCollector{
			Plugin: strings.ToLower(strings.TrimSpace(test.CollectorPlugin)), Config: cfg, QueryTemplate: tmpl, Enabled: true,
		})
	}
	return out
}

func (m *SpecialTestManager) runCollect(ctx context.Context, testID, runID int64, test *db.SpecialTest, roots, excludes []string, collectors []db.SpecialTestCollector) {
	pg := m.srv.m.pg
	existing, _ := pg.ExistingSpecialAssetKeys(testID)
	seen := map[string]bool{}
	pending := make([]*db.SpecialTestCandidate, 0, 256)
	flush := func() {
		if len(pending) == 0 {
			return
		}
		if err := pg.InsertSpecialCandidates(testID, runID, pending); err != nil {
			m.collectLog(testID, "写入候选失败: %v", err)
		}
		pending = pending[:0]
	}

	finalState := "finished"
	for _, root := range roots {
		if ctx.Err() != nil {
			finalState = "stopped"
			break
		}
		foundThisRoot := 0
		for _, col := range collectors {
			if ctx.Err() != nil {
				finalState = "stopped"
				break
			}
			query := renderSpecialQuery(col.QueryTemplate, root)
			cfg := cloneAnyMap(col.Config)
			cfg["query"] = query
			m.collectLog(testID, "[%s][%s] 查询: %s", root, col.Plugin, query)
			assets, logs, err := collectSubscriptionAssets(ctx, col.Plugin, cfg)
			for _, l := range logs {
				m.collectLog(testID, "[%s][%s] %s", root, col.Plugin, l)
			}
			if err != nil {
				m.updateCollect(testID, func(j *specialCollectJob) { j.Failed++ })
				m.collectLog(testID, "[%s][%s] 收集失败: %v", root, col.Plugin, err)
				continue
			}
			for _, raw := range assets {
				if ctx.Err() != nil {
					finalState = "stopped"
					break
				}
				a, nerr := normalizeSubscriptionAsset(raw)
				if nerr != nil {
					m.updateCollect(testID, func(j *specialCollectJob) { j.Invalid++ })
					continue
				}
				host, port, rawURL, rootDomain, ok := specialTargetFromSubscriptionAsset(a)
				if !ok {
					m.updateCollect(testID, func(j *specialCollectJob) { j.Invalid++ })
					continue
				}
				foundThisRoot++
				key := specialAssetKey(host, port)
				state := "new"
				if len(roots) > 0 && !hostInAnyBase(host, roots) {
					state = "excluded"
				} else if hostInAnyBase(host, excludes) {
					state = "excluded"
				} else if existing[key] || seen[key] {
					state = "duplicate"
				}
				seen[key] = true
				switch state {
				case "new":
					m.updateCollect(testID, func(j *specialCollectJob) { j.New++ })
				case "duplicate":
					m.updateCollect(testID, func(j *specialCollectJob) { j.Duplicate++ })
				case "excluded":
					m.updateCollect(testID, func(j *specialCollectJob) { j.Excluded++ })
				}
				if rootDomain == "" {
					rootDomain = specialRootDomain(host)
				}
				pending = append(pending, &db.SpecialTestCandidate{
					TestID: testID, RunID: runID, AssetKey: key, Host: host, Port: port,
					RootDomain: rootDomain, Source: "collect:" + col.Plugin, State: state,
					Payload: map[string]any{
						"type": a.Type, "url": rawURL, "plugin": col.Plugin,
						"tech": a.Technologies, "status_code": a.StatusCode, "title": a.PageTitle,
					},
				})
				if len(pending) >= 200 {
					flush()
				}
			}
		}
		m.updateCollect(testID, func(j *specialCollectJob) {
			j.RootsDone++
			j.Found += foundThisRoot
		})
		m.collectLog(testID, "[%s] 完成：合并 %d 个资产", root, foundThisRoot)
	}
	flush()

	var summary specialCollectJob
	m.updateCollect(testID, func(j *specialCollectJob) {
		j.State = finalState
		j.FinishedAt = time.Now().Unix()
		summary = *j
		if ctx.Err() != nil && finalState == "stopped" {
			j.Err = "收集已停止"
		}
	})
	logText := strings.Join(append([]string(nil), summary.Logs...), "\n")
	_ = pg.FinishSpecialRun(runID, mapCollectStatus(finalState), logText)
	_ = pg.SetSpecialTestStatus(testID, "ready")
}

func mapCollectStatus(state string) string {
	switch state {
	case "finished":
		return "finished"
	case "stopped":
		return "stopped"
	default:
		return "error"
	}
}

func renderSpecialQuery(template, root string) string {
	r := strings.NewReplacer(
		"{{root_domain}}", root,
		"{{domain}}", root,
		"{root_domain}", root,
		"{domain}", root,
	)
	return strings.TrimSpace(r.Replace(template))
}

func cloneAnyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// specialTargetFromSubscriptionAsset 从订阅资产提取 host/port/url/根域。
func specialTargetFromSubscriptionAsset(a subscriptionAsset) (host string, port int, rawURL, rootDomain string, ok bool) {
	rootDomain = strings.TrimSpace(a.RootDomain)
	if strings.TrimSpace(a.URL) != "" {
		if u, err := url.Parse(a.URL); err == nil && u.Hostname() != "" {
			host = strings.ToLower(u.Hostname())
			if p := u.Port(); p != "" {
				port = atoiDefault(p, 0)
			}
			rawURL = a.URL
		}
	}
	if host == "" && strings.TrimSpace(a.Domain) != "" {
		host = strings.ToLower(strings.TrimSpace(a.Domain))
		port = a.Port
	}
	if host == "" && strings.TrimSpace(a.IP) != "" {
		host = strings.ToLower(strings.TrimSpace(a.IP))
		port = a.Port
	}
	if host == "" || !validSpecialHost(host) {
		return "", 0, "", "", false
	}
	if port < 0 || port > 65535 {
		port = 0
	}
	return host, port, rawURL, rootDomain, true
}

// ---------- 收集 HTTP 端点 ----------

func (s *Server) startSpecialCollect(w http.ResponseWriter, r *http.Request) {
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	job, err := s.special.StartCollect(id)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"collect": job})
}

func (s *Server) specialCollectStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	writeJSON(w, 200, map[string]any{"collect": s.special.collectSnapshot(id)})
}

func (s *Server) stopSpecialCollect(w http.ResponseWriter, r *http.Request) {
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	_ = s.special.StopCollect(id)
	writeJSON(w, 200, map[string]any{"collect": s.special.collectSnapshot(id)})
}

func (s *Server) listSpecialCandidates(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	q := r.URL.Query()
	state := strings.TrimSpace(q.Get("state"))
	limit := atoiDefault(q.Get("limit"), 100)
	offset := atoiDefault(q.Get("offset"), 0)
	items, total, err := pg.ListSpecialCandidates(id, state, limit, offset)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	counts, _ := pg.SpecialCandidateCounts(id)
	writeJSON(w, 200, map[string]any{"items": items, "total": total, "counts": counts})
}

func (s *Server) confirmSpecialCandidates(w http.ResponseWriter, r *http.Request) {
	pg := s.specialPG(w)
	if pg == nil {
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	inserted, err := pg.ConfirmSpecialCandidates(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	counts, _ := pg.SpecialAssetCounts(id)
	_ = pg.SetSpecialTestStatus(id, "ready")
	writeJSON(w, 200, map[string]any{"inserted": inserted, "asset_counts": counts})
}
