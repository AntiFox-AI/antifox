package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"antifox/db"
)

const (
	subscriptionMask       = "********"
	subscriptionMaxPreview = 100
	subscriptionMaxManual  = 50
)

// isSubscriptionSecretField reports whether a plugin config field carries a
// credential. It deliberately mirrors the runtime redaction rules.
func isSubscriptionSecretField(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	return strings.Contains(k, "api_key") || strings.Contains(k, "apikey") ||
		strings.Contains(k, "token") || strings.Contains(k, "password") ||
		strings.Contains(k, "secret") || strings.HasSuffix(k, "_key") ||
		strings.HasSuffix(k, "key") || strings.HasSuffix(k, "key_id")
}

func isSubscriptionSecretPlaceholder(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) == subscriptionMask
}

// redactSubscriptionConfig returns a copy safe for list/detail responses.
func redactSubscriptionConfig(raw json.RawMessage) map[string]any {
	config := subscriptionConfigMap(raw)
	for key, value := range config {
		if isSubscriptionSecretField(key) {
			if text, ok := value.(string); !ok || text != "" {
				config[key] = subscriptionMask
			}
		}
	}
	return config
}

// mergeSubscriptionSecret preserves the stored secret when the client sends the
// mask back, so editing an unrelated field never overwrites a real credential.
func mergeSubscriptionSecret(old, incoming json.RawMessage) json.RawMessage {
	oldConfig := subscriptionConfigMap(old)
	newConfig := subscriptionConfigMap(incoming)
	for key, value := range newConfig {
		if isSubscriptionSecretPlaceholder(value) {
			if previous, ok := oldConfig[key]; ok {
				newConfig[key] = previous
			} else {
				delete(newConfig, key)
			}
		}
	}
	encoded, err := json.Marshal(newConfig)
	if err != nil {
		return incoming
	}
	return encoded
}

// mergeClonedSubscriptionConfig inherits every real secret from the source
// subscription: a mask can never become a stored credential.
func mergeClonedSubscriptionConfig(source, incoming json.RawMessage) json.RawMessage {
	sourceConfig := subscriptionConfigMap(source)
	newConfig := subscriptionConfigMap(incoming)
	for key, value := range sourceConfig {
		if !isSubscriptionSecretField(key) {
			continue
		}
		if _, ok := newConfig[key]; !ok {
			newConfig[key] = value
			continue
		}
		if isSubscriptionSecretPlaceholder(newConfig[key]) {
			newConfig[key] = value
		}
	}
	encoded, err := json.Marshal(newConfig)
	if err != nil {
		return incoming
	}
	return encoded
}

func redactSubscriptionRun(run *db.AssetSubscriptionRun) map[string]any {
	if run == nil {
		return nil
	}
	out := map[string]any{
		"id": run.ID, "run_id": run.ID, "subscription_id": run.SubscriptionID,
		"trigger": run.Trigger, "status": run.Status,
		"assets_found": run.AssetsFound, "assets_new": run.AssetsNew, "tasks_created": run.TasksCreated,
		"error": run.Error, "log": run.Log, "started_at": run.StartedAt,
	}
	if run.FinishedAt != nil {
		out["finished_at"] = run.FinishedAt
	} else {
		out["finished_at"] = nil
	}
	return out
}

