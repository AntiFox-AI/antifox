package db

import (
	"fmt"
	"strings"
)

// XSS 基线扫描状态（与 reviewed_at 正交）。
//
// 为什么单独一列而不是复用 review_result：
//   - review_result 的语义是「模型测完得出的结论」（vuln/clean/unreachable/skipped），
//     它决定覆盖度，写进去就等于声称"这个资产测过了"。
//   - xscan 只覆盖反射型 + 爬虫可达面；存储型、DOM 型、需登录后才出现的注入点它扫不到。
//     把"扫过"写成"测过"，规划者就会跳过本该手测的面 —— 覆盖度虚高，且没人能发现。
//
// 所以两列各记各的：xss_scanned_at 只回答"基线跑没跑过"，reviewed_at 才回答"测没测过"。

// XSS 扫描结果取值。
const (
	XSSScanFound  = "found"  // 发现候选（仍需验证才算漏洞）
	XSSScanClean  = "clean"  // 扫完无候选
	XSSScanFailed = "failed" // 目标不可达/扫描失败
)

func validXSSScanResult(r string) bool {
	switch r {
	case XSSScanFound, XSSScanClean, XSSScanFailed:
		return true
	}
	return false
}

// urlAuthoritySQL 从 url 提取 lower(host[:port])，同时剥掉 ?query 与 #fragment，
// 确保带非标准端口（如 :8080/:8443）或无斜杠直跟查询串的 URL 队列与回写完全一致。
const urlAuthoritySQL = `lower(split_part(split_part(split_part(split_part(url, '://', 2), '/', 1), '?', 1), '#', 1))`

