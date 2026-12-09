package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"antifox/db"
)

// subscriptionTestEnv boots a server against the configured PostgreSQL and
// creates a throwaway research space plus an admin JWT, so subscription tests
// never touch real spaces or the running service.
type subscriptionTestEnv struct {
	t       *testing.T
	m       *Manager
	s       *Server
	h       http.Handler
	token   string
	spaceID int64
}

func newSubscriptionTestEnv(t *testing.T) *subscriptionTestEnv {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	dataDir := t.TempDir()
	s := New(context.Background(), m, dataDir, dataDir)
	user, err := m.pg.CreateRBACUser("sub-test-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "unused", true, []string{db.RBACRoleAdmin})
	if err != nil {
		m.Close()
		t.Skipf("create test user: %v", err)
	}
	tok, err := signJWT(s.jwtKey, user.ID, user.Username)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	space, err := m.pg.CreateSpace("t-sub-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatalf("create space: %v", err)
	}
	env := &subscriptionTestEnv{t: t, m: m, s: s, h: s.Handler(), token: tok, spaceID: space.ID}
	t.Cleanup(func() {
		// Association/run rows cascade from the subscription; tasks and assets
		// are space-scoped, so remove them before dropping the space itself.
		_, _ = m.pg.Exec(`DELETE FROM asset_subscriptions WHERE space_id=$1`, space.ID)
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, space.ID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, space.ID)
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE space_id=$1`, space.ID)
		_, _ = m.pg.Exec(`DELETE FROM explorations WHERE space_id=$1`, space.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, space.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, space.ID)
		_ = m.pg.DeleteRBACUser(user.ID)
		m.Close()
	})
	return env
}

func (e *subscriptionTestEnv) call(method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("X-Space-ID", strconv.FormatInt(e.spaceID, 10))
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (e *subscriptionTestEnv) mustCall(method, path string, body any, want int) map[string]any {
	e.t.Helper()
	code, out := e.call(method, path, body)
	if code != want {
		e.t.Fatalf("%s %s = %d, want %d (%v)", method, path, code, want, out)
	}
	return out
}

// assetSource fakes an upstream asset-provider API so a plugin can be exercised
// end-to-end without contacting any real service.
type assetSource struct {
	server *httptest.Server
	mu     sync.Mutex
	hits   int
	auth   []string
	assets []map[string]any
}

func newAssetSource(t *testing.T, assets ...map[string]any) *assetSource {
	t.Helper()
	src := &assetSource{assets: assets}
	src.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		src.mu.Lock()
		src.hits++
		src.auth = append(src.auth, r.Header.Get("Authorization"))
		src.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"assets": src.assets})
	}))
	t.Cleanup(src.server.Close)
	return src
}

const subscriptionFetchPlugin = `export function collect() {
  const c = host.config();
  host.log("fetching", c.base_url);
  const r = host.http({url: c.base_url, headers: {Authorization: "Bearer " + c.api_key}});
  return JSON.parse(r.body).assets;
}`

func (e *subscriptionTestEnv) createSubscription(source *assetSource, extra map[string]any) map[string]any {
	e.t.Helper()
	body := map[string]any{
		"name":   "订阅测试",
		"plugin": "custom",
		"config": map[string]any{"source": subscriptionFetchPlugin, "base_url": source.server.URL, "api_key": "real-secret-key"},
		"task_params": map[string]any{
			"description": "订阅扫描 · {{asset}}", "goal": "对 {{asset}} 执行 {{type}} 测试",
			"seed_first_intent": false,
		},
	}
	for key, value := range extra {
		body[key] = value
	}
	return e.mustCall("POST", "/api/asset-subscriptions", body, 201)
}

func TestAssetSubscriptionCRUDandSecretRedaction(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t, map[string]any{"type": "subdomain", "domain": "a.example.test"})
	created := env.createSubscription(source, nil)
	if created["config"].(map[string]any)["api_key"] != subscriptionMask {
		t.Fatalf("create response leaked secret: %v", created["config"])
	}
	id := int64(created["id"].(float64))

	var stored string
	if err := env.m.pg.QueryRow(`SELECT config->>'api_key' FROM asset_subscriptions WHERE id=$1 AND space_id=$2`, id, env.spaceID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "real-secret-key" {
		t.Fatalf("stored secret = %q", stored)
	}

	list := env.mustCall("GET", "/api/asset-subscriptions", nil, 200)
	items := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("list items = %d", len(items))
	}
	if items[0].(map[string]any)["config"].(map[string]any)["api_key"] != subscriptionMask {
		t.Fatal("list leaked secret")
	}

	// Sending the mask back must preserve the stored credential.
	env.mustCall("PUT", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10), map[string]any{
		"name":   "重命名",
		"plugin": "custom",
		"config": map[string]any{"source": subscriptionFetchPlugin, "base_url": source.server.URL, "api_key": subscriptionMask},
	}, 200)
	if err := env.m.pg.QueryRow(`SELECT config->>'api_key' FROM asset_subscriptions WHERE id=$1`, id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "real-secret-key" {
		t.Fatalf("mask overwrote stored secret: %q", stored)
	}

	// Clone inherits the real secret even when the payload repeats the mask.
	cloned := env.mustCall("POST", "/api/asset-subscriptions", map[string]any{
		"name": "克隆", "plugin": "custom", "clone_of": id,
		"config": map[string]any{"api_key": subscriptionMask},
	}, 201)
	cloneID := int64(cloned["id"].(float64))
	if err := env.m.pg.QueryRow(`SELECT config->>'api_key' FROM asset_subscriptions WHERE id=$1`, cloneID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "real-secret-key" {
		t.Fatalf("clone secret = %q", stored)
	}

	if code, _ := env.call("DELETE", "/api/asset-subscriptions/"+strconv.FormatInt(cloneID, 10), nil); code != http.StatusNoContent {
		t.Fatalf("delete clone = %d", code)
	}
}

func TestAssetSubscriptionPreviewUsesStoredSecretAndPersistsNothing(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t,
		map[string]any{"type": "service", "url": "https://one.example.test/"},
		map[string]any{"type": "service", "url": "http://two.example.test:8080/"},
	)
	created := env.createSubscription(source, nil)
	id := int64(created["id"].(float64))

	out := env.mustCall("POST", "/api/asset-subscriptions/preview", map[string]any{
		"plugin": "custom", "subscription_id": id,
		"config": map[string]any{"source": subscriptionFetchPlugin, "base_url": source.server.URL, "api_key": subscriptionMask},
	}, 200)
	if total := int(out["total"].(float64)); total != 2 {
		t.Fatalf("preview total = %d (%v)", total, out)
	}
	source.mu.Lock()
	auth := append([]string(nil), source.auth...)
	source.mu.Unlock()
	if len(auth) == 0 || auth[0] != "Bearer real-secret-key" {
		t.Fatalf("preview did not use stored secret: %v", auth)
	}
	var assoc int
	if err := env.m.pg.QueryRow(`SELECT count(*) FROM asset_subscription_assets WHERE subscription_id=$1`, id).Scan(&assoc); err != nil {
		t.Fatal(err)
	}
	if assoc != 0 {
		t.Fatalf("preview persisted %d associations", assoc)
	}
	var runs int
	if err := env.m.pg.QueryRow(`SELECT count(*) FROM asset_subscription_runs WHERE subscription_id=$1`, id).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != 0 {
		t.Fatalf("preview wrote %d runs", runs)
	}
}

func TestAssetSubscriptionRunDedupsAndAutoCreatesBoundedTasks(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	// Same host reported as http and https plus one extra host: the http/https
	// pair must collapse to a single association.
	source := newAssetSource(t,
		map[string]any{"type": "service", "url": "http://dup.example.test/path?x=1"},
		map[string]any{"type": "service", "url": "https://dup.example.test/path?x=1"},
		map[string]any{"type": "subdomain", "domain": "other.example.test"},
		map[string]any{"type": "subdomain", "domain": "other.example.test"},
	)
	created := env.createSubscription(source, map[string]any{
		"auto_create_task": true, "max_tasks_per_run": 1,
	})
	id := int64(created["id"].(float64))

	out := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)
	if got := int(out["tasks_created"].(float64)); got != 1 {
		t.Fatalf("tasks_created = %d, want 1 (max_tasks_per_run)", got)
	}
	if got := int(out["assets_found"].(float64)); got != 4 {
		t.Fatalf("assets_found = %d", got)
	}

	var assoc, newLeft int
	if err := env.m.pg.QueryRow(`SELECT count(*) FROM asset_subscription_assets WHERE subscription_id=$1`, id).Scan(&assoc); err != nil {
		t.Fatal(err)
	}
	// 2 distinct assets after equivalence + duplicate collapsing: the http/https
	// pair is one asset, and the repeated subdomain is one asset.
	if assoc != 2 {
		t.Fatalf("associations = %d, want 2", assoc)
	}
	if err := env.m.pg.QueryRow(`SELECT count(*) FROM asset_subscription_assets WHERE subscription_id=$1 AND status='new'`, id).Scan(&newLeft); err != nil {
		t.Fatal(err)
	}
	if newLeft != 1 {
		t.Fatalf("new left = %d, want 1", newLeft)
	}

	var runs int
	var trigger, status, logText string
	if err := env.m.pg.QueryRow(`SELECT count(*), max(trigger), max(status), max(log) FROM asset_subscription_runs WHERE subscription_id=$1`, id).Scan(&runs, &trigger, &status, &logText); err != nil {
		t.Fatal(err)
	}
	if runs != 1 || trigger != "manual" || status != "success" {
		t.Fatalf("run audit = %d/%s/%s", runs, trigger, status)
	}

	// A second run must not duplicate the first task, and the remaining asset
	// becomes the only new one eligible for auto task creation.
	out = env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)
	if got := int(out["assets_new"].(float64)); got != 0 {
		t.Fatalf("second run assets_new = %d, want 0", got)
	}
	if err := env.m.pg.QueryRow(`SELECT count(*) FROM tasks WHERE space_id=$1`, env.spaceID).Scan(&assoc); err != nil {
		t.Fatal(err)
	}
	if assoc != 1 {
		t.Fatalf("task count = %d, want 1", assoc)
	}
}

func TestAssetSubscriptionManualTasksOnlyForNewAssets(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t,
		map[string]any{"type": "subdomain", "domain": "m1.example.test"},
		map[string]any{"type": "subdomain", "domain": "m2.example.test"},
	)
	created := env.createSubscription(source, nil)
	id := int64(created["id"].(float64))
	env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)

	assets := env.mustCall("GET", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/assets", nil, 200)
	items := assets["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("assets = %d", len(items))
	}
	ids := make([]any, 0, len(items))
	keys := make([]string, 0, len(items))
	for _, raw := range items {
		item := raw.(map[string]any)
		ids = append(ids, item["id"])
		keys = append(keys, item["asset_key"].(string))
	}

	first := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/tasks", map[string]any{
		"ids": ids, "task_params": map[string]any{"seed_first_intent": false},
	}, 200)
	if got := int(first["tasks_created"].(float64)); got != 2 {
		t.Fatalf("tasks_created = %d (%v)", got, first)
	}

	// Nothing is new any more: a repeat must create zero tasks and explain why.
	second := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/tasks", map[string]any{
		"ids": ids, "task_params": map[string]any{"seed_first_intent": false},
	}, 200)
	if got := int(second["tasks_created"].(float64)); got != 0 {
		t.Fatalf("repeat tasks_created = %d", got)
	}
	if errs, _ := second["errors"].([]any); len(errs) == 0 {
		t.Fatal("expected a skip explanation for non-new assets")
	}

	// Task names/descriptions must come from the rendered template.
	var name, description, goal string
	if err := env.m.pg.QueryRow(`SELECT name, description, goal FROM tasks WHERE space_id=$1 ORDER BY id LIMIT 1`, env.spaceID).Scan(&name, &description, &goal); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(name, "{{") || strings.Contains(description, "{{") || strings.Contains(goal, "{{") {
		t.Fatalf("unrendered template: %q / %q / %q", name, description, goal)
	}
	if !strings.HasPrefix(name, "订阅测试 · ") {
		t.Fatalf("task name = %q", name)
	}

	// More than 50 ids in one request is rejected.
	many := make([]any, 0, 51)
	for i := 0; i < 51; i++ {
		many = append(many, float64(i+1))
	}
	if code, _ := env.call("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/tasks", map[string]any{"ids": many}); code != 400 {
		t.Fatalf("51 ids = %d, want 400", code)
	}
	_ = keys
}

func TestAssetSubscriptionValidationBounds(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t)
	base := func() map[string]any {
		return map[string]any{
			"name": "校验", "plugin": "custom",
			"config": map[string]any{"source": subscriptionFetchPlugin, "base_url": source.server.URL, "api_key": "k"},
		}
	}
	cases := []struct {
		name  string
		patch map[string]any
	}{
		{"interval too small", map[string]any{"interval_seconds": 59}},
		{"interval too large", map[string]any{"interval_seconds": 2592001}},
		{"max tasks too large", map[string]any{"max_tasks_per_run": 101}},
		{"max retries too large", map[string]any{"max_retries": 11}},
		{"retry interval too small", map[string]any{"retry_interval_seconds": 59}},
		{"retry interval too large", map[string]any{"retry_interval_seconds": 86401}},
		{"empty name", map[string]any{"name": "   "}},
		{"name too long", map[string]any{"name": strings.Repeat("名", 121)}},
		{"config array", map[string]any{"config": []any{}}},
		{"task params array", map[string]any{"task_params": []any{}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := base()
			for key, value := range tc.patch {
				body[key] = value
			}
			if code, out := env.call("POST", "/api/asset-subscriptions", body); code != 400 {
				t.Fatalf("code = %d, want 400 (%v)", code, out)
			}
		})
	}

	// Explicit zero must be preserved rather than replaced by a default.
	created := env.mustCall("POST", "/api/asset-subscriptions", withKeys(base(), map[string]any{
		"max_retries": 0, "max_tasks_per_run": 0, "retry_interval_seconds": 0,
	}), 201)
	if created["max_retries"].(float64) != 0 || created["max_tasks_per_run"].(float64) != 0 {
		t.Fatalf("explicit zero lost: %v", created)
	}
}

func withKeys(base, extra map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range base {
		out[key] = value
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}

func TestAssetSubscriptionCrossSpaceIsolation(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t)
	created := env.createSubscription(source, nil)
	id := int64(created["id"].(float64))

	other, err := env.m.pg.CreateSpace("t-sub-other-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = env.m.pg.Exec(`DELETE FROM asset_subscriptions WHERE space_id=$1`, other.ID)
		_, _ = env.m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, other.ID)
	})

	req := httptest.NewRequest("GET", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10), nil)
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("X-Space-ID", strconv.FormatInt(other.ID, 10))
	rec := httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("cross-space read = %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
}

func TestAssetSubscriptionClaimIsExclusive(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t)
	created := env.createSubscription(source, map[string]any{"enabled": true})
	id := int64(created["id"].(float64))

	store := env.m.pg.AssetSubscriptionsForSpace(env.spaceID)
	now := time.Now()
	first, token, err := store.ClaimAssetSubscription(id, now)
	if err != nil || first == nil || token == "" {
		t.Fatalf("first claim: %v", err)
	}
	if _, _, err := store.ClaimAssetSubscription(id, now); err == nil {
		t.Fatal("second claim must not succeed while the first lease is live")
	}
	due, err := store.ClaimDueAssetSubscriptions(now, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range due {
		if sub.ID == id {
			t.Fatal("claimed subscription returned as due")
		}
	}
	if err := store.ReleaseAssetSubscriptionClaim(id, token); err != nil {
		t.Fatalf("release: %v", err)
	}
	// Releasing with a stale token must fail: it can no longer own the row.
	if err := store.ReleaseAssetSubscriptionClaim(id, token); err == nil {
		t.Fatal("stale release must fail")
	}
	again, _, err := store.ClaimAssetSubscription(id, time.Now())
	if err != nil || again == nil {
		t.Fatalf("reclaim after release: %v", err)
	}
	_ = fmt.Sprint(again.ID)
}

func TestAssetSubscriptionListStatsAndRuns(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t, map[string]any{"type": "ip", "ip": "192.0.2.7"})
	created := env.createSubscription(source, map[string]any{"enabled": true})
	id := int64(created["id"].(float64))
	env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)

	stats := env.mustCall("GET", "/api/asset-subscriptions", nil, 200)["stats"].(map[string]any)
	if stats["total"].(float64) != 1 || stats["enabled"].(float64) != 1 {
		t.Fatalf("stats = %v", stats)
	}
	runs := env.mustCall("GET", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/runs", nil, 200)
	if int(runs["total"].(float64)) != 1 {
		t.Fatalf("runs total = %v", runs["total"])
	}
	run := runs["items"].([]any)[0].(map[string]any)
	if run["trigger"] != "manual" || run["status"] != "success" {
		t.Fatalf("run = %v", run)
	}
	all := env.mustCall("GET", "/api/asset-subscriptions/assets", nil, 200)
	if int(all["total"].(float64)) != 1 {
		t.Fatalf("all assets = %v", all["total"])
	}
	counts := all["counts"].(map[string]any)
	if counts["new"].(float64) != 1 {
		t.Fatalf("counts = %v", counts)
	}
}

// 克隆：前端把 id 统一存成字符串，clone_of 传 "12" 曾因按 *int64 解码被判参数无效。
func TestAssetSubscriptionCloneAcceptsStringID(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t)
	created := env.createSubscription(source, nil)
	id := int64(created["id"].(float64))

	for _, value := range []any{strconv.FormatInt(id, 10), id} {
		cloned := env.mustCall("POST", "/api/asset-subscriptions", map[string]any{
			"clone_of": value, "name": "克隆 " + fmt.Sprint(value), "enabled": false,
		}, 201)
		clonedID := int64(cloned["id"].(float64))
		if clonedID == id {
			t.Fatalf("clone_of=%v reused the source id", value)
		}
		// 响应里的密钥是掩码，必须查库确认克隆继承的是源订阅的真密钥。
		var storedKey, storedURL string
		if err := env.m.pg.QueryRow(`SELECT config->>'api_key', config->>'base_url' FROM asset_subscriptions WHERE id=$1 AND space_id=$2`, clonedID, env.spaceID).Scan(&storedKey, &storedURL); err != nil {
			t.Fatalf("read clone config: %v", err)
		}
		if storedKey != "real-secret-key" || storedURL != source.server.URL {
			t.Fatalf("clone_of=%v stored config = %q / %q", value, storedKey, storedURL)
		}
		if cfg := cloned["config"].(map[string]any); cfg["api_key"] != subscriptionMask {
			t.Fatalf("clone_of=%v response leaked the secret: %v", value, cfg)
		}
	}
	// 非数字必须继续报 400，而不是被静默忽略。
	if code, _ := env.call("POST", "/api/asset-subscriptions", map[string]any{
		"clone_of": "abc", "name": "坏克隆", "plugin": "custom",
	}); code != 400 {
		t.Fatalf("clone_of=abc = %d, want 400", code)
	}
}

// 批量设超时必须与建任务时的校验区间一致，否则之后每次建任务都会失败。
func TestAssetSubscriptionBatchTimeoutBounds(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t, map[string]any{"type": "subdomain", "domain": "timeout.example.test"})
	created := env.createSubscription(source, nil)
	id := int64(created["id"].(float64))

	for _, seconds := range []int{-1, 30*24*60*60 + 1} {
		code, out := env.call("PATCH", "/api/asset-subscriptions/task-timeout", map[string]any{
			"ids": []any{id}, "timeout_seconds": seconds,
		})
		if code != 400 {
			t.Fatalf("timeout %d = %d, want 400 (%v)", seconds, code, out)
		}
	}
	if out := env.mustCall("PATCH", "/api/asset-subscriptions/task-timeout", map[string]any{
		"ids": []any{id}, "timeout_seconds": 600,
	}, 200); int(out["updated"].(float64)) != 1 {
		t.Fatalf("valid timeout not applied: %v", out)
	}
	// 写入的值必须能被建任务路径接受。
	out := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)
	if out["error"] != nil {
		t.Fatalf("run after timeout patch: %v", out)
	}
}

// 建任务认的是关联行 id（asset_subscription_assets.id），不是全局资产 id：
// 界面上勾选必须传关联行 id，传资产 id 会认领不到任何行。
func TestAssetSubscriptionManualTasksUseAssociationIDs(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t,
		map[string]any{"type": "subdomain", "domain": "assoc1.example.test"},
		map[string]any{"type": "subdomain", "domain": "assoc2.example.test"},
	)
	created := env.createSubscription(source, nil)
	id := int64(created["id"].(float64))
	env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)

	items := env.mustCall("GET", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/assets", nil, 200)["items"].([]any)
	assocIDs := make([]any, 0, len(items))
	assetIDs := make([]any, 0, len(items))
	overlap := false
	for _, raw := range items {
		item := raw.(map[string]any)
		assocIDs = append(assocIDs, item["id"])
		assetIDs = append(assetIDs, item["asset_id"])
	}
	for _, asset := range assetIDs {
		for _, assoc := range assocIDs {
			if fmt.Sprint(asset) == fmt.Sprint(assoc) {
				overlap = true
			}
		}
	}
	if overlap {
		t.Skip("association ids and asset ids coincide in this database; the distinction cannot be asserted")
	}
	// 传资产 id：一行都认领不到（这正是界面上勾选必须用关联行 id 的原因）。
	out := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/tasks", map[string]any{
		"ids": assetIDs, "task_params": map[string]any{"seed_first_intent": false},
	}, 200)
	if got := int(out["tasks_created"].(float64)); got != 0 {
		t.Fatalf("asset ids claimed %d rows, want 0 (%v)", got, out)
	}

	// 关联行 id 必须能正常建任务。
	out = env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/tasks", map[string]any{
		"ids": assocIDs, "task_params": map[string]any{"seed_first_intent": false},
	}, 200)
	if got := int(out["tasks_created"].(float64)); got != len(assocIDs) {
		t.Fatalf("association ids created %d tasks, want %d (%v)", got, len(assocIDs), out)
	}
}

// ---------- 去重与"跳过已测过" ----------

func (e *subscriptionTestEnv) subscriptionAssets(id int64) []map[string]any {
	e.t.Helper()
	items := e.mustCall("GET", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/assets", nil, 200)["items"].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, raw := range items {
		out = append(out, raw.(map[string]any))
	}
	return out
}

func (e *subscriptionTestEnv) markAssetReviewed(assetID int64, result string) {
	e.t.Helper()
	as := e.m.pg.AssetsForSpace(e.spaceID)
	n, err := as.MarkAssetReviewed([]int64{assetID}, "", "", result)
	if err != nil {
		e.t.Fatalf("mark reviewed: %v", err)
	}
	if n != 1 {
		e.t.Fatalf("mark reviewed affected %d rows, want 1 (asset %d space %d)", n, assetID, e.spaceID)
	}
	var got *time.Time
	if err := e.m.pg.QueryRow(`SELECT reviewed_at FROM assets WHERE id=$1 AND space_id=$2`, assetID, e.spaceID).Scan(&got); err != nil {
		e.t.Fatalf("read reviewed_at: %v", err)
	}
	if got == nil {
		e.t.Fatalf("reviewed_at still NULL for asset %d", assetID)
	}
}

func (e *subscriptionTestEnv) taskCount() int {
	e.t.Helper()
	var n int
	if err := e.m.pg.QueryRow(`SELECT count(*) FROM tasks WHERE space_id=$1`, e.spaceID).Scan(&n); err != nil {
		e.t.Fatalf("count tasks: %v", err)
	}
	return n
}

// 已测过（assets.reviewed_at 非空）的资产不再自动建任务；没测过的照旧。
func TestAssetSubscriptionSkipsReviewedAssets(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t,
		map[string]any{"type": "subdomain", "domain": "reviewed.example.test"},
		map[string]any{"type": "subdomain", "domain": "fresh.example.test"},
	)
	created := env.createSubscription(source, map[string]any{"auto_create_task": true, "max_tasks_per_run": 5})
	if created["skip_reviewed"] != true || created["dedup_scope"] != "space" {
		t.Fatalf("defaults not applied: %v", created)
	}
	id := int64(created["id"].(float64))
	env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)

	// 先跑一轮把资产建出来，然后只给其中一个打上"大模型测试"标记，
	// 再清空台账模拟"下一轮重新发现"。
	first := env.subscriptionAssets(id)
	if len(first) != 2 {
		t.Fatalf("associations = %d, want 2", len(first))
	}
	var reviewedAssetID int64
	for _, item := range first {
		if item["asset_key"] == "subdomain:reviewed.example.test" {
			reviewedAssetID = int64(item["asset_id"].(float64))
		}
	}
	if reviewedAssetID == 0 {
		t.Fatalf("reviewed asset not found in %v", first)
	}
	env.markAssetReviewed(reviewedAssetID, "clean")
	if _, err := env.m.pg.Exec(`DELETE FROM asset_subscription_assets WHERE subscription_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := env.m.pg.Exec(`DELETE FROM tasks WHERE space_id=$1`, env.spaceID); err != nil {
		t.Fatal(err)
	}

	out := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)
	if got := int(out["assets_new"].(float64)); got != 1 {
		t.Fatalf("assets_new = %d, want 1 (reviewed one must be skipped)", got)
	}
	if got := int(out["tasks_created"].(float64)); got != 1 {
		t.Fatalf("tasks_created = %d, want 1", got)
	}
	byKey := map[string]map[string]any{}
	for _, item := range env.subscriptionAssets(id) {
		byKey[item["asset_key"].(string)] = item
	}
	skipped := byKey["subdomain:reviewed.example.test"]
	if skipped == nil || skipped["status"] != "ignored" || skipped["skip_reason"] != "reviewed" {
		t.Fatalf("reviewed asset ledger = %v", skipped)
	}
	if skipped["asset_reviewed_at"] == nil || skipped["asset_review_result"] != "clean" {
		t.Fatalf("review snapshot missing: %v", skipped)
	}
	if skipped["task_id"] != nil {
		t.Fatalf("skipped asset must not have a task: %v", skipped)
	}
	if fresh := byKey["subdomain:fresh.example.test"]; fresh == nil || fresh["status"] != "task_created" {
		t.Fatalf("fresh asset = %v", fresh)
	}
}

// 新端口=新站点：同一 host 上的另一个端口不算"已测过"。
func TestAssetSubscriptionNewPortIsStillNew(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t, map[string]any{"type": "service", "url": "https://multi.example.test"})
	created := env.createSubscription(source, nil)
	id := int64(created["id"].(float64))
	env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)

	items := env.subscriptionAssets(id)
	if len(items) != 1 {
		t.Fatalf("associations = %d", len(items))
	}
	env.markAssetReviewed(int64(items[0]["asset_id"].(float64)), "clean")

	source.mu.Lock()
	source.assets = []map[string]any{{"type": "service", "url": "https://multi.example.test:8443"}}
	source.mu.Unlock()

	out := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)
	if got := int(out["assets_new"].(float64)); got != 1 {
		t.Fatalf("assets_new = %d, want 1: a new port is a new site (%v)", got, out)
	}
	byKey := map[string]map[string]any{}
	for _, item := range env.subscriptionAssets(id) {
		byKey[item["asset_key"].(string)] = item
	}
	if got := byKey["service:https://multi.example.test:8443"]; got == nil || got["status"] != "new" {
		t.Fatalf("new port association = %v", got)
	}
}

