package db

// XSS 基线「重扫」：把某个空间里由 XSS 基线产生的数据全部清掉，让扫描从头再来。
//
// 为什么必须是一个原子操作：清了一半（比如候选删了、扫描标记还在）会让看板显示
// "扫过但没候选"，而队列又是空的——用户点重扫后既不会再扫、也看不到旧结果，
// 数据处于一种谁也解释不清楚的状态。
//
// 刻意保留的东西：资产本身、reviewed_at（模型测试标记）、以及**智能体上报的漏洞**。
// 重扫是"把基线扫描从头跑一遍"，不是"把空间里跟 XSS 有关的一切抹掉"——
// 智能体上报的 XSS 是人工/模型实测的成果，删掉就找不回来了。
// 因此这里的删除范围**固定**为本功能自己写的 worker（xscan-verify / xscan-auto），
// 不提供"顺手删更多"的开关。

// XSSResetResult 是重扫前清理的计数，用于向用户交代"清掉了什么"。
type XSSResetResult struct {
	Assets     int64 `json:"assets"`     // 清掉扫描标记的资产行数
	Candidates int64 `json:"candidates"` // 删除的候选条数
	Findings   int64 `json:"findings"`   // 删除的本模块生成漏洞数
}

// XSSResetPreview 预估一次重扫会清掉多少数据（前端确认弹窗要显示具体数字）。
// 只统计本模块的数据；智能体上报的 XSS 漏洞不在清理范围内，故不计入。
func (s *AssetStore) XSSResetPreview() (XSSResetResult, error) {
	var r XSSResetResult
	err := s.db.QueryRow(`SELECT
		(SELECT count(*) FROM assets WHERE space_id=$1 AND (xss_scanned_at IS NOT NULL OR xss_scan_result <> '')),
		(SELECT count(*) FROM xss_candidates WHERE space_id=$1),
		(SELECT count(*) FROM findings WHERE space_id=$1 AND worker IN ('xscan-verify','xscan-auto'))`,
		s.spaceID).Scan(&r.Assets, &r.Candidates, &r.Findings)
	return r, err
}

// ResetXSSState 清理该空间的 XSS 基线数据（候选 + 扫描标记 + 本模块生成的漏洞）。
func (s *AssetStore) ResetXSSState() (XSSResetResult, error) {
	var r XSSResetResult

	tx, err := s.db.Begin()
	if err != nil {
		return r, err
	}
	defer func() { _ = tx.Rollback() }()

	// 1) 扫描标记：清空后这些 host 重新进入「未扫」队列。
	res, err := tx.Exec(`UPDATE assets SET xss_scanned_at = NULL, xss_scan_result = ''
		WHERE space_id = $1 AND (xss_scanned_at IS NOT NULL OR xss_scan_result <> '')`, s.spaceID)
	if err != nil {
		return r, err
	}
	r.Assets, _ = res.RowsAffected()

	// 2) 候选：旧候选必须一起删，否则重扫会立刻"又有候选"，看着像没清干净。
	res, err = tx.Exec(`DELETE FROM xss_candidates WHERE space_id = $1`, s.spaceID)
	if err != nil {
		return r, err
	}
	r.Candidates, _ = res.RowsAffected()

	// 3) 本模块生成的漏洞（worker 固定为 xscan-verify）。
	res, err = tx.Exec(`DELETE FROM findings
		WHERE space_id = $1 AND worker IN ('xscan-verify','xscan-auto')`, s.spaceID)
	if err != nil {
		return r, err
	}
	r.Findings, _ = res.RowsAffected()

	// 智能体上报的漏洞（worker<>'xscan-verify'）**一律不动**：那是人工/模型实测的成果。

	if err := tx.Commit(); err != nil {
		return r, err
	}
	return r, nil
}
