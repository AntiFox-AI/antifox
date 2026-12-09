package db

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

//go:embed spaces_schema.sql
var spacesSchemaSQL string

var ErrRevisionConflict = errors.New("record changed; reload before saving")
var ErrSpaceMismatch = errors.New("reference does not belong to this space")

type Space struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Goal        string    `json:"goal"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

func (d *DB) InitSpaceSchema() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(spacesSchemaSQL); err != nil {
		return fmt.Errorf("space migration: %w", err)
	}
	return tx.Commit()
}
func scanSpace(row interface{ Scan(...any) error }) (*Space, error) {
	var s Space
	if e := row.Scan(&s.ID, &s.Name, &s.Goal, &s.Description, &s.CreatedAt, &s.UpdatedAt); e != nil {
		if e == sql.ErrNoRows {
			return nil, nil
		}
		return nil, e
	}
	return &s, nil
}
func (d *DB) ListSpaces() ([]*Space, error) {
	rs, e := d.Query(`SELECT id,name,goal,description,created_at,updated_at FROM spaces ORDER BY updated_at DESC,id DESC`)
	if e != nil {
		return nil, e
	}
	defer rs.Close()
	out := []*Space{}
	for rs.Next() {
		s, e := scanSpace(rs)
		if e != nil {
			return nil, e
		}
		out = append(out, s)
	}
	return out, rs.Err()
}
func (d *DB) GetSpace(id int64) (*Space, error) {
	return scanSpace(d.QueryRow(`SELECT id,name,goal,description,created_at,updated_at FROM spaces WHERE id=$1`, id))
}
func (d *DB) CreateSpace(name, goal, description string) (*Space, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("space name required")
	}
	return scanSpace(d.QueryRow(`INSERT INTO spaces(name,goal,description) VALUES($1,$2,$3) RETURNING id,name,goal,description,created_at,updated_at`, strings.TrimSpace(name), goal, description))
}
func (d *DB) UpdateSpace(id int64, name, goal, description string) (*Space, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("space name required")
	}
	return scanSpace(d.QueryRow(`UPDATE spaces SET name=$2,goal=$3,description=$4 WHERE id=$1 RETURNING id,name,goal,description,created_at,updated_at`, id, strings.TrimSpace(name), goal, description))
}

type SpaceDeletion struct {
	TaskIDs []int64  `json:"task_ids"`
	Files   []string `json:"files"`
}

// DeleteSpace deletes one container atomically. Derived content outlives individual
// tasks, but belongs to the space. Files are removed by the host after commit.
func (d *DB) DeleteSpace(id int64) (*SpaceDeletion, error) {
	tx, e := d.Begin()
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var locked int64
	if e = tx.QueryRow(`SELECT id FROM spaces WHERE id=$1 FOR UPDATE`, id).Scan(&locked); e != nil {
		if e == sql.ErrNoRows {
			return nil, nil
		}
		return nil, e
	}
	out := &SpaceDeletion{TaskIDs: []int64{}, Files: []string{}}
	rs, e := tx.Query(`SELECT id FROM tasks WHERE space_id=$1`, id)
	if e != nil {
		return nil, e
	}
	for rs.Next() {
		var n int64
		if e = rs.Scan(&n); e != nil {
			rs.Close()
			return nil, e
		}
		out.TaskIDs = append(out.TaskIDs, n)
	}
	if e = rs.Err(); e != nil {
		rs.Close()
		return nil, e
	}
	rs.Close()
	rs, e = tx.Query(`SELECT path FROM reports WHERE space_id=$1`, id)
	if e != nil {
		return nil, e
	}
	for rs.Next() {
		var p string
		if e = rs.Scan(&p); e != nil {
			rs.Close()
			return nil, e
		}
		out.Files = append(out.Files, p)
	}
	if e = rs.Err(); e != nil {
		rs.Close()
		return nil, e
	}
	rs.Close()
	// Exclusion rules belong to the space; the table is optional on a schema that
	// never ran the asset-scope migration (partial restore / isolated fixture).
	var hasExclusions bool
	if e = tx.QueryRow(`SELECT to_regclass('asset_exclusions') IS NOT NULL`).Scan(&hasExclusions); e != nil {
		return nil, e
	}
	if hasExclusions {
		if _, e = tx.Exec(`DELETE FROM asset_exclusions WHERE space_id=$1`, id); e != nil {
			return nil, e
		}
	}
	// Task rows reference exploration with RESTRICT. Remove registry rows first;
	// output records have intentionally retained numeric provenance, without FKs.
	for _, q := range []string{
		`DELETE FROM finding_evidence WHERE node_id IN (SELECT n.id FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE e.space_id=$1 UNION SELECT source_node_id FROM research_records WHERE space_id=$1 AND source_node_id IS NOT NULL)`,
		`DELETE FROM finding_traffic WHERE node_id IN (SELECT n.id FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE e.space_id=$1 UNION SELECT source_node_id FROM research_records WHERE space_id=$1 AND source_node_id IS NOT NULL)`,
		`DELETE FROM finding_enrichment WHERE node_id IN (SELECT n.id FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id WHERE e.space_id=$1 UNION SELECT source_node_id FROM research_records WHERE space_id=$1 AND source_node_id IS NOT NULL)`,
		`DELETE FROM tasks WHERE space_id=$1`,
		`DELETE FROM explorations WHERE space_id=$1`,
		`DELETE FROM findings WHERE space_id=$1`,
		`DELETE FROM reports WHERE space_id=$1`,
		`DELETE FROM conversations WHERE space_id=$1`,
		`DELETE FROM knowledge_docs WHERE space_id=$1`,
		`DELETE FROM knowledge_retrieval_logs WHERE space_id=$1`,
		`DELETE FROM assets WHERE space_id=$1`,
		`DELETE FROM company_scope WHERE space_id=$1`,
		`DELETE FROM companies WHERE space_id=$1`,
		`DELETE FROM spaces WHERE id=$1`,
	} {
		if _, e = tx.Exec(q, id); e != nil {
			return nil, e
		}
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return out, nil
}

type ResearchRecord struct {
	ID         int64           `json:"id"`
	SpaceID    int64           `json:"space_id"`
	Kind       string          `json:"kind"`
	Title      string          `json:"title"`
	Content    string          `json:"content"`
	Status     string          `json:"status"`
	Epistemic  string          `json:"epistemic"`
	Context    json.RawMessage `json:"context"`
	Conditions json.RawMessage `json:"conditions"`
	// BlockedBy / Remaining 是 conditions.missing 的拆分（阶段2）：
	// blocked_by=缺外部条件（凭据/出口/key，别反复重试）；
	// remaining=当前任务还差的活（立刻该干）。
	BlockedBy     json.RawMessage `json:"blocked_by,omitempty"`
	Remaining     json.RawMessage `json:"remaining,omitempty"`
	Attempts      json.RawMessage `json:"attempts"`
	NextSteps     json.RawMessage `json:"next_steps"`
	SourceTaskID  *int64          `json:"source_task_id,omitempty"`
	SourceNodeID  *int64          `json:"source_node_id,omitempty"`
	SourceAssetID *int64          `json:"source_asset_id,omitempty"`
	Revision      int64           `json:"revision"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}
