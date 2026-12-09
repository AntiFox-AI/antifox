package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// XScan 模块：XSS 基线扫描的**独立执行器**，不经过大模型。
//
// 为什么必须和大模型解耦：
//  1. 基线扫描是纯机械动作（爬虫 + 反射探测），让模型"决定要不要扫、传什么参数"
//     只会引入不确定性：实测出现过大模型漏派、传错 space、把扫描结果当漏洞上报。
//  2. 扫描是长任务（一个空间几小时），塞在 worker 的意图生命周期里会被步数上限/
//     任务超时截断，扫到一半就断，进度全丢。
//  3. 进度必须以数据库为真相：assets.xss_scanned_at 由扫描器自己写回，看板读同一份
//     数据，因此平台显示扫过哪些 host 与工具实际扫过的永远一致。
//
// 本模块只做三件事：拉起扫描器进程、把它的输出收进环形缓冲、按 space 维护作业状态。
// 扫描器本身仍是 data/xss/bin/xss_scan.py（内部调 xscan 二进制），行为不变。

const (
	xscanStateIdle     = "idle"
	xscanStateRunning  = "running"
	xscanStateStopped  = "stopped"
	xscanStateFinished = "finished"
	xscanStateError    = "error"

	xscanMaxLogLines = 400
)

// xscanJob 是一个空间当前的扫描作业。运行期驻留内存，同时落盘到
// spaces/<id>/xss/job.json：进度以 DB 为真相，日志与终态则以磁盘为真相，
// 服务重启后看板仍能看到"上一次扫描跑了什么、结果如何"，而不是变成空白。
type xscanJob struct {
	SpaceID     int64  `json:"space_id"`
	State       string `json:"state"`
	StartedAt   int64  `json:"started_at"`
	FinishedAt  int64  `json:"finished_at"`
	Max         int    `json:"max"`
	RetryFailed bool   `json:"retry_failed"`
	// 进度锚点：本轮"要扫多少 host"和"开始时已经扫过多少"。
	// 百分比 = (当前已扫 - StartScanned) / TargetHosts，这样无论用 --max 限制多少，
	// 进度条都从 0% 走到 100%，而不是在整个空间的几千里显得纹丝不动。
	TargetHosts  int      `json:"target_hosts"`
	StartScanned int      `json:"start_scanned"`
	TotalHosts   int      `json:"total_hosts"` // 该空间 host 总数（用于展示 X / Y host）
	ResetCounts  any      `json:"reset_counts,omitempty"`
	Command      string   `json:"command"`
	LastLine     string   `json:"last_line"`
	Err          string   `json:"err,omitempty"`
	Logs         []string `json:"logs"`

	cancel context.CancelFunc
	// incrCancel 停掉"增量登记"协程（作业结束/停止时调用）。
	incrCancel context.CancelFunc
}

// XScanManager 按空间维护扫描作业，同一空间同时只允许一个（避免两个 xscan 抢同一个
// 出口并发和同一批 host，互相把进度写乱）。
type XScanManager struct {
	srv   *Server
	mu    sync.Mutex
	jobs  map[int64]*xscanJob
	vjobs map[int64]*xscanVerifyJob // 候选验证作业（工具取证 + 大模型裁决）
	// 上次验证成功的 LLM profile：粘住它，避免每条候选都先撞一遍不可用的网关。
	prefProfile int64
	// autoMu 串行化"工具判据登记"：增量登记与收尾登记可能并发触发。
	autoMu sync.Mutex
	// persistMu 串行化作业状态落盘，避免收尾与逐行追加同时 rename 抢同一路径。
	persistMu sync.Mutex
}

func newXScanManager(s *Server) *XScanManager {
	return &XScanManager{srv: s, jobs: map[int64]*xscanJob{}, vjobs: map[int64]*xscanVerifyJob{}}
}

// jobStatePath 是本空间扫描作业的持久化位置。放在 spaces/<id>/xss/ 下，
// 与扫描结果（findings.jsonl、raw/）同目录，便于一起备份与清理。
func (s *Server) xscanJobStatePath(spaceID int64) string {
	return filepath.Join(s.dataDir, "spaces", strconv.FormatInt(spaceID, 10), "xss", "job.json")
}

