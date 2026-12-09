package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"antifox/db"
)

const (
	subscriptionRunTimeout   = 2 * time.Minute
	subscriptionTick         = 30 * time.Second
	subscriptionSlots        = 4
	subscriptionClaimBatch   = 8
	subscriptionManualSlack  = 10 * time.Second
	subscriptionLogMaxStored = 200
)

// subscriptionExecution is the JSON shape returned by the manual run endpoint
// and by the preview/debug paths.
type subscriptionExecution struct {
	RunID        int64    `json:"run_id"`
	Trigger      string   `json:"trigger"`
	AssetsFound  int      `json:"assets_found"`
	AssetsNew    int      `json:"assets_new"`
	TasksCreated int      `json:"tasks_created"`
	Logs         []string `json:"logs"`
	Error        string   `json:"error,omitempty"`
}

func subscriptionConfigMap(raw json.RawMessage) map[string]any {
	obj, err := subscriptionObject(raw)
	if err != nil {
		return map[string]any{}
	}
	return obj
}

// subscriptionClaimToken mints the per-request token that makes an asset claim
// exclusive: only the holder can complete or release it.
func subscriptionClaimToken() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// subscriptionAssetReviewState 读取资产"大模型测试"痕迹：reviewed_at 非空即算测过。
// 这是唯一的"测过"真值来源（与 XSS 基线 xss_scanned_at 正交）。
func (s *Server) subscriptionAssetReviewState(spaceID, assetID int64) (reviewedAt *time.Time, result string, err error) {
	if spaceID <= 0 || assetID <= 0 || s.m == nil || s.m.pg == nil {
		return nil, "", nil
	}
	err = s.m.pg.QueryRow(`SELECT reviewed_at, COALESCE(review_result,'') FROM assets WHERE id=$1 AND space_id=$2`, assetID, spaceID).Scan(&reviewedAt, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	return reviewedAt, result, err
}

// subscriptionIngestOutcome 区分"这次采集里发生了什么"，用于计数与日志：
// 已收录（刷新）、新增（要建任务）、按策略跳过（已测过/被别的订阅收录）。
type subscriptionIngestOutcome int

const (
	subscriptionIngestExisting subscriptionIngestOutcome = iota
	subscriptionIngestNew
	subscriptionIngestSkipped
)

// ingestSubscriptionAsset maps one plugin asset onto the shared asset graph and
// records the subscription association. Equivalent service spellings (http/https,
// explicit default ports) are resolved to an existing association first so a
// subdomain reported twice does not create two tasks.
//
// 去重与跳过的判定顺序（isNew=false 表示"不该建任务"）：
//  1. 这条订阅自己见过这个 key → 只刷新 last_seen；
//  2. 资产已被"大模型测试"测过（assets.reviewed_at 非空）→ 记 ignored/reviewed；
//  3. dedup_scope=space 时，同空间其它订阅已收录过同一 key → 记 ignored/other_subscription。
//
// 第 2 条优先于第 3 条：对用户来说"已经测过"比"别的订阅先收录"更能解释为什么没测。
func (s *Server) ingestSubscriptionAsset(sub *db.AssetSubscription, a subscriptionAsset) (*db.AssetSubscriptionAsset, subscriptionIngestOutcome, error) {
	store := s.m.pg.AssetSubscriptionsForSpace(sub.SpaceID)
	keys := subscriptionServiceEquivalentKeys(a)
	if len(keys) == 0 {
		keys = []string{subscriptionAssetKey(a)}
	}
	if existing, err := store.FindAssetSubscriptionAssetByKeys(sub.ID, keys); err != nil {
		return nil, subscriptionIngestExisting, err
	} else if existing != nil {
		// 台账校准：上一轮记为"待建任务"、但资产其实已经被测过了 → 就地改成跳过，
		// 免得它一直挂在待测队列里（下一轮通常不会再走到"新建台账"那条路）。
		if sub.SkipReviewed && existing.Status == "new" && existing.TaskID == nil {
			reviewedAt, result, reviewErr := s.subscriptionAssetReviewState(sub.SpaceID, existing.AssetID)
			if reviewErr != nil {
				log.Printf("[subscription] #%d reconcile %s: %v", sub.ID, existing.AssetKey, reviewErr)
			} else if reviewedAt != nil {
				skip := db.AssetSubscriptionSkip{Reason: db.AssetSubscriptionSkipReviewed, ReviewedAt: reviewedAt, ReviewResult: result}
				if markErr := store.MarkAssetSubscriptionAssetSkipped(existing.ID, skip); markErr == nil {
					existing.Status, existing.SkipReason = "ignored", db.AssetSubscriptionSkipReviewed
					existing.AssetReviewedAt, existing.AssetReviewResult = reviewedAt, result
					return existing, subscriptionIngestSkipped, nil
				}
			}
		}
		return existing, subscriptionIngestExisting, nil
	}
	assets := s.m.pg.AssetsForSpace(sub.SpaceID)
	var (
		assetID int64
		err     error
	)
	switch a.Type {
	case "root_domain":
		assetID, err = assets.UpsertRootDomain(db.UpsertRootDomainReq{Domain: a.RootDomain, ICP: a.ICP})
	case "subdomain":
		assetID, err = assets.UpsertSubdomain(db.UpsertSubdomainReq{Domain: a.Domain, RecordType: a.RecordType, RecordValue: a.RecordValue, ICP: a.ICP})
	case "ip":
		assetID, err = assets.UpsertIP(db.UpsertIPReq{IP: a.IP, BoundDomains: a.BoundDomains, OpenPorts: a.OpenPorts})
	case "app":
		assetID, err = assets.UpsertApp(db.UpsertAppReq{Name: a.AppName, BundleID: a.BundleID, Category: a.Category, Description: a.Description, ICP: a.ICP})
	case "service":
		if strings.TrimSpace(a.URL) != "" {
			req := db.UpsertHTTPServiceReq{URL: a.URL, Technologies: a.Technologies, PageTitle: a.PageTitle, FaviconMMH3: a.FaviconMMH3}
			if a.StatusCode > 0 {
				code := a.StatusCode
				req.StatusCode = &code
			}
			if a.ContentLength > 0 {
				length := a.ContentLength
				req.ContentLength = &length
			}
			if len(a.Auth) > 0 {
				req.Auth = subscriptionAuthMaps(a.Auth)
			}
			assetID, err = assets.UpsertHTTPService(req)
			break
		}
		if a.Port <= 0 {
			return nil, subscriptionIngestExisting, errors.New("service 资产缺少 url 和 port")
		}
		name := a.ServiceName
		if name == "" {
			name = "unknown"
		}
		assetID, err = assets.UpsertOtherService(db.UpsertOtherServiceReq{Domain: a.Domain, IP: a.IP, Port: a.Port, ServiceName: name, Auth: subscriptionAuthMaps(a.Auth)})
	case "endpoint":
		assetID, err = assets.UpsertEndpoint(db.UpsertEndpointReq{URL: a.URL, Method: a.Method, Params: subscriptionParamMaps(a.Params), IP: a.IP})
	default:
		return nil, subscriptionIngestExisting, fmt.Errorf("不支持的资产类型 %q", a.Type)
	}
	if err != nil {
		return nil, subscriptionIngestExisting, err
	}
	if assetID <= 0 {
		return nil, subscriptionIngestExisting, errors.New("资产入库未返回有效 ID")
	}
	key := subscriptionAssetKey(a)
	if sub.SkipReviewed {
		reviewedAt, result, reviewErr := s.subscriptionAssetReviewState(sub.SpaceID, assetID)
		if reviewErr != nil {
			return nil, subscriptionIngestExisting, reviewErr
		}
		if reviewedAt != nil {
			// 跳过 = 不新（不建任务），即使台账行是这次新插入的。
			assoc, _, skipErr := store.RecordSkippedAssetSubscriptionAsset(sub.ID, assetID, key, a.Type, a.Name, db.AssetSubscriptionSkip{
				Reason: db.AssetSubscriptionSkipReviewed, ReviewedAt: reviewedAt, ReviewResult: result,
			})
			return assoc, subscriptionIngestSkipped, skipErr
		}
	}
	if sub.DedupScope == db.AssetSubscriptionDedupSpace {
		other, dupErr := store.FindAssetSubscriptionAssetInSpace(keys, sub.ID)
		if dupErr != nil {
			return nil, subscriptionIngestExisting, dupErr
		}
		if other != nil {
			dupID := other.SubscriptionID
			assoc, _, skipErr := store.RecordSkippedAssetSubscriptionAsset(sub.ID, assetID, key, a.Type, a.Name, db.AssetSubscriptionSkip{
				Reason: db.AssetSubscriptionSkipOtherSubscription, DuplicateSubscription: &dupID,
			})
			return assoc, subscriptionIngestSkipped, skipErr
		}
	}
	assoc, _, recordErr := store.RecordAssetSubscriptionAsset(sub.ID, assetID, key, a.Type, a.Name)
	if recordErr != nil {
		return nil, subscriptionIngestExisting, recordErr
	}
	return assoc, subscriptionIngestNew, nil
}

func subscriptionAuthMaps(items []db.AuthItem) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		entry := map[string]any{}
		for key, value := range map[string]string{
			"type": item.Type, "username": item.Username, "password": item.Password,
			"token": item.Token, "description": item.Description,
		} {
			if value != "" {
				entry[key] = value
			}
		}
		if len(entry) > 0 {
			out = append(out, entry)
		}
	}
	return out
}

