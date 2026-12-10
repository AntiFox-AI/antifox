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

//go:embed special_tests_schema.sql
var specialTestsSchemaSQL string

// InitSpecialTestsSchema 应用专项测试表（幂等、仅新增）。不依赖空间/资产表，
// 因为专项是独立任务空间，自带资产表。
func (d *DB) InitSpecialTestsSchema() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(specialTestsSchemaSQL); err != nil {
		return fmt.Errorf("apply special tests schema: %w", err)
	}
	return tx.Commit()
}

// ---------- 类型 ----------

// SpecialTestCollector 是一个数据源采集配置：插件 + 凭据配置 + 根域查询模板。
// 一个专项可配置多个数据源，收集时对每个根域逐个数据源执行，结果合并去重。
type SpecialTestCollector struct {
	Plugin        string         `json:"plugin"`
	Config        map[string]any `json:"config"`
	QueryTemplate string         `json:"query_template"`
	Enabled       bool           `json:"enabled"`
}

type SpecialTest struct {
	ID                     int64          `json:"id"`
	Name                   string         `json:"name"`
	VulnName               string         `json:"vuln_name"`
	Severity               string         `json:"severity"`
	Description            string         `json:"description"`
	ScopeSyntax            string         `json:"scope_syntax"`
	CollectorPlugin        string         `json:"collector_plugin"`
	CollectorConfig        map[string]any `json:"collector_config"`
	CollectorQueryTemplate string         `json:"collector_query_template"`
	// Collectors 是多数据源配置（新）。为空时回退到上面的单数据源字段（兼容旧数据）。
	Collectors      []SpecialTestCollector `json:"collectors"`
	POCKind         string                 `json:"poc_kind"`
	POCScriptName   string                 `json:"poc_script_name"`
	POCScriptPath   string                 `json:"poc_script_path"`
	POCScriptSHA256 string                 `json:"poc_script_sha256"`
	POCConfig       map[string]any         `json:"poc_config"`
	ModelProfileID  int64                  `json:"model_profile_id"`
	LLMJudge        bool                   `json:"llm_judge"`
	Concurrency     int                    `json:"concurrency"`
	RateLimit       int                    `json:"rate_limit"`
	TimeoutMS       int                    `json:"timeout_ms"`
	MaxRetries      int                    `json:"max_retries"`
	Status          string                 `json:"status"`
	CreatedAt       time.Time              `json:"created_at"`
	UpdatedAt       time.Time              `json:"updated_at"`

	// 列表聚合（非表列）
	AssetTotal    int        `json:"asset_total"`
	AssetTested   int        `json:"asset_tested"`
	AssetHit      int        `json:"asset_hit"`
	LastRunStatus string     `json:"last_run_status"`
	LastRunAt     *time.Time `json:"last_run_at,omitempty"`
}

type SpecialTestAsset struct {
	ID          int64          `json:"id"`
	TestID      int64          `json:"test_id"`
	AssetKey    string         `json:"asset_key"`
	Host        string         `json:"host"`
	Port        int            `json:"port"`
	RootDomain  string         `json:"root_domain"`
	Source      string         `json:"source"`
	URL         string         `json:"url"`
	Status      string         `json:"status"`
	ToolProbe   map[string]any `json:"tool_probe"`
	LLMVerdict  map[string]any `json:"llm_verdict"`
	EvidenceDir string         `json:"evidence_dir"`
	FindingID   int64          `json:"finding_id"`
	Attempts    int            `json:"attempts"`
	TestedAt    *time.Time     `json:"tested_at,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
}

type SpecialTestCandidate struct {
	ID         int64          `json:"id"`
	TestID     int64          `json:"test_id"`
	RunID      int64          `json:"run_id"`
	AssetKey   string         `json:"asset_key"`
	Host       string         `json:"host"`
	Port       int            `json:"port"`
	RootDomain string         `json:"root_domain"`
	Source     string         `json:"source"`
	State      string         `json:"state"`
	Payload    map[string]any `json:"payload"`
	CreatedAt  time.Time      `json:"created_at"`
}

type SpecialTestRun struct {
	ID          int64      `json:"id"`
	TestID      int64      `json:"test_id"`
	Kind        string     `json:"kind"`
	Trigger     string     `json:"trigger"`
	Status      string     `json:"status"`
	Total       int        `json:"total"`
	Done        int        `json:"done"`
	Hit         int        `json:"hit"`
	Clean       int        `json:"clean"`
	Unreachable int        `json:"unreachable"`
	Errors      int        `json:"errors"`
	Log         string     `json:"log"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
}

