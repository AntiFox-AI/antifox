package db

import (
	"database/sql"
	"fmt"
	"net/url"
	"strings"
)

// XSSCandidate 是 XScan 扫出来的一个**待验证**反射点。
//
// 为什么必须落库、不能只在工具输出里过一遍：
//  1. 工具输出会被上下文压缩丢掉，候选就没了；落库才能"扫出来的结果必须被验证"。
//  2. 验证是有状态的（pending → verified/rejected），没有状态就无法回答"还有多少没验"。
//  3. 只有 verified 的才允许变成 finding 进漏洞列表 —— 未验证的绝不冒充漏洞。
//
// 与 assets 的关系：候选按 URL 定位，一条 URL 可能对应多个候选（不同参数/位置/类型）。
type XSSCandidate struct {
	ID             int64  `json:"id"`
	SpaceID        int64  `json:"space_id"`
	URL            string `json:"url"`
	Param          string `json:"param"`
	Position       string `json:"position"`
	XSSType        string `json:"xss_type"`
	Payload        string `json:"payload,omitempty"`
	SuggestPayload string `json:"suggest_payload,omitempty"`
	Description    string `json:"description,omitempty"`
	Hidden         bool   `json:"hidden,omitempty"`
	Status         string `json:"status"` // pending | verified | rejected
	Reason         string `json:"reason,omitempty"`
	Evidence       string `json:"evidence,omitempty"`
	FindingID      int64  `json:"finding_id,omitempty"`
	// FindingVerifyState 是它登记出来的那条漏洞的 AI 验证状态
	// （ai_unverified / ai_confirmed / 空）。看板必须靠它区分
	// "工具判据已登记"和"AI 已确认"，否则没跑 AI 的也会被显示成已确认。
	FindingVerifyState string `json:"finding_verify_state,omitempty"`
	CreatedAt          string `json:"created_at,omitempty"`
	VerifiedAt         string `json:"verified_at,omitempty"`
}

// 候选状态。
const (
	XSSCandidatePending  = "pending"
	XSSCandidateVerified = "verified"
	XSSCandidateRejected = "rejected"
)

const xssCandidateCols = `id, space_id, url, param, position, xss_type,
       payload, suggest_payload, description, hidden, status, reason, evidence,
       finding_id, created_at::text, COALESCE(verified_at::text,'')`