// persistJob 把作业快照原子写盘（临时文件 + rename），避免崩溃时留下半个 JSON。
// 调用方必须持有 m.mu：序列化期间字段不能被子协程并发修改。
// 写失败只记日志：日志持久化是"更好用"，不该反过来让扫描本身失败。
func (m *XScanManager) persistJob(job *xscanJob) {
	if m.srv == nil || m.srv.dataDir == "" || job == nil || job.SpaceID <= 0 {
		return
	}
	path := m.srv.xscanJobStatePath(job.SpaceID)
	data, err := json.Marshal(job)
	if err != nil {
		log.Printf("[xscan] 序列化作业状态失败: %v", err)
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("[xscan] 创建作业状态目录失败: %v", err)
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		log.Printf("[xscan] 写作业状态失败: %v", err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		log.Printf("[xscan] 替换作业状态失败: %v", err)
	}
}

// loadPersistedJob 读取上次落盘的作业（无文件时返回 nil）。
// 重启时上一轮很可能停在 running：进程已经没了，必须如实标成"中断"，
// 否则看板会一直显示"扫描中"，而且 Start 也会被这个幽灵作业挡住。
func (m *XScanManager) loadPersistedJob(spaceID int64) *xscanJob {
	if m.srv == nil || m.srv.dataDir == "" || spaceID <= 0 {
		return nil
	}
	data, err := os.ReadFile(m.srv.xscanJobStatePath(spaceID))
	if err != nil {
		return nil
	}
	var job xscanJob
	if err := json.Unmarshal(data, &job); err != nil {
		log.Printf("[xscan] 读取历史作业状态失败（忽略）: %v", err)
		return nil
	}
	job.SpaceID = spaceID
	job.cancel = nil
	job.incrCancel = nil
	if job.Logs == nil {
		job.Logs = []string{}
	}
	if job.State == xscanStateRunning {
		job.State = xscanStateError
		job.Err = "扫描中断（服务重启）"
		if job.FinishedAt == 0 {
			job.FinishedAt = job.StartedAt
		}
		job.Logs = append(job.Logs, "- ⚠️ 扫描进程随服务重启而中断；已扫描的进度已写入数据库，可重新开始继续。")
		if len(job.Logs) > xscanMaxLogLines {
			job.Logs = job.Logs[len(job.Logs)-xscanMaxLogLines:]
		}
	}
	return &job
}

// snapshot 返回某空间作业的深拷贝（无作业时给出 idle 视图）。
// 内存里没有作业时先尝试读盘：服务重启后用户打开看板，看到的是上一轮的日志和终态，
// 而不是"什么都没有"。
func (m *XScanManager) snapshot(spaceID int64) xscanJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[spaceID]
	if !ok {
		if p := m.loadPersistedJob(spaceID); p != nil {
			m.jobs[spaceID] = p
			j, ok = p, true
		}
	}
	if !ok {
		return xscanJob{SpaceID: spaceID, State: xscanStateIdle, Logs: []string{}}
	}
	cp := *j
	cp.Logs = append([]string(nil), j.Logs...)
	cp.cancel = nil
	cp.incrCancel = nil
	return cp
}

// Running 报告该空间是否有扫描在跑（看板与任务状态提示用）。
func (m *XScanManager) Running(spaceID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[spaceID]
	return ok && j.State == xscanStateRunning
}

// scriptPath 返回扫描包装器的绝对路径（随 dataDir 走，不依赖启动目录）。
func (s *Server) xscanScriptPath() string {
	return filepath.Join(s.dataDir, "xss", "bin", "xss_scan.py")
}