// 跨订阅去重：同一空间里 A 已收录的 key，B 不重复建任务；B 显式 include_ignored 可以重测。
func TestAssetSubscriptionCrossSubscriptionDedup(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t, map[string]any{"type": "subdomain", "domain": "shared.example.test"})
	first := env.createSubscription(source, map[string]any{"auto_create_task": true, "max_tasks_per_run": 5})
	firstID := int64(first["id"].(float64))
	env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(firstID, 10)+"/run", nil, 200)

	second := env.createSubscription(source, map[string]any{"auto_create_task": true, "max_tasks_per_run": 5})
	secondID := int64(second["id"].(float64))
	tasksBefore := env.taskCount()
	out := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(secondID, 10)+"/run", nil, 200)
	if got := int(out["tasks_created"].(float64)); got != 0 {
		t.Fatalf("second subscription created %d tasks, want 0 (%v)", got, out)
	}
	if got := env.taskCount(); got != tasksBefore {
		t.Fatalf("task rows changed: %d -> %d", tasksBefore, got)
	}
	items := env.subscriptionAssets(secondID)
	if len(items) != 1 || items[0]["status"] != "ignored" || items[0]["skip_reason"] != "other_subscription" {
		t.Fatalf("second subscription ledger = %v", items)
	}
	if int64(items[0]["duplicate_subscription_id"].(float64)) != firstID {
		t.Fatalf("duplicate_subscription_id = %v, want %d", items[0]["duplicate_subscription_id"], firstID)
	}

	// 显式要求重测：include_ignored 必须能建出任务。
	again := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(secondID, 10)+"/tasks", map[string]any{
		"ids": []any{items[0]["id"]}, "include_ignored": true,
		"task_params": map[string]any{"seed_first_intent": false},
	}, 200)
	if got := int(again["tasks_created"].(float64)); got != 1 {
		t.Fatalf("include_ignored tasks_created = %d, want 1 (%v)", got, again)
	}

	// dedup_scope=subscription 的订阅回到旧行为：各算各的。
	third := env.createSubscription(source, map[string]any{"dedup_scope": "subscription"})
	thirdID := int64(third["id"].(float64))
	thirdOut := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(thirdID, 10)+"/run", nil, 200)
	if got := int(thirdOut["assets_new"].(float64)); got != 1 {
		t.Fatalf("dedup_scope=subscription assets_new = %d, want 1 (%v)", got, thirdOut)
	}
}

