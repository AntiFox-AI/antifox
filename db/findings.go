package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// DBFinding is a row in the standalone findings table (persists across task deletion).
type DBFinding struct {
	SpaceID         int64 `json:"space_id"`
	ID              int64
	TaskID          *int64
	NodeID          *int64
	VulnClass       string
	Severity        string
	Summary         string
	Evidence        string
	Worker          string
	AssetIDs        []int64
	CreatedAt       time.Time
	TaskDescription string          // populated via LEFT JOIN on tasks
	Reproduction    json.RawMessage // agent 就地记录的结构化复现过程(可空);null=无(走事后富化兜底)
	EvidenceLevel   string          `json:"evidence_level"`
	VerifyState     string          `json:"verify_state"`
}

// AddFinding inserts a finding into the standalone findings table. taskID and
// nodeID may be 0 (stored as NULL). Returns the new finding id.
func (d *DB) AddFinding(taskID, nodeID int64, vulnclass, severity, summary, evidence, worker string, assetIDs []int64) (int64, error) {
	return d.addFinding(nil, taskID, nodeID, vulnclass, severity, summary, evidence, worker, assetIDs)
}

// explorationID also restricts the source to a particular graph when supplied.
func (d *DB) addFinding(explorationID *int64, taskID, nodeID int64, vulnclass, severity, summary, evidence, worker string, assetIDs []int64) (int64, error) {
	aidsJSON, _ := json.Marshal(assetIDs)
	if assetIDs == nil {
		aidsJSON = []byte("[]")
	}
	var tid, nid *int64
	if taskID > 0 {
		tid = &taskID
	}
	if nodeID > 0 {
		nid = &nodeID
	}
	var id int64
	err := d.QueryRow(
		`INSERT INTO findings (task_id, node_id, vulnclass, severity, summary, evidence, worker, asset_ids, space_id)
   SELECT $1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9
   WHERE ($10::bigint IS NULL OR EXISTS (SELECT 1 FROM explorations WHERE id=$10 AND space_id=$9))
     AND ($1::bigint IS NULL OR EXISTS (SELECT 1 FROM tasks WHERE id=$1 AND space_id=$9
          AND ($10::bigint IS NULL OR exploration_id=$10)))
     AND ($2::bigint IS NULL OR EXISTS (
          SELECT 1 FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id
          WHERE n.id=$2 AND e.space_id=$9 AND ($10::bigint IS NULL OR e.id=$10)
            AND ($1::bigint IS NULL OR e.id=(SELECT exploration_id FROM tasks WHERE id=$1 AND space_id=$9))))
     AND NOT EXISTS (SELECT 1 FROM jsonb_array_elements_text($8::jsonb) AS ref(id)
       WHERE NOT EXISTS (SELECT 1 FROM assets WHERE id=ref.id::bigint AND space_id=$9))
   RETURNING id`,
		tid, nid, vulnclass, severity, summary, evidence, worker, string(aidsJSON), d.SpaceID(), explorationID,
	).Scan(&id)
	return id, err
}

// SetFindingReproduction stores the agent-captured structured reproduction recipe for
// the finding at nodeID (report_finding writes it inline). No-op on empty input.
func (d *DB) SetFindingReproduction(nodeID int64, repro json.RawMessage) error {
	return d.setFindingReproduction(nil, nodeID, repro)
}

func (d *DB) setFindingReproduction(explorationID *int64, nodeID int64, repro json.RawMessage) error {
	if len(repro) == 0 {
		return nil
	}
	_, err := d.Exec(`UPDATE findings SET reproduction=$1 WHERE node_id=$2 AND space_id=$3
 AND ($4::bigint IS NULL OR EXISTS (
  SELECT 1 FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id
  WHERE n.id=$2 AND e.id=$4 AND e.space_id=$3))`, string(repro), nodeID, d.SpaceID(), explorationID)
	return err
}