func subscriptionDTO(sub *db.AssetSubscription) map[string]any {
	if sub == nil {
		return nil
	}
	taskParams := map[string]any{}
	if obj, err := subscriptionObject(sub.TaskParams); err == nil {
		taskParams = obj
	}
	return map[string]any{
		"id": sub.ID, "space_id": sub.SpaceID, "name": sub.Name, "description": sub.Description,
		"plugin": sub.Plugin, "config": redactSubscriptionConfig(sub.Config),
		"enabled": sub.Enabled, "interval_seconds": sub.IntervalSeconds,
		"auto_create_task": sub.AutoCreateTask, "skip_reviewed": sub.SkipReviewed, "dedup_scope": sub.DedupScope,
		"task_params":       taskParams,
		"max_tasks_per_run": sub.MaxTasksPerRun, "max_retries": sub.MaxRetries,
		"retry_interval_seconds": sub.RetryIntervalSeconds, "retry_attempt": sub.RetryAttempt,
		"last_run_at": sub.LastRunAt, "last_run_status": sub.LastRunStatus,
		"last_run_error": sub.LastRunError, "last_new_assets": sub.LastNewAssets,
		"next_run_at": sub.NextRunAt, "created_at": sub.CreatedAt, "updated_at": sub.UpdatedAt,
	}
}

func subscriptionAssetDTO(assoc *db.AssetSubscriptionAsset) map[string]any {
	out := map[string]any{
		"id": assoc.ID, "subscription_id": assoc.SubscriptionID, "asset_id": assoc.AssetID,
		"asset_key": assoc.AssetKey, "asset_type": assoc.AssetType, "asset_name": assoc.AssetName,
		"status": assoc.Status, "task_id": nil, "first_seen": assoc.FirstSeen, "last_seen": assoc.LastSeen,
		"skip_reason": assoc.SkipReason, "asset_review_result": assoc.AssetReviewResult,
		"asset_reviewed_at": nil, "duplicate_subscription_id": nil,
	}
	if assoc.TaskID != nil {
		out["task_id"] = *assoc.TaskID
	}
	if assoc.AssetReviewedAt != nil {
		out["asset_reviewed_at"] = *assoc.AssetReviewedAt
	}
	if assoc.DuplicateSubscriptionID != nil {
		out["duplicate_subscription_id"] = *assoc.DuplicateSubscriptionID
	}
	return out
}

func subscriptionSpace(r *http.Request) int64 { return requestSpaceID(r) }

// writeSubscriptionError maps data-layer sentinels onto HTTP status codes, so a
// missing (or cross-space) id is a 404 rather than an opaque 500.
func writeSubscriptionError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, db.ErrAssetSubscriptionNotFound):
		writeErr(w, 404, "订阅不存在")
	case errors.Is(err, db.ErrAssetSubscriptionInvalid):
		writeErr(w, 400, err.Error())
	case errors.Is(err, db.ErrAssetSubscriptionBusy):
		writeErr(w, 409, "该订阅正在执行")
	default:
		writeErr(w, 500, fallback)
	}
}

func (s *Server) subscriptionStore(r *http.Request) *db.AssetSubscriptionStore {
	return s.m.pg.AssetSubscriptionsForSpace(subscriptionSpace(r))
}

