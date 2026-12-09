package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"antifox/db"
)

// defaultSubscriptionGoal 是订阅建任务时的默认目标。
//
// 必须与界面「新建订阅」预填的那份**完全一致**（web/src/app/(main)/function/subscriptions/page.tsx
// 的 blankDraft.task_params.goal）：同一功能，界面建和 API 建下发出去的目标不能是两套口径，
// 否则模型收到的"测什么/禁止什么"截然不同。改这里时同步改前端，反之亦然。
const defaultSubscriptionGoal = "对 {{asset}} 执行安全测试：覆盖全部接口，尽最大可能发现漏洞；仅测 RCE、SSRF、任意文件读取/包含、SQLi、未授权访问、认证绕过、XXE、SSTI、信息泄露、弱口令、权限提升、注册逻辑漏洞、账户接管；禁止 DDOS 及 DELETE/PUT/PATCH 等高危写入操作。"

func defaultSubscriptionTaskParams() json.RawMessage {
	b, _ := json.Marshal(map[string]any{
		"description": "订阅扫描 · {{asset}}", "goal": defaultSubscriptionGoal,
		"seed_first_intent": true, "share_global_assets": false,
	})
	return b
}

func subscriptionObject(raw json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("参数必须为 JSON 对象")
	}
	return obj, nil
}

// Save only validates the task-parameter envelope. Detailed task validation is
// performed when creating a task, as it is for the normal task endpoint.
func validateSubscriptionTaskParams(raw json.RawMessage) error {
	_, err := subscriptionObject(raw)
	return err
}

// subscriptionAssetPrior 是"这个资产以前被测过什么"的快照，用来让下发的任务
// 知道从哪儿接着测，而不是从零重来。
type subscriptionAssetPrior struct {
	TaskIDs      []int64
	ReviewedAt   *time.Time
	ReviewResult string
	Findings     int
}

func (p subscriptionAssetPrior) empty() bool {
	return len(p.TaskIDs) == 0 && p.ReviewedAt == nil && p.Findings == 0
}

// describe 供模板变量使用：没有任何痕迹时给出明确的"无"。
func (p subscriptionAssetPrior) describeTests() string {
	if len(p.TaskIDs) == 0 {
		return "无历史任务"
	}
	ids := make([]string, 0, len(p.TaskIDs))
	for _, id := range p.TaskIDs {
		ids = append(ids, "#"+strconv.FormatInt(id, 10))
	}
	if len(ids) > 8 {
		ids = append(ids[:8], "…")
	}
	return "任务 " + strings.Join(ids, "、")
}

func (p subscriptionAssetPrior) describeReview() string {
	if p.ReviewedAt == nil {
		return ""
	}
	result := p.ReviewResult
	if result == "" {
		result = "未判定"
	}
	return fmt.Sprintf("大模型测试结论 %s（%s）", result, p.ReviewedAt.Format("2006-01-02"))
}

// note 拼进任务目标的末尾：明确要求做增量，并且不要重复上报已有漏洞。
func (p subscriptionAssetPrior) note() string {
	if p.empty() {
		return ""
	}
	parts := make([]string, 0, 3)
	parts = append(parts, p.describeTests())
	if review := p.describeReview(); review != "" {
		parts = append(parts, review)
	}
	parts = append(parts, fmt.Sprintf("已有漏洞 %d 条", p.Findings))
	return "\n\n【增量测试】该资产此前已被测过：" + strings.Join(parts, "；") +
		"。请优先覆盖尚未测过的接口、参数与端口，验证是否存在新增攻击面；已确认的漏洞不要重复上报。"
}

// loadSubscriptionAssetPrior 读取资产的测试痕迹（大模型测试标记 + 历史任务 + 漏洞数）。
func (s *Server) loadSubscriptionAssetPrior(spaceID int64, assetID int64) subscriptionAssetPrior {
	var prior subscriptionAssetPrior
	if spaceID <= 0 || assetID <= 0 || s.m == nil || s.m.pg == nil {
		return prior
	}
	// task_ids 走 array_to_json 再解析：直接 COALESCE 成数组字面量时驱动会按 text 返回，
	// 扫进 []int64 会报 "unsupported Scan"，于是整条历史被静默丢掉。
	var taskIDsJSON string
	if err := s.m.pg.QueryRow(`SELECT COALESCE(array_to_json(task_ids)::text,'[]'), reviewed_at, COALESCE(review_result,'') FROM assets WHERE id=$1 AND space_id=$2`,
		assetID, spaceID).Scan(&taskIDsJSON, &prior.ReviewedAt, &prior.ReviewResult); err != nil {
		log.Printf("[subscription] asset #%d prior context: %v", assetID, err)
		return prior
	}
	if taskIDsJSON != "" {
		_ = json.Unmarshal([]byte(taskIDsJSON), &prior.TaskIDs)
	}
	// findings.asset_ids 是 JSONB 数组：包含该资产就算关联。
	if err := s.m.pg.QueryRow(`SELECT count(*) FROM findings WHERE space_id=$1 AND asset_ids @> to_jsonb($2::bigint)`,
		spaceID, assetID).Scan(&prior.Findings); err != nil {
		log.Printf("[subscription] asset #%d findings count: %v", assetID, err)
	}
	return prior
}