// GetFindingByNodeID returns the standalone finding row for an exploration node
// id (the canonical finding key), or (nil, nil) if none.
func (d *DB) GetFindingByNodeID(nodeID int64) (*DBFinding, error) {
	f := &DBFinding{}
	var aidsJSON, repro string
	err := d.QueryRow(`
		SELECT f.id, f.space_id, f.task_id, f.node_id, f.vulnclass, f.severity, f.summary,
		       f.evidence, f.worker, f.asset_ids, f.created_at,
		       COALESCE(t.description, '') AS task_description, COALESCE(f.reproduction::text, ''),
		       f.evidence_level, f.verify_state
		FROM findings f LEFT JOIN tasks t ON f.task_id = t.id AND f.space_id = t.space_id
		WHERE f.node_id = $1 AND f.space_id = $2
		ORDER BY f.id DESC LIMIT 1`, nodeID, d.SpaceID()).
		Scan(&f.ID, &f.SpaceID, &f.TaskID, &f.NodeID, &f.VulnClass, &f.Severity, &f.Summary,
			&f.Evidence, &f.Worker, &aidsJSON, &f.CreatedAt, &f.TaskDescription, &repro,
			&f.EvidenceLevel, &f.VerifyState)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(aidsJSON), &f.AssetIDs)
	if repro != "" {
		f.Reproduction = json.RawMessage(repro)
	}
	return f, nil
}

// ListFindings returns all findings (newest first), joined with task description.
func (d *DB) ListFindings(limit int) ([]*DBFinding, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := d.Query(`
		SELECT f.id, f.space_id, f.task_id, f.node_id, f.vulnclass, f.severity, f.summary,
		       f.evidence, f.worker, f.asset_ids, f.created_at,
		       COALESCE(t.description, '') AS task_description, f.evidence_level, f.verify_state
		FROM findings f
		LEFT JOIN tasks t ON f.task_id = t.id AND f.space_id = t.space_id
		WHERE f.space_id = $2
		  -- AI 已否证的不进发现列表：列表只代表"确认的 + 待判的"，
		  -- 否证混在里面会被误读成还有一堆待处理漏洞。存量脏数据也靠这句兜住。
		  AND f.verify_state <> 'ai_rejected'
        ORDER BY f.created_at DESC
		LIMIT $1`, limit, d.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*DBFinding{} // non-nil so an empty result marshals to [] not null
	for rows.Next() {
		f := &DBFinding{}
		var aidsJSON string
		if err := rows.Scan(&f.ID, &f.SpaceID, &f.TaskID, &f.NodeID, &f.VulnClass, &f.Severity,
			&f.Summary, &f.Evidence, &f.Worker, &aidsJSON, &f.CreatedAt, &f.TaskDescription,
			&f.EvidenceLevel, &f.VerifyState); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(aidsJSON), &f.AssetIDs)
		out = append(out, f)
	}
	return out, rows.Err()
}

// ── R4 验证铁律：findings.evidence_level ──────────────────────────────────────
//
// 取值：
//
//	machine_verified —— 证据里含可机读的 HTTP 请求/响应（请求行 + 状态码 + 关键正文），
//	                    或由工具（如 xss_verify）产出并已重放确认；
//	text_only        —— 只有文字描述/截图路径，无法机器复核。
//
// 报告默认只收 machine_verified：把"看起来像"和"确实打到了"分开，
// 交付件的可信度才是可辩护的。text_only 不是丢弃，而是留在库里等补证据。
const (
	EvidenceMachineVerified = "machine_verified"
	EvidenceTextOnly        = "text_only"
)

// SetFindingEvidenceLevel 记录某条漏洞的证据等级（按 node_id 定位）。
func (d *DB) SetFindingEvidenceLevel(nodeID int64, level string) error {
	if nodeID <= 0 {
		return nil
	}
	_, err := d.Exec(`UPDATE findings SET evidence_level=$1 WHERE node_id=$2 AND space_id=$3`,
		level, nodeID, d.SpaceID())
	return err
}

// FindingEvidenceLevels 返回本空间 node_id → evidence_level 映射（报告过滤用）。
func (d *DB) FindingEvidenceLevels() (map[int64]string, error) {
	rows, err := d.Query(`SELECT node_id, evidence_level FROM findings
		WHERE space_id=$1 AND node_id IS NOT NULL AND evidence_level <> ''`, d.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var nid int64
		var lv string
		if err := rows.Scan(&nid, &lv); err != nil {
			return nil, err
		}
		out[nid] = lv
	}
	return out, rows.Err()
}