// ---------- JSON 辅助 ----------

func marshalSpecialTestJSON(m map[string]any) []byte {
	if m == nil {
		return []byte(`{}`)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return []byte(`{}`)
	}
	return b
}

func unmarshalSpecialTestJSON(raw []byte) map[string]any {
	out := map[string]any{}
	if len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	return out
}

func marshalSpecialTestCollectors(in []SpecialTestCollector) []byte {
	if len(in) == 0 {
		return []byte(`[]`)
	}
	b, err := json.Marshal(in)
	if err != nil {
		return []byte(`[]`)
	}
	return b
}

func unmarshalSpecialTestCollectors(raw []byte) []SpecialTestCollector {
	out := []SpecialTestCollector{}
	if len(raw) == 0 {
		return out
	}
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = []SpecialTestCollector{}
	}
	return out
}

const specialTestSelectCols = `id, name, vuln_name, severity, description, scope_syntax,
 collector_plugin, collector_config, collector_query_template, collectors, poc_kind, poc_script_name,
 poc_script_path, poc_script_sha256, poc_config, model_profile_id, llm_judge,
 concurrency, rate_limit, timeout_ms, max_retries, status, created_at, updated_at`

// specialTestSelectColsT 是带 t. 前缀的同一组列，用于带 join 的查询，避免 status 等同名列歧义。
const specialTestSelectColsT = `t.id, t.name, t.vuln_name, t.severity, t.description, t.scope_syntax,
 t.collector_plugin, t.collector_config, t.collector_query_template, t.collectors, t.poc_kind, t.poc_script_name,
 t.poc_script_path, t.poc_script_sha256, t.poc_config, t.model_profile_id, t.llm_judge,
 t.concurrency, t.rate_limit, t.timeout_ms, t.max_retries, t.status, t.created_at, t.updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSpecialTest(row rowScanner) (*SpecialTest, error) {
	var t SpecialTest
	var cc, pc, colls []byte
	err := row.Scan(&t.ID, &t.Name, &t.VulnName, &t.Severity, &t.Description, &t.ScopeSyntax,
		&t.CollectorPlugin, &cc, &t.CollectorQueryTemplate, &colls, &t.POCKind, &t.POCScriptName,
		&t.POCScriptPath, &t.POCScriptSHA256, &pc, &t.ModelProfileID, &t.LLMJudge,
		&t.Concurrency, &t.RateLimit, &t.TimeoutMS, &t.MaxRetries, &t.Status, &t.CreatedAt, &t.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.CollectorConfig = unmarshalSpecialTestJSON(cc)
	t.POCConfig = unmarshalSpecialTestJSON(pc)
	t.Collectors = unmarshalSpecialTestCollectors(colls)
	return &t, nil
}

// ---------- 专项 CRUD ----------

func (d *DB) ListSpecialTests(q string, limit, offset int) ([]*SpecialTest, int, error) {
	if limit <= 0 {
		limit = 50
	}
	q = strings.TrimSpace(q)
	where := `WHERE ($1 = '' OR t.name ILIKE '%'||$1||'%' OR t.vuln_name ILIKE '%'||$1||'%')`
	var total int
	if err := d.QueryRow(`SELECT count(*) FROM special_tests t `+where, q).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := d.Query(`
SELECT `+specialTestSelectColsT+`,
 COALESCE(a.total,0), COALESCE(a.tested,0), COALESCE(a.hit,0),
 COALESCE(r.status,''), r.started_at