type Relation struct {
	ID          int64     `json:"id"`
	SpaceID     int64     `json:"space_id"`
	SourceID    int64     `json:"source_id"`
	TargetID    int64     `json:"target_id"`
	Relation    string    `json:"relation"`
	Status      string    `json:"status"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}
type Page[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}
type RecordFilter struct {
	Kind, Status, Epistemic, Search string
	Limit, Offset                   int
	// IncludeLegacy also returns pre-tightening process records (fact/note/task/evidence).
	// Default false: the space only surfaces cross-task conclusions — clues, findings,
	// half-chains and their asset anchors.
	IncludeLegacy bool
}
type SpaceOverview struct {
	Space           *Space           `json:"space"`
	Counts          map[string]int   `json:"counts"`
	RecordsByKind   map[string]int   `json:"records_by_kind"`
	RecordsByStatus map[string]int   `json:"records_by_status"`
	TasksByStatus   map[string]int   `json:"tasks_by_status"`
	OpenChains      []ResearchRecord `json:"open_chains"`
	Candidates      []Relation       `json:"candidates"`
	RecentRecords   []ResearchRecord `json:"recent_records"`
	// 同空间共享信息：跨任务聚合，空间总览直接消费，任务删除后仍保留来源线索。
	Tasks              []SpaceTaskSummary    `json:"tasks"`
	Findings           []SpaceFindingSummary `json:"findings"`
	Assets             []SpaceAssetSummary   `json:"assets"`
	FindingsBySeverity map[string]int        `json:"findings_by_severity"`
	AssetsByType       map[string]int        `json:"assets_by_type"`
}

// SpaceTaskSummary 是空间内某个任务的聚合摘要（任务本身归属该空间）。
type SpaceTaskSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Description string `json:"description"`
	CreatedAt   string `json:"created_at"`
}

// SpaceFindingSummary 是空间内某条发现的跨任务摘要。
type SpaceFindingSummary struct {
	ID        int64  `json:"id"`
	TaskID    string `json:"task_id"`
	Vulnclass string `json:"vulnclass"`
	Severity  string `json:"severity"`
	Summary   string `json:"summary"`
	CreatedAt string `json:"created_at"`
}

// SpaceAssetSummary 是空间内某个资产的跨任务摘要。
type SpaceAssetSummary struct {
	ID        int64   `json:"id"`
	Type      string  `json:"type"`
	Title     string  `json:"title"`
	URL       string  `json:"url"`
	Domain    string  `json:"domain"`
	IP        string  `json:"ip"`
	TaskIDs   []int64 `json:"task_ids"`
	CreatedAt string  `json:"created_at"`
}

// ActivatableClue 是"挂着等条件"的可复用线索/半条链，注入 planner 每轮态势用。
//
// 取摘要而非全文：15 条 × 200 字 ≈ 3K token，会挤占本来已经很紧的上下文。
// 只给 title + blocked_by + 第一步 next_step，模型据此判断"条件满足了没"，
// 需要全文再调 list_research(id)。
type ActivatableClue struct {
	ID        int64    `json:"id"`
	Kind      string   `json:"kind"`
	Status    string   `json:"status"`
	Title     string   `json:"title"`
	BlockedBy []string `json:"blocked_by,omitempty"` // 等什么条件
	Remaining []string `json:"remaining,omitempty"`  // 还差多少活（进度型，可直接干）
	NextStep  string   `json:"next_step,omitempty"`  // 下一步接哪
	Attempts  int      `json:"attempts"`             // 试过几次
}

// ActivatableClues 取本空间里"还没结束、值得复用"的线索与半条链。
//
// 口径说明（容易搞错的地方）：
//   - **包含 open 也包含 blocked**：实测 clue 里 open 26 条、blocked 只有 2 条——
//     若只取 blocked，等于丢掉了绝大多数"等条件"的线索（worker 习惯写成 open），
//     整个需求就落空了。
//   - **排除 done**（已解决）**与 abandoned**（试够了）。
//   - **只取 clue/chain**：finding 的 status 是 confirmed（已确认漏洞），不是线索，
//     注进去只会稀释注意力。
//   - **排除触发器镜像**（mirror_key 非空）：实测有 6 条 clue/chain 也是镜像来的，
//     不是 worker 主动沉淀的结论。
//   - 优先取有 blocked_by 的（真正在等条件），其次按更新时间倒序。
func (d *DB) ActivatableClues(limit int) ([]ActivatableClue, error) {
	if limit <= 0 {
		limit = 15
	}
	rows, err := d.Query(`
		SELECT id, kind, status, title,
		       COALESCE(blocked_by, '[]'::jsonb),
		       COALESCE(remaining,  '[]'::jsonb),
		       COALESCE(next_steps, '[]'::jsonb),
		       COALESCE(jsonb_array_length(attempts), 0)
		  FROM research_records
		 WHERE space_id = $1
		   AND kind IN ('clue','chain')
		   AND status NOT IN ('done','abandoned')
		   AND mirror_key IS NULL
		 ORDER BY (jsonb_array_length(COALESCE(blocked_by,'[]'::jsonb)) > 0) DESC,
		          updated_at DESC
		 LIMIT $2`, d.SpaceID(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActivatableClue
	for rows.Next() {
		var c ActivatableClue
		var blockedRaw, remainRaw, nextRaw []byte
		if err := rows.Scan(&c.ID, &c.Kind, &c.Status, &c.Title,
			&blockedRaw, &remainRaw, &nextRaw, &c.Attempts); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(blockedRaw, &c.BlockedBy)
		_ = json.Unmarshal(remainRaw, &c.Remaining)
		var steps []string
		_ = json.Unmarshal(nextRaw, &steps)
		if len(steps) > 0 {
			c.NextStep = steps[0] // 只给第一步，省 token
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// GlobalOverview 是跨空间数据看板：把所有空间的关键指标汇总到一屏。
//
// 为什么需要：空间维度只能看单个空间；用户要在"研究空间"之上有个总览，
// 一眼看到所有空间的进度（测试了多少站点、多少漏洞、哪些任务在跑）。
// 实现上逐空间查再累加——空间数量是个位数，比自己拼一条巨型 SQL 更易读，
// 也避免 assets/findings/tasks 三表 distintas 相乘导致的笛卡尔积。
type GlobalOverview struct {
	Totals GlobalTotals    `json:"totals"`
	Spaces []SpaceMetrics  `json:"spaces"`
	Recent []GlobalFinding `json:"recent_findings"`
}

// GlobalTotals 是所有空间的合计值。
type GlobalTotals struct {
	Spaces      int `json:"spaces"`
	Assets      int `json:"assets"`
	Tested      int `json:"tested"`        // 已测资产数（reviewed_at 非空）
	UntestedP0  int `json:"untested_p0"`   // 未测的 P0 —— 渗透进度最关键的单一指标
	Findings    int `json:"findings"`      // 确认漏洞总数
	Tasks       int `json:"tasks"`         // 任务总数
	RunningTask int `json:"running_tasks"` // 正在跑的任务
	Chains      int `json:"chains"`        // 半条链（跨任务积累）
	Clues       int `json:"clues"`         // 线索（挂着等条件）
	// Tokens 是所有空间（含对话）的 token 消耗合计——成本视角的唯一总量。
	Tokens TokenUsage `json:"tokens"`
}

// SpaceMetrics 是单个空间的看板指标。
type SpaceMetrics struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Goal     string `json:"goal"`
	Assets   int    `json:"assets"`
	Tested   int    `json:"tested"`
	Findings int    `json:"findings"`
	Tasks    int    `json:"tasks"`
	Running  int    `json:"running"`
	P0Left   int    `json:"p0_left"` // 未测 P0
	Chains   int    `json:"chains"`
	Clues    int    `json:"clues"`
	// 优先级分布：未测数，用于看板画进度条
	ByPriority map[string]int `json:"by_priority"`
	ByStatus   map[string]int `json:"tasks_by_status"`
	// Tokens 是该空间的 token 消耗（任务 + 对话），用于对比各空间成本。
	Tokens TokenUsage `json:"tokens"`
}

// GlobalFinding 是跨空间的最近漏洞条目。
type GlobalFinding struct {
	ID        int64  `json:"id"`
	SpaceID   int64  `json:"space_id"`
	Space     string `json:"space"`
	Severity  string `json:"severity"`
	VulnClass string `json:"vulnclass"`
	Summary   string `json:"summary"`
	Created   string `json:"created_at"`
}

// GlobalOverview 汇总所有空间指标。
func (d *DB) GlobalOverview() (*GlobalOverview, error) {
	spaces, err := d.ListSpaces()
	if err != nil {
		return nil, err
	}
	out := &GlobalOverview{Spaces: make([]SpaceMetrics, 0, len(spaces)),
		Recent: make([]GlobalFinding, 0, 20)}
	out.Totals.Spaces = len(spaces)

	// 若查询失败则整体报错：总览不应静默展示为 0 token。
	tokenBySpace, err := d.TokenUsageBySpace()
	if err != nil {
		return nil, err
	}

	for _, sp := range spaces {
		m := SpaceMetrics{ID: sp.ID, Name: sp.Name, Goal: sp.Goal,
			ByPriority: map[string]int{}, ByStatus: map[string]int{}}
		// 资产/覆盖度
		_ = d.QueryRow(`SELECT count(*),
		       count(*) FILTER (WHERE reviewed_at IS NOT NULL),
		       count(*) FILTER (WHERE priority='P0' AND reviewed_at IS NULL)
		  FROM assets WHERE space_id=$1`, sp.ID).
			Scan(&m.Assets, &m.Tested, &m.P0Left)
		// 各优先级未测数
		if rows, e := d.Query(`SELECT COALESCE(priority,'?'), count(*) FILTER (WHERE reviewed_at IS NULL)
			FROM assets WHERE space_id=$1 AND priority IS NOT NULL GROUP BY 1`, sp.ID); e == nil {
			for rows.Next() {
				var p string
				var n int
				if rows.Scan(&p, &n) == nil {
					m.ByPriority[p] = n
				}
			}
			rows.Close()
		}
		// 漏洞数（独立 findings 表，不依赖空间镜像）
		_ = d.QueryRow(`SELECT count(*) FROM findings WHERE space_id=$1`, sp.ID).Scan(&m.Findings)
		// 任务数与运行中
		// 必须排除已删除任务：否则删掉的任务仍被算进"任务总数/运行中"，
		// 总览数字和空间任务列表对不上（用户会看到"总览 2 个任务"但列表只有 1 个）。
		if rows, e := d.Query(`SELECT COALESCE(status,'created'), count(*) FROM tasks
			WHERE space_id=$1 AND deleted_at IS NULL GROUP BY 1`, sp.ID); e == nil {
			for rows.Next() {
				var st string
				var n int
				if rows.Scan(&st, &n) == nil {
					m.ByStatus[st] = n
					m.Tasks += n
					// running/created 都算"在推进"，done/failed/timeout 是终态
					if st == "running" || st == "created" {
						m.Running += n
					}
				}
			}
			rows.Close()
		}
		// 跨任务积累的线索与半条链（排除触发器镜像）
		_ = d.QueryRow(`SELECT
			count(*) FILTER (WHERE kind='chain' AND status NOT IN ('done','abandoned')),
			count(*) FILTER (WHERE kind='clue'  AND status NOT IN ('done','abandoned'))
			FROM research_records WHERE space_id=$1 AND mirror_key IS NULL`, sp.ID).
			Scan(&m.Chains, &m.Clues)

		out.Totals.Assets += m.Assets
		out.Totals.Tested += m.Tested
		out.Totals.UntestedP0 += m.P0Left
		out.Totals.Findings += m.Findings
		out.Totals.Tasks += m.Tasks
		out.Totals.RunningTask += m.Running
		out.Totals.Chains += m.Chains
		out.Totals.Clues += m.Clues

		if u, ok := tokenBySpace[sp.ID]; ok {
			m.Tokens = u
		}
		out.Totals.Tokens.InputTokens += m.Tokens.InputTokens
		out.Totals.Tokens.OutputTokens += m.Tokens.OutputTokens
		out.Totals.Tokens.CacheReadTokens += m.Tokens.CacheReadTokens
		out.Totals.Tokens.CacheWriteTokens += m.Tokens.CacheWriteTokens
		out.Spaces = append(out.Spaces, m)
	}

	// 最近漏洞：跨空间取最新 20 条，看板"最新产出"区块用
	if rows, e := d.Query(`
		SELECT f.id, f.space_id, COALESCE(s.name,''), COALESCE(f.severity,''),
		       COALESCE(f.vulnclass,''), COALESCE(f.summary,''), f.created_at::text
		  FROM findings f LEFT JOIN spaces s ON s.id=f.space_id
		 ORDER BY f.created_at DESC LIMIT 20`); e == nil {
		for rows.Next() {
			var g GlobalFinding
			if rows.Scan(&g.ID, &g.SpaceID, &g.Space, &g.Severity, &g.VulnClass, &g.Summary, &g.Created) == nil {
				out.Recent = append(out.Recent, g)
			}
		}
		rows.Close()
	}
	return out, nil
}

// RecordCard 把一条研究记录压成 ≤220 字的「短卡」。
//
// 为什么需要：实测 list_research 被调用 286 次，返回内容平均 22,158 字符、
// 最大 230,201 字符——这是全系统最大的单次上下文开销之一。规划者真正需要的
// 是"这条线索讲什么、还缺什么"，而不是整段 content。细节仍可用 id 单独取全文。
func RecordCard(r ResearchRecord) string {
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = "(无标题)"
	}
	card := title
	// 正文只取第一句（到句号/换行），并硬截断，保证卡片短。
	if c := strings.TrimSpace(r.Content); c != "" {
		if i := strings.IndexAny(c, "。\n"); i > 0 {
			c = c[:i]
		}
		c = strings.TrimSpace(c)
		if len([]rune(c)) > 120 {
			c = string([]rune(c)[:120]) + "…"
		}
		if c != "" {
			card += " — " + c
		}
	}
	// 缺什么 / 还差多少，是"该不该继续"的关键判断依据
	var conds []string
	pickJSONStrings := func(raw json.RawMessage, label string) {
		var arr []string
		if len(raw) > 0 && json.Unmarshal(raw, &arr) == nil {
			for i, v := range arr {
				if i >= 2 {
					break
				}
				if s := strings.TrimSpace(v); s != "" {
					conds = append(conds, label+s)
				}
			}
		}
	}
	pickJSONStrings(r.BlockedBy, "缺:")
	pickJSONStrings(r.Remaining, "差:")
	// 下一步接哪里：链卡最 actionable 的信息（"接着打哪个接口"），
	// 只取第一条，避免卡片膨胀。
	var next []string
	if len(r.NextSteps) > 0 && json.Unmarshal(r.NextSteps, &next) == nil {
		for _, v := range next {
			if v = strings.TrimSpace(v); v != "" {
				if len([]rune(v)) > 60 {
					v = string([]rune(v)[:60]) + "…"
				}
				conds = append(conds, "下一步:"+v)
				break
			}
		}
	}
	if len(conds) > 0 {
		card += " [" + strings.Join(conds, "; ") + "]"
	}
	if len([]rune(card)) > 220 {
		card = string([]rune(card)[:220]) + "…"
	}
	return card
}