// Start 拉起一次基线扫描。scope=0 表示扫全部未扫 host（模块默认行为）。
//
// 参数刻意保持极简：调用方（看板按钮）只需要决定"扫哪个空间、扫多少、要不要重试失败的"，
// 不需要也不允许传任意命令行 —— 这是与"让模型自由拼命令"的关键区别。
func (m *XScanManager) Start(spaceID int64, maxN int, retryFailed bool) (xscanJob, error) {
	if spaceID <= 0 {
		return xscanJob{}, errors.New("缺少空间 id")
	}
	m.mu.Lock()
	if j, ok := m.jobs[spaceID]; ok && j.State == xscanStateRunning {
		cp := *j
		cp.cancel = nil
		m.mu.Unlock()
		return cp, fmt.Errorf("空间 %d 已有扫描在运行中", spaceID)
	}
	m.mu.Unlock()

	script := m.srv.xscanScriptPath()
	if _, err := os.Stat(script); err != nil {
		return xscanJob{}, fmt.Errorf("扫描器未安装：找不到 %s（%v）", script, err)
	}
	interp := m.srv.pythonInterpreter()
	if interp == "" {
		return xscanJob{}, errors.New("未配置且未检测到 python 解释器，无法运行扫描器")
	}

	// -u：无缓冲。python 输出到管道时默认块缓冲（8KB），不加这个看板在整个扫描期间
	// 一行日志都收不到，只在进程退出时一次性冲出来——这正是"点了开始扫描但一直没日志"的原因。
	args := []string{"-u", script, "--space", strconv.FormatInt(spaceID, 10)}
	if maxN > 0 {
		args = append(args, "--max", strconv.Itoa(maxN))
	}
	if retryFailed {
		args = append(args, "--retry-failed")
	}
	// 每批站点数：批量扫描的进度粒度。设 1 时每扫完一个站点就回写一次进度。
	chunkN := m.wrapperChunk()
	args = append(args, "--chunk", strconv.Itoa(chunkN))
	// 单站点上限：防止个别爬不完的站点堵死整个空间队列。
	args = append(args, "--site-timeout", strconv.Itoa(m.wrapperInt("site_timeout", 3600)))

	// 进度锚点：本轮目标 = min(max, 未扫数)，起点 = 当前已扫数。
	target, startScanned, totalHosts := 0, 0, 0
	if as := m.srv.m.pg.AssetsForSpace(spaceID); as != nil {
		if p, err := as.XScanProgress(); err == nil {
			target = p.UnscannedHosts
			startScanned = p.ScannedHosts
			totalHosts = p.TotalHosts
			if retryFailed {
				target += p.Failed // 重试失败的那批也在本轮目标里
			}
			if maxN > 0 && maxN < target {
				target = maxN
			}
		}
	}

	ctx, cancel := context.WithCancel(m.srv.ctx)
	job := &xscanJob{
		SpaceID:      spaceID,
		State:        xscanStateRunning,
		StartedAt:    time.Now().Unix(),
		Max:          maxN,
		RetryFailed:  retryFailed,
		Command:      interp + " " + strings.Join(args, " "),
		TargetHosts:  target,
		StartScanned: startScanned,
		TotalHosts:   totalHosts,
		cancel:       cancel,
	}
	m.mu.Lock()
	job.Logs = []string{fmt.Sprintf("- 已启动扫描器（max=%d retry_failed=%v），等待输出…", maxN, retryFailed)}
	m.jobs[spaceID] = job
	m.persistJob(job)
	m.mu.Unlock()

	go m.run(ctx, job, interp, args)
	log.Printf("[xscan] 空间 %d 开始基线扫描（max=%d retry_failed=%v）", spaceID, maxN, retryFailed)
	return m.snapshot(spaceID), nil
}

