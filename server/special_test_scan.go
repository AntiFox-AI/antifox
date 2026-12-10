package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"antifox/db"
)

// 专项测试：批量检测执行器。
// 独立于任务引擎：工具逐 host 执行 POC（脚本/HTTP 模板），判据不确定时交大模型兜底。
// 进度以 special_test_assets.status 为真相，支持停止与断点续跑。

type specialScanJob struct {
	TestID      int64    `json:"test_id"`
	RunID       int64    `json:"run_id"`
	State       string   `json:"state"` // idle|running|finished|stopped|error
	StartedAt   int64    `json:"started_at"`
	FinishedAt  int64    `json:"finished_at"`
	Total       int      `json:"total"`
	Done        int      `json:"done"`
	Hit         int      `json:"hit"`
	Clean       int      `json:"clean"`
	Unreachable int      `json:"unreachable"`
	Errors      int      `json:"errors"`
	Current     string   `json:"current"`
	LastLine    string   `json:"last_line"`
	Err         string   `json:"err,omitempty"`
	Logs        []string `json:"logs"`

	cancel context.CancelFunc
}

func (m *SpecialTestManager) scanSnapshot(testID int64) specialScanJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.scanJobs[testID]
	if !ok {
		return specialScanJob{TestID: testID, State: "idle", Logs: []string{}}
	}
	cp := *j
	cp.Logs = append([]string(nil), j.Logs...)
	cp.cancel = nil
	return cp
}

func (m *SpecialTestManager) scanLog(testID int64, format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.scanJobs[testID]
	if j == nil {
		return
	}
	j.Logs = append(j.Logs, line)
	if len(j.Logs) > 400 {
		j.Logs = j.Logs[len(j.Logs)-400:]
	}
	j.LastLine = line
}

func (m *SpecialTestManager) updateScan(testID int64, fn func(*specialScanJob)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.scanJobs[testID]; j != nil {
		fn(j)
	}
}

// StartScan 启动一次批量检测。mode: pending|all|retry_failed|ids。
func (m *SpecialTestManager) StartScan(testID int64, mode string, ids []int64) (specialScanJob, error) {
	m.mu.Lock()
	if j, ok := m.scanJobs[testID]; ok && j.State == "running" {
		m.mu.Unlock()
		return m.scanSnapshot(testID), fmt.Errorf("该专项已有检测任务在运行")
	}
	if j, ok := m.collectJobs[testID]; ok && j.State == "running" {
		m.mu.Unlock()
		return specialScanJob{}, fmt.Errorf("该专项正在收集资产，请先等待收集完成")
	}
	m.mu.Unlock()

	pg := m.srv.m.pg
	test, err := pg.GetSpecialTest(testID)
	if err != nil {
		return specialScanJob{}, err
	}
	if test == nil {
		return specialScanJob{}, fmt.Errorf("专项不存在")
	}
	if test.POCKind == "python" && strings.TrimSpace(test.POCScriptPath) == "" {
		return specialScanJob{}, fmt.Errorf("请先上传 POC 脚本")
	}
	if test.POCKind == "nl" {
		return specialScanJob{}, fmt.Errorf("自然语言 POC 不支持批量执行，请改用 Python 脚本或 HTTP 模板")
	}
	if err := pg.ResetRunningSpecialAssets(testID); err != nil {
		return specialScanJob{}, err
	}
	if mode == "" {
		mode = "pending"
	}
	assets, err := pg.ListSpecialAssetsForRun(testID, mode, ids, 0)
	if err != nil {
		return specialScanJob{}, err
	}
	if len(assets) == 0 {
		return specialScanJob{}, fmt.Errorf("没有可检测的资产（可能都已测过）")
	}
	run, err := pg.CreateSpecialRun(testID, "scan", "manual", len(assets))
	if err != nil {
		return specialScanJob{}, err
	}
	ctx, cancel := context.WithCancel(m.srv.ctx)
	job := &specialScanJob{
		TestID: testID, RunID: run.ID, State: "running", StartedAt: time.Now().Unix(),
		Total: len(assets), Logs: []string{}, cancel: cancel,
	}
	m.mu.Lock()
	m.scanJobs[testID] = job
	m.mu.Unlock()
	_ = pg.SetSpecialTestStatus(testID, "running")

	go m.runScan(ctx, testID, run.ID, test, assets)
	return m.scanSnapshot(testID), nil
}

func (m *SpecialTestManager) StopScan(testID int64) error {
	m.mu.Lock()
	j, ok := m.scanJobs[testID]
	if ok && j.State == "running" && j.cancel != nil {
		j.cancel()
	}
	m.mu.Unlock()
	return nil
}

