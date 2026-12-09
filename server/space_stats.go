package server

// 研究空间列表的卡片统计：资产数、漏洞数、token 消耗，以及"是否有任务在跑"的水印。
//
// 为什么要单独一个接口：空间卡片是一屏 N 张，如果每张卡片各打 3 个接口，
// 5 个空间就是 15 个请求。这里用 3 条聚合 SQL 一次拿到所有空间的数字，
// 运行态（XSS / 引擎）从内存里读，代价可以忽略。
//
// 口径必须与各页面一致，否则会出现"卡片说 100 个漏洞、点进去 98 个"这种让人不信任的偏差：
//   · 资产：assets 表按 space_id 计数
//   · 漏洞：findings 表按 space_id 计数，且**排除 AI 判否的**（与发现页一致）
//   · token：activity 中 kind='result' 的输入+输出合计（与任务列表同口径）
//   · 运行态：XSS 用 XScanManager 的内存作业；引擎沿用 deriveTaskStatus 的派生结果

import (
	"net/http"
	"time"
)

// SpaceStat 是单个空间卡片的统计。
type SpaceStat struct {
	SpaceID int64 `json:"space_id"`
	Assets  int   `json:"assets"`
	// Tested 与总览"测试覆盖"同口径：assets.reviewed_at 非空 = 已被 LLM 测过。
	// 卡片画进度条必须与总览一致，否则会出现"总览 40%、空间卡片 30%"。
	Tested       int   `json:"tested"`
	Tasks        int   `json:"tasks"`
	Findings     int   `json:"findings"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	Tokens       int64 `json:"tokens"` // 输入+输出的总消耗（卡片直接显示这个）
	// XSSRunning / TaskRunning 决定卡片上要不要盖「进行中」章。
	// 注意：XSS 扫描**不算**在 Tasks / RunningTasks 里——它有自己的盖章和徽标，
	// 混进任务数会让"任务 1 运行中"在没有 AI 任务时也显示，用户会以为有任务在跑。
	XSSRunning  bool `json:"xss_running"`
	TaskRunning bool `json:"task_running"`
	// RunningTasks 是真正在跑的 AI 任务数（引擎派生，不是 DB 的 status）。
	RunningTasks int `json:"running_tasks"`
	// LastActivity 是该空间最近一条活动的时间（unix 秒，0=从未有活动）。
	// 前端不用它，但服务端判定"AI 测试进行中"要用，所以一并带出便于排查。
	LastActivity int64 `json:"last_activity,omitempty"`
	// Running 是两者的合并（前端只需要一个布尔就能决定水印）。
	Running bool `json:"running"`
}

// spaceStatsAll 用聚合查询一次性取所有空间的基础计数。
func (s *Server) spaceStatsAll() (map[int64]*SpaceStat, error) {
	out := map[int64]*SpaceStat{}
	get := func(id int64) *SpaceStat {
		st, ok := out[id]
		if !ok {
			st = &SpaceStat{SpaceID: id}
			out[id] = st
		}
		return st
	}

	rows, err := s.m.pg.Query(`SELECT space_id, count(*),
			count(*) FILTER (WHERE reviewed_at IS NOT NULL)
		FROM assets GROUP BY space_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var n, tested int
		if err := rows.Scan(&id, &n, &tested); err == nil {
			st := get(id)
			st.Assets, st.Tested = n, tested
		}
	}
	rows.Close()

	// 任务数（排除已删除，与总览一致）。
	rows, err = s.m.pg.Query(`SELECT space_id, count(*) FROM tasks
		WHERE deleted_at IS NULL GROUP BY space_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err == nil {
			get(id).Tasks = n
		}
	}
	rows.Close()

	// 与发现页保持一致：AI 判否的不算进漏洞数。
	rows, err = s.m.pg.Query(`SELECT space_id, count(*) FROM findings
		WHERE verify_state <> 'ai_rejected' GROUP BY space_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err == nil {
			get(id).Findings = n
		}
	}
	rows.Close()

	// token：activity 里 kind='result' 的累计（与任务列表同口径）。
	rows, err = s.m.pg.Query(`SELECT e.space_id,
			COALESCE(SUM(a.input_tokens),0), COALESCE(SUM(a.output_tokens),0)
		FROM activity a JOIN explorations e ON e.id = a.exploration_id
		WHERE a.kind = 'result'
		GROUP BY e.space_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, in, outTok int64
		if err := rows.Scan(&id, &in, &outTok); err == nil {
			st := get(id)
			st.InputTokens, st.OutputTokens = in, outTok
			st.Tokens = in + outTok
		}
	}
	rows.Close()

	// 最近活动时间：用于判断"这个空间的 AI 任务是否真的在干活"。
	// 为什么不直接用 deriveTaskStatus：它要求"此刻有 LLM 调用在飞"，而两次调用之间
	// 必然有间隙——卡片上的"进行中"会一秒亮一秒灭，看着像故障。
	// 空间级指示器要的是"最近还在推进"，所以看最近 10 分钟有没有活动。
	rows, err = s.m.pg.Query(`SELECT e.space_id, EXTRACT(EPOCH FROM max(a.created_at))::bigint
		FROM activity a JOIN explorations e ON e.id = a.exploration_id
		GROUP BY e.space_id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, ts int64
		if err := rows.Scan(&id, &ts); err == nil {
			get(id).LastActivity = ts
		}
	}
	rows.Close()

	return out, rows.Err()
}

// spacesStats 返回所有空间的统计（含运行态）。
func (s *Server) spacesStats(w http.ResponseWriter, r *http.Request) {
	stats, err := s.spaceStatsAll()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 补运行态：XSS 作业在内存里，直接问管理器。
	for id, st := range stats {
		st.XSSRunning = s.xscan.Running(id)
	}

	// 引擎运行态：沿用 globalOverview 的做法——遍历内存里的活任务，
	// 用与任务列表同一套派生逻辑（deriveTaskStatus）判断"是否真在跑"。
	// 直接读 DB 的 status 会把"从没启动过"的 created 任务也算成运行中。
	// 空间级"AI 测试进行中"的判定：任务未到终态、未暂停，且（此刻有调用在飞
	// 或最近 10 分钟内有活动）。只看"此刻在飞"会抖动，只看 DB status 又会把
	// 从没启动过的 created 任务算成在跑——两者都不可接受。
	const activeWindow = 10 * 60
	now := time.Now().Unix()
	for _, t := range s.m.List() {
		if t == nil || t.SpaceID <= 0 {
			continue
		}
		st, ok := stats[t.SpaceID]
		if !ok {
			st = &SpaceStat{SpaceID: t.SpaceID}
			stats[t.SpaceID] = st
		}
		if t.Paused || isTerminalStatus(t.Status) {
			continue
		}
		live := s.deriveTaskStatus(t) == "running"
		recent := st.LastActivity > 0 && now-st.LastActivity <= activeWindow
		if live || recent {
			st.TaskRunning = true
			st.RunningTasks++
		}
	}
	for _, st := range stats {
		st.Running = st.XSSRunning || st.TaskRunning
	}

	list := make([]*SpaceStat, 0, len(stats))
	for _, st := range stats {
		list = append(list, st)
	}
	writeJSON(w, 200, map[string]any{"stats": list})
}