// MarkXSSScanned 把某批 host 下的 HTTP 资产标记为「XSS 基线已扫」，并记录结果。
//
// hosts 传域名（不含 scheme/路径），如 "www.example.com"。这是工具的实际扫描单位：
// xscan 按域名爬全站，一次扫描覆盖该域名下的所有资产，所以按 host 批量落库最贴合真实粒度。
//
// 只更新 http(s) 且有 url 的资产 —— 子域/IP/APP 这类没有网页面的资产扫不了，
// 标上"已扫"会让覆盖度失真。
func (s *AssetStore) MarkXSSScanned(hosts []string, result string) (int64, error) {
	if len(hosts) == 0 {
		return 0, nil
	}
	if result != "" && !validXSSScanResult(result) {
		return 0, fmt.Errorf("xss_scan_result 只能是 found/clean/failed，收到 %q", result)
	}
	// 归一化：小写、去空白、去重复，避免同一次扫描因大小写差异漏标。
	clean := make([]string, 0, len(hosts))
	seen := map[string]bool{}
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		clean = append(clean, h)
	}
	if len(clean) == 0 {
		return 0, nil
	}

	setSQL := "xss_scanned_at = now()"
	args := []any{}
	if result != "" {
		setSQL += ", xss_scan_result = $1"
		args = append(args, result)
	}
	args = append(args, s.spaceID)
	spaceIdx := len(args)
	args = append(args, clean)
	hostsIdx := len(args)

	// host 用 urlAuthoritySQL 现算，不依赖 assets 上是否存了 host 列（url 才是权威字段）。
	q := "UPDATE assets SET " + setSQL + " WHERE space_id = $" + fmt.Sprint(spaceIdx) +
		" AND url IS NOT NULL AND url <> ''" +
		" AND " + urlAuthoritySQL + " = ANY($" + fmt.Sprint(hostsIdx) + ")"
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UnscannedXSSDomains 返回该空间里「还没跑过 XSS 基线」的域名，按优先级降序。
//
// 这是工具扫描队列的唯一来源：不再维护外部 ledger 文件，数据库就是进度真相。
// 好处是工具扫到哪、平台显示到哪，两边永远一致；换机器/重装也不会丢进度。
//
// maxN<=0 表示不限。includeFailed 为 true 时把上次扫描失败的域名也纳入重试队列。
func (s *AssetStore) UnscannedXSSDomains(maxN int, includeFailed bool) ([]string, error) {
	cond := "xss_scanned_at IS NULL"
	if includeFailed {
		cond = "(xss_scanned_at IS NULL OR xss_scan_result = 'failed')"
	}
	limit := ""
	if maxN > 0 {
		limit = fmt.Sprintf(" LIMIT %d", maxN)
	}
	q := `SELECT host FROM (
	        SELECT ` + urlAuthoritySQL + ` AS host,
	               max(priority_score) AS prio
	        FROM assets
	        WHERE space_id = $1 AND url IS NOT NULL AND url <> ''
	          AND (url LIKE 'http://%' OR url LIKE 'https://%')
	          AND ` + cond + `
	        GROUP BY 1
	        HAVING ` + urlAuthoritySQL + ` <> ''
	      ) t
	      ORDER BY prio DESC NULLS LAST` + limit
	rows, err := s.db.Query(q, s.spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// IDsByURL 按 URL 精确匹配取资产 id（用于把漏洞挂到对应资产上）。
//
// 候选里的 URL 是 xscan 报告的原样 URL（可能带参数），而资产表存的是收集时的 URL，
// 两者不一定完全一致；匹配不到就返回空，不报错——漏洞照样记录，只是少一个资产锚点。
func (s *AssetStore) IDsByURL(urls []string) ([]int64, error) {
	if len(urls) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT id FROM assets WHERE space_id = $1 AND url = ANY($2)`, s.spaceID, urls)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ForeignIDs 返回 ids 中**不属于当前空间**的那些资产 id。
//
// 用途：report_finding 的锚点校验。实测事故——空间 6 的 worker 用 psql 直连数据库读到
// 全库资产，把空间 3 的腾讯目标当成自己的目标扫了，漏洞记进了错误的空间（且挂不上锚点）。
// 只要锚点里出现别的空间的资产，就说明这个发现不属于本空间，必须拒绝而不是静默记录。
func (s *AssetStore) ForeignIDs(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT id FROM assets WHERE id = ANY($1) AND space_id <> $2`, ids, s.spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ---------- XScan 模块（独立看板）用到的进度聚合 ----------

// XScanProgress 是某空间 XSS 基线扫描的进度快照。
//
// 以 **host（url authority，含非标准端口）为计数单位**，与扫描器实际的扫描单位一致：
// xscan 按域名爬全站，一次扫描覆盖该域名下所有资产，用资产行数当分母会把
// "一个域名 20 条资产"算成 20 个进度，进度条永远不准。
type XScanProgress struct {
	TotalHosts     int `json:"total_hosts"`     // 该空间可扫的 host 总数（分母）
	ScannedHosts   int `json:"scanned_hosts"`   // 已跑过基线的 host
	UnscannedHosts int `json:"unscanned_hosts"` // 还没跑过的 host（模块默认扫描对象）
	Found          int `json:"found"`           // 扫出候选的 host
	Clean          int `json:"clean"`           // 扫完无候选的 host
	Failed         int `json:"failed"`          // 不可达/扫描失败的 host
	PendingCand    int `json:"pending_candidates"`
}

// XScanProgress 统计当前空间的 XSS 基线进度（与看板同一份数据源）。
func (s *AssetStore) XScanProgress() (XScanProgress, error) {
	var p XScanProgress
	// 一次性扫完 host 维度分布：分母 + 三态计数。
	q := `SELECT
	        count(*)::int,
	        count(*) FILTER (WHERE xss_scanned_at IS NOT NULL)::int,
	        count(*) FILTER (WHERE xss_scan_result = 'found')::int,
	        count(*) FILTER (WHERE xss_scan_result = 'clean')::int,
	        count(*) FILTER (WHERE xss_scan_result = 'failed')::int
	      FROM (
	        SELECT ` + urlAuthoritySQL + ` AS host,
	               max(xss_scanned_at) AS xss_scanned_at,
	               max(xss_scan_result) AS xss_scan_result
	        FROM assets
	        WHERE space_id = $1 AND url IS NOT NULL AND url <> ''
	          AND (url LIKE 'http://%' OR url LIKE 'https://%')
	        GROUP BY 1
	        HAVING ` + urlAuthoritySQL + ` <> ''
	      ) t`
	if err := s.db.QueryRow(q, s.spaceID).Scan(&p.TotalHosts, &p.ScannedHosts, &p.Found, &p.Clean, &p.Failed); err != nil {
		return p, err
	}
	p.UnscannedHosts = p.TotalHosts - p.ScannedHosts
	if p.UnscannedHosts < 0 {
		p.UnscannedHosts = 0
	}
	if err := s.db.QueryRow(`SELECT count(*)::int FROM xss_candidates WHERE space_id = $1 AND status = 'pending'`, s.spaceID).Scan(&p.PendingCand); err != nil {
		return p, err
	}
	return p, nil
}

// XScanHost 是看板某一列里的一条 host 记录。
type XScanHost struct {
	Host      string `json:"host"`
	Result    string `json:"result,omitempty"` // found/clean/failed（未扫为空）
	ScannedAt string `json:"scanned_at,omitempty"`
	Assets    int    `json:"assets"` // 该 host 下的资产条数
}

// XScanHosts 按看板状态取 host 列表。
//
// status 取值：
//
//	unscanned 还没跑过基线（模块的默认扫描队列）
//	found / clean / failed 三种扫描结论
//	"" 全部
//
// 只读查询，空间隔离由 AssetStore 的 spaceID 保证。
func (s *AssetStore) XScanHosts(status string, limit int) ([]XScanHost, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	cond := ""
	switch status {
	case "", "all":
	case "unscanned":
		cond = " AND max(xss_scanned_at) IS NULL"
	case "found", "clean", "failed":
		cond = " AND max(xss_scan_result) = " + "'" + status + "'"
	default:
		return nil, fmt.Errorf("status 只能是 unscanned/found/clean/failed，收到 %q", status)
	}
	q := `SELECT ` + urlAuthoritySQL + ` AS host,
	             COALESCE(max(xss_scan_result), ''),
	             COALESCE(max(xss_scanned_at)::text, ''),
	             count(*)::int
	      FROM assets
	      WHERE space_id = $1 AND url IS NOT NULL AND url <> ''
	        AND (url LIKE 'http://%' OR url LIKE 'https://%')
	      GROUP BY 1
	      HAVING ` + urlAuthoritySQL + ` <> ''` + cond + `
	      ORDER BY count(*) DESC, 1
	      LIMIT $2`
	rows, err := s.db.Query(q, s.spaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []XScanHost
	for rows.Next() {
		var h XScanHost
		if err := rows.Scan(&h.Host, &h.Result, &h.ScannedAt, &h.Assets); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
