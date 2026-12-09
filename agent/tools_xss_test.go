package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 验证判据的核心：只有 payload **原样**出现在响应里才算可注入。
// 这是"扫出来的结果必须验证"的落点 —— 判错一个方向就会把误报写进报告。
func TestProbeReflection(t *testing.T) {
	cases := []struct {
		name    string
		handler func(w http.ResponseWriter, r *http.Request)
		want    bool
	}{
		{
			name: "未转义反射（真漏洞）",
			handler: func(w http.ResponseWriter, r *http.Request) {
				// 直接把参数塞进 HTML 正文，不做任何转义
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte("<html><body><div>" + r.URL.Query().Get("q") + "</div></body></html>"))
			},
			want: true,
		},
		{
			name: "HTML 实体转义（不是漏洞）",
			handler: func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query().Get("q")
				q = strings.ReplaceAll(q, "<", "&lt;")
				q = strings.ReplaceAll(q, ">", "&gt;")
				_, _ = w.Write([]byte("<html><body><div>" + q + "</div></body></html>"))
			},
			want: false,
		},
		{
			name: "引号被转义、尖括号被剥掉（不是漏洞）",
			handler: func(w http.ResponseWriter, r *http.Request) {
				q := strings.NewReplacer("<", "", ">", "", `"`, "&quot;").Replace(r.URL.Query().Get("q"))
				_, _ = w.Write([]byte(`<input value="` + q + `">`))
			},
			want: false,
		},
		{
			name: "参数完全被忽略（不是漏洞）",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("<html><body>static page</body></html>"))
			},
			want: false,
		},
		{
			name: "JSON 转义（\\u003c，不是漏洞）",
			handler: func(w http.ResponseWriter, r *http.Request) {
				q := strings.NewReplacer("<", `\u003c`, ">", `\u003e`).Replace(r.URL.Query().Get("q"))
				_, _ = w.Write([]byte(`{"echo":"` + q + `"}`))
			},
			want: false,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(c.handler))
			defer srv.Close()

			got, reqURL, matchedPayload, reason, evidence, _ := probeReflection(
				context.Background(), srv.Client(), srv.URL+"/search?q=1", "q")

			if got != c.want {
				t.Fatalf("verified = %v, want %v（reason=%s evidence=%s）", got, c.want, reason, evidence)
			}
			if got {
				// 命中时必须给出可复核的请求与证据，否则报告里没法复现
				if !strings.Contains(reqURL, "q=") {
					t.Fatalf("验证通过却没有可复现的请求 URL: %q", reqURL)
				}
				if !strings.Contains(evidence, "HTTP 200") {
					t.Fatalf("证据缺少状态码: %q", evidence)
				}
				if matchedPayload == "" {
					t.Fatal("命中后未返回 payload，漏洞证据会缺失")
				}
			} else if reason == "" {
				t.Fatal("判否时必须给出原因，否则无法解释为什么不算漏洞")
			}
		})
	}
}

// 属性上下文需要先闭合引号才能执行：`"><svg ...>` 在未转义时也应判为可注入。
func TestProbeReflectionAttributeBreakout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 典型漏洞：参数直接进属性值且不转义引号
		_, _ = w.Write([]byte(`<html><body><input value="` + r.URL.Query().Get("q") + `"></body></html>`))
	}))
	defer srv.Close()

	got, _, payload, reason, _, _ := probeReflection(context.Background(), srv.Client(), srv.URL+"/?q=1", "q")
	if !got || payload == "" {
		t.Fatalf("属性上下文闭合引号应判可注入，got=%v payload=%q reason=%s", got, payload, reason)
	}
}

func TestNewXSSVerifyClientProxy(t *testing.T) {
	c := newXSSVerifyClient("http://127.0.0.1:8788", "")
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		t.Fatal("配置 proxyAddr 后应设置 HTTP Transport.Proxy")
	}
}

// 参数不存在时也要能验证（追加参数），否则扫出来的隐藏参数候选永远验不了。
func TestSetQueryParamAppends(t *testing.T) {
	got, err := setQueryParam("https://x.example.com/a?b=1", "q", "PAY")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "q=PAY") || !strings.Contains(got, "b=1") {
		t.Fatalf("setQueryParam = %q, want 保留原参数并追加 q", got)
	}
}