func (m *SpecialTestManager) runScan(ctx context.Context, testID, runID int64, test *db.SpecialTest, assets []*db.SpecialTestAsset) {
	pg := m.srv.m.pg
	concurrency := test.Concurrency
	if concurrency <= 0 {
		concurrency = 8
	}
	if concurrency > 64 {
		concurrency = 64
	}
	var limiter *time.Ticker
	if test.RateLimit > 0 {
		interval := time.Second / time.Duration(test.RateLimit)
		if interval <= 0 {
			interval = time.Millisecond
		}
		limiter = time.NewTicker(interval)
		defer limiter.Stop()
	}
	ch := make(chan *db.SpecialTestAsset)
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for asset := range ch {
				if ctx.Err() != nil {
					continue
				}
				if limiter != nil {
					select {
					case <-limiter.C:
					case <-ctx.Done():
						return
					}
				}
				m.updateScan(testID, func(j *specialScanJob) { j.Current = asset.Host })
				_ = pg.MarkSpecialAssetRunning(asset.ID)
				status, targetURL, probe, verdict, evDir, errText := m.executeAssetWithRetry(ctx, test, asset)
				_ = pg.UpdateSpecialAssetResult(asset.ID, status, targetURL, probe, verdict, evDir)
				m.updateScan(testID, func(j *specialScanJob) {
					j.Done++
					switch status {
					case "hit":
						j.Hit++
					case "clean":
						j.Clean++
					case "unreachable":
						j.Unreachable++
					default:
						j.Errors++
					}
					if errText != "" {
						j.LastLine = fmt.Sprintf("%s → %s（%s）", asset.Host, status, errText)
					} else {
						j.LastLine = fmt.Sprintf("%s → %s", asset.Host, status)
					}
				})
				if j := m.scanSnapshot(testID); j.State == "running" {
					_ = pg.UpdateSpecialRunProgress(runID, j.Done, j.Hit, j.Clean, j.Unreachable, j.Errors)
				}
			}
		}()
	}
	for _, a := range assets {
		if ctx.Err() != nil {
			break
		}
		ch <- a
	}
	close(ch)
	wg.Wait()

	final := "finished"
	if ctx.Err() != nil {
		final = "stopped"
	}
	_ = pg.ResetRunningSpecialAssets(testID)
	var snap specialScanJob
	m.updateScan(testID, func(j *specialScanJob) {
		j.State = final
		j.FinishedAt = time.Now().Unix()
		j.Current = ""
		if final == "stopped" {
			j.Err = "检测已停止"
		}
		snap = *j
	})
	_ = pg.FinishSpecialRun(runID, final, strings.Join(append([]string(nil), snap.Logs...), "\n"))
	_ = pg.SetSpecialTestStatus(testID, "ready")
}

func (m *SpecialTestManager) executeAssetWithRetry(ctx context.Context, test *db.SpecialTest, asset *db.SpecialTestAsset) (status, targetURL string, probe, verdict map[string]any, evDir, errText string) {
	targetURL, ok := m.srv.resolveSpecialTarget(ctx, asset)
	if !ok {
		probe = map[string]any{"ran": false, "error": "https/http 均不可达"}
		verdict = map[string]any{"verdict": "inconclusive", "source": "tool", "reason": "目标不可达"}
		return "unreachable", "", probe, verdict, "", "unreachable"
	}
	attempts := test.MaxRetries + 1
	if attempts < 1 {
		attempts = 1
	}
	var out specialExecOutcome
	for i := 0; i < attempts; i++ {
		if ctx.Err() != nil {
			break
		}
		out = m.srv.executeSpecialPOC(ctx, test, asset, targetURL)
		if out.Err == "" {
			break
		}
		if i < attempts-1 {
			select {
			case <-time.After(time.Duration(300*(i+1)) * time.Millisecond):
			case <-ctx.Done():
			}
		}
	}
	probe = map[string]any{
		"ran": true, "kind": test.POCKind, "target": targetURL,
		"exit_code": out.ExitCode, "duration_ms": out.DurationMS,
		"stdout": clipSpecial(out.Stdout, 4000), "stderr": clipSpecial(out.Stderr, 2000),
		"detail": out.Detail,
	}
	if out.Err != "" {
		probe["error"] = out.Err
	}
	if out.Evidence != "" {
		probe["evidence"] = out.Evidence
	}

	status = "error"
	verdict = map[string]any{"verdict": "inconclusive", "source": "tool", "reason": out.Err}
	switch {
	case out.Err != "" && out.NetworkError:
		status = "unreachable"
		verdict["reason"] = out.Err
		errText = out.Err
	case out.Err != "":
		status = "error"
		verdict["reason"] = out.Err
		errText = out.Err
	case out.Hit:
		status = "hit"
		verdict = map[string]any{"verdict": "vuln", "source": "tool", "reason": out.Evidence, "title": out.Title, "detail": out.Detail}
	case !out.Inconclusive:
		status = "clean"
		verdict = map[string]any{"verdict": "not_vuln", "source": "tool", "reason": out.Evidence}
	default:
		// 判据不确定：按配置交大模型兜底。
		if test.LLMJudge {
			v, jerr := m.srv.judgeSpecialTest(ctx, m, test, asset, targetURL, probe)
			if jerr == nil && v != nil {
				verdict = v
				switch fmt.Sprint(v["verdict"]) {
				case "vuln":
					status = "hit"
				case "not_vuln":
					status = "clean"
				default:
					status = "error"
					errText = "模型判定 inconclusive"
				}
				break
			}
			if jerr != nil {
				verdict["reason"] = "模型裁决失败: " + jerr.Error()
				errText = "模型裁决失败"
			}
		} else {
			verdict["reason"] = "工具判据不确定且未启用模型兜底"
			errText = "inconclusive"
		}
		status = "error"
	}
	evDir = m.writeEvidenceDir(testIDOf(test), asset, probe, verdict, out.Stdout, out.Stderr)
	return status, targetURL, probe, verdict, evDir, errText
}

