package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// 覆盖度账本：把"某个根域的某一层跑到哪了"持久化，替代"靠模型上下文记"。
//
// 设计要点见 db/spaces_schema.sql 里 coverage 表的注释。这里只强调三条：
//   - 写入由 recon_* 工具跑完自动触发，**不依赖模型记得写**（模型会忘，工具不会）；
//   - 读取只给摘要（CoverageSummary / CoverageTodo），保证注入 system 的量是几百 token 级；
//   - 失败源进 next_retry_at 队列，下一轮优先补，避免"跑过一次就算完"。

// CoverageLayer 是账本里的一层。与 frontmatter 的 L0–L9 对应，但按工具粒度切分。
type CoverageLayer string

const (
	CoveragePassive CoverageLayer = "passive" // 多源被动子域
	CoverageDNS     CoverageLayer = "dns"     // 解析 + 泛解析对照
	CoverageBrute   CoverageLayer = "brute"   // 字典爆破
	CoverageProbe   CoverageLayer = "probe"   // 存活 + 指纹
	CoverageJS      CoverageLayer = "js"      // JS 深挖
	CoverageDir     CoverageLayer = "dir"     // 目录暴露面
	CoverageWayback CoverageLayer = "wayback" // 历史面
	CoverageFOFA    CoverageLayer = "fofa"    // 测绘
	CoverageAssets  CoverageLayer = "assets"  // 归并入库
)

// CoverageStatus 是一层的完成态。
type CoverageStatus string

const (
	CoveragePending CoverageStatus = "pending" // 还没跑
	CoveragePartial CoverageStatus = "partial" // 跑了但没跑透（源失败/产出不足）
	CoverageDone    CoverageStatus = "done"    // 已跑透
	CoverageFailed  CoverageStatus = "failed"  // 整层失败
)

// Coverage 是一行账本。
type Coverage struct {
	SpaceID     int64           `json:"space_id"`
	RootDomain  string          `json:"root_domain"`
	Layer       CoverageLayer   `json:"layer"`
	Status      CoverageStatus  `json:"status"`
	SourcesOK   int             `json:"sources_ok"`
	SourcesFail int             `json:"sources_fail"`
	HostCount   int             `json:"host_count"`
	AssetCount  int             `json:"asset_count"`
	LastRunAt   *time.Time      `json:"last_run_at,omitempty"`
	NextRetryAt *time.Time      `json:"next_retry_at,omitempty"`
	Detail      json.RawMessage `json:"detail,omitempty"`
}

// CoverageUpsertReq 是工具跑完后写入的一行进度。
// Root 是 RootDomain 的别名：脚本侧历史上打印过 "root"，两边字段名不一致会让
// 账本永远写空（解析不报错、覆盖率一直是 0，极难发现）。统一在此做兜底。
type CoverageUpsertReq struct {
	RootDomain  string          `json:"root_domain"`
	Root        string          `json:"root,omitempty"`
	Layer       CoverageLayer   `json:"layer"`
	Status      CoverageStatus  `json:"status"`
	SourcesOK   int             `json:"sources_ok"`
	SourcesFail int             `json:"sources_fail"`
	HostCount   int             `json:"host_count"`
	AssetCount  int             `json:"asset_count"`
	Detail      json.RawMessage `json:"detail"`
}

// coverageMinSourcesOK 是一层被判定为 done 的最低"成功源"数。
// 少于它的记为 partial 并进重试队列——防止"只跑 1 个源就宣称采集完成"。
// 实测 admuse-cdn.com 曾以 0 源命中被当作"已采集"，正是这条缺失的后果。
const coverageMinSourcesOK = 3

// NormalizeStatus 依据产出与失败源校正状态，避免工具自报 done 却明显没跑透。
// NormalizeRoot 把 root 别名并到 root_domain。
func (r *CoverageUpsertReq) NormalizeRoot() {
	if r.RootDomain == "" {
		r.RootDomain = r.Root
	}
	r.Root = ""
}

func (r *CoverageUpsertReq) NormalizeStatus() {
	if r.Status == CoverageDone && r.Layer == CoveragePassive && r.SourcesOK < coverageMinSourcesOK {
		r.Status = CoveragePartial
	}
	if r.SourcesFail > 0 && r.Status == CoverageDone {
		r.Status = CoveragePartial
	}
}

// retryDelay 按状态给出重试间隔：失败(全挂)等久一点，partial(部分源挂)短一点。
func retryDelay(s CoverageStatus) time.Duration {
	switch s {
	case CoverageFailed:
		return 2 * time.Hour
	case CoveragePartial:
		return 30 * time.Minute
	default:
		return 0 // done：不进重试队列
	}
}

// UpsertCoverage 写入/更新一层进度。幂等。工具跑完自动调用。
func (d *DB) UpsertCoverage(spaceID int64, r *CoverageUpsertReq) error {
	r.NormalizeRoot()
	if spaceID <= 0 || r.RootDomain == "" || r.Layer == "" {
		return fmt.Errorf("coverage: space/root/layer required")
	}
	r.NormalizeStatus()
	if r.Status == "" {
		r.Status = CoveragePartial
	}
	detail := r.Detail
	if len(detail) == 0 {
		detail = json.RawMessage(`{}`)
	}
	var nextRetry any
	if dly := retryDelay(r.Status); dly > 0 {
		nextRetry = time.Now().Add(dly)
	}
	_, err := d.Exec(`
INSERT INTO coverage(space_id, root_domain, layer, status, sources_ok, sources_fail,
                     host_count, asset_count, last_run_at, next_retry_at, detail)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8, now(), $9, $10)
ON CONFLICT (space_id, root_domain, layer) DO UPDATE SET
  status        = EXCLUDED.status,
  sources_ok    = GREATEST(coverage.sources_ok, EXCLUDED.sources_ok),
  sources_fail  = EXCLUDED.sources_fail,
  host_count    = GREATEST(coverage.host_count, EXCLUDED.host_count),
  asset_count   = GREATEST(coverage.asset_count, EXCLUDED.asset_count),
  last_run_at   = now(),
  next_retry_at = EXCLUDED.next_retry_at,
  detail        = coverage.detail || EXCLUDED.detail`,
		spaceID, r.RootDomain, string(r.Layer), string(r.Status),
		r.SourcesOK, r.SourcesFail, r.HostCount, r.AssetCount, nextRetry, detail)
	return err
}

