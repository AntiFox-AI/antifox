package db

import (
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Asset subscription errors are stable sentinels for HTTP handlers.
var (
	ErrAssetSubscriptionInvalid  = errors.New("invalid asset subscription")
	ErrAssetSubscriptionNotFound = errors.New("asset subscription not found")
	ErrAssetSubscriptionBusy     = errors.New("asset subscription busy")
)

const assetSubscriptionLease = 10 * time.Minute

// 跨订阅去重的范围。
const (
	AssetSubscriptionDedupSpace        = "space"        // 同一空间内任一订阅收录过就算重复（默认）
	AssetSubscriptionDedupSubscription = "subscription" // 各订阅独立（旧行为）
)

// 关联行被跳过的原因。
const (
	AssetSubscriptionSkipReviewed          = "reviewed"           // 资产已被大模型测试过
	AssetSubscriptionSkipOtherSubscription = "other_subscription" // 已被同空间其它订阅收录
)

//go:embed subscriptions_schema.sql
var assetSubscriptionSchemaSQL string

// InitAssetSubscriptionSchema applies the subscription migration. It is kept
// separate from InitSpaceSchema because the latter creates research_spaces.
func (d *DB) InitAssetSubscriptionSchema() error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.Exec(assetSubscriptionSchemaSQL); err != nil {
		return fmt.Errorf("apply asset subscription schema: %w", err)
	}
	return tx.Commit()
}

// AssetSubscription is one configured asset collection source.
type AssetSubscription struct {
	ID                   int64           `json:"id"`
	SpaceID              int64           `json:"space_id"`
	Name                 string          `json:"name"`
	Description          string          `json:"description"`
	Plugin               string          `json:"plugin"`
	Config               json.RawMessage `json:"config"`
	Enabled              bool            `json:"enabled"`
	IntervalSeconds      int             `json:"interval_seconds"`
	AutoCreateTask       bool            `json:"auto_create_task"`
	SkipReviewed         bool            `json:"skip_reviewed"`
	DedupScope           string          `json:"dedup_scope"`
	TaskParams           json.RawMessage `json:"task_params"`
	MaxTasksPerRun       int             `json:"max_tasks_per_run"`
	MaxRetries           int             `json:"max_retries"`
	RetryIntervalSeconds int             `json:"retry_interval_seconds"`
	RetryAttempt         int             `json:"retry_attempt"`
	LastRunAt            *time.Time      `json:"last_run_at,omitempty"`
	LastRunStatus        string          `json:"last_run_status"`
	LastRunError         *string         `json:"last_run_error,omitempty"`
	LastNewAssets        *int            `json:"last_new_assets,omitempty"`
	NextRunAt            *time.Time      `json:"next_run_at,omitempty"`
	ClaimToken           string          `json:"-"`
	ClaimedAt            *time.Time      `json:"-"`
	LeaseUntil           *time.Time      `json:"-"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

// AssetSubscriptionInput is used by both create and update. Nil pointers
// retain the existing value in Update and select defaults in Create.
type AssetSubscriptionInput struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description"`
	Plugin               string          `json:"plugin"`
	Config               json.RawMessage `json:"config"`
	Enabled              *bool           `json:"enabled"`
	IntervalSeconds      *int            `json:"interval_seconds"`
	AutoCreateTask       *bool           `json:"auto_create_task"`
	SkipReviewed         *bool           `json:"skip_reviewed"`
	DedupScope           *string         `json:"dedup_scope"`
	TaskParams           json.RawMessage `json:"task_params"`
	MaxTasksPerRun       *int            `json:"max_tasks_per_run"`
	MaxRetries           *int            `json:"max_retries"`
	RetryIntervalSeconds *int            `json:"retry_interval_seconds"`
}

// AssetSubscriptionAsset records a subscription's first-seen ledger entry.
type AssetSubscriptionAsset struct {
	ID             int64  `json:"id"`
	SpaceID        int64  `json:"space_id"`
	SubscriptionID int64  `json:"subscription_id"`
	AssetID        int64  `json:"asset_id"`
	AssetKey       string `json:"asset_key"`
	AssetType      string `json:"asset_type"`
	AssetName      string `json:"asset_name"`
	Status         string `json:"status"`
	// SkipReason 说明 status=ignored 的原因：reviewed / other_subscription。
	SkipReason string `json:"skip_reason,omitempty"`
	// AssetReviewedAt / AssetReviewResult 是收录当时该资产"大模型测试"的快照。
	AssetReviewedAt   *time.Time `json:"asset_reviewed_at,omitempty"`
	AssetReviewResult string     `json:"asset_review_result,omitempty"`
	// DuplicateSubscriptionID 指向抢先收录同一 key 的那条订阅（跨订阅去重）。
	DuplicateSubscriptionID *int64     `json:"duplicate_subscription_id,omitempty"`
	TaskID                  *int64     `json:"task_id,omitempty"`
	FirstSeen               time.Time  `json:"first_seen"`
	LastSeen                time.Time  `json:"last_seen"`
	ClaimToken              *string    `json:"claim_token,omitempty"`
	ClaimedAt               *time.Time `json:"claimed_at,omitempty"`
	LeaseUntil              *time.Time `json:"lease_until,omitempty"`
}

