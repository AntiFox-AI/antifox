package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"sort"
)

// 存量垃圾清理：把"入库闸门"的同一套规则回头跑一遍，清掉闸门上线前已经进来的数据。
//
// 与"批量移除根域"共用同一套安全模型：
//   - 预览与执行走同一段判定代码，避免"看到的要删"和"实际删的"不一致；
//   - 预览返回令牌，执行必须带令牌；令牌是目标集合的指纹，期间只要资产集合或
//     版本变化就失效（409），必须重新预览；
//   - 只删自动生成的空间镜像记录，人工编辑过的记录改为解除资产关联并打标记；
//   - 任务、漏洞、报告、审计不动。
//
// 与根域移除的区别：这里按"质量规则"选目标，而不是按根域；清完不会写排除规则
// （拦截由入库闸门负责，规则本身不该因为一次清理而固化）。

const (
	QualityCleanupOrphan = "orphan_mirror" // 指向已删资产的镜像记录
)

type QualityCleanupRequest struct {
	PreviewToken   string `json:"preview_token,omitempty"`
	IncludeOrphans *bool  `json:"include_orphans,omitempty"`
}

type QualityCleanupResult struct {
	Counts        map[string]int      `json:"counts"`
	Samples       map[string][]string `json:"samples"`
	Total         int                 `json:"total"`
	OrphanMirrors int                 `json:"orphan_mirrors"`
	PreviewToken  string              `json:"preview_token"`
}

type qualityCandidate struct {
	ID      int64
	Type    string
	Domain  string
	Root    string
	URL     string
	IP      string
	Status  *int
	Length  *int64
	Title   string
	Tech    []string
	Favicon string
	Updated string
	Reason  string
}

type qualityPlan struct {
	Result    QualityCleanupResult
	Assets    []qualityCandidate
	OrphanIDs []int64
	TargetIDs []int64
}

// classifyQualityCandidate 复用入库闸门的判定，保证"清存量"和"拦新增"是同一把尺子。
func classifyQualityCandidate(c *qualityCandidate) string {
	host := c.URL
	if host == "" {
		host = c.Domain
	}
	if reason, junk := classifyHostQuality(host); junk {
		return reason
	}
	if c.Type == "service" && serviceLooksEmptyShell(c.Status, c.Length, c.Title, c.Tech, c.Favicon) {
		return FilterEmptyShell
	}
	return ""
}

