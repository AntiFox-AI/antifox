package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// utf8Clean makes a string safe for a PostgreSQL text column. It (1) replaces
// invalid UTF-8 byte sequences with U+FFFD and (2) strips NUL (0x00) bytes.
// Tool output (nmap/curl/… stdout) can carry raw/truncated bytes that PostgreSQL's
// UTF8 encoding rejects ("invalid byte sequence for encoding UTF8"); without this
// the INSERT fails and the activity record is silently lost. NUL is *valid* UTF-8
// (U+0000) so ToValidUTF8 leaves it in place, yet PostgreSQL text still rejects it
// (SQLSTATE 22021) — so it must be removed separately. JSONB payloads are fine
// (json.Marshal already sanitizes), so only the plain text columns need it.
func utf8Clean(s string) string {
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return strings.ToValidUTF8(s, "�")
}

// Node is a typed reasoning node (= old task_nodes). kind ∈ goal|intent|finding|hint.
type Node struct {
	ID        int64           `json:"id"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload"`
	Priority  int             `json:"priority"`
	State     string          `json:"state"`
	Origin    string          `json:"origin,omitempty"`
	Owner     string          `json:"owner,omitempty"`
	Anchors   []int64         `json:"anchors,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
}

// Activity is one worker execution step (= old task_activity).
type Activity struct {
	ID        int64     `json:"id"`
	NodeID    *int64    `json:"node_id,omitempty"`
	Worker    string    `json:"worker,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Tool      string    `json:"tool,omitempty"`
	ToolUseID string    `json:"tool_use_id,omitempty"`
	IsError   bool      `json:"is_error"`
	Summary   string    `json:"summary,omitempty"`
	Detail    string    `json:"-"` // full blob; lazy-loaded, omitted from list payloads
	CreatedAt time.Time `json:"created_at"`
	// Token usage — set only on the terminal kind='result' record; nil elsewhere.
	InputTokens      *int `json:"input_tokens,omitempty"`
	OutputTokens     *int `json:"output_tokens,omitempty"`
	CacheReadTokens  *int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int `json:"cache_write_tokens,omitempty"`
}