// scanXSSCandidatesState 扫带 verify_state 的查询（多一列）。
func scanXSSCandidatesState(rows *sql.Rows) ([]*XSSCandidate, error) {
	var out []*XSSCandidate
	for rows.Next() {
		c := &XSSCandidate{}
		if err := rows.Scan(&c.ID, &c.SpaceID, &c.URL, &c.Param, &c.Position, &c.XSSType,
			&c.Payload, &c.SuggestPayload, &c.Description, &c.Hidden, &c.Status,
			&c.Reason, &c.Evidence, &c.FindingID, &c.CreatedAt, &c.VerifiedAt,
			&c.FindingVerifyState); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func scanXSSCandidates(rows *sql.Rows) ([]*XSSCandidate, error) {
	var out []*XSSCandidate
	for rows.Next() {
		c := &XSSCandidate{}
		if err := rows.Scan(&c.ID, &c.SpaceID, &c.URL, &c.Param, &c.Position, &c.XSSType,
			&c.Payload, &c.SuggestPayload, &c.Description, &c.Hidden, &c.Status,
			&c.Reason, &c.Evidence, &c.FindingID, &c.CreatedAt, &c.VerifiedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// InsertXSSCandidates 批量写入候选；同一 (空间,URL,参数,位置,类型) 只保留一条。
//
// 去重键刻意不含 payload：同一个反射点会被不同 payload 反复命中，那是"命中次数"，
// 不是"多个漏洞"。重复扫描只会刷新已有记录，不会把候选表刷爆。
func (s *AssetStore) InsertXSSCandidates(cands []XSSCandidate) (int, error) {
	if len(cands) == 0 {
		return 0, nil
	}
	n := 0
	for _, c := range cands {
		if c.URL == "" {
			continue
		}
		_, err := s.db.Exec(`INSERT INTO xss_candidates
			(space_id, url, param, position, xss_type, payload, suggest_payload, description, hidden)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (space_id, url, param, position, xss_type) DO UPDATE
			SET suggest_payload = EXCLUDED.suggest_payload,
			    description     = EXCLUDED.description,
			    payload         = EXCLUDED.payload`,
			s.spaceID, c.URL, c.Param, c.Position, c.XSSType,
			c.Payload, c.SuggestPayload, c.Description, c.Hidden)
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// PendingXSSCandidates 取待验证候选，按 id 升序（先扫到的先验）。
// limit<=0 表示不限。
func (s *AssetStore) PendingXSSCandidates(limit int) ([]*XSSCandidate, error) {
	lim := ""
	if limit > 0 {
		lim = fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := s.db.Query(`SELECT `+xssCandidateCols+` FROM xss_candidates
		WHERE space_id = $1 AND status = 'pending' ORDER BY id`+lim, s.spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanXSSCandidates(rows)
}

// XSSCandidatesByIDs 按 id 取候选（校验空间归属，避免跨空间误操作）。
func (s *AssetStore) XSSCandidatesByIDs(ids []int64) ([]*XSSCandidate, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT `+xssCandidateCols+` FROM xss_candidates
		WHERE space_id = $1 AND id = ANY($2) ORDER BY id`, s.spaceID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanXSSCandidates(rows)
}

// XSSCandidateStats 返回各状态计数，供"还有多少没验"的进度判断。
func (s *AssetStore) XSSCandidateStats() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT status, count(*) FROM xss_candidates
		WHERE space_id = $1 GROUP BY status`, s.spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// MarkXSSCandidate 写验证结论。findingID>0 表示已验证并生成了漏洞节点。
func (s *AssetStore) MarkXSSCandidate(id int64, status, reason, evidence string, findingID int64) error {
	switch status {
	case XSSCandidateVerified, XSSCandidateRejected:
	default:
		return fmt.Errorf("候选状态只能是 verified/rejected，收到 %q", status)
	}
	_, err := s.db.Exec(`UPDATE xss_candidates
		SET status = $1, reason = $2, evidence = $3, finding_id = $4, verified_at = now()
		WHERE space_id = $5 AND id = $6`,
		status, reason, evidence, findingID, s.spaceID, id)
	return err
}

// XSSCandidatesByStatus 按状态取候选（"pending/verified/rejected/空=全部"）。
//
// 供 XScan 模块的漏洞列表使用：用户要能看到"扫出来什么、验过没有、结论是什么"，
// 而不只是 pending 队列。
func (s *AssetStore) XSSCandidatesByStatus(status string, limit int) ([]*XSSCandidate, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	// 列清单显式带表别名，并把 findings 的 verify_state 一并取出：
	// 看板要区分"工具判据已登记"和"AI 已确认"，否则没跑 AI 的也会显示成已确认漏洞。
	q := `SELECT c.id, c.space_id, c.url, c.param, c.position, c.xss_type,
	             c.payload, c.suggest_payload, c.description, c.hidden,
	             c.status, c.reason, c.evidence, c.finding_id,
	             c.created_at::text, COALESCE(c.verified_at::text,''),
	             COALESCE(f.verify_state,'')
	      FROM xss_candidates c
	      LEFT JOIN findings f ON f.id = c.finding_id AND f.space_id = c.space_id
	      WHERE c.space_id = $1`
	args := []any{s.spaceID}
	switch status {
	case "", "all":
	case XSSCandidatePending, XSSCandidateVerified, XSSCandidateRejected:
		q += ` AND c.status = $2`
		args = append(args, status)
	default:
		return nil, fmt.Errorf("status 只能是 pending/verified/rejected/all，收到 %q", status)
	}
	// pending 优先、再按 id：列表顶部永远是"该验没验的"。
	q += fmt.Sprintf(` ORDER BY (c.status = 'pending') DESC, c.id LIMIT %d`, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanXSSCandidatesState(rows)
}

// AssetIDsForURL 为候选里的 URL 找到应锚定的资产。
//
// 先精确匹配（资产 URL 与候选 URL 完全一致），失败再按 host 匹配：扫描器产出的候选
// URL 往往带一长串查询串（它自己拼的探测参数），与资产表里登记的干净 URL 不相等；
// 只做精确匹配会让"确认的漏洞"挂不到任何资产上，资产覆盖度也就统计不到。
func (s *AssetStore) AssetIDsForURL(rawURL string) ([]int64, error) {
	if ids, err := s.IDsByURL([]string{rawURL}); err == nil && len(ids) > 0 {
		return ids, nil
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return nil, err
	}
	host := strings.ToLower(u.Host)
	rows, err := s.db.Query(`SELECT id FROM assets
		WHERE space_id = $1 AND `+urlAuthoritySQL+` = $2
		ORDER BY id LIMIT 20`, s.spaceID, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			out = append(out, id)
		}
	}
	return out, rows.Err()
}

// CandidatesNeedingAIVerification 返回"还该让 AI 判一次"的候选：
//
//	pending（工具没判出结论）
//	或 finding_id>0 但对应漏洞的 verify_state='ai_unverified'（工具判据登记过、AI 还没裁决）
//
// 为什么需要第二类：工具判据只是"机器复核过反射"，不是 AI 结论。如果只取 pending，
// 那批已经被工具登记成漏洞的候选永远不会被 AI 判一次，看板上就永远停在「AI 未验证」——
// 用户点「一键验证」却什么都没变，这是最容易被当成 bug 的行为。
func (s *AssetStore) CandidatesNeedingAIVerification(limit int) ([]*XSSCandidate, error) {
	lim := ""
	args := []any{s.spaceID}
	if limit > 0 {
		lim = fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := s.db.Query(`SELECT `+xssCandidateCols+` FROM xss_candidates c
		WHERE c.space_id = $1
		  AND (c.status = 'pending'
		       OR (c.finding_id > 0 AND EXISTS (
		             SELECT 1 FROM findings f
		             WHERE f.id = c.finding_id AND f.space_id = c.space_id
		               AND f.verify_state = 'ai_unverified')))
		ORDER BY (c.status = 'pending') DESC, c.id`+lim, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanXSSCandidates(rows)
}