func subscriptionIDsFrom(raw []json.Number) ([]int64, error) {
	if len(raw) == 0 {
		return nil, errors.New("请至少选择一个订阅")
	}
	ids := make([]int64, 0, len(raw))
	for _, item := range raw {
		id, err := item.Int64()
		if err != nil || id <= 0 {
			return nil, errors.New("订阅 ID 无效")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// parseFlexibleIDs accepts both numeric and string ids so the UI can send either.
func parseFlexibleIDs(items []any) ([]int64, error) {
	if len(items) == 0 {
		return nil, errors.New("请至少选择一项")
	}
	ids := make([]int64, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case float64:
			if v <= 0 || v != float64(int64(v)) {
				return nil, errors.New("ID 无效")
			}
			ids = append(ids, int64(v))
		case json.Number:
			id, err := v.Int64()
			if err != nil || id <= 0 {
				return nil, errors.New("ID 无效")
			}
			ids = append(ids, id)
		case string:
			id, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil || id <= 0 {
				return nil, errors.New("ID 无效")
			}
			ids = append(ids, id)
		default:
			return nil, errors.New("ID 无效")
		}
	}
	return ids, nil
}

// optionalSubscriptionID 解析可选的订阅 id，数字与字符串两种写法都接受：
// 前端为了统一处理把 id 存成字符串，只认 int64 会让「克隆」直接 400。
func optionalSubscriptionID(raw json.RawMessage) (int64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return 0, nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return 0, errors.New("clone_of 无效")
	}
	ids, err := parseFlexibleIDs([]any{value})
	if err != nil {
		return 0, errors.New("clone_of 无效")
	}
	return ids[0], nil
}

// subscriptionTemplateVars 是任务模板里允许出现的变量（与 renderSubscriptionTemplate 一致）。
var subscriptionTemplateVars = map[string]bool{
	"asset": true, "name": true, "subscription": true, "type": true, "url": true,
	"prior_tests": true, "prior_findings": true, "prior_review": true,
}

var subscriptionTemplateVarRe = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// validateSubscriptionTemplates 拒绝未知模板变量：写错变量名不会报错、只会原样留在
// 任务目标里，模型读到一句带 {{xxx}} 的指令，排查起来毫无线索。
func validateSubscriptionTemplates(raw json.RawMessage) error {
	obj, err := subscriptionObject(raw)
	if err != nil {
		return err
	}
	for _, key := range []string{"name", "description", "goal"} {
		text, ok := obj[key].(string)
		if !ok || text == "" {
			continue
		}
		for _, m := range subscriptionTemplateVarRe.FindAllStringSubmatch(text, -1) {
			if !subscriptionTemplateVars[m[1]] {
				return fmt.Errorf("任务参数 %s 里的模板变量 {{%s}} 不可用；可用：asset / name / subscription / type / url / prior_tests / prior_findings / prior_review", key, m[1])
			}
		}
	}
	return nil
}

type subscriptionWriteRequest struct {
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
	CloneOf              json.RawMessage `json:"clone_of"`
}

func (req *subscriptionWriteRequest) input() db.AssetSubscriptionInput {
	return db.AssetSubscriptionInput{
		Name: req.Name, Description: req.Description, Plugin: req.Plugin,
		Config: req.Config, TaskParams: req.TaskParams,
		Enabled: req.Enabled, IntervalSeconds: req.IntervalSeconds,
		AutoCreateTask: req.AutoCreateTask, SkipReviewed: req.SkipReviewed, DedupScope: req.DedupScope,
		MaxTasksPerRun: req.MaxTasksPerRun,
		MaxRetries:     req.MaxRetries, RetryIntervalSeconds: req.RetryIntervalSeconds,
	}
}

func (s *Server) requireSubscriptionSpace(w http.ResponseWriter, r *http.Request) bool {
	if subscriptionSpace(r) <= 0 {
		writeErr(w, 400, "请先创建并进入研究空间")
		return false
	}
	return true
}

func (s *Server) listAssetSubscriptions(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 50)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := atoiDefault(r.URL.Query().Get("offset"), 0)
	if offset < 0 {
		offset = 0
	}
	store := s.subscriptionStore(r)
	items, total, err := store.List(strings.TrimSpace(r.URL.Query().Get("q")), limit, offset)
	if err != nil {
		writeErr(w, 500, "读取订阅失败: "+err.Error())
		return
	}
	stats, err := store.Stats()
	if err != nil {
		writeErr(w, 500, "读取订阅统计失败: "+err.Error())
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, sub := range items {
		out = append(out, subscriptionDTO(sub))
	}
	writeJSON(w, 200, map[string]any{"items": out, "total": total, "stats": stats})
}

func (s *Server) assetSubscriptionPluginsHandler(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, assetSubscriptionPlugins())
}

func (s *Server) getAssetSubscription(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "订阅 ID 无效")
		return
	}
	sub, err := s.subscriptionStore(r).Get(id)
	if err != nil {
		writeSubscriptionError(w, err, "读取订阅失败")
		return
	}
	writeJSON(w, 200, subscriptionDTO(sub))
}