func subscriptionParamMaps(items []db.ParamItem) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		entry := map[string]any{"location": item.Location, "name": item.Name}
		if item.Value != "" {
			entry["value"] = item.Value
		}
		if item.Type != "" {
			entry["type"] = item.Type
		}
		out = append(out, entry)
	}
	return out
}

// executeAssetSubscription runs one subscription to completion. It never returns
// an error: failures are recorded on the run row so the UI history stays complete.
func (s *Server) executeAssetSubscription(parent context.Context, sub *db.AssetSubscription, trigger, token string) subscriptionExecution {
	exec := subscriptionExecution{Trigger: trigger, Logs: []string{}}
	store := s.m.pg.AssetSubscriptionsForSpace(sub.SpaceID)
	run, err := store.StartAssetSubscriptionRun(sub.ID, trigger)
	if err != nil {
		// 认领已经生效（last_run_status=running）。这里必须先还回去，否则这条订阅
		// 要等到 10 分钟租约过期才会再被调度，看板上一直是"执行中"。
		if releaseErr := store.ReleaseAssetSubscriptionClaim(sub.ID, token); releaseErr != nil {
			log.Printf("[subscription] #%d release claim after run-create failure: %v", sub.ID, releaseErr)
		}
		exec.Error = "创建执行记录失败: " + err.Error()
		exec.Logs = append(exec.Logs, exec.Error)
		log.Printf("[subscription] #%d %s: %v", sub.ID, sub.Name, err)
		return exec
	}
	exec.RunID = run.ID
	// 兜底：任何提前返回（含后续 await 中的 panic）都不应让认领悬着 10 分钟。
	settled := false
	defer func() {
		if settled {
			return
		}
		if releaseErr := store.ReleaseAssetSubscriptionClaim(sub.ID, token); releaseErr != nil {
			log.Printf("[subscription] #%d release unsettled claim: %v", sub.ID, releaseErr)
		}
	}()
	// Holding the claim proves no other run of this subscription is alive, so any
	// run still marked "running" is left over from a crash. Close it before the
	// new one starts, otherwise history shows two concurrent runs forever.
	if _, err := s.m.pg.Exec(`UPDATE asset_subscription_runs
SET status='error', error='执行中断（上次执行未正常结束）', finished_at=now()
WHERE subscription_id=$1 AND space_id=$2 AND status='running' AND id<>$3`, sub.ID, sub.SpaceID, run.ID); err != nil {
		log.Printf("[subscription] #%d close stale runs: %v", sub.ID, err)
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, subscriptionRunTimeout)
	defer cancel()

	assets, logs, collectErr := collectSubscriptionAssets(ctx, sub.Plugin, subscriptionConfigMap(sub.Config))
	exec.Logs = append(exec.Logs, logs...)

	status := "success"
	errText := ""
	newCount := 0
	tasksCreated := 0
	skippedReviewed := 0
	skippedDuplicate := 0
	skippedExcluded := 0
	skippedFiltered := 0
	if collectErr != nil {
		status = "error"
		errText = collectErr.Error()
		exec.Logs = append(exec.Logs, "采集失败: "+errText)
	} else {
		exec.AssetsFound = len(assets)
		seen := make(map[string]bool, len(assets))
		newIDs := make([]int64, 0, len(assets))
		for _, raw := range assets {
			asset, normErr := normalizeSubscriptionAsset(raw)
			if normErr != nil {
				exec.Logs = append(exec.Logs, "跳过无效资产: "+normErr.Error())
				continue
			}
			key := subscriptionAssetKey(asset)
			if seen[key] {
				continue
			}
			seen[key] = true
			assoc, outcome, ingestErr := s.ingestSubscriptionAsset(sub, asset)
			if ingestErr != nil {
				// An excluded root domain/IP is a deliberate scope decision, not a
				// collection failure: report it as skipped and never build a task.
				if db.IsAssetExcluded(ingestErr) {
					skippedExcluded++
					continue
				}
				// 质量闸门拒收（通配假主机/空壳/占位域）：属预期过滤，不算失败。
				if db.IsAssetFiltered(ingestErr) {
					skippedFiltered++
					continue
				}
				exec.Logs = append(exec.Logs, fmt.Sprintf("资产 %s 入库失败: %v", key, ingestErr))
				continue
			}
			switch outcome {
			case subscriptionIngestNew:
				newCount++
				newIDs = append(newIDs, assoc.ID)
			case subscriptionIngestSkipped:
				switch assoc.SkipReason {
				case db.AssetSubscriptionSkipReviewed:
					skippedReviewed++
				case db.AssetSubscriptionSkipOtherSubscription:
					skippedDuplicate++
				}
			}
		}
		exec.AssetsNew = newCount
		if skippedFiltered > 0 {
			exec.Logs = append(exec.Logs, fmt.Sprintf(
				"按质量规则过滤 %d 个垃圾资产（通配假主机/边缘空壳/占位域），未写入资产库与空间", skippedFiltered))
		}
		if skippedExcluded > 0 {
			exec.Logs = append(exec.Logs, fmt.Sprintf(
				"按排除规则跳过 %d 个资产：所属根域或 IP 已被人工排除，不入库、不建任务", skippedExcluded))
		}
		if skippedReviewed > 0 || skippedDuplicate > 0 {
			exec.Logs = append(exec.Logs, fmt.Sprintf(
				"按策略跳过 %d 个资产：已被大模型测试过 %d 个、已被同空间其它订阅收录 %d 个（台账状态为 ignored，不建任务）",
				skippedReviewed+skippedDuplicate, skippedReviewed, skippedDuplicate))
		}

		if sub.AutoCreateTask {
			limit := sub.MaxTasksPerRun
			if limit < 0 {
				limit = 0
			}
			if limit > 0 {
				if len(newIDs) > limit {
					exec.Logs = append(exec.Logs, fmt.Sprintf("本次新增 %d 个资产，按上限只自动创建 %d 个任务", len(newIDs), limit))
					newIDs = newIDs[:limit]
				}
				if len(newIDs) > 0 {
					claimed, claimErr := store.ClaimAssetSubscriptionAssetsForTasks(sub.ID, newIDs, token, false)
					if claimErr != nil {
						exec.Logs = append(exec.Logs, "认领新资产失败: "+claimErr.Error())
					} else {
						for _, assoc := range claimed {
							if _, taskErr := s.createTaskForSubscriptionAsset(ctx, sub, assoc, token, nil); taskErr != nil {
								exec.Logs = append(exec.Logs, fmt.Sprintf("为 %s 创建任务失败: %v", assoc.AssetKey, taskErr))
								continue
							}
							tasksCreated++
						}
					}
				}
			}
		}
	}
	exec.TasksCreated = tasksCreated

	allowRetry := trigger == "schedule" || trigger == "retry"
	allowRetry = allowRetry && sub.Enabled
	if finishErr := store.FinishAssetSubscriptionRun(run.ID, status, exec.AssetsFound, newCount, tasksCreated, errText, strings.Join(exec.Logs, "\n")); finishErr != nil {
		log.Printf("[subscription] #%d finish run %d: %v", sub.ID, run.ID, finishErr)
	}
	if finishErr := store.FinishAssetSubscription(sub.ID, token, status, newCount, errText, allowRetry); finishErr != nil {
		log.Printf("[subscription] #%d finish: %v", sub.ID, finishErr)
		// Busy 表示认领已经不是我们的了（例如服务停机时已被标记为中断），
		// 这时再"释放"只会多一条无意义的错误日志。
		settled = errors.Is(finishErr, db.ErrAssetSubscriptionBusy)
	} else {
		settled = true // 终态已写，认领已释放，兜底 defer 不必再动
	}
	if status == "error" {
		exec.Error = errText
	}
	log.Printf("[subscription] #%d %s: %s found=%d new=%d tasks=%d", sub.ID, sub.Name, status, exec.AssetsFound, newCount, tasksCreated)
	return exec
}