func renderSubscriptionTemplate(template string, sub *db.AssetSubscription, asset *db.AssetSubscriptionAsset, prior subscriptionAssetPrior) string {
	pairs := []string{}
	for _, kv := range [][2]string{
		{"asset", asset.AssetName}, {"name", asset.AssetName}, {"subscription", sub.Name},
		{"type", asset.AssetType}, {"url", asset.AssetKey},
		{"prior_tests", prior.describeTests()}, {"prior_findings", strconv.Itoa(prior.Findings)},
		{"prior_review", prior.describeReview()},
	} {
		pairs = append(pairs, "{{"+kv[0]+"}}", kv[1], "{"+kv[0]+"}", kv[1])
	}
	return strings.NewReplacer(pairs...).Replace(template)
}

func truncateSubscriptionRunes(value string, max int) string {
	runes := []rune(value)
	if len(runes) > max {
		return string(runes[:max])
	}
	return value
}

func buildSubscriptionTaskRequest(sub *db.AssetSubscription, asset *db.AssetSubscriptionAsset, override json.RawMessage, prior subscriptionAssetPrior) (createTaskReq, bool, error) {
	var result createTaskReq
	params, err := subscriptionObject(defaultSubscriptionTaskParams())
	if err != nil {
		return result, false, err
	}
	for _, raw := range []json.RawMessage{sub.TaskParams, override} {
		obj, err := subscriptionObject(raw)
		if err != nil {
			return result, false, err
		}
		for key, value := range obj {
			params[key] = value
		}
	}
	seed := true
	if value, ok := params["seed_first_intent"]; ok {
		flag, valid := value.(bool)
		if !valid {
			return result, false, fmt.Errorf("seed_first_intent 必须为布尔值")
		}
		seed = flag
		delete(params, "seed_first_intent")
	}
	if value, ok := params["share_global_assets"]; ok {
		flag, valid := value.(bool)
		if !valid || flag {
			return result, false, fmt.Errorf("订阅任务不能共享其他研究空间的资产")
		}
		delete(params, "share_global_assets")
	}
	encoded, err := json.Marshal(params)
	if err != nil {
		return result, false, err
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil {
		return result, false, fmt.Errorf("任务参数不受当前版本支持或类型无效: %w", err)
	}
	if result.TimeoutSeconds < 0 || result.TimeoutSeconds > 30*24*60*60 {
		return result, false, fmt.Errorf("任务超时必须在 0–2592000 秒之间")
	}
	if result.LLMProfileID != nil && *result.LLMProfileID <= 0 {
		return result, false, fmt.Errorf("LLM 配置 ID 必须为正整数")
	}
	if result.Egress != "" && result.Egress != "direct" && result.Egress != "proxy" {
		return result, false, fmt.Errorf("无效的出口代理设置")
	}
	if strings.TrimSpace(result.Name) == "" {
		result.Name = sub.Name + " · " + asset.AssetName
	}
	if strings.TrimSpace(result.Description) == "" {
		result.Description = "订阅扫描 · {{asset}}"
	}
	if strings.TrimSpace(result.Goal) == "" {
		result.Goal = defaultSubscriptionGoal
	}
	result.Name = truncateSubscriptionRunes(renderSubscriptionTemplate(result.Name, sub, asset, prior), 100)
	result.Description = renderSubscriptionTemplate(result.Description, sub, asset, prior)
	result.Goal = renderSubscriptionTemplate(result.Goal, sub, asset, prior) + prior.note()
	return result, seed, nil
}

// The caller must first atomically claim this association. The task does not
// start until the database has recorded its ownership of the discovered asset.
func (s *Server) createTaskForSubscriptionAsset(ctx context.Context, sub *db.AssetSubscription, asset *db.AssetSubscriptionAsset, token string, override json.RawMessage) (string, error) {
	store := s.m.pg.AssetSubscriptionsForSpace(sub.SpaceID)
	reset := func() { _ = store.ResetAssetSubscriptionAssetClaim(asset.ID, token) }
	if err := ctx.Err(); err != nil {
		reset()
		return "", err
	}
	// 先读"以前测过什么"，注入任务目标：同一个资产被重测时不做从零开始的无用功。
	prior := s.loadSubscriptionAssetPrior(sub.SpaceID, asset.AssetID)
	req, seed, err := buildSubscriptionTaskRequest(sub, asset, override, prior)
	if err != nil {
		reset()
		return "", err
	}
	task, err := s.createTaskFromRequest(sub.SpaceID, req)
	if err != nil {
		reset()
		return "", err
	}
	taskID, _ := strconv.ParseInt(task.ID, 10, 64)
	if err := store.CompleteAssetSubscriptionAssetTask(asset.ID, token, taskID); err != nil {
		// Never leave an unassociated task running. Keep the claim if deletion
		// fails, since releasing it could create another task on the next retry.
		if deleteErr := s.m.DeleteTask(task.ID); deleteErr != nil {
			return "", fmt.Errorf("任务关联失败且需人工检查任务 #%s", task.ID)
		}
		reset()
		return "", err
	}
	if begin, err := task.Store.OriginFactID(); err == nil && begin > 0 {
		_ = task.Store.Anchor(begin, asset.AssetID)
	}
	if seed {
		s.startCreatedTask(task)
	}
	return task.ID, nil
}