FROM special_tests t
LEFT JOIN (
  SELECT test_id, count(*) AS total,
         count(*) FILTER (WHERE status NOT IN ('pending','running')) AS tested,
         count(*) FILTER (WHERE status = 'hit') AS hit
  FROM special_test_assets GROUP BY test_id
) a ON a.test_id = t.id
LEFT JOIN LATERAL (
  SELECT status, started_at FROM special_test_runs WHERE test_id = t.id ORDER BY id DESC LIMIT 1
) r ON true
`+where+` ORDER BY t.updated_at DESC, t.id DESC LIMIT $2 OFFSET $3`, q, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]*SpecialTest, 0)
	for rows.Next() {
		var t SpecialTest
		var cc, pc, colls []byte
		var started sql.NullTime
		if err := rows.Scan(&t.ID, &t.Name, &t.VulnName, &t.Severity, &t.Description, &t.ScopeSyntax,
			&t.CollectorPlugin, &cc, &t.CollectorQueryTemplate, &colls, &t.POCKind, &t.POCScriptName,
			&t.POCScriptPath, &t.POCScriptSHA256, &pc, &t.ModelProfileID, &t.LLMJudge,
			&t.Concurrency, &t.RateLimit, &t.TimeoutMS, &t.MaxRetries, &t.Status, &t.CreatedAt, &t.UpdatedAt,
			&t.AssetTotal, &t.AssetTested, &t.AssetHit, &t.LastRunStatus, &started); err != nil {
			return nil, 0, err
		}
		t.CollectorConfig = unmarshalSpecialTestJSON(cc)
		t.POCConfig = unmarshalSpecialTestJSON(pc)
		t.Collectors = unmarshalSpecialTestCollectors(colls)
		if started.Valid {
			v := started.Time
			t.LastRunAt = &v
		}
		out = append(out, &t)
	}
	return out, total, rows.Err()
}

func (d *DB) GetSpecialTest(id int64) (*SpecialTest, error) {
	return scanSpecialTest(d.QueryRow(`SELECT `+specialTestSelectCols+` FROM special_tests WHERE id=$1`, id))
}

func (d *DB) CreateSpecialTest(t *SpecialTest) (*SpecialTest, error) {
	if strings.TrimSpace(t.Name) == "" {
		return nil, errors.New("专项名称不能为空")
	}
	applySpecialTestDefaults(t)
	return scanSpecialTest(d.QueryRow(`
INSERT INTO special_tests
 (name,vuln_name,severity,description,scope_syntax,collector_plugin,collector_config,collector_query_template,collectors,
  poc_kind,poc_script_name,poc_script_path,poc_script_sha256,poc_config,model_profile_id,llm_judge,
  concurrency,rate_limit,timeout_ms,max_retries,status)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)
RETURNING `+specialTestSelectCols,
		t.Name, t.VulnName, t.Severity, t.Description, t.ScopeSyntax, t.CollectorPlugin,
		marshalSpecialTestJSON(t.CollectorConfig), t.CollectorQueryTemplate, marshalSpecialTestCollectors(t.Collectors),
		t.POCKind, t.POCScriptName, t.POCScriptPath, t.POCScriptSHA256, marshalSpecialTestJSON(t.POCConfig),
		t.ModelProfileID, t.LLMJudge, t.Concurrency, t.RateLimit, t.TimeoutMS, t.MaxRetries, t.Status))
}

func (d *DB) UpdateSpecialTest(t *SpecialTest) (*SpecialTest, error) {
	if t.ID <= 0 {
		return nil, errors.New("缺少专项 id")
	}
	if strings.TrimSpace(t.Name) == "" {
		return nil, errors.New("专项名称不能为空")
	}
	applySpecialTestDefaults(t)
	return scanSpecialTest(d.QueryRow(`
UPDATE special_tests SET
 name=$2, vuln_name=$3, severity=$4, description=$5, scope_syntax=$6,
 collector_plugin=$7, collector_config=$8, collector_query_template=$9, collectors=$10,
 poc_kind=$11, poc_script_name=$12, poc_script_path=$13, poc_script_sha256=$14, poc_config=$15,
 model_profile_id=$16, llm_judge=$17, concurrency=$18, rate_limit=$19, timeout_ms=$20, max_retries=$21, status=$22,
 updated_at=now()