// assetSubscriptionRunner schedules enabled subscriptions. Claims use one atomic
// UPDATE per subscription, so several server instances never run the same due
// subscription twice.
type assetSubscriptionRunner struct {
	s     *Server
	slots chan struct{}
	mu    sync.Mutex
	// active maps a subscription id to the claim token this process holds, so a
	// shutdown can mark exactly its own interrupted runs and leave other
	// instances' leases untouched.
	active map[int64]string
}

func newAssetSubscriptionRunner(s *Server) *assetSubscriptionRunner {
	return &assetSubscriptionRunner{s: s, slots: make(chan struct{}, subscriptionSlots), active: map[int64]string{}}
}

func (r *assetSubscriptionRunner) begin(subID int64, token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.active[subID] = token
}

func (r *assetSubscriptionRunner) end(subID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.active, subID)
}

func (r *assetSubscriptionRunner) Run(ctx context.Context) {
	ticker := time.NewTicker(subscriptionTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			r.shutdown()
			return
		case <-ticker.C:
			r.tick(ctx)
		}
	}
}

// shutdown waits briefly for in-flight runs to record their own result, then
// marks whatever this process still owns as interrupted. It only touches claims
// held by this process, so a second instance keeps running undisturbed.
func (r *assetSubscriptionRunner) shutdown() {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		empty := len(r.active) == 0
		r.mu.Unlock()
		if empty {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.mu.Lock()
	pending := make(map[int64]string, len(r.active))
	for subID, token := range r.active {
		pending[subID] = token
	}
	r.active = map[int64]string{}
	r.mu.Unlock()
	if r.s == nil || r.s.m == nil || r.s.m.pg == nil {
		return
	}
	for subID, token := range pending {
		var spaceID int64
		if err := r.s.m.pg.QueryRow(`SELECT space_id FROM asset_subscriptions WHERE id=$1`, subID).Scan(&spaceID); err != nil {
			continue
		}
		store := r.s.m.pg.AssetSubscriptionsForSpace(spaceID)
		// Close the run rows this process still owns, so history never keeps a
		// run "running" after the process that started it is gone.
		if rows, err := r.s.m.pg.Query(`SELECT id FROM asset_subscription_runs WHERE subscription_id=$1 AND space_id=$2 AND status='running'`, subID, spaceID); err == nil {
			var runIDs []int64
			for rows.Next() {
				var runID int64
				if rows.Scan(&runID) == nil {
					runIDs = append(runIDs, runID)
				}
			}
			rows.Close()
			for _, runID := range runIDs {
				_ = store.FinishAssetSubscriptionRun(runID, "error", 0, 0, 0, "执行中断（服务重启）", "")
			}
		}
		if err := store.MarkAssetSubscriptionRestartedWithToken(subID, token); err != nil {
			log.Printf("[subscription] shutdown: #%d not marked interrupted: %v", subID, err)
		}
	}
}

func (r *assetSubscriptionRunner) tick(ctx context.Context) {
	store := r.s.m.pg.AssetSubscriptionsForSpace(1)
	subs, err := store.ClaimDueAssetSubscriptionsAll(time.Now(), subscriptionClaimBatch)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[subscription] claim due: %v", err)
		}
		return
	}
	for _, sub := range subs {
		select {
		case r.slots <- struct{}{}:
			r.begin(sub.ID, sub.ClaimToken)
			go func(sub *db.AssetSubscription) {
				defer func() {
					<-r.slots
					r.end(sub.ID)
				}()
				trigger := "schedule"
				if sub.RetryAttempt > 0 {
					trigger = "retry"
				}
				r.s.executeAssetSubscription(ctx, sub, trigger, sub.ClaimToken)
			}(sub)
		default:
			// No free slot: hand the claim back so the next tick retries at once.
			_ = store.ReleaseAssetSubscriptionClaim(sub.ID, sub.ClaimToken)
		}
	}
}