func testIDOf(t *db.SpecialTest) int64 {
	if t == nil {
		return 0
	}
	return t.ID
}

func (m *SpecialTestManager) writeEvidenceDir(testID int64, asset *db.SpecialTestAsset, probe, verdict map[string]any, stdout, stderr string) string {
	if testID <= 0 || asset == nil || asset.ID <= 0 {
		return ""
	}
	rel := filepath.Join("special-tests", strconv.FormatInt(testID, 10), "evidence", strconv.FormatInt(asset.ID, 10))
	abs := filepath.Join(m.srv.dataDir, rel)
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return ""
	}
	payload := map[string]any{"probe": probe, "verdict": verdict}
	if b, err := jsonMarshalPretty(payload); err == nil {
		_ = os.WriteFile(filepath.Join(abs, "result.json"), b, 0o644)
	}
	_ = os.WriteFile(filepath.Join(abs, "stdout.txt"), []byte(stdout), 0o644)
	_ = os.WriteFile(filepath.Join(abs, "stderr.txt"), []byte(stderr), 0o644)
	return rel
}

// resolveSpecialTarget 选择实际目标 URL：优先用资产自带 scheme，否则 https→http 探测。
func (s *Server) resolveSpecialTarget(ctx context.Context, asset *db.SpecialTestAsset) (string, bool) {
	if asset == nil {
		return "", false
	}
	if strings.TrimSpace(asset.URL) != "" && strings.Contains(asset.URL, "://") {
		return asset.URL, true
	}
	hostport := asset.Host
	if asset.Port > 0 {
		hostport = fmt.Sprintf("%s:%d", asset.Host, asset.Port)
	}
	client := &http.Client{
		Timeout:   6 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	for _, scheme := range []string{"https", "http"} {
		u := scheme + "://" + hostport
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; AntiFox-SpecialTest/1.0)")
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 32<<10))
			resp.Body.Close()
			return u, true
		}
		if ctx.Err() != nil {
			return "", false
		}
	}
	return "", false
}

func clipSpecial(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---------- 检测 HTTP 端点 ----------

func (s *Server) startSpecialScan(w http.ResponseWriter, r *http.Request) {
	// POC 脚本执行等价于宿主机代码执行，仅 admin 可触发。
	if !isAdmin(r) {
		writeErr(w, 403, "权限不足：仅管理员可执行 POC 脚本")
		return
	}
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	var in struct {
		Mode string  `json:"mode"`
		IDs  []int64 `json:"ids"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	job, err := s.special.StartScan(id, in.Mode, in.IDs)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"scan": job})
}

func (s *Server) stopSpecialScan(w http.ResponseWriter, r *http.Request) {
	id, ok := specialTestPathID(r)
	if !ok {
		writeErr(w, 400, "无效的专项 id")
		return
	}
	_ = s.special.StopScan(id)
	writeJSON(w, 200, map[string]any{"scan": s.special.scanSnapshot(id)})
}