// SetFindingEvidenceLevelByID 按 findings 表主键写证据等级。
//
// 与 SetFindingEvidenceLevel 的区别：后者按 node_id 定位，只适用于探索图里的漏洞节点；
// XScan 模块产生的漏洞是**空间级独立记录**（node_id 为 NULL），只能按主键写。
func (d *DB) SetFindingEvidenceLevelByID(id int64, level string) error {
	if id <= 0 || strings.TrimSpace(level) == "" {
		return nil
	}
	_, err := d.Exec(`UPDATE findings SET evidence_level=$1 WHERE id=$2 AND space_id=$3`, level, id, d.SpaceID())
	return err
}

// UpdateStandaloneFinding 更新一条空间级独立漏洞的内容（重验时复用同一条记录）。
//
// 为什么更新而不是再插一条：候选可以反复验证（换模型复核、目标修了又改回去），
// 每次都插新 finding 会让漏洞列表里堆出同一处的多条重复漏洞——那是明显的脏数据。
func (d *DB) UpdateStandaloneFinding(id int64, vulnclass, severity, summary, evidence string, assetIDs []int64) error {
	if id <= 0 {
		return fmt.Errorf("无效的 finding id")
	}
	aidsJSON, _ := json.Marshal(assetIDs)
	if assetIDs == nil {
		aidsJSON = []byte("[]")
	}
	res, err := d.Exec(`UPDATE findings SET vulnclass=$1, severity=$2, summary=$3, evidence=$4, asset_ids=$5::jsonb
		WHERE id=$6 AND space_id=$7`, vulnclass, severity, summary, evidence, string(aidsJSON), id, d.SpaceID())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("漏洞 %d 不存在或不属于本空间", id)
	}
	return nil
}

// DeleteStandaloneFinding 删除一条由平台验证生成的空间级漏洞（重验翻案时回滚）。
//
// 限定 worker='xscan-verify'：只允许回滚本模块自己生成的记录，绝不碰智能体上报的漏洞。
func (d *DB) DeleteStandaloneFinding(id int64) (int64, error) {
	if id <= 0 {
		return 0, nil
	}
	// 守卫必须是"本功能自己写的两类 worker"：XScan 的漏洞有两个来源——
	// xscan-verify（AI 裁决生成）与 xscan-auto（工具判据自动登记）。
	// 只放行前者会让撤回首者以外的记录静默失败（删除返回 0 行、不报错），
	// 表现为"AI 判了否证，可疑项却还留在发现列表里"。
	res, err := d.Exec(`DELETE FROM findings
		WHERE id=$1 AND space_id=$2 AND worker IN ('xscan-verify','xscan-auto')`, id, d.SpaceID())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ── 漏洞的 AI 验证状态 ────────────────────────────────────────────────────────
//
// 为什么要有这一维：工具（xscan）扫出来的命中是"可疑反射点"，不是结论。
// 看板必须让用户一眼看出"这条还没被 AI 判过"和"AI 确认过了"，否则
// "扫出来 4 条"和"确认 4 个漏洞"会被当成同一件事，交付时无法辩护。
const (
	VerifyStateNone         = ""              // 与 AI 验证无关（智能体自己上报的漏洞）
	VerifyStateAIUnverified = "ai_unverified" // 工具扫到、AI 还没判 → 看板「AI 未验证」
	VerifyStateAIConfirmed  = "ai_confirmed"  // AI 判定确实是漏洞 → 看板「AI 确认漏洞」
	VerifyStateAIRejected   = "ai_rejected"   // AI 判定不是漏洞 → 看板「不是漏洞」
)

// SetFindingVerifyState 写某条漏洞的 AI 验证状态（按 findings 主键，空间作用域内）。
func (d *DB) SetFindingVerifyState(id int64, state string) error {
	if id <= 0 {
		return nil
	}
	switch state {
	case VerifyStateNone, VerifyStateAIUnverified, VerifyStateAIConfirmed, VerifyStateAIRejected:
	default:
		return fmt.Errorf("verify_state 只能是 ''/ai_unverified/ai_confirmed/ai_rejected，收到 %q", state)
	}
	_, err := d.Exec(`UPDATE findings SET verify_state=$1 WHERE id=$2 AND space_id=$3`,
		state, id, d.SpaceID())
	return err
}

// VerifyStateStats 返回本空间各验证状态的漏洞数，供看板顶部计数。
func (d *DB) VerifyStateStats() (map[string]int, error) {
	rows, err := d.Query(`SELECT verify_state, count(*) FROM findings
		WHERE space_id=$1 GROUP BY verify_state`, d.SpaceID())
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