// TokenUsage is a per-worker token aggregate (TokenStatsByWorker).
type TokenUsage struct {
	Worker           string `json:"worker"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// DailyTokenBucket is one day's global token aggregate across all tasks.
type DailyTokenBucket struct {
	Day             string `json:"day"` // "YYYY-MM-DD"
	InputTokens     int    `json:"input_tokens"`
	OutputTokens    int    `json:"output_tokens"`
	CacheReadTokens int    `json:"cache_read_tokens"`
}

// TokenDailyAll aggregates token consumption by calendar day (UTC) for the
// past `days` days across all explorations. Only kind='result' rows carry token
// counts (the terminal per-run summary), so there is no double-counting.
func (d *DB) TokenDailyAll(days int) ([]DailyTokenBucket, error) {
	if days <= 0 {
		days = 30
	}
	rows, err := d.Query(`
		SELECT TO_CHAR(DATE_TRUNC('day', a.created_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD') AS day,
		       COALESCE(SUM(input_tokens), 0),
		       COALESCE(SUM(output_tokens), 0),
		       COALESCE(SUM(cache_read_tokens), 0)
		FROM activity a JOIN explorations e ON e.id=a.exploration_id
		WHERE a.kind = 'result' AND e.space_id=$2
		  AND a.created_at >= NOW() - ($1 * INTERVAL '1 day')
		GROUP BY day
		ORDER BY day`, days, d.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DailyTokenBucket
	for rows.Next() {
		var b DailyTokenBucket
		if err := rows.Scan(&b.Day, &b.InputTokens, &b.OutputTokens, &b.CacheReadTokens); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ExplorationStore is a handle onto one exploration's reasoning graph + activity.
type ExplorationStore struct {
	db    *DB
	expID int64
}

// CreateExploration creates a new exploration root and returns its id.
func (d *DB) CreateExploration(description, goal string) (int64, error) {
	var id int64
	err := d.QueryRow(`INSERT INTO explorations(description, goal, space_id) VALUES ($1, $2, $3) RETURNING id`, description, goal, d.SpaceID()).Scan(&id)
	return id, err
}

// Exploration returns a handle bound to an exploration id.
func (d *DB) Exploration(id int64) *ExplorationStore { return &ExplorationStore{db: d, expID: id} }

// DB returns the underlying database handle (used to build sibling services, e.g.
// the knowledge-base service, from a store already threaded through the agents).
func (s *ExplorationStore) DB() *DB { return s.db }

func (s *ExplorationStore) ID() int64 { return s.expID }

// SpaceID returns the space this handle is scoped to.
func (s *ExplorationStore) SpaceID() int64 { return s.db.SpaceID() }

// Root returns the exploration's description and goal.
func (s *ExplorationStore) Root() (description, goal string, err error) {
	var d sql.NullString
	err = s.db.QueryRow(`SELECT description, goal FROM explorations WHERE id=$1 AND space_id=$2`, s.expID, s.SpaceID()).Scan(&d, &goal)
	return d.String, goal, err
}

// AddNode writes a typed reasoning node with optional anchors to asset ids.
func (s *ExplorationStore) AddNode(kind string, payload map[string]any, priority int, state, origin string, anchors []int64) (int64, error) {
	raw, _ := json.Marshal(payload)
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	if err := tx.QueryRow(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
SELECT id, $2, $3::jsonb, $4::int, $5, $6 FROM explorations WHERE id=$1 AND space_id=$7
RETURNING id`,
		s.expID, kind, string(raw), priority, state, origin, s.SpaceID()).Scan(&id); err != nil {
		return 0, err
	}
	for _, a := range anchors {
		var anchorID int64
		if err := tx.QueryRow(`INSERT INTO exploration_anchors(node_id, asset_id)
 SELECT $1,id FROM assets WHERE id=$2 AND space_id=$3
 ON CONFLICT (node_id, asset_id) DO UPDATE SET asset_id=EXCLUDED.asset_id RETURNING asset_id`, id, a, s.SpaceID()).Scan(&anchorID); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// AddIntent is a convenience: an open intent.
func (s *ExplorationStore) AddIntent(payload map[string]any, priority int, anchors []int64, origin string) (int64, error) {
	if origin == "" {
		origin = "planner"
	}
	return s.AddNode("intent", payload, priority, "open", origin, anchors)
}

// AddGoal writes a goal node (state open).
func (s *ExplorationStore) AddGoal(payload map[string]any, origin string) (int64, error) {
	return s.AddNode("goal", payload, 0, "open", origin, nil)
}

// OriginFactID returns this exploration's root fact id — the KindFact node with
// state='origin' seeded at task creation (the task root). Every intent traces
// back to it. Returns 0 (no error) when none exists (legacy explorations created
// under the old 'begin' root, or none yet).
func (s *ExplorationStore) OriginFactID() (int64, error) {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM exploration_nodes WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$2) AND kind='fact' AND state='origin' ORDER BY id LIMIT 1`, s.expID, s.SpaceID()).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

// Anchor records a node→asset reference edge (many-to-many): it captures which
// assets in the same space an exploration node touched, as lineage/provenance.
// Idempotent.
func (s *ExplorationStore) Anchor(nodeID, assetID int64) error {
	if nodeID <= 0 || assetID <= 0 {
		return nil
	}
	var allowed bool
	err := s.db.QueryRow(`WITH endpoint AS (
  SELECT n.id FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id
  WHERE n.id=$1 AND e.id=$3 AND e.space_id=$4
   AND EXISTS (SELECT 1 FROM assets WHERE id=$2 AND space_id=$4)
 ), inserted AS (
  INSERT INTO exploration_anchors(node_id, asset_id)
  SELECT id,$2::bigint FROM endpoint ON CONFLICT DO NOTHING
 ) SELECT EXISTS (SELECT 1 FROM endpoint)`, nodeID, assetID, s.expID, s.SpaceID()).Scan(&allowed)
	if err == nil && !allowed {
		return sql.ErrNoRows
	}
	return err
}

// Link adds a typed exploration edge (idempotent).
func (s *ExplorationStore) Link(from int64, rel string, to int64) error {
	var allowed bool
	err := s.db.QueryRow(`WITH endpoints AS (
  SELECT e.id AS exploration_id, src.id AS src_id, dst.id AS dst_id
  FROM explorations e JOIN exploration_nodes src ON src.exploration_id=e.id
                      JOIN exploration_nodes dst ON dst.exploration_id=e.id
  WHERE e.id=$1 AND src.id=$2 AND dst.id=$4 AND e.space_id=$5
 ), inserted AS (
  INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
  SELECT exploration_id,src_id,$3,dst_id FROM endpoints
  ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING
 ) SELECT EXISTS (SELECT 1 FROM endpoints)`, s.expID, from, rel, to, s.SpaceID()).Scan(&allowed)
	if err == nil && !allowed {
		return sql.ErrNoRows
	}
	return err
}

// SetNodeState updates any node's state (never deletes).
func (s *ExplorationStore) SetNodeState(id int64, state string) error {
	_, err := s.db.Exec(`UPDATE exploration_nodes SET state=$1 WHERE id=$2 AND exploration_id=(SELECT id FROM explorations WHERE id=$3 AND space_id=$4)`, state, id, s.expID, s.SpaceID())
	return err
}

// SetIntentState updates an intent node's state (done/blocked/exhausted/open).
// ResetRunningIntents returns any intent left in 'running' back to 'open' so it
// is re-claimed. Called on startup: a 'running' intent with no live worker (a
// backend restart or crashed worker goroutine left it stuck) would otherwise spin
// forever in the UI. Workers re-run an intent from scratch, so reopening is safe.
func (s *ExplorationStore) ResetRunningIntents() (int64, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes SET state='open', completed_at=NULL
WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$2) AND kind='intent' AND state='running'`, s.expID, s.SpaceID())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *ExplorationStore) SetIntentState(id int64, state string) error {
	// terminal states stamp completed_at; reopening (back to open/running) clears it.
	terminal := state == "done" || state == "blocked" || state == "exhausted" || state == "stopped"
	_, err := s.db.Exec(`UPDATE exploration_nodes
SET state=$1, completed_at = CASE WHEN $4 THEN now() ELSE NULL END
WHERE id=$2 AND exploration_id=(SELECT id FROM explorations WHERE id=$3 AND space_id=$5) AND kind='intent'`, state, id, s.expID, terminal, s.SpaceID())
	return err
}

const nodeCols = `id, kind, payload, priority, state, COALESCE(origin,''), COALESCE(owner,''), created_at`

func scanNode(sc interface{ Scan(...any) error }) (*Node, error) {
	var n Node
	var payload []byte
	if err := sc.Scan(&n.ID, &n.Kind, &payload, &n.Priority, &n.State, &n.Origin, &n.Owner, &n.CreatedAt); err != nil {
		return nil, err
	}
	n.Payload = json.RawMessage(payload)
	return &n, nil
}

func scanNodes(rows *sql.Rows) ([]*Node, error) {
	var out []*Node
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ListByKind lists nodes of a kind (newest first).
func (s *ExplorationStore) ListByKind(kind string, limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$4) AND kind=$2 ORDER BY id DESC LIMIT $3`, s.expID, kind, limit, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// GetNode returns one node of this exploration by id (nil, nil if not found).
func (s *ExplorationStore) GetNode(id int64) (*Node, error) {
	n, err := scanNode(s.db.QueryRow(`SELECT `+nodeCols+` FROM exploration_nodes WHERE id=$1 AND exploration_id=(SELECT id FROM explorations WHERE id=$2 AND space_id=$3)`, id, s.expID, s.SpaceID()))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return n, err
}

// Nodes lists all nodes (for graph viz).
func (s *ExplorationStore) Nodes(limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 2000
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$3) ORDER BY id LIMIT $2`, s.expID, limit, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// Edge is one row from exploration_edges.
type Edge struct {
	From int64
	Rel  string
	To   int64
}

// Edges lists exploration edges (for graph viz).
func (s *ExplorationStore) Edges(limit int) ([]Edge, error) {
	if limit <= 0 {
		limit = 5000
	}
	rows, err := s.db.Query(`SELECT src_id, rel, dst_id FROM exploration_edges WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$3) LIMIT $2`, s.expID, limit, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Edge
	for rows.Next() {
		var e Edge
		if err := rows.Scan(&e.From, &e.Rel, &e.To); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// FindingIntents maps each finding id to the intent that produced it (the
// intent --yields--> finding edge; report_finding links it). Findings with no
// producing intent are absent. Precise (JOIN, no edge-scan limit).
func (s *ExplorationStore) FindingIntents() (map[int64]int64, error) {
	rows, err := s.db.Query(`SELECT e.dst_id, e.src_id
FROM exploration_edges e
JOIN exploration_nodes n ON n.id = e.dst_id AND n.exploration_id = e.exploration_id
WHERE e.exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$3) AND e.rel=$2 AND n.kind='finding'`, s.expID, RelYields, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var findingID, intentID int64
		if err := rows.Scan(&findingID, &intentID); err != nil {
			return nil, err
		}
		out[findingID] = intentID
	}
	return out, rows.Err()
}

// Frontier returns open intents ordered by priority desc then id (FIFO tiebreak).
func (s *ExplorationStore) Frontier(limit int) ([]*Node, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$3) AND kind='intent' AND state='open'
ORDER BY priority DESC, id ASC LIMIT $2`, s.expID, limit, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// ClaimIntent atomically moves an open intent to running. Returns true if claimed.
func (s *ExplorationStore) ClaimIntent(id int64, owner string) (bool, error) {
	res, err := s.db.Exec(`UPDATE exploration_nodes SET state='running', owner=$1
WHERE id=$2 AND exploration_id=(SELECT id FROM explorations WHERE id=$3 AND space_id=$4) AND kind='intent' AND state='open'`, owner, id, s.expID, s.SpaceID())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// Stats returns node counts grouped by kind (for dashboard).
func (s *ExplorationStore) Stats() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT kind, count(*) FROM exploration_nodes WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$2) GROUP BY kind`, s.expID, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var k string
		var c int
		if err := rows.Scan(&k, &c); err != nil {
			return nil, err
		}
		out[k] = c
	}
	return out, rows.Err()
}

// --- activity (poll by global id cursor) ---

// AppendActivity records one worker step and returns its id.
func (s *ExplorationStore) AppendActivity(a Activity) (int64, error) {
	var id int64
	err := s.db.QueryRow(`
INSERT INTO activity(exploration_id, node_id, worker, kind, tool, tool_use_id, is_error, summary, detail, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
SELECT e.id,$2,NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),NULLIF($6,''),$7::boolean,NULLIF($8,''),NULLIF($9,''),$10::int,$11::int,$12::int,$13::int
FROM explorations e WHERE e.id=$1 AND e.space_id=$14
AND ($2::bigint IS NULL OR EXISTS (SELECT 1 FROM exploration_nodes WHERE id=$2 AND exploration_id=e.id))
RETURNING id`, s.expID, a.NodeID, utf8Clean(a.Worker), utf8Clean(a.Kind), utf8Clean(a.Tool), utf8Clean(a.ToolUseID), a.IsError, utf8Clean(a.Summary), utf8Clean(a.Detail),
		a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheWriteTokens, s.SpaceID()).Scan(&id)
	return id, err
}

// TokenTotal sums token usage across ALL workers for this exploration (whole-task
// total). Same source as TokenStatsByWorker (kind='result' rows), just ungrouped.
func (s *ExplorationStore) TokenTotal() (TokenUsage, error) {
	var u TokenUsage
	err := s.db.QueryRow(`SELECT
		COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0)
	FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$2) AND kind='result'`, s.expID, s.SpaceID()).
		Scan(&u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens)
	return u, err
}

// TokenTotalsAll returns the whole-task token total for every exploration in one
// query (exploration_id → total), so the task list can show per-task consumption
// without a query per row.
func (d *DB) TokenTotalsAll() (map[int64]TokenUsage, error) {
	rows, err := d.Query(`SELECT exploration_id,
		COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0)
	FROM activity a JOIN explorations e ON e.id=a.exploration_id
 WHERE a.kind='result' AND e.space_id=$1 GROUP BY exploration_id`, d.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TokenUsage{}
	for rows.Next() {
		var eid int64
		var u TokenUsage
		if err := rows.Scan(&eid, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens); err != nil {
			return nil, err
		}
		out[eid] = u
	}
	return out, rows.Err()
}

// LastActivityAll returns the unix time of the most recent activity per
// exploration (exploration_id → max created_at epoch), one query for all tasks.
// Persisted (unlike Engine.LastActivity's in-memory map), so it survives restarts
// and gives终态任务 a stable "ran until" time for computing run duration.
func (d *DB) LastActivityAll() (map[int64]int64, error) {
	rows, err := d.Query(`SELECT exploration_id, EXTRACT(EPOCH FROM MAX(a.created_at))::bigint
 FROM activity a JOIN explorations e ON e.id=a.exploration_id WHERE e.space_id=$1 GROUP BY exploration_id`, d.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var eid, ts int64
		if err := rows.Scan(&eid, &ts); err != nil {
			return nil, err
		}
		out[eid] = ts
	}
	return out, rows.Err()
}

// GoalCounts is the goal summary for one exploration.
type GoalCounts struct{ Total, Met int }

// GoalCountsAll returns goal totals (total / met) per exploration id, one query
// for all tasks — used by listTasks so the task list shows progress for every task.
func (d *DB) GoalCountsAll() (map[int64]GoalCounts, error) {
	rows, err := d.Query(`
		SELECT exploration_id,
		       COUNT(*) AS total,
		       COUNT(*) FILTER (WHERE n.state = 'met') AS met
		FROM exploration_nodes n JOIN explorations e ON e.id=n.exploration_id
		WHERE n.kind = 'goal' AND e.space_id=$1
		GROUP BY exploration_id`, d.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]GoalCounts{}
	for rows.Next() {
		var eid int64
		var gc GoalCounts
		if err := rows.Scan(&eid, &gc.Total, &gc.Met); err != nil {
			return nil, err
		}
		out[eid] = gc
	}
	return out, rows.Err()
}

// TokenStatsByWorker sums token usage per worker for this exploration (from the
// kind='result' records that carry usage). Used by the per-agent token display.
func (s *ExplorationStore) TokenStatsByWorker() ([]TokenUsage, error) {
	rows, err := s.db.Query(`SELECT COALESCE(worker,''),
		COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0)
	FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$2) AND kind='result'
	GROUP BY worker ORDER BY worker`, s.expID, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TokenUsage{}
	for rows.Next() {
		var u TokenUsage
		if err := rows.Scan(&u.Worker, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ActivityList returns steps after sinceID (exclusive), optionally filtered by node.
// Returns items and the new cursor (max id seen).
func (s *ExplorationStore) ActivityList(nodeID *int64, sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 300
	}
	var rows *sql.Rows
	var err error
	const cols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens`
	if nodeID != nil {
		rows, err = s.db.Query(`SELECT `+cols+`
FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$5) AND node_id=$2 AND id>$3 ORDER BY id LIMIT $4`, s.expID, *nodeID, sinceID, limit, s.SpaceID())
	} else {
		rows, err = s.db.Query(`SELECT `+cols+`
FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$4) AND id>$2 ORDER BY id LIMIT $3`, s.expID, sinceID, limit, s.SpaceID())
	}
	if err != nil {
		return nil, sinceID, err
	}
	defer rows.Close()
	out := []Activity{}
	cursor := sinceID
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens); err != nil {
			return nil, sinceID, err
		}
		if a.ID > cursor {
			cursor = a.ID
		}
		out = append(out, a)
	}
	return out, cursor, rows.Err()
}

// activityCols is the shared column list for activity SELECTs feeding scanActivity.
const activityCols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens`

// scanActivities scans rows selected with activityCols into byID (keyed by id, so the
// same row from two overlapping queries collapses to one). Closes rows.
func scanActivities(rows *sql.Rows, byID map[int64]Activity) error {
	defer rows.Close()
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens); err != nil {
			return err
		}
		byID[a.ID] = a
	}
	return rows.Err()
}

// ActivityReplay returns the transcript slice used to SEED a fresh SSE subscriber of
// the whole-task stream (nodeID==nil). It is the most-recent `limit` steps overall
// (so a long-running task shows CURRENT activity, not the first `limit` recon steps),
// UNIONed with the most-recent `limit` main-agent steps (worker='mainagent' — the
// 编排会话). The conversation is small but on a long task it predates the recent
// window; without this union it falls off the replay and 编排会话 renders empty even
// though the turns are persisted. Ascending by id; cursor = max id returned.
func (s *ExplorationStore) ActivityReplay(sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 2000
	}
	byID := map[int64]Activity{}
	// (1) most-recent `limit` steps overall — DESC+LIMIT then the caller sorts asc.
	recent, err := s.db.Query(`SELECT `+activityCols+`
FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$4) AND id>$2 ORDER BY id DESC LIMIT $3`, s.expID, sinceID, limit, s.SpaceID())
	if err != nil {
		return nil, sinceID, err
	}
	if err := scanActivities(recent, byID); err != nil {
		return nil, sinceID, err
	}
	// (2) most-recent `limit` main-agent steps — guarantees the conversation is present
	//     even when it is older than the overall recent window.
	conv, err := s.db.Query(`SELECT `+activityCols+`
FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$4) AND id>$2 AND worker='mainagent' ORDER BY id DESC LIMIT $3`, s.expID, sinceID, limit, s.SpaceID())
	if err != nil {
		return nil, sinceID, err
	}
	if err := scanActivities(conv, byID); err != nil {
		return nil, sinceID, err
	}
	out := make([]Activity, 0, len(byID))
	cursor := sinceID
	for _, a := range byID {
		out = append(out, a)
		if a.ID > cursor {
			cursor = a.ID
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, cursor, nil
}

// ActivityDetail lazily returns the full detail blob for one step.
func (s *ExplorationStore) ActivityDetail(id int64) (string, error) {
	var d sql.NullString
	err := s.db.QueryRow(`SELECT detail FROM activity WHERE id=$1 AND exploration_id=(SELECT id FROM explorations WHERE id=$2 AND space_id=$3)`, id, s.expID, s.SpaceID()).Scan(&d)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return d.String, err
}

// scanTrace reads the summary-only column set shared by the worker-trace tools
// (ActivityTrace / ActivityTraceSearch). Detail is never selected here — it is
// pulled separately, on demand, via ActivityByIDs.
func scanTrace(rows *sql.Rows) ([]Activity, error) {
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Worker, &a.Kind, &a.Tool, &a.IsError, &a.Summary); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const traceCols = `id, node_id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), is_error, COALESCE(summary,'')`

// ActivityTrace lists one work's steps (by intent/node id) for the trace tools:
// summaries only (detail is lazy — fetch via ActivityByIDs). thinking/usage rows
// are dropped so the caller sees the work's actions + observations, not the
// model's internal reasoning or token-accounting noise.
func (s *ExplorationStore) ActivityTrace(nodeID int64, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT `+traceCols+`
FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$4) AND node_id=$2 AND kind NOT IN ('thinking','usage')
ORDER BY id LIMIT $3`, s.expID, nodeID, limit, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityTraceSearch finds steps whose summary OR detail matches q
// (case-insensitive), returning summaries only. nodeID != nil scopes to one work;
// nil searches across ALL works (node_id IS NOT NULL — planner/main steps have no
// node_id, so this cleanly means "worker traces"). thinking/usage rows dropped.
func (s *ExplorationStore) ActivityTraceSearch(nodeID *int64, q string, limit int) ([]Activity, error) {
	if limit <= 0 {
		limit = 100
	}
	like := "%" + q + "%"
	var rows *sql.Rows
	var err error
	if nodeID != nil {
		rows, err = s.db.Query(`SELECT `+traceCols+`
FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$5) AND node_id=$2 AND kind NOT IN ('thinking','usage')
AND (summary ILIKE $3 OR detail ILIKE $3) ORDER BY id LIMIT $4`, s.expID, *nodeID, like, limit, s.SpaceID())
	} else {
		rows, err = s.db.Query(`SELECT `+traceCols+`
FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$4) AND node_id IS NOT NULL AND kind NOT IN ('thinking','usage')
AND (summary ILIKE $2 OR detail ILIKE $2) ORDER BY id LIMIT $3`, s.expID, like, limit, s.SpaceID())
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTrace(rows)
}

// ActivityByIDs loads full detail for specific step ids (the trace drill-down),
// scoped to this exploration. thinking rows are skipped (never returned, even if
// their id is asked for). Order is ascending id, not the input order.
func (s *ExplorationStore) ActivityByIDs(ids []int64) ([]Activity, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ph := make([]string, len(ids))
	args := make([]any, len(ids)+2)
	args[0], args[1] = s.expID, s.SpaceID()
	for i, id := range ids {
		ph[i] = fmt.Sprintf("$%d", i+3)
		args[i+2] = id
	}
	rows, err := s.db.Query(`SELECT id, node_id, COALESCE(kind,''), COALESCE(tool,''), is_error, COALESCE(detail,'')
FROM activity WHERE exploration_id=(SELECT id FROM explorations WHERE id=$1 AND space_id=$2) AND kind<>'thinking' AND id IN (`+strings.Join(ph, ",")+`) ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.NodeID, &a.Kind, &a.Tool, &a.IsError, &a.Detail); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AddStandaloneFinding writes a finding to the standalone findings table, which
// persists across task deletion (task_id / node_id become NULL when the task or
// exploration node is deleted). taskID and nodeID may be 0 (stored as NULL).
func (s *ExplorationStore) AddStandaloneFinding(taskID, nodeID int64, vulnclass, severity, summary, evidence, worker string, assetIDs []int64) (int64, error) {
	return s.db.addFinding(&s.expID, taskID, nodeID, vulnclass, severity, summary, evidence, worker, assetIDs)
}

// SetFindingReproduction stores the agent-captured structured reproduction recipe onto
// the standalone finding row (by node id). Written inline by report_finding.
func (s *ExplorationStore) SetFindingReproduction(nodeID int64, repro json.RawMessage) error {
	return s.db.setFindingReproduction(&s.expID, nodeID, repro)
}

// AnchoredAssets 返回某条意图（或任意节点）锚定的资产 id 列表。
// worker 收尾时用它把"这条意图测过哪些资产"批量标记 reviewed。
func (s *ExplorationStore) AnchoredAssets(nodeID int64) ([]int64, error) {
	rows, err := s.db.Query(`
		SELECT a.asset_id FROM exploration_anchors a
		JOIN assets s ON s.id = a.asset_id AND s.space_id = $2
		WHERE a.node_id = $1 ORDER BY a.asset_id`, nodeID, s.SpaceID())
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

// Primitive 是一条「利用原语」：从事实里提炼出的、可直接复用于攻击别处的原料
// （凭据 / token / 可写路径 / SSRF 入口 / 上传绕过…）。这是"认 A 打 B"的地基。
type Primitive struct {
	NodeID int64  `json:"node_id"`
	Type   string `json:"type"`
	Value  string `json:"value,omitempty"`
	Host   string `json:"host,omitempty"`
	Fact   string `json:"fact,omitempty"` // 来源事实摘要
}

// PrimitiveCount 返回本空间利用原语总数与最近几条。
func (s *ExplorationStore) PrimitiveCount(recent int) (int, []Primitive, error) {
	if recent <= 0 {
		recent = 5
	}
	var total int
	// 带空间校验：exploration_id 全局唯一，但句柄可能被传入别的空间的 id
	// （历史上出过跨空间串数据事故），这里把"只能读本空间"写成 SQL 约束而不是约定。
	if err := s.db.QueryRow(`SELECT count(*) FROM exploration_nodes
		WHERE exploration_id=$1 AND kind='fact' AND payload ? 'primitive'
		  AND EXISTS (SELECT 1 FROM explorations e WHERE e.id=$1 AND e.space_id=$2)`,
		s.expID, s.SpaceID()).Scan(&total); err != nil {
		return 0, nil, err
	}
	if total == 0 {
		return 0, nil, nil
	}
	list, err := s.ListPrimitives("", recent)
	return total, list, err
}

// ListPrimitives 按类型查询利用原语（type 为空=全部）。
func (s *ExplorationStore) ListPrimitives(typ string, limit int) ([]Primitive, error) {
	if limit <= 0 {
		limit = 30
	}
	args := []any{s.expID, s.SpaceID()}
	w := `exploration_id=$1 AND kind='fact' AND payload ? 'primitive'
		AND EXISTS (SELECT 1 FROM explorations e WHERE e.id=$1 AND e.space_id=$2)`
	if strings.TrimSpace(typ) != "" {
		args = append(args, typ)
		w += fmt.Sprintf(" AND payload->'primitive'->>'type'=$%d", len(args))
	}
	args = append(args, limit)
	rows, err := s.db.Query(`SELECT id, payload FROM exploration_nodes WHERE `+w+
		fmt.Sprintf(" ORDER BY id DESC LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Primitive
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var p map[string]any
		if json.Unmarshal(raw, &p) != nil {
			continue
		}
		prim, ok := p["primitive"].(map[string]any)
		if !ok {
			continue
		}
		item := Primitive{NodeID: id}
		item.Type, _ = prim["type"].(string)
		item.Value, _ = prim["value"].(string)
		item.Host, _ = prim["host"].(string)
		item.Fact, _ = p["summary"].(string)
		out = append(out, item)
	}
	return out, rows.Err()
}

// IntentPhaseCounts 按 stage/phase 统计意图（R4 阶段核算）。
//
// 目的：暴露"重打轻验"的结构性偏差——实测任务 15 里 xscan_xss: xss_verify = 32:3，
// 意图几乎全在 attack/recon，verify 阶段严重不足，planer 却无从得知。
// phase 存在 intent payload 的 phase 字段；未标注的归入 unlabeled。
func (s *ExplorationStore) IntentPhaseCounts() (map[string]int, error) {
	rows, err := s.db.Query(`SELECT COALESCE(NULLIF(payload->>'phase',''),NULLIF(payload->>'stage',''),'unlabeled') AS ph, count(*)
		FROM exploration_nodes
		WHERE exploration_id=$1 AND kind='intent' AND state IN ('open','running')
		  AND EXISTS (SELECT 1 FROM explorations e WHERE e.id=$1 AND e.space_id=$2)
		GROUP BY 1`, s.expID, s.SpaceID())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var ph string
		var n int
		if err := rows.Scan(&ph, &n); err != nil {
			return nil, err
		}
		out[ph] = n
	}
	return out, rows.Err()
}

// TokenUsageBySpace 按空间汇总 token 消耗（任务 run + 对话 run），跨全部空间一次查完。
//
// 为什么需要：TokenTotalsAll 只覆盖"当前空间的任务"，看板要的是"所有空间加起来烧了多少"。
// 两类消耗必须一起算——对话(chat)同样走 LLM，只统计任务会系统性低估真实用量
// （仪表盘早就把两者合并了，总览不能另立一套口径）。
// 全量聚合：不带 space 过滤，由调用方（总览接口）本身是跨空间视角。
func (d *DB) TokenUsageBySpace() (map[int64]TokenUsage, error) {
	rows, err := d.Query(`
		SELECT space_id,
		       COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		       COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0)
		FROM (
			SELECT e.space_id, a.input_tokens, a.output_tokens, a.cache_read_tokens, a.cache_write_tokens
			  FROM activity a JOIN explorations e ON e.id = a.exploration_id
			 WHERE a.kind = 'result'
			UNION ALL
			SELECT c.space_id, ca.input_tokens, ca.output_tokens, ca.cache_read_tokens, ca.cache_write_tokens
			  FROM conversation_activities ca JOIN conversations c ON c.id = ca.conversation_id
			 WHERE ca.kind = 'result'
		) u
		GROUP BY space_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]TokenUsage{}
	for rows.Next() {
		var sid int64
		var u TokenUsage
		if err := rows.Scan(&sid, &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens); err != nil {
			return nil, err
		}
		out[sid] = u
	}
	return out, rows.Err()
}
