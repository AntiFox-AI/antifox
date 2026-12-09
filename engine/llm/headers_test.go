package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ---- NormalizeCustomHeaders ----

// nil 与空 map 语义必须区分开：nil=「本次没提供」(更新时保留已存值)，空 map=「显式清空」。
// 混淆这两者会让旧客户端/脚本在不带 custom_headers 的 PUT 里把用户配好的头清掉。
func TestNormalizeCustomHeadersNilVsEmpty(t *testing.T) {
	got, err := NormalizeCustomHeaders(nil)
	if err != nil {
		t.Fatalf("nil: unexpected error: %v", err)
	}
	if got != nil {
		t.Fatalf("nil: got %#v, want nil (nil must stay nil to mean \"not provided\")", got)
	}

	got, err = NormalizeCustomHeaders(map[string]string{})
	if err != nil {
		t.Fatalf("empty: unexpected error: %v", err)
	}
	if got == nil {
		t.Fatal("empty map: got nil, want non-nil empty map (must mean \"clear\")")
	}
	if len(got) != 0 {
		t.Fatalf("empty map: got %#v, want empty", got)
	}
}

// 头名大小写不敏感地规整成规范形式，值原样保留（包括空值：有些网关要求「头存在但为空」）。
func TestNormalizeCustomHeadersCanonicalizes(t *testing.T) {
	got, err := NormalizeCustomHeaders(map[string]string{
		"x-tenant-id":  "acme",
		"X-EMPTY":      "",
		"HTTP-Referer": "https://example.com",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := map[string]string{
		"X-Tenant-Id":  "acme",
		"X-Empty":      "",
		"Http-Referer": "https://example.com",
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("canonical %q = %q, want %q (all: %#v)", k, got[k], v, got)
		}
	}
}

// 非法头名必须报错，而不是静默丢弃 —— net/http 会丢掉非法名，用户会以为配好了。
func TestNormalizeCustomHeadersRejectsInvalidNames(t *testing.T) {
	for _, name := range []string{"X Tenant", "X-Tenant:", "X-\nTenant", "  ", "X-Tenant/Id", "X:\nY"} {
		if _, err := NormalizeCustomHeaders(map[string]string{name: "v"}); err == nil {
			t.Fatalf("name %q: expected error, got nil", name)
		}
	}
}

// 头名首尾空白（粘贴常带的换行/空格）应当被裁掉后正常接受，而不是报错——
// 裁掉后是合法 token，不存在注入风险。
func TestNormalizeCustomHeadersTrimsNameWhitespace(t *testing.T) {
	got, err := NormalizeCustomHeaders(map[string]string{"  X-Tenant\n": "v"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got["X-Tenant"] != "v" {
		t.Fatalf("got %#v, want it normalized to X-Tenant", got)
	}
}

// 头值里的 CR/LF/NUL 是请求头注入入口，必须拒绝。
func TestNormalizeCustomHeadersRejectsControlChars(t *testing.T) {
	for _, v := range []string{"a\r\nX-Evil: 1", "a\nb", "a\rb", "a\x00b"} {
		if _, err := NormalizeCustomHeaders(map[string]string{"X-Test": v}); err == nil {
			t.Fatalf("value %q: expected error, got nil", v)
		}
	}
	// HTAB 是 RFC 允许的，不能误杀。
	if _, err := NormalizeCustomHeaders(map[string]string{"X-Test": "a\tb"}); err != nil {
		t.Fatalf("tab in value should be allowed, got error: %v", err)
	}
}

// 同名（不区分大小写）必须报错，绝不悄悄覆盖。
func TestNormalizeCustomHeadersRejectsCaseInsensitiveDuplicates(t *testing.T) {
	_, err := NormalizeCustomHeaders(map[string]string{"X-Tenant": "a", "x-tenant": "b"})
	if err == nil {
		t.Fatal("expected duplicate-name error, got nil")
	}
}

// ---- ApplyCustomHeaders ----

// Host 不是普通请求头：写进 Header 会被 net/http 忽略，必须落到 req.Host。
func TestApplyCustomHeadersHost(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://real.example.com/v1/messages", nil)
	ApplyCustomHeaders(req, map[string]string{"Host": "virtual.example.com"})
	if req.Host != "virtual.example.com" {
		t.Fatalf("req.Host = %q, want virtual.example.com", req.Host)
	}
	if _, exists := req.Header["Host"]; exists {
		t.Fatal("Host must not be written into Header map")
	}
}

// ---- 端到端：三种协议都要真把自定义头发出去 ----

func TestProvidersSendCustomHeaders(t *testing.T) {
	const tenant = "acme-tenant"

	cases := []struct {
		name   string
		format Format
		path   string
		body   string
		ctype  string
		stream bool
	}{
		{
			name:   "openai-stream",
			format: FormatOpenAI,
			path:   "/chat/completions",
			ctype:  "text/event-stream",
			stream: true,
			body: "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":null}]}\n\n" +
				"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: [DONE]\n\n",
		},
		{
			name:   "openai-nonstream",
			format: FormatOpenAI,
			path:   "/chat/completions",
			ctype:  "application/json",
			stream: false,
			body:   `{"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`,
		},
		{
			name:   "anthropic-stream",
			format: FormatAnthropic,
			path:   "/v1/messages",
			ctype:  "text/event-stream",
			stream: true,
			body: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"x\",\"stop_reason\":null,\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"OK\"}}\n\n" +
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		},
		{
			name:   "openai-responses-stream",
			format: FormatOpenAIResponses,
			path:   "/responses",
			ctype:  "text/event-stream",
			stream: true,
			body: "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"OK\"}\n\n" +
				"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotTenant, gotAuth, gotDefault string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotTenant = r.Header.Get("X-Tenant-Id")
				gotAuth = r.Header.Get("Authorization")
				gotDefault = r.Header.Get("X-Default")
				if r.URL.Path != tc.path {
					t.Errorf("path = %q, want %q", r.URL.Path, tc.path)
				}
				w.Header().Set("Content-Type", tc.ctype)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			headers, err := NormalizeCustomHeaders(map[string]string{
				"x-tenant-id": tenant,
				// 同名覆盖内置 Authorization：这正是"换成网关自有鉴权方案"的用法。
				"Authorization": "Token custom-scheme",
				"X-Default":     "kept",
			})
			if err != nil {
				t.Fatalf("normalize: %v", err)
			}

			p, err := NewProvider(Config{
				Format:        tc.format,
				BaseURL:       srv.URL,
				APIKey:        "test-key",
				Model:         "test-model",
				CustomHeaders: headers,
			})
			if err != nil {
				t.Fatalf("NewProvider: %v", err)
			}

			req := CompletionRequest{
				Messages:  []Message{{Role: RoleUser, Content: []ContentBlock{{Type: BlockText, Text: "ping"}}}},
				MaxTokens: 8,
			}
			if tc.stream {
				for _, serr := range p.Stream(context.Background(), req) {
					if serr != nil {
						t.Fatalf("stream error: %v", serr)
					}
				}
			} else if _, _, _, cerr := p.Complete(context.Background(), req); cerr != nil {
				t.Fatalf("complete error: %v", cerr)
			}

			if gotTenant != tenant {
				t.Fatalf("X-Tenant-Id = %q, want %q", gotTenant, tenant)
			}
			if gotAuth != "Token custom-scheme" {
				t.Fatalf("Authorization = %q, want the custom header to override the built-in Bearer", gotAuth)
			}
			if gotDefault != "kept" {
				t.Fatalf("X-Default = %q, want %q", gotDefault, "kept")
			}
		})
	}
}

// 没配自定义头时不许多发任何头（保持旧行为逐字节不变）。
func TestProvidersSendNoCustomHeadersWhenUnset(t *testing.T) {
	var sawAny bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Tenant-Id") != "" {
			sawAny = true
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":null}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	p, err := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	for _, serr := range p.Stream(context.Background(), CompletionRequest{
		Messages:  []Message{{Role: RoleUser, Content: []ContentBlock{{Type: BlockText, Text: "ping"}}}},
		MaxTokens: 8,
	}) {
		if serr != nil {
			t.Fatalf("stream error: %v", serr)
		}
	}
	if sawAny {
		t.Fatal("a custom header was sent even though none was configured")
	}
}
