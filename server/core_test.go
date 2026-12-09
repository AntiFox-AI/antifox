package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"antifox/db"
)

// TestCoreTaskLifecyclePG exercises the migrated core (tasks/exploration on PG)
// through the real HTTP mux: create → goal nodes seeded → list → delete cascade.
func TestCoreTaskLifecyclePG(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	// 用 t.Cleanup 而不是 defer：Cleanup 是 LIFO，这里先注册 Close，后面注册的
	// 删数据 cleanup 就会在 Close **之前**执行。用 defer Close 会让 DB 先关，
	// 后面的删数据全部静默失败 → 每跑一次测试就在库里留一个垃圾空间+任务。
	t.Cleanup(func() { m.Close() })
	td := t.TempDir()
	s := New(context.Background(), m, td, td)
	h := s.Handler()
	u, err := m.pg.CreateRBACUser("core-test-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "unused", true, []string{db.RBACRoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	defer m.pg.DeleteRBACUser(u.ID)
	tok, err := signJWT(s.jwtKey, u.ID, u.Username)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	// 不能硬编码 X-Space-ID: 1 —— 生产库里 space 1 早已不存在（多空间重构后按需创建），
	// 这会让建任务直接 404 space not found。这里自建一个临时空间并在结束时清掉。
	sp, err := m.pg.CreateSpace("t-core-lifecycle-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatalf("create space: %v", err)
	}
	spaceID := strconv.FormatInt(sp.ID, 10)
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM assets WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})

	do := func(method, path string, body any) (int, map[string]any) {
		var r *http.Request
		if body != nil {
			b, _ := json.Marshal(body)
			r = httptest.NewRequest(method, path, bytes.NewReader(b))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("X-Space-ID", spaceID)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// doRetry retries on 5xx (transient DB conflicts from parallel test packages).
	doRetry := func(method, path string, body any) (int, map[string]any) {
		var code int
		var out map[string]any
		for i := 0; i < 5; i++ {
			code, out = do(method, path, body)
			if code < 500 {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		return code, out
	}

	// create a task → 201, returns PG task (string id + exploration_id)
	code, out := doRetry("POST", "/api/tasks", map[string]string{"description": "smoke", "goal": "测试 SQLi/XSS"})
	if code != 201 {
		t.Fatalf("create task: %d (%v)", code, out)
	}
	id, _ := out["id"].(string)
	expID := int64(out["exploration_id"].(float64))
	if id == "" || expID == 0 {
		t.Fatalf("bad task payload: %v", out)
	}

	// the exploration owns goal node(s) — goal seeding is async, poll briefly
	var goals []*db.Node
	for i := 0; i < 30; i++ {
		// 必须用**该空间**的 store 查：ListByKind 带 space_id 过滤，
		// 用基础 DB（默认空间）查临时空间的节点会永远返回 0。
		goals, err = m.pg.ForSpace(sp.ID).Exploration(expID).ListByKind("goal", 10)
		if err != nil || len(goals) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(goals) < 1 {
		t.Fatalf("expected goal nodes seeded, got %d", len(goals))
	}

	// it shows in the task list
	code, out = doRetry("GET", "/api/tasks", nil)
	if code != 200 {
		t.Fatalf("list tasks: %d", code)
	}

	// delete → cascade removes the exploration subgraph
	code, _ = doRetry("DELETE", "/api/tasks/"+id, nil)
	if code != 200 {
		t.Fatalf("delete task: %d", code)
	}
	nid, _ := strconv.ParseInt(id, 10, 64)
	if got, _ := m.pg.GetTask(nid); got != nil {
		t.Fatalf("task should be deleted from PG")
	}
	var n int
	m.pg.QueryRow(`SELECT count(*) FROM exploration_nodes WHERE exploration_id=$1`, expID).Scan(&n)
	if n != 0 {
		t.Fatalf("exploration nodes should be cascade-deleted, got %d", n)
	}
}