// run 执行扫描进程并把输出逐行收进环形缓冲。
func (m *XScanManager) run(ctx context.Context, job *xscanJob, interp string, args []string) {
	cmd := exec.CommandContext(ctx, interp, args...)
	cmd.Dir = m.srv.dataDir // 结果落盘按空间隔离到 data/spaces/N/xss，与 cwd 无关
	// 把看板上调过的参数以 JSON 注入：包装器据此 patch 临时的 config.yaml。
	// 不直接改仓库里的 config.yaml——那是基线，被改脏后"恢复默认"就说不清了。
	cmd.Env = append(os.Environ(), "PYTHONUNBUFFERED=1")
	if ov := m.overridesForScan(); len(ov) > 0 {
		if b, err := json.Marshal(ov); err == nil {
			cmd.Env = append(cmd.Env, "ANTIFOX_XSCAN_OVERRIDES="+string(b))
		}
	}
	// 独立进程组：停止时连同 python 拉起的 xscan 子进程一起杀掉，否则 xscan 会变孤儿
	// 继续占着出口和并发，用户看到"已停止"但实际还在扫。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// 取消时杀**整个进程组**（负 pid）。exec.CommandContext 默认只 kill 直接子进程，
	// 包装器 python 死了、它拉起的 xscan 还活着，会继续扫并把进度写乱。
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	// 孤儿进程可能仍持有 stdout 管道：没有这个上限，Wait 会一直等下去，
	// 作业就永远停在"扫描中"。
	cmd.WaitDelay = 10 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.finish(job, xscanStateError, err.Error())
		return
	}
	cmd.Stderr = cmd.Stdout // 合并输出，日志顺序才是真实时序
	if err := cmd.Start(); err != nil {
		m.finish(job, xscanStateError, err.Error())
		return
	}

	// 扫描途中就把命中登记成漏洞：真实站点上一轮可能跑几小时，
	// 全部等到收尾才出结果的话，看板前面几小时看起来像什么都没扫到。
	incrCtx, incrCancel := context.WithCancel(ctx)
	// 必须持锁赋值：snapshot 会在锁内整份拷贝作业，裸写是数据竞争（-race 会报）。
	m.mu.Lock()
	job.incrCancel = incrCancel
	m.mu.Unlock()
	go m.runIncrementalRegister(incrCtx, job.SpaceID)

	sc := bufio.NewScanner(stdout)
	// 扫描器的单行输出可能很长（比如带整段 HTML 的命中详情），1MB 会触发
	// bufio.Scanner: token too long 并静默中断读取——看板从此再无新日志。
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if line == "" {
			continue
		}
		m.mu.Lock()
		// 必须是这一轮的作业：用户"停止后立刻重新开始"时，上一轮的收尾还在跑，
		// 按 space 取作业会把日志写进新作业、甚至把新作业标成已结束。
		if j := m.jobs[job.SpaceID]; j == job {
			j.Logs = append(j.Logs, line)
			if len(j.Logs) > xscanMaxLogLines {
				j.Logs = j.Logs[len(j.Logs)-xscanMaxLogLines:]
			}
			j.LastLine = line
			m.persistJob(j)
		}
		m.mu.Unlock()
	}
	if err := sc.Err(); err != nil {
		m.appendJobLog(job, "- 读取扫描输出失败："+err.Error())
	}

	waitErr := cmd.Wait()
	// 先停增量登记，再走收尾登记：否则两者可能同时处理同一批候选。
	if job.incrCancel != nil {
		job.incrCancel()
	}
	// 停止是用户主动行为：进程被 kill 的退出码不该显示成"扫描失败"。
	m.mu.Lock()
	cancelled := job.State == xscanStateStopped
	m.mu.Unlock()

	state, errMsg := xscanStateFinished, ""
	switch {
	case cancelled:
		state = xscanStateStopped
	case waitErr != nil:
		state, errMsg = xscanStateError, waitErr.Error()
	}

	// 收尾登记必须发生在写终态之前：前端一看到非 running 就停止轮询，
	// 终态之后追加的日志永远到不了看板——这正是"扫描结束后日志戛然而止"的原因。
	if state == xscanStateFinished {
		// 扫完立刻用**纯工具判据**把候选登记成漏洞（不调用任何大模型）。
		// 放在扫描进程退出之后：先把覆盖跑完，再做判定，避免拖慢扫描本身。
		if m.srv.xscanAutoRegisterEnabled() {
			if r, err := m.AutoRegister(job.SpaceID); err != nil {
				m.appendLog(job.SpaceID, "- 自动登记失败："+err.Error())
			} else if r.Total > 0 {
				m.appendLog(job.SpaceID, fmt.Sprintf(
					"- 工具判据自动登记：共 %d 条候选 → 登记漏洞 %d 条、否证 %d 条、判不了 %d 条",
					r.Total, r.Registered, r.Rejected, r.Inconclusive))
			}
		}
		// 进度到 100%（本轮目标全部跑完）后自动接 AI 验证：
		// 用户不必盯着进度条等结束再手动点一次「验证」。
		if runDone, target := m.progressPercent(job); target == 0 || runDone >= target {
			m.autoVerifyAfterScan(job.SpaceID)
		}
	}

	m.finish(job, state, errMsg)
	log.Printf("[xscan] 空间 %d 基线扫描结束: %s", job.SpaceID, m.snapshot(job.SpaceID).State)
}