WHERE id=$1 RETURNING `+specialTestSelectCols,
		t.ID, t.Name, t.VulnName, t.Severity, t.Description, t.ScopeSyntax,
		t.CollectorPlugin, marshalSpecialTestJSON(t.CollectorConfig), t.CollectorQueryTemplate, marshalSpecialTestCollectors(t.Collectors),
		t.POCKind, t.POCScriptName, t.POCScriptPath, t.POCScriptSHA256, marshalSpecialTestJSON(t.POCConfig),
		t.ModelProfileID, t.LLMJudge, t.Concurrency, t.RateLimit, t.TimeoutMS, t.MaxRetries, t.Status))
}

func applySpecialTestDefaults(t *SpecialTest) {
	if t.Status == "" {
		t.Status = "draft"
	}
	if t.POCKind == "" {
		t.POCKind = "python"
	}
	if t.Concurrency <= 0 {
		t.Concurrency = 8
	}
	if t.RateLimit < 0 {
		t.RateLimit = 0
	}
	if t.TimeoutMS <= 0 {
		t.TimeoutMS = 30000
	}
	if t.MaxRetries < 0 {
		t.MaxRetries = 0
	}
	// 数据源列表：规范插件名/模板；老数据只有单数据源字段时自动补成一条，保证向后兼容。
	for i := range t.Collectors {
		t.Collectors[i].Plugin = strings.ToLower(strings.TrimSpace(t.Collectors[i].Plugin))
		t.Collectors[i].QueryTemplate = strings.TrimSpace(t.Collectors[i].QueryTemplate)
		if t.Collectors[i].QueryTemplate == "" {
			if q, ok := t.Collectors[i].Config["query"].(string); ok && strings.Contains(q, "{{root_domain}}") {
				t.Collectors[i].QueryTemplate = strings.TrimSpace(q)
			}
		}
		if t.Collectors[i].Config == nil {
			t.Collectors[i].Config = map[string]any{}
		}
	}
	if len(t.Collectors) == 0 && strings.TrimSpace(t.CollectorPlugin) != "" {
		t.Collectors = []SpecialTestCollector{{
			Plugin:        strings.ToLower(strings.TrimSpace(t.CollectorPlugin)),
			Config:        t.CollectorConfig,
			QueryTemplate: strings.TrimSpace(t.CollectorQueryTemplate),
			Enabled:       true,
		}}
	}
	// 同步单数据源字段（兼容旧前端/旧接口读法）：取第一个启用项，其次第一项。
	if len(t.Collectors) > 0 {
		pick := t.Collectors[0]
		for _, c := range t.Collectors {
			if c.Enabled {
				pick = c
				break
			}
		}
		t.CollectorPlugin = pick.Plugin
		t.CollectorConfig = pick.Config
		t.CollectorQueryTemplate = pick.QueryTemplate
	}
}

func (d *DB) DeleteSpecialTest(id int64) error {
	res, err := d.Exec(`DELETE FROM special_tests WHERE id=$1`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (d *DB) SetSpecialTestStatus(id int64, status string) error {
	_, err := d.Exec(`UPDATE special_tests SET status=$2, updated_at=now() WHERE id=$1`, id, status)
	return err
}

func (d *DB) SetSpecialTestModel(id, profileID int64) error {
	_, err := d.Exec(`UPDATE special_tests SET model_profile_id=$2, updated_at=now() WHERE id=$1`, id, profileID)
	return err
}

// ---------- 专项资产 ----------

const specialAssetCols = `id, test_id, asset_key, host, port, root_domain, source, url, status,
 tool_probe, llm_verdict, evidence_dir, finding_id, attempts, tested_at, created_at`

func scanSpecialAsset(row rowScanner) (*SpecialTestAsset, error) {
	var a SpecialTestAsset
	var probe, verdict []byte
	var tested sql.NullTime
	err := row.Scan(&a.ID, &a.TestID, &a.AssetKey, &a.Host, &a.Port, &a.RootDomain, &a.Source,
		&a.URL, &a.Status, &probe, &verdict, &a.EvidenceDir, &a.FindingID, &a.Attempts, &tested, &a.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.ToolProbe = unmarshalSpecialTestJSON(probe)
	a.LLMVerdict = unmarshalSpecialTestJSON(verdict)
	if tested.Valid {
		v := tested.Time
		a.TestedAt = &v
	}
	return &a, nil
}

// InsertSpecialAsset 插入一条专项资产；ignoreDup=true 时主键冲突静默跳过并返回 nil。
func (d *DB) InsertSpecialAsset(testID int64, a *SpecialTestAsset, ignoreDup bool) (*SpecialTestAsset, error) {
	if strings.TrimSpace(a.AssetKey) == "" {
		return nil, errors.New("asset_key 不能为空")
	}
	clause := ""
	if ignoreDup {
		clause = " ON CONFLICT (test_id, asset_key) DO NOTHING"
	}
	sqlText := `INSERT INTO special_test_assets
 (test_id, asset_key, host, port, root_domain, source, url, status)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)` + clause + `
 RETURNING ` + specialAssetCols
	if ignoreDup {
		// ON CONFLICT DO NOTHING 时 RETURNING 无行，必须用 Query 容忍空结果。
		rows, err := d.Query(sqlText, testID, a.AssetKey, a.Host, a.Port, a.RootDomain, a.Source, a.URL, "pending")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		if rows.Next() {
			return scanSpecialAsset(rows)
		}
		return nil, nil
	}
	return scanSpecialAsset(d.QueryRow(sqlText, testID, a.AssetKey, a.Host, a.Port, a.RootDomain, a.Source, a.URL, "pending"))
}

func (d *DB) ListSpecialAssets(testID int64, status, q string, limit, offset int) ([]*SpecialTestAsset, int, error) {
	if limit <= 0 {
		limit = 50
	}
	where := `WHERE test_id=$1 AND ($2='' OR status=$2) AND ($3='' OR host ILIKE '%'||$3||'%' OR url ILIKE '%'||$3||'%' OR root_domain ILIKE '%'||$3||'%')`
	var total int
	if err := d.QueryRow(`SELECT count(*) FROM special_test_assets `+where, testID, status, q).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := d.Query(`SELECT `+specialAssetCols+` FROM special_test_assets `+where+` ORDER BY id ASC LIMIT $4 OFFSET $5`, testID, status, q, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]*SpecialTestAsset, 0)
	for rows.Next() {
		a, err := scanSpecialAsset(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

func (d *DB) SpecialAssetCounts(testID int64) (map[string]int, error) {
	rows, err := d.Query(`SELECT status, count(*)::int FROM special_test_assets WHERE test_id=$1 GROUP BY status`, testID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[s] = n
	}
	return out, rows.Err()
}

func (d *DB) DeleteSpecialAssets(testID int64, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, 0, len(ids)+1)
	args = append(args, testID)
	ph := make([]string, len(ids))
	for i, id := range ids {
		args = append(args, id)
		ph[i] = fmt.Sprintf("$%d", i+2)
	}
	res, err := d.Exec(`DELETE FROM special_test_assets WHERE test_id=$1 AND id IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (d *DB) ResetRunningSpecialAssets(testID int64) error {
	_, err := d.Exec(`UPDATE special_test_assets SET status='pending' WHERE test_id=$1 AND status='running'`, testID)
	return err
}