// AssetSubscriptionRun is one execution audit record.
type AssetSubscriptionRun struct {
	ID             int64      `json:"id"`
	SpaceID        int64      `json:"space_id"`
	SubscriptionID int64      `json:"subscription_id"`
	Trigger        string     `json:"trigger"`
	Status         string     `json:"status"`
	AssetsFound    int        `json:"assets_found"`
	AssetsNew      int        `json:"assets_new"`
	TasksCreated   int        `json:"tasks_created"`
	Error          string     `json:"error,omitempty"`
	Log            string     `json:"log,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

// AssetSubscriptionCounts is the status breakdown for association rows.
type AssetSubscriptionCounts struct {
	Total       int `json:"total"`
	New         int `json:"new"`
	TaskCreated int `json:"task_created"`
	Ignored     int `json:"ignored"`
	// 跳过原因细分：已测过 / 已被其它订阅收录。
	SkippedReviewed  int `json:"skipped_reviewed"`
	SkippedDuplicate int `json:"skipped_duplicate"`
}

// AssetSubscriptionStats is the summary shown on the subscriptions list.
type AssetSubscriptionStats struct {
	Total           int `json:"total"`
	Enabled         int `json:"enabled"`
	AutoCreateTask  int `json:"auto_create_task"`
	RecentNewAssets int `json:"recent_new_assets"`
}

type AssetSubscriptionStore struct {
	db      *DB
	spaceID int64
}

func (d *DB) AssetSubscriptions() *AssetSubscriptionStore {
	return d.AssetSubscriptionsForSpace(d.SpaceID())
}
func (d *DB) AssetSubscriptionsForSpace(id int64) *AssetSubscriptionStore {
	scoped := d.ForSpace(id)
	return &AssetSubscriptionStore{db: scoped, spaceID: scoped.SpaceID()}
}
func (s *AssetSubscriptionStore) ForSpace(id int64) *AssetSubscriptionStore {
	return s.db.AssetSubscriptionsForSpace(id)
}
func (s *AssetSubscriptionStore) SpaceID() int64 { return s.spaceID }
func (s *AssetSubscriptionStore) DB() *DB        { return s.db }

func objectJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return json.RawMessage(`{}`), nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("JSON must be an object")
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func normalizeAssetSubscriptionInput(in AssetSubscriptionInput) (AssetSubscriptionInput, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Plugin = strings.TrimSpace(in.Plugin)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 {
		return in, fmt.Errorf("name must be 1..120 runes")
	}
	if in.Plugin == "" {
		return in, fmt.Errorf("plugin is required")
	}
	var err error
	if in.Config, err = objectJSON(in.Config); err != nil {
		return in, err
	}
	if in.TaskParams, err = objectJSON(in.TaskParams); err != nil {
		return in, err
	}
	if in.DedupScope == nil {
		scope := AssetSubscriptionDedupSpace
		in.DedupScope = &scope
	} else {
		scope := strings.ToLower(strings.TrimSpace(*in.DedupScope))
		if scope == "" {
			scope = AssetSubscriptionDedupSpace
		}
		if scope != AssetSubscriptionDedupSpace && scope != AssetSubscriptionDedupSubscription {
			return in, fmt.Errorf("dedup_scope must be space or subscription")
		}
		in.DedupScope = &scope
	}
	if in.SkipReviewed == nil {
		v := true // 默认跳过已被大模型测试过的资产
		in.SkipReviewed = &v
	}
	interval, maxTasks, retries, retryInterval := 86400, 10, 0, 300
	if in.IntervalSeconds != nil {
		interval = *in.IntervalSeconds
	}
	if in.MaxTasksPerRun != nil {
		maxTasks = *in.MaxTasksPerRun
	}
	if in.MaxRetries != nil {
		retries = *in.MaxRetries
	}
	if in.RetryIntervalSeconds != nil {
		retryInterval = *in.RetryIntervalSeconds
	}
	if interval < 60 || interval > 2592000 {
		return in, fmt.Errorf("interval_seconds must be 60..2592000")
	}
	if maxTasks < 0 || maxTasks > 100 {
		return in, fmt.Errorf("max_tasks_per_run must be 0..100")
	}
	if retries < 0 || retries > 10 {
		return in, fmt.Errorf("max_retries must be 0..10")
	}
	if retryInterval < 60 || retryInterval > 86400 {
		return in, fmt.Errorf("retry_interval_seconds must be 60..86400")
	}
	in.IntervalSeconds, in.MaxTasksPerRun, in.MaxRetries, in.RetryIntervalSeconds = &interval, &maxTasks, &retries, &retryInterval
	if in.Enabled == nil {
		v := false
		in.Enabled = &v
	}
	if in.AutoCreateTask == nil {
		v := false
		in.AutoCreateTask = &v
	}
	return in, nil
}

// NormalizeAssetSubscriptionInput validates and applies create defaults.
func NormalizeAssetSubscriptionInput(in AssetSubscriptionInput) (AssetSubscriptionInput, error) {
	n, err := normalizeAssetSubscriptionInput(in)
	if err != nil {
		return n, fmt.Errorf("%w: %v", ErrAssetSubscriptionInvalid, err)
	}
	return n, nil
}

const assetSubscriptionColumns = `id, space_id, name, description, plugin, config, enabled,
 interval_seconds, auto_create_task, skip_reviewed, dedup_scope, task_params, max_tasks_per_run, max_retries,
 retry_interval_seconds, retry_attempt, last_run_at, last_run_status, last_run_error,
 last_new_assets, next_run_at, COALESCE(claim_token,''), claimed_at, lease_until, created_at, updated_at`

func scanAssetSubscription(sc interface{ Scan(...any) error }) (*AssetSubscription, error) {
	var x AssetSubscription
	var config, params []byte
	var lastErr sql.NullString
	var lastNew sql.NullInt64
	var claim sql.NullString
	if err := sc.Scan(&x.ID, &x.SpaceID, &x.Name, &x.Description, &x.Plugin, &config, &x.Enabled,
		&x.IntervalSeconds, &x.AutoCreateTask, &x.SkipReviewed, &x.DedupScope, &params, &x.MaxTasksPerRun, &x.MaxRetries,
		&x.RetryIntervalSeconds, &x.RetryAttempt, &x.LastRunAt, &x.LastRunStatus, &lastErr,
		&lastNew, &x.NextRunAt, &claim, &x.ClaimedAt, &x.LeaseUntil, &x.CreatedAt, &x.UpdatedAt); err != nil {
		return nil, err
	}
	x.Config = append(json.RawMessage(nil), config...)
	x.TaskParams = append(json.RawMessage(nil), params...)
	x.ClaimToken = claim.String
	if lastErr.Valid {
		x.LastRunError = &lastErr.String
	}
	if lastNew.Valid {
		n := int(lastNew.Int64)
		x.LastNewAssets = &n
	}
	return &x, nil
}

func (s *AssetSubscriptionStore) Get(id int64) (*AssetSubscription, error) {
	x, err := scanAssetSubscription(s.db.QueryRow(`SELECT `+assetSubscriptionColumns+` FROM asset_subscriptions WHERE id=$1 AND space_id=$2`, id, s.spaceID))
	if err == sql.ErrNoRows {
		return nil, ErrAssetSubscriptionNotFound
	}
	if err != nil {
		return nil, err
	}
	return x, nil
}
func (s *AssetSubscriptionStore) Create(in AssetSubscriptionInput) (*AssetSubscription, error) {
	n, err := normalizeAssetSubscriptionInput(in)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAssetSubscriptionInvalid, err)
	}
	var id int64
	err = s.db.QueryRow(`INSERT INTO asset_subscriptions
	 (space_id,name,description,plugin,config,enabled,interval_seconds,auto_create_task,skip_reviewed,dedup_scope,task_params,max_tasks_per_run,max_retries,retry_interval_seconds)
	 VALUES($1,$2,$3,$4,$5::jsonb,$6,$7,$8,$9,$10,$11::jsonb,$12,$13,$14) RETURNING id`,
		s.spaceID, n.Name, in.Description, n.Plugin, n.Config, *n.Enabled, *n.IntervalSeconds, *n.AutoCreateTask,
		*n.SkipReviewed, *n.DedupScope, n.TaskParams, *n.MaxTasksPerRun, *n.MaxRetries, *n.RetryIntervalSeconds).Scan(&id)
	if err != nil {
		return nil, err
	}
	return s.Get(id)
}
func (s *AssetSubscriptionStore) Update(id int64, in AssetSubscriptionInput) (*AssetSubscription, error) {
	old, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	if in.Name == "" {
		in.Name = old.Name
	}
	if in.Plugin == "" {
		in.Plugin = old.Plugin
	}
	if in.Config == nil {
		in.Config = old.Config
	}
	if in.TaskParams == nil {
		in.TaskParams = old.TaskParams
	}
	if in.Enabled == nil {
		in.Enabled = &old.Enabled
	}
	if in.AutoCreateTask == nil {
		in.AutoCreateTask = &old.AutoCreateTask
	}
	if in.SkipReviewed == nil {
		in.SkipReviewed = &old.SkipReviewed
	}
	if in.DedupScope == nil {
		in.DedupScope = &old.DedupScope
	}
	if in.IntervalSeconds == nil {
		in.IntervalSeconds = &old.IntervalSeconds
	}
	if in.MaxTasksPerRun == nil {
		in.MaxTasksPerRun = &old.MaxTasksPerRun
	}
	if in.MaxRetries == nil {
		in.MaxRetries = &old.MaxRetries
	}
	if in.RetryIntervalSeconds == nil {
		in.RetryIntervalSeconds = &old.RetryIntervalSeconds
	}
	n, err := normalizeAssetSubscriptionInput(in)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAssetSubscriptionInvalid, err)
	}
	res, err := s.db.Exec(`UPDATE asset_subscriptions SET name=$1,description=$2,plugin=$3,config=$4::jsonb,enabled=$5,
	 interval_seconds=$6,auto_create_task=$7,skip_reviewed=$8,dedup_scope=$9,task_params=$10::jsonb,max_tasks_per_run=$11,max_retries=$12,retry_interval_seconds=$13
	 WHERE id=$14 AND space_id=$15`, n.Name, in.Description, n.Plugin, n.Config, *n.Enabled, *n.IntervalSeconds, *n.AutoCreateTask,
		*n.SkipReviewed, *n.DedupScope, n.TaskParams, *n.MaxTasksPerRun, *n.MaxRetries, *n.RetryIntervalSeconds, id, s.spaceID)
	if err != nil {
		return nil, err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		return nil, ErrAssetSubscriptionNotFound
	}
	return s.Get(id)
}
func (s *AssetSubscriptionStore) Delete(id int64) error {
	res, err := s.db.Exec(`DELETE FROM asset_subscriptions WHERE id=$1 AND space_id=$2`, id, s.spaceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAssetSubscriptionNotFound
	}
	return nil
}

func normalizeSubscriptionPage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}
func (s *AssetSubscriptionStore) List(q string, limit, offset int) ([]*AssetSubscription, int, error) {
	limit, offset = normalizeSubscriptionPage(limit, offset)
	q = strings.TrimSpace(q)
	args := []any{s.spaceID}
	where := "space_id=$1"
	if q != "" {
		args = append(args, "%"+q+"%")
		where += " AND (name ILIKE $2 OR description ILIKE $2 OR plugin ILIKE $2)"
	}
	var total int
	if err := s.db.QueryRow(`SELECT count(*) FROM asset_subscriptions WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit, offset)
	rows, err := s.db.Query(`SELECT `+assetSubscriptionColumns+` FROM asset_subscriptions WHERE `+where+` ORDER BY created_at DESC,id DESC LIMIT $`+fmt.Sprint(len(args)-1)+` OFFSET $`+fmt.Sprint(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]*AssetSubscription, 0)
	for rows.Next() {
		x, e := scanAssetSubscription(rows)
		if e != nil {
			return nil, 0, e
		}
		out = append(out, x)
	}
	return out, total, rows.Err()
}
func (s *AssetSubscriptionStore) Stats() (*AssetSubscriptionStats, error) {
	var out AssetSubscriptionStats
	err := s.db.QueryRow(`SELECT count(*),count(*) FILTER(WHERE enabled),count(*) FILTER(WHERE auto_create_task) FROM asset_subscriptions WHERE space_id=$1`, s.spaceID).Scan(&out.Total, &out.Enabled, &out.AutoCreateTask)
	if err != nil {
		return nil, err
	}
	err = s.db.QueryRow(`SELECT count(*) FROM asset_subscription_assets WHERE space_id=$1 AND first_seen >= now()-interval '24 hours'`, s.spaceID).Scan(&out.RecentNewAssets)
	return &out, err
}
func (s *AssetSubscriptionStore) UpdateIntervals(ids []int64, seconds int) (int, error) {
	if seconds < 60 || seconds > 2592000 {
		return 0, fmt.Errorf("%w: interval_seconds must be 60..2592000", ErrAssetSubscriptionInvalid)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	r, e := s.db.Exec(`UPDATE asset_subscriptions SET interval_seconds=$1 WHERE space_id=$2 AND id=ANY($3)`, seconds, s.spaceID, ids)
	if e != nil {
		return 0, e
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}
func (s *AssetSubscriptionStore) UpdateTaskGoal(ids []int64, goal string) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	r, e := s.db.Exec(`UPDATE asset_subscriptions SET task_params=jsonb_set(COALESCE(task_params,'{}'::jsonb),'{goal}',to_jsonb($1::text),true) WHERE space_id=$2 AND id=ANY($3)`, goal, s.spaceID, ids)
	if e != nil {
		return 0, e
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

// subscriptionMaxTaskTimeout 与任务创建接口的上限保持一致（30 天）。
// 批量设置时若允许写入更大的值，之后每次建任务都会在参数校验处失败，
// 而失败原因指向"任务参数"，排查时很难联想到是批量设置写坏了参数。
const subscriptionMaxTaskTimeout = 30 * 24 * 60 * 60

func (s *AssetSubscriptionStore) UpdateTaskTimeout(ids []int64, seconds int) (int, error) {
	if seconds < 0 || seconds > subscriptionMaxTaskTimeout {
		return 0, fmt.Errorf("%w: timeout_seconds must be 0..%d", ErrAssetSubscriptionInvalid, subscriptionMaxTaskTimeout)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	r, e := s.db.Exec(`UPDATE asset_subscriptions SET task_params=jsonb_set(COALESCE(task_params,'{}'::jsonb),'{timeout_seconds}',to_jsonb($1::int),true) WHERE space_id=$2 AND id=ANY($3)`, seconds, s.spaceID, ids)
	if e != nil {
		return 0, e
	}
	n, _ := r.RowsAffected()
	return int(n), nil
}

func tokenString() (string, error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
func (s *AssetSubscriptionStore) ClaimAssetSubscription(id int64, now time.Time) (*AssetSubscription, string, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	tok, e := tokenString()
	if e != nil {
		return nil, "", e
	}
	var exists bool
	if e = s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM asset_subscriptions WHERE id=$1 AND space_id=$2)`, id, s.spaceID).Scan(&exists); e != nil {
		return nil, "", e
	}
	if !exists {
		return nil, "", ErrAssetSubscriptionNotFound
	}
	x, e := scanAssetSubscription(s.db.QueryRow(`UPDATE asset_subscriptions SET last_run_status='running',claim_token=$1,claimed_at=$2,lease_until=$2+interval '10 minutes',next_run_at=$2+interval_seconds*interval '1 second' WHERE id=$3 AND space_id=$4 AND (last_run_status <> 'running' OR lease_until IS NULL OR lease_until <= $2) RETURNING `+assetSubscriptionColumns, tok, now, id, s.spaceID))
	if e != nil {
		if e == sql.ErrNoRows {
			return nil, "", ErrAssetSubscriptionBusy
		}
		return nil, "", e
	}
	return x, tok, nil
}

func (s *AssetSubscriptionStore) claimDue(now time.Time, limit int, all bool) ([]*AssetSubscription, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if limit <= 0 {
		limit = 8
	}
	if limit > 100 {
		limit = 100
	}
	tx, e := s.db.Begin()
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	where := `enabled AND (next_run_at IS NULL OR next_run_at <= $1) AND (last_run_status <> 'running' OR lease_until IS NULL OR lease_until <= $1)`
	args := []any{now, limit}
	if !all {
		where += ` AND space_id=$3`
		args = append(args, s.spaceID)
	}
	rows, e := tx.Query(`SELECT `+assetSubscriptionColumns+` FROM asset_subscriptions WHERE `+where+` ORDER BY COALESCE(next_run_at,created_at),id LIMIT $2 FOR UPDATE SKIP LOCKED`, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	picked := make([]*AssetSubscription, 0)
	for rows.Next() {
		x, er := scanAssetSubscription(rows)
		if er != nil {
			return nil, er
		}
		picked = append(picked, x)
	}
	if er := rows.Err(); er != nil {
		return nil, er
	}
	if er := rows.Close(); er != nil {
		return nil, er
	}
	for i, x := range picked {
		tok, er := tokenString()
		if er != nil {
			return nil, er
		}
		q := `UPDATE asset_subscriptions SET last_run_status='running',claim_token=$1,claimed_at=$2,lease_until=$2+interval '10 minutes',next_run_at=$2+interval_seconds*interval '1 second' WHERE id=$3 AND space_id=$4 RETURNING ` + assetSubscriptionColumns
		updated, er := scanAssetSubscription(tx.QueryRow(q, tok, now, x.ID, x.SpaceID))
		if er != nil {
			return nil, er
		}
		picked[i] = updated
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	return picked, nil
}

// ClaimDueAssetSubscriptions claims due subscriptions in the current space.
func (s *AssetSubscriptionStore) ClaimDueAssetSubscriptions(now time.Time, limit int) ([]*AssetSubscription, error) {
	return s.claimDue(now, limit, false)
}

// ClaimDueAssetSubscriptionsAll is intentionally scheduler-only and crosses spaces.
func (s *AssetSubscriptionStore) ClaimDueAssetSubscriptionsAll(now time.Time, limit int) ([]*AssetSubscription, error) {
	return s.claimDue(now, limit, true)
}
func (s *AssetSubscriptionStore) ReleaseAssetSubscriptionClaim(id int64, token string) error {
	if token == "" {
		return fmt.Errorf("%w: claim token is required", ErrAssetSubscriptionInvalid)
	}
	r, e := s.db.Exec(`UPDATE asset_subscriptions SET last_run_status='',claim_token=NULL,claimed_at=NULL,lease_until=NULL,next_run_at=now() WHERE id=$1 AND space_id=$2 AND claim_token=$3`, id, s.spaceID, token)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrAssetSubscriptionBusy
	}
	return nil
}
func (s *AssetSubscriptionStore) MarkAssetSubscriptionRestarted(subID int64) error {
	// Without an owner token, only recover an expired lease. A live lease may
	// belong to another process and must never be cleared by a stale shutdown.
	r, e := s.db.Exec(`UPDATE asset_subscriptions SET last_run_status='error',last_run_error='执行中断（服务重启）',next_run_at=now(),claim_token=NULL,claimed_at=NULL,lease_until=NULL WHERE id=$1 AND space_id=$2 AND last_run_status='running' AND (lease_until IS NULL OR lease_until <= now())`, subID, s.spaceID)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrAssetSubscriptionBusy
	}
	return nil
}

// MarkAssetSubscriptionRestartedWithToken records shutdown for the current
// instance's claim only, leaving any later lease untouched.
func (s *AssetSubscriptionStore) MarkAssetSubscriptionRestartedWithToken(subID int64, token string) error {
	if token == "" {
		return fmt.Errorf("%w: claim token is required", ErrAssetSubscriptionInvalid)
	}
	r, e := s.db.Exec(`UPDATE asset_subscriptions SET last_run_status='error',last_run_error='执行中断（服务重启）',next_run_at=now(),claim_token=NULL,claimed_at=NULL,lease_until=NULL WHERE id=$1 AND space_id=$2 AND last_run_status='running' AND claim_token=$3`, subID, s.spaceID, token)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrAssetSubscriptionBusy
	}
	return nil
}

const assetSubscriptionRunColumns = `id,space_id,subscription_id,trigger,status,assets_found,assets_new,tasks_created,error,log,started_at,finished_at`

func scanAssetSubscriptionRun(sc interface{ Scan(...any) error }) (*AssetSubscriptionRun, error) {
	var x AssetSubscriptionRun
	if e := sc.Scan(&x.ID, &x.SpaceID, &x.SubscriptionID, &x.Trigger, &x.Status, &x.AssetsFound, &x.AssetsNew, &x.TasksCreated, &x.Error, &x.Log, &x.StartedAt, &x.FinishedAt); e != nil {
		return nil, e
	}
	return &x, nil
}
func (s *AssetSubscriptionStore) StartAssetSubscriptionRun(subID int64, trigger string) (*AssetSubscriptionRun, error) {
	if trigger != "schedule" && trigger != "manual" && trigger != "retry" {
		return nil, fmt.Errorf("%w: invalid trigger", ErrAssetSubscriptionInvalid)
	}
	var id int64
	e := s.db.QueryRow(`INSERT INTO asset_subscription_runs(space_id,subscription_id,trigger) SELECT space_id,id,$1 FROM asset_subscriptions WHERE id=$2 AND space_id=$3 RETURNING id`, trigger, subID, s.spaceID).Scan(&id)
	if e == sql.ErrNoRows {
		return nil, ErrAssetSubscriptionNotFound
	}
	if e != nil {
		return nil, e
	}
	return scanAssetSubscriptionRun(s.db.QueryRow(`SELECT `+assetSubscriptionRunColumns+` FROM asset_subscription_runs WHERE id=$1 AND space_id=$2`, id, s.spaceID))
}
func (s *AssetSubscriptionStore) FinishAssetSubscriptionRun(runID int64, status string, found, newCount, tasks int, errMsg, logText string) error {
	if status != "success" && status != "error" && status != "running" {
		return fmt.Errorf("%w: invalid run status", ErrAssetSubscriptionInvalid)
	}
	r, e := s.db.Exec(`UPDATE asset_subscription_runs SET status=$1,assets_found=$2,assets_new=$3,tasks_created=$4,error=$5,log=$6,finished_at=CASE WHEN $1='running' THEN NULL ELSE now() END WHERE id=$7 AND space_id=$8`, status, found, newCount, tasks, errMsg, logText, runID, s.spaceID)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrAssetSubscriptionNotFound
	}
	return nil
}
func (s *AssetSubscriptionStore) FinishAssetSubscription(subID int64, token, status string, newCount int, errMsg string, allowRetry bool) error {
	if status != "success" && status != "error" {
		return fmt.Errorf("%w: status must be success or error", ErrAssetSubscriptionInvalid)
	}
	if token == "" {
		return fmt.Errorf("%w: claim token is required", ErrAssetSubscriptionInvalid)
	}
	q := `UPDATE asset_subscriptions SET last_run_at=now(),last_run_status=$4,last_new_assets=$5,last_run_error=NULLIF($6,''),retry_attempt=CASE WHEN $4='success' THEN 0 WHEN $7 AND retry_attempt < max_retries THEN retry_attempt+1 ELSE 0 END,next_run_at=now()+CASE WHEN $4='error' AND $7 AND retry_attempt < max_retries THEN retry_interval_seconds*interval '1 second' ELSE interval_seconds*interval '1 second' END,claim_token=NULL,claimed_at=NULL,lease_until=NULL WHERE id=$1 AND space_id=$2 AND claim_token=$3`
	r, e := s.db.Exec(q, subID, s.spaceID, token, status, newCount, errMsg, allowRetry)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrAssetSubscriptionBusy
	}
	return nil
}

const assetSubscriptionAssetColumns = `id,space_id,subscription_id,asset_id,asset_key,asset_type,asset_name,status,task_id,first_seen,last_seen,claim_token,claimed_at,lease_until,skip_reason,asset_reviewed_at,asset_review_result,duplicate_subscription_id`

// assetSubscriptionAssetColumnsQualified is the same list prefixed for statements
// whose FROM clause also exposes an `id` (e.g. UPDATE ... FROM picked), where an
// unqualified RETURNING list is ambiguous in PostgreSQL.
const assetSubscriptionAssetColumnsQualified = `a.id,a.space_id,a.subscription_id,a.asset_id,a.asset_key,a.asset_type,a.asset_name,a.status,a.task_id,a.first_seen,a.last_seen,a.claim_token,a.claimed_at,a.lease_until,a.skip_reason,a.asset_reviewed_at,a.asset_review_result,a.duplicate_subscription_id`

func scanAssetSubscriptionAsset(sc interface{ Scan(...any) error }) (*AssetSubscriptionAsset, error) {
	var x AssetSubscriptionAsset
	var reviewResult sql.NullString
	if e := sc.Scan(&x.ID, &x.SpaceID, &x.SubscriptionID, &x.AssetID, &x.AssetKey, &x.AssetType, &x.AssetName, &x.Status, &x.TaskID, &x.FirstSeen, &x.LastSeen, &x.ClaimToken, &x.ClaimedAt, &x.LeaseUntil, &x.SkipReason, &x.AssetReviewedAt, &reviewResult, &x.DuplicateSubscriptionID); e != nil {
		return nil, e
	}
	x.AssetReviewResult = reviewResult.String
	return &x, nil
}

// AssetSubscriptionSkip 描述"这一行不建任务"的原因与当时看到的测试痕迹。
type AssetSubscriptionSkip struct {
	// Reason 取 AssetSubscriptionSkipReviewed / AssetSubscriptionSkipOtherSubscription。
	Reason       string
	ReviewedAt   *time.Time
	ReviewResult string
	// DuplicateSubscription 是抢先收录同一 key 的那条订阅。
	DuplicateSubscription *int64
}

func (s *AssetSubscriptionStore) RecordAssetSubscriptionAsset(subID, assetID int64, key, typ, name string) (*AssetSubscriptionAsset, bool, error) {
	return s.recordAssetSubscriptionAsset(subID, assetID, key, typ, name, nil)
}

// RecordSkippedAssetSubscriptionAsset 记录一条被跳过的关联行：资产仍然入库并留痕，
// 但状态直接是 ignored，不会参与建任务。
func (s *AssetSubscriptionStore) RecordSkippedAssetSubscriptionAsset(subID, assetID int64, key, typ, name string, skip AssetSubscriptionSkip) (*AssetSubscriptionAsset, bool, error) {
	if skip.Reason != AssetSubscriptionSkipReviewed && skip.Reason != AssetSubscriptionSkipOtherSubscription {
		return nil, false, fmt.Errorf("%w: unknown skip reason %q", ErrAssetSubscriptionInvalid, skip.Reason)
	}
	return s.recordAssetSubscriptionAsset(subID, assetID, key, typ, name, &skip)
}

func (s *AssetSubscriptionStore) recordAssetSubscriptionAsset(subID, assetID int64, key, typ, name string, skip *AssetSubscriptionSkip) (*AssetSubscriptionAsset, bool, error) {
	key = strings.TrimSpace(key)
	if subID <= 0 || assetID <= 0 || key == "" {
		return nil, false, fmt.Errorf("%w: subscription, asset and asset key are required", ErrAssetSubscriptionInvalid)
	}
	status, skipReason := "new", ""
	var reviewedAt *time.Time
	var reviewResult string
	var duplicateOf *int64
	if skip != nil {
		status, skipReason = "ignored", skip.Reason
		reviewedAt, reviewResult, duplicateOf = skip.ReviewedAt, skip.ReviewResult, skip.DuplicateSubscription
	}
	tx, e := s.db.Begin()
	if e != nil {
		return nil, false, e
	}
	defer tx.Rollback()
	var ok bool
	if e = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM asset_subscriptions WHERE id=$1 AND space_id=$2)`, subID, s.spaceID).Scan(&ok); e != nil {
		return nil, false, e
	}
	if !ok {
		return nil, false, ErrAssetSubscriptionNotFound
	}
	if e = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE id=$1 AND space_id=$2)`, assetID, s.spaceID).Scan(&ok); e != nil {
		return nil, false, e
	}
	if !ok {
		return nil, false, fmt.Errorf("%w: asset does not belong to space", ErrAssetSubscriptionInvalid)
	}
	row := tx.QueryRow(`INSERT INTO asset_subscription_assets(space_id,subscription_id,asset_id,asset_key,asset_type,asset_name,status,skip_reason,asset_reviewed_at,asset_review_result,duplicate_subscription_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT DO NOTHING RETURNING `+assetSubscriptionAssetColumns,
		s.spaceID, subID, assetID, key, typ, name, status, skipReason, reviewedAt, reviewResult, duplicateOf)
	a, ie := scanAssetSubscriptionAsset(row)
	if ie == nil {
		if e = tx.Commit(); e != nil {
			return nil, false, e
		}
		return a, true, nil
	}
	if ie != sql.ErrNoRows {
		return nil, false, ie
	}
	a, ie = scanAssetSubscriptionAsset(tx.QueryRow(`SELECT `+assetSubscriptionAssetColumns+` FROM asset_subscription_assets WHERE subscription_id=$1 AND (asset_id=$2 OR asset_key=$3) ORDER BY CASE WHEN asset_id=$2 THEN 0 ELSE 1 END,id LIMIT 1 FOR UPDATE`, subID, assetID, key))
	if ie == sql.ErrNoRows {
		return nil, false, fmt.Errorf("%w: association conflict disappeared", ErrAssetSubscriptionBusy)
	}
	if ie != nil {
		return nil, false, ie
	}
	// 已存在：刷新观测时间；若这行还没建任务而现在判定为"该跳过"，顺手把状态校正过来，
	// 免得历史上留下的 new 行一直躺在待测队列里。
	if skip != nil && a.Status == "new" && a.TaskID == nil {
		if _, e = tx.Exec(`UPDATE asset_subscription_assets SET last_seen=now(),asset_type=$1,asset_name=$2,status='ignored',skip_reason=$3,asset_reviewed_at=$4,asset_review_result=$5,duplicate_subscription_id=$6 WHERE id=$7`,
			typ, name, skipReason, reviewedAt, reviewResult, duplicateOf, a.ID); e != nil {
			return nil, false, e
		}
		a.Status, a.SkipReason = "ignored", skipReason
		a.AssetReviewedAt, a.AssetReviewResult, a.DuplicateSubscriptionID = reviewedAt, reviewResult, duplicateOf
	} else if _, e = tx.Exec(`UPDATE asset_subscription_assets SET last_seen=now(),asset_type=$1,asset_name=$2 WHERE id=$3`, typ, name, a.ID); e != nil {
		return nil, false, e
	}
	a.AssetType, a.AssetName = typ, name
	if e = tx.Commit(); e != nil {
		return nil, false, e
	}
	return a, false, nil
}

// MarkAssetSubscriptionAssetSkipped 把一条还是 new、也还没建任务的关联行改成 ignored。
// 用于"上一轮记为待测、这一轮发现它已经被测过了"的台账校准。
func (s *AssetSubscriptionStore) MarkAssetSubscriptionAssetSkipped(associationID int64, skip AssetSubscriptionSkip) error {
	if skip.Reason != AssetSubscriptionSkipReviewed && skip.Reason != AssetSubscriptionSkipOtherSubscription {
		return fmt.Errorf("%w: unknown skip reason %q", ErrAssetSubscriptionInvalid, skip.Reason)
	}
	r, e := s.db.Exec(`UPDATE asset_subscription_assets
 SET status='ignored', skip_reason=$1, asset_reviewed_at=$2, asset_review_result=$3, duplicate_subscription_id=$4
 WHERE id=$5 AND space_id=$6 AND status='new' AND task_id IS NULL`,
		skip.Reason, skip.ReviewedAt, skip.ReviewResult, skip.DuplicateSubscription, associationID, s.spaceID)
	if e != nil {
		return e
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrAssetSubscriptionBusy
	}
	return nil
}

// FindAssetSubscriptionAssetInSpace 在**同一空间**里按 key 找已收录的关联行，
// 用于跨订阅去重：excludeSubID>0 时跳过这条订阅自己（它有自己的 key 判重）。
func (s *AssetSubscriptionStore) FindAssetSubscriptionAssetInSpace(keys []string, excludeSubID int64) (*AssetSubscriptionAsset, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	a, e := scanAssetSubscriptionAsset(s.db.QueryRow(`SELECT `+assetSubscriptionAssetColumns+` FROM asset_subscription_assets
 WHERE space_id=$1 AND asset_key=ANY($2) AND ($3 = 0 OR subscription_id <> $3)
 ORDER BY id LIMIT 1`, s.spaceID, keys, excludeSubID))
	if e == sql.ErrNoRows {
		return nil, nil
	}
	return a, e
}

func (s *AssetSubscriptionStore) FindAssetSubscriptionAssetByKeys(subID int64, keys []string) (*AssetSubscriptionAsset, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	a, e := scanAssetSubscriptionAsset(s.db.QueryRow(`SELECT `+assetSubscriptionAssetColumns+` FROM asset_subscription_assets WHERE subscription_id=$1 AND space_id=$2 AND asset_key=ANY($3) ORDER BY id LIMIT 1`, subID, s.spaceID, keys))
	if e == sql.ErrNoRows {
		return nil, nil
	}
	return a, e
}

func (s *AssetSubscriptionStore) listAssets(subID int64, status, q string, limit, offset int) ([]*AssetSubscriptionAsset, int, AssetSubscriptionCounts, error) {
	limit, offset = normalizeSubscriptionPage(limit, offset)
	args := []any{s.spaceID}
	where := `space_id=$1`
	if subID > 0 {
		args = append(args, subID)
		where += ` AND subscription_id=$2`
	}
	countArgs := append([]any(nil), args...)
	countWhere := where
	if status != "" {
		args = append(args, status)
		where += ` AND status=$` + fmt.Sprint(len(args))
	}
	if q = strings.TrimSpace(q); q != "" {
		args = append(args, "%"+q+"%")
		n := len(args)
		where += ` AND (asset_key ILIKE $` + fmt.Sprint(n) + ` OR asset_name ILIKE $` + fmt.Sprint(n) + ` OR asset_type ILIKE $` + fmt.Sprint(n) + `)`
	}
	var total int
	if e := s.db.QueryRow(`SELECT count(*) FROM asset_subscription_assets WHERE `+where, args...).Scan(&total); e != nil {
		return nil, 0, AssetSubscriptionCounts{}, e
	}
	var c AssetSubscriptionCounts
	if e := s.db.QueryRow(`SELECT count(*),count(*) FILTER(WHERE status='new'),count(*) FILTER(WHERE status='task_created'),count(*) FILTER(WHERE status='ignored'),
 count(*) FILTER(WHERE status='ignored' AND skip_reason='reviewed'),count(*) FILTER(WHERE status='ignored' AND skip_reason='other_subscription')
 FROM asset_subscription_assets WHERE `+countWhere, countArgs...).Scan(&c.Total, &c.New, &c.TaskCreated, &c.Ignored, &c.SkippedReviewed, &c.SkippedDuplicate); e != nil {
		return nil, 0, c, e
	}
	args = append(args, limit, offset)
	lp, op := len(args)-1, len(args)
	rows, e := s.db.Query(`SELECT `+assetSubscriptionAssetColumns+` FROM asset_subscription_assets WHERE `+where+` ORDER BY last_seen DESC,id DESC LIMIT $`+fmt.Sprint(lp)+` OFFSET $`+fmt.Sprint(op), args...)
	if e != nil {
		return nil, 0, c, e
	}
	defer rows.Close()
	out := make([]*AssetSubscriptionAsset, 0)
	for rows.Next() {
		a, er := scanAssetSubscriptionAsset(rows)
		if er != nil {
			return nil, 0, c, er
		}
		out = append(out, a)
	}
	return out, total, c, rows.Err()
}
func (s *AssetSubscriptionStore) ListAssets(subID int64, status, q string, limit, offset int) ([]*AssetSubscriptionAsset, int, AssetSubscriptionCounts, error) {
	if subID > 0 {
		if _, e := s.Get(subID); e != nil {
			return nil, 0, AssetSubscriptionCounts{}, e
		}
	}
	return s.listAssets(subID, status, q, limit, offset)
}
func (s *AssetSubscriptionStore) ListAllAssets(status, q string, limit, offset int) ([]*AssetSubscriptionAsset, int, AssetSubscriptionCounts, error) {
	return s.listAssets(0, status, q, limit, offset)
}

func (s *AssetSubscriptionStore) listRuns(subID int64, limit, offset int) ([]*AssetSubscriptionRun, int, error) {
	limit, offset = normalizeSubscriptionPage(limit, offset)
	args := []any{s.spaceID}
	where := `space_id=$1`
	if subID > 0 {
		args = append(args, subID)
		where += ` AND subscription_id=$2`
	}
	var total int
	if e := s.db.QueryRow(`SELECT count(*) FROM asset_subscription_runs WHERE `+where, args...).Scan(&total); e != nil {
		return nil, 0, e
	}
	args = append(args, limit, offset)
	rows, e := s.db.Query(`SELECT `+assetSubscriptionRunColumns+` FROM asset_subscription_runs WHERE `+where+` ORDER BY started_at DESC,id DESC LIMIT $`+fmt.Sprint(len(args)-1)+` OFFSET $`+fmt.Sprint(len(args)), args...)
	if e != nil {
		return nil, 0, e
	}
	defer rows.Close()
	out := make([]*AssetSubscriptionRun, 0)
	for rows.Next() {
		r, er := scanAssetSubscriptionRun(rows)
		if er != nil {
			return nil, 0, er
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}
func (s *AssetSubscriptionStore) ListRuns(subID int64, limit, offset int) ([]*AssetSubscriptionRun, int, error) {
	if subID <= 0 {
		return nil, 0, ErrAssetSubscriptionNotFound
	}
	if _, e := s.Get(subID); e != nil {
		return nil, 0, e
	}
	return s.listRuns(subID, limit, offset)
}
func (s *AssetSubscriptionStore) ListAllRuns(limit, offset int) ([]*AssetSubscriptionRun, int, error) {
	return s.listRuns(0, limit, offset)
}

// ClaimAssetSubscriptionAssetsForTasks 认领一批关联行准备建任务。
// includeIgnored=true 表示用户显式要求"连已跳过的也测"（手工重测）。
func (s *AssetSubscriptionStore) ClaimAssetSubscriptionAssetsForTasks(subID int64, ids []int64, claimToken string, includeIgnored bool) ([]*AssetSubscriptionAsset, error) {
	if len(ids) > 50 {
		return nil, fmt.Errorf("%w: no more than 50 assets", ErrAssetSubscriptionInvalid)
	}
	if len(ids) == 0 {
		return []*AssetSubscriptionAsset{}, nil
	}
	if claimToken == "" {
		var e error
		claimToken, e = tokenString()
		if e != nil {
			return nil, e
		}
	}
	if _, e := s.Get(subID); e != nil {
		return nil, e
	}
	now := time.Now().UTC()
	rows, e := s.db.Query(`WITH picked AS (SELECT id FROM asset_subscription_assets WHERE space_id=$1 AND subscription_id=$2 AND id=ANY($3) AND (status='new' OR (status='task_created' AND task_id IS NULL) OR ($6 AND status='ignored')) AND (claim_token IS NULL OR lease_until IS NULL OR lease_until <= $4) ORDER BY id FOR UPDATE SKIP LOCKED) UPDATE asset_subscription_assets a SET status='task_created',claim_token=$5,claimed_at=$4,lease_until=$4+interval '10 minutes' FROM picked WHERE a.id=picked.id RETURNING `+assetSubscriptionAssetColumnsQualified, s.spaceID, subID, ids, now, claimToken, includeIgnored)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := make([]*AssetSubscriptionAsset, 0)
	for rows.Next() {
		a, er := scanAssetSubscriptionAsset(rows)
		if er != nil {
			return nil, er
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
func (s *AssetSubscriptionStore) CompleteAssetSubscriptionAssetTask(associationID int64, claimToken string, taskID int64) error {
	if claimToken == "" || taskID <= 0 {
		return fmt.Errorf("%w: claim token and task id are required", ErrAssetSubscriptionInvalid)
	}
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var space, asset int64
	var tok sql.NullString
	var status string
	var task sql.NullInt64
	var lease sql.NullTime
	if e = tx.QueryRow(`SELECT space_id,asset_id,status,task_id,claim_token,lease_until FROM asset_subscription_assets WHERE id=$1 AND space_id=$2 FOR UPDATE`, associationID, s.spaceID).Scan(&space, &asset, &status, &task, &tok, &lease); e == sql.ErrNoRows {
		return ErrAssetSubscriptionNotFound
	} else if e != nil {
		return e
	}
	if status != "task_created" || task.Valid || !tok.Valid || tok.String != claimToken {
		return ErrAssetSubscriptionBusy
	}
	if lease.Valid && lease.Time.Before(time.Now()) {
		return ErrAssetSubscriptionBusy
	}
	var exists bool
	if e = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1 AND space_id=$2)`, taskID, s.spaceID).Scan(&exists); e != nil {
		return e
	}
	if !exists {
		return fmt.Errorf("%w: task does not belong to space", ErrAssetSubscriptionInvalid)
	}
	if e = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM assets WHERE id=$1 AND space_id=$2)`, asset, s.spaceID).Scan(&exists); e != nil {
		return e
	}
	if !exists {
		return fmt.Errorf("%w: asset does not belong to space", ErrAssetSubscriptionInvalid)
	}
	if _, e = tx.Exec(`UPDATE assets SET task_ids=ARRAY(SELECT DISTINCT unnest(COALESCE(task_ids,'{}'::bigint[]) || ARRAY[$1]::bigint[])) WHERE id=$2 AND space_id=$3`, taskID, asset, s.spaceID); e != nil {
		return e
	}
	r, e := tx.Exec(`UPDATE asset_subscription_assets SET task_id=$1,status='task_created',claim_token=NULL,claimed_at=NULL,lease_until=NULL WHERE id=$2 AND space_id=$3 AND claim_token=$4 AND task_id IS NULL`, taskID, associationID, s.spaceID, claimToken)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrAssetSubscriptionBusy
	}
	return tx.Commit()
}
func (s *AssetSubscriptionStore) ResetAssetSubscriptionAssetClaim(associationID int64, claimToken string) error {
	if claimToken == "" {
		return fmt.Errorf("%w: claim token is required", ErrAssetSubscriptionInvalid)
	}
	r, e := s.db.Exec(`UPDATE asset_subscription_assets SET status='new',task_id=NULL,claim_token=NULL,claimed_at=NULL,lease_until=NULL WHERE id=$1 AND space_id=$2 AND claim_token=$3 AND status='task_created' AND task_id IS NULL`, associationID, s.spaceID, claimToken)
	if e != nil {
		return e
	}
	n, _ := r.RowsAffected()
	if n == 0 {
		return ErrAssetSubscriptionBusy
	}
	return nil
}