// appendJobLog 与 appendLog 相同，但只在 job 仍是当前作业时写入。
func (m *XScanManager) appendJobLog(job *xscanJob, line string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[job.SpaceID]
	if !ok || j != job {
		return
	}
	j.Logs = append(j.Logs, line)
	if len(j.Logs) > xscanMaxLogLines {
		j.Logs = j.Logs[len(j.Logs)-xscanMaxLogLines:]
	}
	j.LastLine = line
	m.persistJob(j)
}

// appendLog 往作业日志尾部追加一行（扫描结束后自动登记的输出也走这里，看板可见）。
func (m *XScanManager) appendLog(spaceID int64, line string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[spaceID]
	if !ok {
		return
	}
	j.Logs = append(j.Logs, line)
	if len(j.Logs) > xscanMaxLogLines {
		j.Logs = j.Logs[len(j.Logs)-xscanMaxLogLines:]
	}
	j.LastLine = line
	m.persistJob(j)
}

// finish 收尾：写终态、清 cancel、记录结束时间。状态已由 Stop 写成 stopped 时保持 stopped。
// 只对"当前作业"生效：被新一轮取代的旧作业不得改写新作业的状态。
func (m *XScanManager) finish(job *xscanJob, state, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[job.SpaceID]
	if !ok || j != job {
		return
	}
	if j.State == xscanStateStopped && state != xscanStateStopped {
		state = xscanStateStopped // 用户已停止，不要被进程退出码覆盖
	}
	j.State = state
	j.FinishedAt = time.Now().Unix()
	j.Err = errMsg
	if j.cancel != nil {
		j.cancel()
		j.cancel = nil
	}
	m.persistJob(j)
}

// Stop 停止该空间的扫描（连同子进程组）。
func (m *XScanManager) Stop(spaceID int64) (xscanJob, error) {
	m.mu.Lock()
	j, ok := m.jobs[spaceID]
	if !ok || j.State != xscanStateRunning {
		m.mu.Unlock()
		return m.snapshot(spaceID), errors.New("该空间没有正在运行的扫描")
	}
	j.State = xscanStateStopped
	j.FinishedAt = time.Now().Unix()
	j.Logs = append(j.Logs, "- 用户请求停止扫描，正在终止进程…")
	if len(j.Logs) > xscanMaxLogLines {
		j.Logs = j.Logs[len(j.Logs)-xscanMaxLogLines:]
	}
	cancel := j.cancel
	m.persistJob(j)
	m.mu.Unlock()

	if cancel != nil {
		cancel() // CommandContext 取消 → kill 整个进程组（Setpgid）
	}
	log.Printf("[xscan] 空间 %d 基线扫描已停止", spaceID)
	return m.snapshot(spaceID), nil
}

// ---------- HTTP 端点 ----------

// xscanStatus 返回该空间的作业状态 + 数据库进度 + 看板各列计数。
func (s *Server) xscanStatus(w http.ResponseWriter, r *http.Request) {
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
	prog, err := as.XScanProgress()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	job := s.xscan.snapshot(spaceID)
	if !s.xscan.Running(spaceID) && (job.State == xscanStateRunning) {
		// 进程已退出但收尾没跑完（极端竞态）：按 DB 进度给个一致的视图。
		job.State = xscanStateFinished
	}
	writeJSON(w, 200, map[string]any{
		"space_id": spaceID,
		"job":      job,
		"progress": prog,
		"running":  s.xscan.Running(spaceID),
	})
}

// xscanStart 启动扫描。请求体可选：{"max": N, "retry_failed": bool}。
func (s *Server) xscanStart(w http.ResponseWriter, r *http.Request) {
	spaceID := requestSpaceID(r)
	if spaceID <= 0 {
		writeErr(w, 400, "缺少空间 id（X-Space-ID）")
		return
	}
	var req struct {
		Max         int  `json:"max"`
		RetryFailed bool `json:"retry_failed"`
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, 400, err.Error())
			return
		}
	}
	job, err := s.xscan.Start(spaceID, req.Max, req.RetryFailed)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"job": job})
}

// xscanStop 停止扫描。
func (s *Server) xscanStop(w http.ResponseWriter, r *http.Request) {
	spaceID := requestSpaceID(r)
	if spaceID <= 0 {
		writeErr(w, 400, "缺少空间 id（X-Space-ID）")
		return
	}
	job, err := s.xscan.Stop(spaceID)
	if err != nil {
		writeErr(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"job": job})
}