func (d *DB) ListSpecialAssetsForRun(testID int64, mode string, ids []int64, limit int) ([]*SpecialTestAsset, error) {
	if limit <= 0 {
		limit = 100000
	}
	var rows *sql.Rows
	var err error
	switch mode {
	case "ids":
		if len(ids) == 0 {
			return nil, nil
		}
		args := []any{testID}
		ph := make([]string, len(ids))
		for i, id := range ids {
			args = append(args, id)
			ph[i] = fmt.Sprintf("$%d", i+2)
		}
		rows, err = d.Query(`SELECT `+specialAssetCols+` FROM special_test_assets WHERE test_id=$1 AND id IN (`+strings.Join(ph, ",")+`) ORDER BY id ASC`, args...)
	case "retry_failed":
		rows, err = d.Query(`SELECT `+specialAssetCols+` FROM special_test_assets WHERE test_id=$1 AND status IN ('error','unreachable') ORDER BY id ASC LIMIT $2`, testID, limit)
	case "all":
		rows, err = d.Query(`SELECT `+specialAssetCols+` FROM special_test_assets WHERE test_id=$1 ORDER BY id ASC LIMIT $2`, testID, limit)
	default: // pending
		rows, err = d.Query(`SELECT `+specialAssetCols+` FROM special_test_assets WHERE test_id=$1 AND status IN ('pending') ORDER BY id ASC LIMIT $2`, testID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*SpecialTestAsset, 0)
	for rows.Next() {
		a, err := scanSpecialAsset(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d *DB) GetSpecialAsset(id int64) (*SpecialTestAsset, error) {
	return scanSpecialAsset(d.QueryRow(`SELECT `+specialAssetCols+` FROM special_test_assets WHERE id=$1`, id))
}

func (d *DB) MarkSpecialAssetRunning(id int64) error {
	_, err := d.Exec(`UPDATE special_test_assets SET status='running', attempts=attempts+1 WHERE id=$1`, id)
	return err
}

func (d *DB) UpdateSpecialAssetResult(id int64, status, url string, probe, verdict map[string]any, evidenceDir string) error {
	if url != "" {
		_, err := d.Exec(`UPDATE special_test_assets SET status=$2, url=$3, tool_probe=$4, llm_verdict=$5, evidence_dir=$6, tested_at=now() WHERE id=$1`,
			id, status, url, marshalSpecialTestJSON(probe), marshalSpecialTestJSON(verdict), evidenceDir)
		return err
	}
	_, err := d.Exec(`UPDATE special_test_assets SET status=$2, tool_probe=$3, llm_verdict=$4, evidence_dir=$5, tested_at=now() WHERE id=$1`,
		id, status, marshalSpecialTestJSON(probe), marshalSpecialTestJSON(verdict), evidenceDir)
	return err
}

func (d *DB) ExistingSpecialAssetKeys(testID int64) (map[string]bool, error) {
	rows, err := d.Query(`SELECT asset_key FROM special_test_assets WHERE test_id=$1`, testID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}

// ---------- 收集候选 ----------

func (d *DB) ClearSpecialCandidates(testID int64) error {
	_, err := d.Exec(`DELETE FROM special_test_collect_candidates WHERE test_id=$1`, testID)
	return err
}

// InsertSpecialCandidates 批量写入候选；同 test_id+asset_key 冲突时更新状态与载荷。
func (d *DB) InsertSpecialCandidates(testID, runID int64, cands []*SpecialTestCandidate) error {
	if len(cands) == 0 {
		return nil
	}
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	stmt, err := tx.Prepare(`INSERT INTO special_test_collect_candidates
 (test_id, run_id, asset_key, host, port, root_domain, source, state, payload)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
 ON CONFLICT (test_id, asset_key) DO UPDATE SET state=EXCLUDED.state, payload=EXCLUDED.payload`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, c := range cands {
		if _, err := stmt.Exec(testID, runID, c.AssetKey, c.Host, c.Port, c.RootDomain, c.Source, c.State, marshalSpecialTestJSON(c.Payload)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *DB) ListSpecialCandidates(testID int64, state string, limit, offset int) ([]*SpecialTestCandidate, int, error) {
	if limit <= 0 {
		limit = 100
	}
	where := `WHERE test_id=$1 AND ($2='' OR state=$2)`
	var total int
	if err := d.QueryRow(`SELECT count(*) FROM special_test_collect_candidates `+where, testID, state).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := d.Query(`SELECT id,test_id,run_id,asset_key,host,port,root_domain,source,state,payload,created_at
 FROM special_test_collect_candidates `+where+` ORDER BY id ASC LIMIT $3 OFFSET $4`, testID, state, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]*SpecialTestCandidate, 0)
	for rows.Next() {
		var c SpecialTestCandidate
		var payload []byte
		if err := rows.Scan(&c.ID, &c.TestID, &c.RunID, &c.AssetKey, &c.Host, &c.Port, &c.RootDomain, &c.Source, &c.State, &payload, &c.CreatedAt); err != nil {
			return nil, 0, err
		}
		c.Payload = unmarshalSpecialTestJSON(payload)
		out = append(out, &c)
	}
	return out, total, rows.Err()
}

func (d *DB) SpecialCandidateCounts(testID int64) (map[string]int, error) {
	rows, err := d.Query(`SELECT state, count(*)::int FROM special_test_collect_candidates WHERE test_id=$1 GROUP BY state`, testID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[s] = n
	}
	return out, rows.Err()
}

// ConfirmSpecialCandidates 把 state='new' 的候选合并进专项资产表，返回新增条数。
func (d *DB) ConfirmSpecialCandidates(testID int64) (int64, error) {
	res, err := d.Exec(`INSERT INTO special_test_assets (test_id, asset_key, host, port, root_domain, source, status)
 SELECT test_id, asset_key, host, port, root_domain, source, 'pending'
 FROM special_test_collect_candidates WHERE test_id=$1 AND state='new'
 ON CONFLICT (test_id, asset_key) DO NOTHING`, testID)
	if err != nil {
		return 0, err
	}
	inserted, _ := res.RowsAffected()
	if _, err := d.Exec(`DELETE FROM special_test_collect_candidates WHERE test_id=$1 AND state='new'`, testID); err != nil {
		return inserted, err
	}
	return inserted, nil
}

// ---------- 运行批次 ----------

func (d *DB) CreateSpecialRun(testID int64, kind, trigger string, total int) (*SpecialTestRun, error) {
	row := d.QueryRow(`INSERT INTO special_test_runs (test_id, kind, trigger, status, total)
 VALUES ($1,$2,$3,'running',$4)
 RETURNING id,test_id,kind,trigger,status,total,done,hit,clean,unreachable,errors,log,started_at,finished_at`,
		testID, kind, trigger, total)
	return scanSpecialRun(row)
}

func scanSpecialRun(row rowScanner) (*SpecialTestRun, error) {
	var r SpecialTestRun
	var fin sql.NullTime
	err := row.Scan(&r.ID, &r.TestID, &r.Kind, &r.Trigger, &r.Status, &r.Total, &r.Done, &r.Hit,
		&r.Clean, &r.Unreachable, &r.Errors, &r.Log, &r.StartedAt, &fin)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if fin.Valid {
		v := fin.Time
		r.FinishedAt = &v
	}
	return &r, nil
}

func (d *DB) UpdateSpecialRunProgress(id int64, done, hit, clean, unreachable, errors int) error {
	_, err := d.Exec(`UPDATE special_test_runs SET done=$2,hit=$3,clean=$4,unreachable=$5,errors=$6 WHERE id=$1`,
		id, done, hit, clean, unreachable, errors)
	return err
}

func (d *DB) FinishSpecialRun(id int64, status, logText string) error {
	_, err := d.Exec(`UPDATE special_test_runs SET status=$2, log=$3, finished_at=now() WHERE id=$1`, id, status, logText)
	return err
}

func (d *DB) ListSpecialRuns(testID int64, limit, offset int) ([]*SpecialTestRun, int, error) {
	if limit <= 0 {
		limit = 20
	}
	var total int
	if err := d.QueryRow(`SELECT count(*) FROM special_test_runs WHERE test_id=$1`, testID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := d.Query(`SELECT id,test_id,kind,trigger,status,total,done,hit,clean,unreachable,errors,log,started_at,finished_at
 FROM special_test_runs WHERE test_id=$1 ORDER BY id DESC LIMIT $2 OFFSET $3`, testID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]*SpecialTestRun, 0)
	for rows.Next() {
		r, err := scanSpecialRun(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}

// LatestSpecialRun 返回最近一条指定 kind 的运行（无则 nil）。
func (d *DB) LatestSpecialRun(testID int64, kind string) (*SpecialTestRun, error) {
	row := d.QueryRow(`SELECT id,test_id,kind,trigger,status,total,done,hit,clean,unreachable,errors,log,started_at,finished_at
 FROM special_test_runs WHERE test_id=$1 AND ($2='' OR kind=$2) ORDER BY id DESC LIMIT 1`, testID, kind)
	return scanSpecialRun(row)
}