// CoverageCounts 是账本的分状态计数。
type CoverageCounts struct {
	Done    int `json:"done"`
	Partial int `json:"partial"`
	Pending int `json:"pending"`
	Failed  int `json:"failed"`
	Total   int `json:"total"`
}

// CoverageTodoItem 是"下一轮该补哪"的一条。
type CoverageTodoItem struct {
	RootDomain  string         `json:"root_domain"`
	Layer       CoverageLayer  `json:"layer"`
	Status      CoverageStatus `json:"status"`
	SourcesOK   int            `json:"sources_ok"`
	SourcesFail int            `json:"sources_fail"`
	NextRetryAt *time.Time     `json:"next_retry_at,omitempty"`
}

// CoverageSummary 返回账本摘要（给 system prompt 用，控制在几百 token）。
//
// 排序即优先级：失败可重试 > partial 待补 > pending 未跑。
// 这样模型每个决策单元开局就能"接着上次的缺口干"，而不是重新挑目标。
func (d *DB) CoverageSummary(spaceID int64) (CoverageCounts, []CoverageTodoItem, error) {
	var c CoverageCounts
	rows, err := d.Query(`SELECT status, count(*) FROM coverage WHERE space_id=$1 GROUP BY status`, spaceID)
	if err != nil {
		return c, nil, err
	}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			rows.Close()
			return c, nil, err
		}
		switch CoverageStatus(st) {
		case CoverageDone:
			c.Done = n
		case CoveragePartial:
			c.Partial = n
		case CoveragePending:
			c.Pending = n
		case CoverageFailed:
			c.Failed = n
		}
		c.Total += n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return c, nil, err
	}

	todo, err := d.CoverageTodo(spaceID, 10)
	return c, todo, err
}

// CoverageTodo 返回待补队列（按"该补的紧迫度"排序）。
func (d *DB) CoverageTodo(spaceID int64, limit int) ([]CoverageTodoItem, error) {
	if limit <= 0 {
		limit = 10
	}
	rows, err := d.Query(`
SELECT root_domain, layer, status, sources_ok, sources_fail, next_retry_at
FROM coverage
WHERE space_id=$1 AND status <> 'done'
ORDER BY
  CASE status WHEN 'failed' THEN 0 WHEN 'partial' THEN 1 ELSE 2 END,
  next_retry_at NULLS LAST,
  updated_at
LIMIT $2`, spaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CoverageTodoItem
	for rows.Next() {
		var it CoverageTodoItem
		var layer, status string
		var next sql.NullTime
		if err := rows.Scan(&it.RootDomain, &layer, &status, &it.SourcesOK, &it.SourcesFail, &next); err != nil {
			return nil, err
		}
		it.Layer = CoverageLayer(layer)
		it.Status = CoverageStatus(status)
		if next.Valid {
			t := next.Time
			it.NextRetryAt = &t
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// SeedPendingCoverage 给一批根域登记 pending 行（幂等，已存在的不覆盖）。
// 用于"确定范围后把全部根域纳入账本"，让覆盖率从一开始就是可度量的分母。
func (d *DB) SeedPendingCoverage(spaceID int64, roots []string, layer CoverageLayer) (int, error) {
	n := 0
	for _, root := range roots {
		if root == "" {
			continue
		}
		res, err := d.Exec(`
INSERT INTO coverage(space_id, root_domain, layer, status)
VALUES ($1,$2,$3,'pending')
ON CONFLICT (space_id, root_domain, layer) DO NOTHING`, spaceID, root, string(layer))
		if err != nil {
			return n, err
		}
		if aff, _ := res.RowsAffected(); aff > 0 {
			n++
		}
	}
	return n, nil
}
// CoverageOfRoot 返回某个根域各层的明细（recon_ledger 按 root 查询时用）。
func (d *DB) CoverageOfRoot(spaceID int64, root string) ([]Coverage, error) {
	rows, err := d.Query(`
SELECT space_id, root_domain, layer, status, sources_ok, sources_fail,
       host_count, asset_count, last_run_at, next_retry_at, detail
FROM coverage WHERE space_id=$1 AND root_domain=$2 ORDER BY layer`, spaceID, root)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Coverage
	for rows.Next() {
		var c Coverage
		var layer, status string
		var lastRun, nextRetry sql.NullTime
		var detail []byte
		if err := rows.Scan(&c.SpaceID, &c.RootDomain, &layer, &status,
			&c.SourcesOK, &c.SourcesFail, &c.HostCount, &c.AssetCount,
			&lastRun, &nextRetry, &detail); err != nil {
			return nil, err
		}
		c.Layer = CoverageLayer(layer)
		c.Status = CoverageStatus(status)
		if lastRun.Valid {
			t := lastRun.Time
			c.LastRunAt = &t
		}
		if nextRetry.Valid {
			t := nextRetry.Time
			c.NextRetryAt = &t
		}
		c.Detail = json.RawMessage(detail)
		out = append(out, c)
	}
	return out, rows.Err()
}
