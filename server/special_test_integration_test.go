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

// 专项测试端到端：建专项 → 上传 POC 脚本 → 单条试跑 → 导入资产 → 批量检测 → 结果。
func TestSpecialTestEndToEnd(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { m.Close() })
	td := t.TempDir()
	s := New(context.Background(), m, td, td)
	h := s.Handler()

	u, err := m.pg.CreateRBACUser("special-test-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "unused", true, []string{db.RBACRoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	defer m.pg.DeleteRBACUser(u.ID)
	tok, err := signJWT(s.jwtKey, u.ID, u.Username)
	if err != nil {
		t.Fatal(err)
	}

	do := func(method, path string, body any) (int, map[string]any, http.Header) {
		var r *http.Request
		if body != nil {
			b, _ := json.Marshal(body)
			r = httptest.NewRequest(method, path, bytes.NewReader(b))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out, rec.Header()
	}

	code, out, _ := do("POST", "/api/special-tests", map[string]any{
		"name": "NemesIIS e2e", "vuln_name": "NemesIIS", "severity": "high",
		"scope_syntax": "example.com", "poc_kind": "python", "llm_judge": false,
		"concurrency": 2, "rate_limit": 0, "timeout_ms": 15000,
	})
	if code != 201 {
		t.Fatalf("create special test: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	// 直接删库清理（比走 HTTP 更可靠：删用户后 JWT 校验可能已 401）。
	t.Cleanup(func() { _ = m.pg.DeleteSpecialTest(id) })

	// 本地靶场：返回含 NemesIIS 特征。
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html>NemesIIS console</html>"))
	}))
	defer target.Close()

	script := `import sys, json, urllib.request
url = sys.argv[1]
try:
    body = urllib.request.urlopen(url, timeout=5).read().decode('utf-8','ignore')
    hit = 'NemesIIS' in body
    print(json.dumps({"hit": hit, "evidence": "banner matched" if hit else "not found", "title": "NemesIIS"}))
except Exception as e:
    print(json.dumps({"hit": False, "evidence": str(e)}))
`
	code, out, _ = do("PUT", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/poc", map[string]any{
		"poc_kind": "python", "poc_script_name": "nemes.py", "poc_script_text": script,
	})
	if code != 200 {
		t.Fatalf("save poc: %d %v", code, out)
	}

	// 单条试跑
	code, out, _ = do("POST", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/poc/test", map[string]any{"target": target.URL})
	if code != 200 {
		t.Fatalf("poc test: %d %v", code, out)
	}
	if out["status"] != "hit" {
		t.Fatalf("poc test expected hit, got %v", out)
	}

	// 导入资产（target.URL 是 http://127.0.0.1:port）
	code, out, _ = do("POST", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/assets/import", map[string]any{"text": target.URL})
	if code != 200 || out["inserted"].(float64) != 1 {
		t.Fatalf("import assets: %d %v", code, out)
	}

	// 批量检测
	code, out, _ = do("POST", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/run", map[string]any{"mode": "all"})
	if code != 200 {
		t.Fatalf("run: %d %v", code, out)
	}

	// 轮询直到结束
	var state string
	for i := 0; i < 100; i++ {
		code, out, _ = do("GET", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/status", nil)
		if code != 200 {
			t.Fatalf("status: %d %v", code, out)
		}
		if scan, ok := out["scan"].(map[string]any); ok {
			state, _ = scan["state"].(string)
			if state == "finished" || state == "error" || state == "stopped" {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	if state != "finished" {
		t.Fatalf("scan did not finish, state=%q", state)
	}

	// 结果应有 1 条命中
	code, out, _ = do("GET", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/results", nil)
	if code != 200 {
		t.Fatalf("results: %d %v", code, out)
	}
	items, _ := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("expected 1 result, got %d (%v)", len(items), out)
	}
	row, _ := items[0].(map[string]any)
	if row["status"] != "hit" {
		t.Fatalf("expected hit result, got %v", row)
	}

	// 导出 + 证据包
	code, _, hdr := do("GET", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/export", nil)
	if code != 200 || hdr.Get("Content-Type") == "" {
		t.Fatalf("export: %d %q", code, hdr.Get("Content-Type"))
	}
	code, _, _ = do("GET", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/evidence", nil)
	if code != 200 {
		t.Fatalf("evidence zip: %d", code)
	}
}

// 多数据源收集：根域 → 两个不同插件并行配置 → 合并去重 → 确认入库。
func TestSpecialTestCollectMultiSource(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { m.Close() })
	td := t.TempDir()
	s := New(context.Background(), m, td, td)
	h := s.Handler()

	u, err := m.pg.CreateRBACUser("special-collect-"+strconv.FormatInt(time.Now().UnixNano(), 10), "", "unused", true, []string{db.RBACRoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	defer m.pg.DeleteRBACUser(u.ID)
	tok, err := signJWT(s.jwtKey, u.ID, u.Username)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, path string, body any) (int, map[string]any) {
		var r *http.Request
		if body != nil {
			b, _ := json.Marshal(body)
			r = httptest.NewRequest(method, path, bytes.NewReader(b))
		} else {
			r = httptest.NewRequest(method, path, nil)
		}
		r.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	// 第二个数据源用 CMDB 插件打本地 JSON 接口。
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"items":[{"url":"http://b.example.com"}]}}`))
	}))
	defer src.Close()

	code, out := do("POST", "/api/special-tests", map[string]any{
		"name": "multi source collect", "scope_syntax": "example.com", "poc_kind": "python",
		"collectors": []any{
			map[string]any{
				"plugin": "custom", "enabled": true, "query_template": "{{root_domain}}",
				"config": map[string]any{"source": "export function collect(){ return [{type:'subdomain', domain:'a.example.com'}]; }"},
			},
			map[string]any{
				"plugin": "cmdb", "enabled": true, "query_template": "{{root_domain}}",
				"config": map[string]any{
					"base_url": src.URL, "api_path": "/api/assets", "method": "GET",
					"data_path": "data.items", "field_map": map[string]any{"url": "url"},
				},
			},
		},
	})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := int64(out["id"].(float64))
	t.Cleanup(func() { _ = m.pg.DeleteSpecialTest(id) })

	code, out = do("POST", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/collect", map[string]any{})
	if code != 200 {
		t.Fatalf("collect start: %d %v", code, out)
	}
	var state string
	for i := 0; i < 100; i++ {
		code, out = do("GET", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/collect/status", nil)
		if code != 200 {
			t.Fatalf("collect status: %d %v", code, out)
		}
		if cj, ok := out["collect"].(map[string]any); ok {
			state, _ = cj["state"].(string)
			if state == "finished" || state == "error" || state == "stopped" {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if state != "finished" {
		t.Fatalf("collect did not finish, state=%q out=%v", state, out)
	}

	code, out = do("GET", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/collect/candidates?state=new", nil)
	if code != 200 {
		t.Fatalf("candidates: %d %v", code, out)
	}
	items, _ := out["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("expected 2 new candidates from 2 sources, got %d (%v)", len(items), out)
	}

	code, out = do("POST", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/collect/confirm", map[string]any{})
	if code != 200 || out["inserted"].(float64) != 2 {
		t.Fatalf("confirm: %d %v", code, out)
	}
	code, out = do("GET", "/api/special-tests/"+strconv.FormatInt(id, 10)+"/assets", nil)
	if code != 200 || out["total"].(float64) != 2 {
		t.Fatalf("assets: %d %v", code, out)
	}
}
