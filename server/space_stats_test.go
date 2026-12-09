package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// /api/spaces/stats 是字面量子路由，不是空间 ID。
// 中间件曾经把它当 ID 解析并返回 400 "invalid space id"，接口等于不存在——
// 这条测试守住"字面量路由不被 ID 校验吃掉"。
func TestLiteralSpaceSubrouteNotTreatedAsID(t *testing.T) {
	for _, seg := range []string{"stats"} {
		if !literalSpaceSubroutes[seg] {
			t.Fatalf("%q 必须登记为字面量子路由，否则中间件会按空间 ID 解析并 400", seg)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/spaces", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("list"))
	})
	mux.HandleFunc("GET /api/spaces/stats", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("stats"))
	})
	mux.HandleFunc("GET /api/spaces/{space}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("one:" + r.PathValue("space")))
	})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/spaces/stats", nil))
	if got := rec.Body.String(); got != "stats" {
		t.Fatalf("字面量子路由被通配路由抢先: %q", got)
	}
	// 数字段仍走通配
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/spaces/4", nil))
	if got := rec.Body.String(); !strings.HasPrefix(got, "one:") {
		t.Fatalf("数字空间 ID 应走通配路由: %q", got)
	}
}