func (s *Server) createAssetSubscription(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	var req subscriptionWriteRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "参数无效")
		return
	}
	input := req.input()
	// 0 is how the UI expresses "use the default interval"; the column's CHECK
	// only accepts 60..86400, so resolve it before validation. max_retries and
	// max_tasks_per_run keep their real 0 meaning (disabled / no tasks).
	if input.RetryIntervalSeconds != nil && *input.RetryIntervalSeconds == 0 {
		def := 300
		input.RetryIntervalSeconds = &def
	}
	store := s.subscriptionStore(r)
	cloneOf, err := optionalSubscriptionID(req.CloneOf)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if cloneOf > 0 {
		source, err := store.Get(cloneOf)
		if err != nil {
			writeSubscriptionError(w, err, "读取源订阅失败")
			return
		}
		if strings.TrimSpace(input.Plugin) == "" {
			input.Plugin = source.Plugin
		}
		if len(input.Config) == 0 {
			input.Config = source.Config
		} else {
			input.Config = mergeClonedSubscriptionConfig(source.Config, input.Config)
		}
		if len(input.TaskParams) == 0 {
			input.TaskParams = source.TaskParams
		}
	}
	if len(input.TaskParams) == 0 {
		input.TaskParams = defaultSubscriptionTaskParams()
	}
	if err := validateSubscriptionTaskParams(input.TaskParams); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := validateSubscriptionTemplates(input.TaskParams); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	sub, err := store.Create(input)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.auditSubscription(r, "create", sub)
	writeJSON(w, 201, subscriptionDTO(sub))
}

func (s *Server) updateAssetSubscription(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "订阅 ID 无效")
		return
	}
	var req subscriptionWriteRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "参数无效")
		return
	}
	store := s.subscriptionStore(r)
	current, err := store.Get(id)
	if err != nil {
		writeSubscriptionError(w, err, "读取订阅失败")
		return
	}
	input := req.input()
	if len(input.Config) > 0 {
		input.Config = mergeSubscriptionSecret(current.Config, input.Config)
	}
	if len(input.TaskParams) == 0 {
		input.TaskParams = current.TaskParams
	}
	if err := validateSubscriptionTaskParams(input.TaskParams); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := validateSubscriptionTemplates(input.TaskParams); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	sub, err := store.Update(id, input)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	s.auditSubscription(r, "update", sub)
	writeJSON(w, 200, subscriptionDTO(sub))
}

func (s *Server) deleteAssetSubscription(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "订阅 ID 无效")
		return
	}
	store := s.subscriptionStore(r)
	sub, err := store.Get(id)
	if err != nil {
		writeSubscriptionError(w, err, "读取订阅失败")
		return
	}
	if err := store.Delete(id); err != nil {
		writeErr(w, 500, "删除订阅失败")
		return
	}
	s.auditSubscription(r, "delete", sub)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) runAssetSubscription(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "订阅 ID 无效")
		return
	}
	sub, err := s.subscriptionStore(r).Get(id)
	if err != nil {
		writeSubscriptionError(w, err, "读取订阅失败")
		return
	}
	// A run on an auto-create subscription starts real penetration tasks. The
	// route only requires asset:write, so task:write must be re-checked here or
	// asset-only operators could spawn tasks through the back door.
	if sub.AutoCreateTask && !isAdmin(r) && s.m.pg.GetBool("rbac.enforce", true) {
		if acc := CurrentAccess(r); acc == nil || !acc.Permissions["task:write"] {
			writeErr(w, 403, "权限不足：task:write")
			return
		}
	}
	exec, err := s.runAssetSubscriptionNow(sub)
	if err != nil {
		writeSubscriptionError(w, err, "执行订阅失败")
		return
	}
	if exec.Error != "" {
		writeJSON(w, 200, exec)
		return
	}
	writeJSON(w, 200, exec)
}

