package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"antifox/db"
)

// 建一个隔离测试环境：管理器 + Server + admin token + 临时空间。
// 用 t.Cleanup（LIFO）保证先删数据、后关连接。
func newOverviewTestEnv(t *testing.T) (*Manager, *Server, string, int64) {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { m.Close() })
	td := t.TempDir()
	s := New(context.Background(), m, td, td)

	u, err := m.pg.CreateRBACUser("ov-test-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "unused", true, []string{db.RBACRoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.pg.DeleteRBACUser(u.ID) })
	tok, err := signJWT(s.jwtKey, u.ID, u.Username)
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}

	sp, err := m.pg.CreateSpace("t-ov-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatalf("create space: %v", err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM activity WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM conversation_activities WHERE conversation_id IN (SELECT id FROM conversations WHERE space_id=$1)`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM conversations WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM findings WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM explorations WHERE space_id=$1`, sp.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, sp.ID)
	})
	return m, s, tok, sp.ID
}

// 总览必须把**所有空间**的 token 都算进来，且任务与对话两类消耗都不能漏。
func TestGlobalOverviewAggregatesTokensAcrossSpaces(t *testing.T) {
	m, s, tok, spaceA := newOverviewTestEnv(t)
	spaceB, err := m.pg.CreateSpace("t-ov-b-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = m.pg.Exec(`DELETE FROM activity WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, spaceB.ID)
		_, _ = m.pg.Exec(`DELETE FROM conversation_activities WHERE conversation_id IN (SELECT id FROM conversations WHERE space_id=$1)`, spaceB.ID)
		_, _ = m.pg.Exec(`DELETE FROM conversations WHERE space_id=$1`, spaceB.ID)
		_, _ = m.pg.Exec(`DELETE FROM exploration_nodes WHERE exploration_id IN (SELECT id FROM explorations WHERE space_id=$1)`, spaceB.ID)
		_, _ = m.pg.Exec(`DELETE FROM tasks WHERE space_id=$1`, spaceB.ID)
		_, _ = m.pg.Exec(`DELETE FROM explorations WHERE space_id=$1`, spaceB.ID)
		_, _ = m.pg.Exec(`DELETE FROM spaces WHERE id=$1`, spaceB.ID)
	})

	// 采样基线（在任何插入之前），后面用增量断言。
	base := tokenTotalsSnapshot(t, m)

	// A 空间：任务 run 100/50 + 缓存 7/3，对话 run 30/10
	ta, err := m.pg.ForSpace(spaceA).CreateTask("a1", "a1", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.Exec(`INSERT INTO activity (exploration_id, kind, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
		VALUES ($1,'result',100,50,7,3)`, ta.ExplorationID); err != nil {
		t.Fatal(err)
	}
	conv, err := m.pg.ForSpace(spaceA).CreateConversation("mainagent", "chat", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.Exec(`INSERT INTO conversation_activities (conversation_id, kind, input_tokens, output_tokens)
		VALUES ($1,'result',30,10)`, conv.ID); err != nil {
		t.Fatal(err)
	}

	// B 空间：任务 run 5/5
	tb, err := m.pg.ForSpace(spaceB.ID).CreateTask("b1", "b1", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.pg.Exec(`INSERT INTO activity (exploration_id, kind, input_tokens, output_tokens)
		VALUES ($1,'result',5,5)`, tb.ExplorationID); err != nil {
		t.Fatal(err)
	}

	ov, err := m.pg.GlobalOverview()
	if err != nil {
		t.Fatal(err)
	}
	// 断言用增量而不是绝对值：测试库与生产库共用实例，别的空间本来就有消耗。
	before := base
	// 入 = 100+30+5 = 135；出 = 50+10+5 = 65（相对增量）
	if d := ov.Totals.Tokens.InputTokens - before.in; d != 135 {
		t.Fatalf("token 输入增量=%d want 135", d)
	}
	if d := ov.Totals.Tokens.OutputTokens - before.out; d != 65 {
		t.Fatalf("token 输出增量=%d want 65", d)
	}

	// 分空间用量必须精确（这两个空间是本测试专属的，和绝对值比较是安全的）。
	byID := map[int64]TokenUsageView{}
	for _, sp := range ov.Spaces {
		byID[sp.ID] = TokenUsageView{sp.Tokens.InputTokens, sp.Tokens.OutputTokens}
	}
	if byID[spaceA].In != 130 || byID[spaceA].Out != 60 {
		t.Fatalf("空间 A token 错误 %+v（want 130/60）", byID[spaceA])
	}
	if byID[spaceB.ID].In != 5 || byID[spaceB.ID].Out != 5 {
		t.Fatalf("空间 B token 错误 %+v（want 5/5）", byID[spaceB.ID])
	}
	// 对话消耗（30/10）必须计入 A 空间，否则就是漏算
	if byID[spaceA].In-byID[spaceA].Out != 70 {
		t.Fatalf("对话 token 未计入空间 A：%+v", byID[spaceA])
	}
	_ = before

	// 走一遍 HTTP 接口，确认字段确实序列化出去了（前端消费的就是这个）。
	req := httptest.NewRequest(http.MethodGet, "/api/overview/global", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("overview HTTP status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Totals struct {
			Tokens struct {
				InputTokens  int `json:"input_tokens"`
				OutputTokens int `json:"output_tokens"`
			} `json:"tokens"`
		} `json:"totals"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if d := payload.Totals.Tokens.InputTokens - before.in; d != 135 {
		t.Fatalf("HTTP 输出 token 增量=%d want 135", d)
	}
}

type TokenUsageView struct{ In, Out int }

// 全空间批量控制：只动未终态任务，终态任务原样保留；非法 action 必须 400。
func TestControlAllTasksSkipsTerminal(t *testing.T) {
	m, s, tok, spaceID := newOverviewTestEnv(t)

	live, err := m.CreateTaskInSpace(spaceID, "ov-live", "ov-live", "goal", "", nil, 0)
	if err != nil {
		t.Fatalf("CreateTaskInSpace: %v", err)
	}

	// 再建一个并置终态，验证它不会被动到。
	done, err := m.CreateTaskInSpace(spaceID, "ov-done", "ov-done", "goal", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.SetTaskStatus(done.ID, "done"); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}

	do := func(body string) (int, map[string]any) {
		req := httptest.NewRequest(http.MethodPost, "/api/overview/tasks/control", bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	spaceBody := fmt.Sprintf(`{"action":"pause","space_id":%d}`, spaceID)
	code, out := do(spaceBody)
	if code != 200 {
		t.Fatalf("pause status=%d out=%v", code, out)
	}
	if changed, _ := out["changed"].(float64); changed < 1 {
		t.Fatalf("pause 应至少影响 1 个任务，got %v", out)
	}
	if !s.engine.IsPaused(live.ID) {
		t.Fatal("未终态任务应被暂停")
	}
	if s.engine.IsPaused(done.ID) {
		t.Fatal("终态任务不应被暂停")
	}

	code, out = do(fmt.Sprintf(`{"action":"resume","space_id":%d}`, spaceID))
	if code != 200 {
		t.Fatalf("resume status=%d out=%v", code, out)
	}
	if s.engine.IsPaused(live.ID) {
		t.Fatal("resume 后应恢复")
	}

	if code, _ := do(fmt.Sprintf(`{"action":"nuke","space_id":%d}`, spaceID)); code != 400 {
		t.Fatalf("非法 action 应 400，got %d", code)
	}
}

// tokenTotalsSnapshot 采集当前全局 token 总量，用于增量断言。
func tokenTotalsSnapshot(t *testing.T, m *Manager) struct{ in, out int } {
	t.Helper()
	ov, err := m.pg.GlobalOverview()
	if err != nil {
		t.Fatal(err)
	}
	return struct{ in, out int }{ov.Totals.Tokens.InputTokens, ov.Totals.Tokens.OutputTokens}
}