// xscanHosts 返回看板某一列的 host 列表（unscanned/found/clean/failed/all）。
func (s *Server) xscanHosts(w http.ResponseWriter, r *http.Request) {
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
	hosts, err := as.XScanHosts(r.URL.Query().Get("status"), limit)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"hosts": hosts, "space_id": spaceID})
}

// ---------- 重扫（清空 XSS 基线数据后重新扫一遍） ----------

// xscanResetPreview 返回"点重扫会清掉什么"的预估，供确认弹窗展示具体数字。
func (s *Server) xscanResetPreview(w http.ResponseWriter, r *http.Request) {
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
	preview, err := as.XSSResetPreview()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"preview": preview, "space_id": spaceID})
}

// xscanRescan 是「重扫」按钮的实现：先清空该空间的 XSS 基线数据，再立刻开始一轮扫描。
//
// 为什么清空要用确认参数兜底：它会删候选和本模块生成的漏洞。误点一次就丢数据，
// 所以没有 confirm=true 一律拒绝，且前端必须先弹出带具体条数的确认弹窗。
func (s *Server) xscanRescan(w http.ResponseWriter, r *http.Request) {
	spaceID := requestSpaceID(r)
	if spaceID <= 0 {
		writeErr(w, 400, "缺少空间 id（X-Space-ID）")
		return
	}
	var req struct {
		Confirm      bool `json:"confirm"`
		IncludeAgent bool `json:"include_agent_xss"`
		Max          int  `json:"max"`
		RetryFailed  bool `json:"retry_failed"`
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, 400, err.Error())
			return
		}
	}
	if !req.Confirm {
		writeErr(w, 400, "重扫会清空该空间的 XSS 基线与候选，必须显式确认（confirm=true）")
		return
	}
	// 扫描进行中不允许重扫：一边扫一边删候选/标记，结果会是一堆互相矛盾的半成品。
	if s.xscan.Running(spaceID) {
		writeErr(w, 409, "扫描进行中，请先停止当前扫描再重扫")
		return
	}
	as := s.m.pg.AssetsForSpace(spaceID)
	if as == nil {
		writeErr(w, 500, "资产库不可用")
		return
	}
	cleared, err := as.ResetXSSState()
	if err != nil {
		writeErr(w, 500, "清理失败："+err.Error())
		return
	}
	// 验证作业也可能还在跑（它只读候选），重扫后候选已变，一并停掉避免它继续写结论。
	_ = s.xscan.StopVerify(spaceID)

	// 候选日志文件是派生数据（数据库才是真相），清掉避免旧候选与新结果混在一起。
	// 只删 findings.jsonl，raw/ 里的原始输出保留（排查时还有据可查）。
	_ = os.Remove(filepath.Join(s.dataDir, "spaces", strconv.FormatInt(spaceID, 10), "xss", "findings.jsonl"))

	job, err := s.xscan.Start(spaceID, req.Max, req.RetryFailed)
	if err != nil {
		// 清理已经完成，属于"清干净了但没扫起来"：如实告诉调用方，让用户手动点开始。
		writeJSON(w, 200, map[string]any{"cleared": cleared, "job": job, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"cleared": cleared, "job": job})
}

// progressPercent 返回本轮已完成数与目标数，用于判断"是否跑到 100%"。
//
// 与看板进度条同口径：目标 = 本轮要扫的 host 数（= min(--max, 未扫数)，重试失败时含 failed）。
// 拿不到进度时返回 (0,0)，调用方按"无法判断即视为已完成"处理——
// 宁可多跑一次验证（候选为空会自动跳过），也不要因为读不到进度而漏掉验证。
func (m *XScanManager) progressPercent(job *xscanJob) (done, target int) {
	m.mu.Lock()
	target = job.TargetHosts
	start := job.StartScanned
	m.mu.Unlock()
	if target <= 0 {
		return 0, 0
	}
	as := m.srv.m.pg.AssetsForSpace(job.SpaceID)
	if as == nil {
		return 0, target
	}
	p, err := as.XScanProgress()
	if err != nil {
		return target, target
	}
	return p.ScannedHosts - start, target
}