// runAssetSubscriptionNow executes a subscription synchronously for the manual
// "run now" action, after an atomic claim proves nothing else is running it.
func (s *Server) runAssetSubscriptionNow(sub *db.AssetSubscription) (subscriptionExecution, error) {
	store := s.m.pg.AssetSubscriptionsForSpace(sub.SpaceID)
	claimed, token, err := store.ClaimAssetSubscription(sub.ID, time.Now())
	if err != nil {
		return subscriptionExecution{}, err
	}
	if claimed == nil {
		return subscriptionExecution{}, db.ErrAssetSubscriptionBusy
	}
	return s.executeAssetSubscription(s.ctx, claimed, "manual", token), nil
}

// previewAssetSubscription runs a plugin without persisting anything.
func (s *Server) previewAssetSubscription(ctx context.Context, plugin string, config map[string]any) ([]subscriptionAsset, []string, error) {
	runCtx, cancel := context.WithTimeout(ctx, subscriptionRunTimeout-30*time.Second)
	defer cancel()
	assets, logs, err := collectSubscriptionAssets(runCtx, plugin, config)
	if err != nil {
		return nil, logs, err
	}
	normalized := make([]subscriptionAsset, 0, len(assets))
	for _, raw := range assets {
		asset, normErr := normalizeSubscriptionAsset(raw)
		if normErr != nil {
			logs = append(logs, "跳过无效资产: "+normErr.Error())
			continue
		}
		normalized = append(normalized, asset)
	}
	return normalized, logs, nil
}