// 关掉 skip_reviewed 时已测资产仍会建任务，但任务目标里必须带上"增量测试"上下文。
func TestAssetSubscriptionSkipReviewedOffInjectsPriorContext(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t, map[string]any{"type": "subdomain", "domain": "retest.example.test"})
	created := env.createSubscription(source, nil)
	id := int64(created["id"].(float64))
	env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)

	items := env.subscriptionAssets(id)
	assetID := int64(items[0]["asset_id"].(float64))
	env.markAssetReviewed(assetID, "clean")

	// 打开"不跳过已测"，并手动为它建任务。
	env.mustCall("PUT", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10), map[string]any{
		"name": "订阅测试", "plugin": "custom", "skip_reviewed": false,
		"config": map[string]any{"source": subscriptionFetchPlugin, "base_url": source.server.URL, "api_key": "real-secret-key"},
	}, 200)
	if _, err := env.m.pg.Exec(`UPDATE asset_subscription_assets SET status='new' WHERE subscription_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	out := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/tasks", map[string]any{
		"ids": []any{items[0]["id"]}, "task_params": map[string]any{"seed_first_intent": false},
	}, 200)
	if got := int(out["tasks_created"].(float64)); got != 1 {
		t.Fatalf("tasks_created = %d, want 1 (%v)", got, out)
	}
	var goal string
	if err := env.m.pg.QueryRow(`SELECT goal FROM tasks WHERE space_id=$1 ORDER BY id DESC LIMIT 1`, env.spaceID).Scan(&goal); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(goal, "【增量测试】") || !strings.Contains(goal, "clean") {
		t.Fatalf("task goal lost prior context: %q", goal)
	}
}

// 台账校准：上一轮记为待建任务、这一轮发现资产已被测过 → 就地改成忽略，不再建任务。
func TestAssetSubscriptionReconcilesStaleNewRows(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	source := newAssetSource(t, map[string]any{"type": "subdomain", "domain": "stale.example.test"})
	created := env.createSubscription(source, map[string]any{"auto_create_task": true, "max_tasks_per_run": 5})
	id := int64(created["id"].(float64))
	// 第一轮只入库不建任务（把上限设 0 的效果用直接改库模拟：留给下一轮）。
	env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)
	items := env.subscriptionAssets(id)
	if len(items) != 1 {
		t.Fatalf("associations = %d", len(items))
	}
	// 把它退回"待建任务"状态，然后标记为已测过。
	if _, err := env.m.pg.Exec(`UPDATE asset_subscription_assets SET status='new',task_id=NULL WHERE id=$1`, items[0]["id"]); err != nil {
		t.Fatal(err)
	}
	if _, err := env.m.pg.Exec(`DELETE FROM tasks WHERE space_id=$1`, env.spaceID); err != nil {
		t.Fatal(err)
	}
	env.markAssetReviewed(int64(items[0]["asset_id"].(float64)), "clean")

	out := env.mustCall("POST", "/api/asset-subscriptions/"+strconv.FormatInt(id, 10)+"/run", nil, 200)
	if got := int(out["tasks_created"].(float64)); got != 0 {
		t.Fatalf("tasks_created = %d, want 0 (%v)", got, out)
	}
	final := env.subscriptionAssets(id)
	if final[0]["status"] != "ignored" || final[0]["skip_reason"] != "reviewed" {
		t.Fatalf("stale row not reconciled: %v", final[0])
	}
}