func (s *Server) previewAssetSubscriptionHandler(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	var req struct {
		Plugin         string          `json:"plugin"`
		Config         json.RawMessage `json:"config"`
		SubscriptionID *int64          `json:"subscription_id"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "参数无效")
		return
	}
	config := subscriptionConfigMap(req.Config)
	store := s.subscriptionStore(r)
	if req.SubscriptionID != nil && *req.SubscriptionID > 0 {
		source, err := store.Get(*req.SubscriptionID)
		if err != nil {
			writeSubscriptionError(w, err, "读取订阅失败")
			return
		}
		merged := mergeSubscriptionSecret(source.Config, req.Config)
		config = subscriptionConfigMap(merged)
	}
	assets, logs, err := s.previewAssetSubscription(r.Context(), req.Plugin, config)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	total := len(assets)
	if len(assets) > subscriptionMaxPreview {
		assets = assets[:subscriptionMaxPreview]
	}
	items := make([]map[string]any, 0, len(assets))
	for _, asset := range assets {
		items = append(items, map[string]any{
			"type": asset.Type, "name": asset.Name, "asset_key": subscriptionAssetKey(asset),
			"url": asset.URL, "domain": asset.Domain, "ip": asset.IP, "port": asset.Port,
		})
	}
	writeJSON(w, 200, map[string]any{"assets": items, "total": total, "logs": logs})
}

func (s *Server) listAssetSubscriptionAssets(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "订阅 ID 无效")
		return
	}
	s.writeSubscriptionAssets(w, r, id)
}

func (s *Server) listAllAssetSubscriptionAssets(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	s.writeSubscriptionAssets(w, r, 0)
}

func (s *Server) writeSubscriptionAssets(w http.ResponseWriter, r *http.Request, subscriptionID int64) {
	limit := atoiDefault(r.URL.Query().Get("limit"), 50)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := atoiDefault(r.URL.Query().Get("offset"), 0)
	store := s.subscriptionStore(r)
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	items, total, counts, err := store.ListAssets(subscriptionID, status, q, limit, offset)
	if err != nil {
		writeErr(w, 500, "读取订阅资产失败: "+err.Error())
		return
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, subscriptionAssetDTO(item))
	}
	writeJSON(w, 200, map[string]any{"items": out, "total": total, "counts": counts})
}

func (s *Server) listAssetSubscriptionRuns(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "订阅 ID 无效")
		return
	}
	s.writeSubscriptionRuns(w, r, id)
}

func (s *Server) listAllAssetSubscriptionRuns(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	s.writeSubscriptionRuns(w, r, 0)
}

func (s *Server) writeSubscriptionRuns(w http.ResponseWriter, r *http.Request, subscriptionID int64) {
	limit := atoiDefault(r.URL.Query().Get("limit"), 50)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	offset := atoiDefault(r.URL.Query().Get("offset"), 0)
	store := s.subscriptionStore(r)
	var (
		runs  []*db.AssetSubscriptionRun
		total int
		err   error
	)
	if subscriptionID > 0 {
		runs, total, err = store.ListRuns(subscriptionID, limit, offset)
	} else {
		runs, total, err = store.ListAllRuns(limit, offset)
	}
	if err != nil {
		writeErr(w, 500, "读取执行记录失败: "+err.Error())
		return
	}
	out := make([]map[string]any, 0, len(runs))
	for _, run := range runs {
		out = append(out, redactSubscriptionRun(run))
	}
	writeJSON(w, 200, map[string]any{"items": out, "total": total})
}

type subscriptionBatchRequest struct {
	IDs []any `json:"ids"`
}

func (s *Server) batchAssetSubscriptionInterval(w http.ResponseWriter, r *http.Request) {
	var req struct {
		subscriptionBatchRequest
		IntervalSeconds *int `json:"interval_seconds"`
	}
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "参数无效")
		return
	}
	ids, err := parseFlexibleIDs(req.IDs)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.IntervalSeconds == nil {
		writeErr(w, 400, "缺少 interval_seconds")
		return
	}
	updated, err := s.subscriptionStore(r).UpdateIntervals(ids, *req.IntervalSeconds)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"updated": updated})
}

func (s *Server) batchAssetSubscriptionTaskGoal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		subscriptionBatchRequest
		Goal *string `json:"goal"`
	}
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "参数无效")
		return
	}
	ids, err := parseFlexibleIDs(req.IDs)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.Goal == nil {
		writeErr(w, 400, "缺少 goal")
		return
	}
	updated, err := s.subscriptionStore(r).UpdateTaskGoal(ids, *req.Goal)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"updated": updated})
}

func (s *Server) batchAssetSubscriptionTaskTimeout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		subscriptionBatchRequest
		TimeoutSeconds *int `json:"timeout_seconds"`
	}
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "参数无效")
		return
	}
	ids, err := parseFlexibleIDs(req.IDs)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.TimeoutSeconds == nil {
		writeErr(w, 400, "缺少 timeout_seconds")
		return
	}
	updated, err := s.subscriptionStore(r).UpdateTaskTimeout(ids, *req.TimeoutSeconds)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"updated": updated})
}

func (s *Server) createAssetSubscriptionTasks(w http.ResponseWriter, r *http.Request) {
	if !s.requireSubscriptionSpace(w, r) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 400, "订阅 ID 无效")
		return
	}
	var req struct {
		IDs        []any           `json:"ids"`
		TaskParams json.RawMessage `json:"task_params"`
		// IncludeIgnored：用户显式要求"已跳过的也测"（例如想重测已被测过的资产）。
		IncludeIgnored bool `json:"include_ignored"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "参数无效")
		return
	}
	if len(req.IDs) > subscriptionMaxManual {
		writeErr(w, 400, fmt.Sprintf("一次最多为 %d 个资产创建任务", subscriptionMaxManual))
		return
	}
	ids, err := parseFlexibleIDs(req.IDs)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(req.TaskParams) > 0 {
		if err := validateSubscriptionTaskParams(req.TaskParams); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		if err := validateSubscriptionTemplates(req.TaskParams); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	store := s.subscriptionStore(r)
	sub, err := store.Get(id)
	if err != nil {
		writeSubscriptionError(w, err, "读取订阅失败")
		return
	}
	token := subscriptionClaimToken()
	claimed, err := store.ClaimAssetSubscriptionAssetsForTasks(id, ids, token, req.IncludeIgnored)
	if err != nil {
		writeErr(w, 500, "认领资产失败: "+err.Error())
		return
	}
	taskIDs := make([]string, 0, len(claimed))
	errs := make([]string, 0)
	for _, assoc := range claimed {
		taskID, taskErr := s.createTaskForSubscriptionAsset(r.Context(), sub, assoc, token, req.TaskParams)
		if taskErr != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", assoc.AssetKey, taskErr))
			continue
		}
		taskIDs = append(taskIDs, taskID)
	}
	if len(claimed) < len(ids) {
		reason := fmt.Sprintf("%d 个资产不是 new 状态或已被占用，已跳过", len(ids)-len(claimed))
		if !req.IncludeIgnored {
			reason += "（已被测过 / 已被其它订阅收录的资产需要勾选「包含已跳过」才会重测）"
		}
		errs = append(errs, reason)
	}
	writeJSON(w, 200, map[string]any{"tasks_created": len(taskIDs), "task_ids": taskIDs, "errors": errs})
}

func (s *Server) auditSubscription(r *http.Request, action string, sub *db.AssetSubscription) {
	if sub == nil || s.m == nil || s.m.pg == nil {
		return
	}
	detail := fmt.Sprintf("资产订阅 #%d %s", sub.ID, sub.Name)
	s.m.pg.RecordAudit(auditActor(r), "asset_subscription", action, "success", clientIP(r), detail,
		map[string]any{"subscription_id": sub.ID, "plugin": sub.Plugin})
}