func (s *AssetStore) qualityCleanupPlan(ctx context.Context, q removalQuery, includeOrphans bool) (*qualityPlan, error) {
	p := &qualityPlan{Result: QualityCleanupResult{
		Counts: map[string]int{}, Samples: map[string][]string{},
	}}
	rows, err := q.QueryContext(ctx, `
SELECT id, type, COALESCE(domain,''), COALESCE(root_domain,''), COALESCE(url,''), COALESCE(ip,''),
       status_code, content_length, COALESCE(page_title,''), array_to_json(technologies)::text,
       COALESCE(favicon_mmh3,''), updated_at::text
FROM assets
WHERE space_id=$1 AND type IN ('root_domain','subdomain','service','endpoint')
ORDER BY id`, s.spaceID)
	if err != nil {
		return nil, err
	}
	var all []qualityCandidate
	for rows.Next() {
		var c qualityCandidate
		var techs string
		if err := rows.Scan(&c.ID, &c.Type, &c.Domain, &c.Root, &c.URL, &c.IP,
			&c.Status, &c.Length, &c.Title, &techs, &c.Favicon, &c.Updated); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal([]byte(techs), &c.Tech)
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for i := range all {
		reason := classifyQualityCandidate(&all[i])
		if reason == "" {
			continue
		}
		all[i].Reason = reason
		p.Assets = append(p.Assets, all[i])
		p.TargetIDs = append(p.TargetIDs, all[i].ID)
		p.Result.Counts[reason]++
		if len(p.Result.Samples[reason]) < 8 {
			sample := all[i].Domain
			if sample == "" {
				sample = all[i].URL
			}
			p.Result.Samples[reason] = append(p.Result.Samples[reason], sample)
		}
	}

	if includeOrphans {
		orphanRows, err := q.QueryContext(ctx, `
SELECT r.id FROM research_records r
WHERE r.space_id=$1 AND r.source_asset_id IS NOT NULL
  AND r.kind IN ('asset','endpoint','parameter')
  AND NOT EXISTS (SELECT 1 FROM assets a WHERE a.id=r.source_asset_id)
ORDER BY r.id`, s.spaceID)
		if err != nil {
			return nil, err
		}
		for orphanRows.Next() {
			var id int64
			if err := orphanRows.Scan(&id); err != nil {
				orphanRows.Close()
				return nil, err
			}
			p.OrphanIDs = append(p.OrphanIDs, id)
		}
		if err := orphanRows.Err(); err != nil {
			orphanRows.Close()
			return nil, err
		}
		orphanRows.Close()
		p.Result.Counts[QualityCleanupOrphan] = len(p.OrphanIDs)
		p.Result.OrphanMirrors = len(p.OrphanIDs)
	}

	p.Result.Total = len(p.TargetIDs)
	payload, _ := json.Marshal(struct {
		SpaceID int64
		Targets []int64
		Orphans []int64
	}{s.spaceID, p.TargetIDs, p.OrphanIDs})
	hash := sha256.Sum256(payload)
	p.Result.PreviewToken = hex.EncodeToString(hash[:])
	sort.Strings(p.Result.Samples[QualityCleanupOrphan])
	return p, nil
}

func (s *AssetStore) PreviewQualityCleanup(ctx context.Context, req QualityCleanupRequest) (*QualityCleanupResult, error) {
	includeOrphans := true
	if req.IncludeOrphans != nil {
		includeOrphans = *req.IncludeOrphans
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	p, err := s.qualityCleanupPlan(ctx, tx, includeOrphans)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &p.Result, nil
}

func (s *AssetStore) CleanupQuality(ctx context.Context, req QualityCleanupRequest, actor string) (*QualityCleanupResult, error) {
	if len(req.PreviewToken) != 64 {
		return nil, removalInvalid("请先预览并确认清理范围")
	}
	includeOrphans := true
	if req.IncludeOrphans != nil {
		includeOrphans = *req.IncludeOrphans
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `LOCK TABLE assets,research_records IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return nil, err
	}
	p, err := s.qualityCleanupPlan(ctx, tx, includeOrphans)
	if err != nil {
		return nil, err
	}
	if p.Result.PreviewToken != req.PreviewToken {
		return nil, ErrRemovalPreviewChanged
	}

	recordIDs := append([]int64{}, p.OrphanIDs...)
	if len(p.TargetIDs) > 0 {
		rows, err := tx.QueryContext(ctx, `
SELECT id FROM research_records
WHERE space_id=$1 AND source_asset_id = ANY($2::bigint[])`, s.spaceID, marshalInt64Array(p.TargetIDs))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			recordIDs = append(recordIDs, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}

	if len(recordIDs) > 0 {
		// 人工编辑过的记录保留，只解除资产关联并标记来源已清理。
		if _, err := tx.ExecContext(ctx, `
UPDATE research_records SET source_asset_id=NULL, context=context||'{"source_asset_removed":true}'::jsonb
WHERE space_id=$1 AND id=ANY($2::bigint[]) AND manually_edited`, s.spaceID, marshalInt64Array(recordIDs)); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM research_records
WHERE space_id=$1 AND id=ANY($2::bigint[]) AND NOT manually_edited`, s.spaceID, marshalInt64Array(recordIDs)); err != nil {
			return nil, err
		}
	}
	if len(p.TargetIDs) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM assets WHERE space_id=$1 AND id=ANY($2::bigint[])`,
			s.spaceID, marshalInt64Array(p.TargetIDs)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	_ = actor
	return &p.Result, nil
}
