package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 某些 OpenAI 兼容网关把 tool_call 的 id 和 function.name 拆在两个 SSE 分片里发送
// （第 1 片只有 id，第 2 片才带 name），以及并行调用时按 index 交错发送 arguments。
// 这里端到端验证不会再出现 ToolName="" 或并行参数串台。
func TestOpenAIStreamSplitNameAndInterleavedParallelTools(t *testing.T) {
	sse := strings.Join([]string{
		// 分片 1: index=0 先给 id（name 为空）
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_0","type":"function","function":{"name":"","arguments":""}}]}}]}`,
		// 分片 2: index=1 先给 id+name 和前半段参数
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_1","type":"function","function":{"name":"Read","arguments":"{\"file_path\":"}}]}}]}`,
		// 分片 3: index=0 补上 name 和前半段参数
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"Bash","arguments":"{\"command\":"}}]}}]}`,
		// 分片 4: index=1 补完参数
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"\"a.txt\"}"}}]}}]}`,
		// 分片 5: index=0 补完参数
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"pwd\"}"}}]}}]}`,
		// 结束帧
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: [DONE]`,
		"",
	}, "\n\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sse))
	}))
	defer srv.Close()

	p, err := NewProvider(Config{Format: FormatOpenAI, BaseURL: srv.URL, APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}

	acc := NewAccumulator()
	for ev, serr := range p.Stream(context.Background(), CompletionRequest{
		Messages:  []Message{UserText("go")},
		MaxTokens: 64,
	}) {
		if serr != nil {
			t.Fatalf("stream error: %v", serr)
		}
		acc.Add(ev)
	}

	msg := acc.Message()
	uses := msg.ToolUses()
	if len(uses) != 2 {
		t.Fatalf("want 2 tool_use blocks, got %d: %+v", len(uses), uses)
	}
	if uses[0].ID != "call_0" || uses[0].Name != "Bash" || string(uses[0].Input) != `{"command":"pwd"}` {
		t.Fatalf("tool[0] corrupted: id=%q name=%q input=%s", uses[0].ID, uses[0].Name, uses[0].Input)
	}
	if uses[1].ID != "call_1" || uses[1].Name != "Read" || string(uses[1].Input) != `{"file_path":"a.txt"}` {
		t.Fatalf("tool[1] corrupted: id=%q name=%q input=%s", uses[1].ID, uses[1].Name, uses[1].Input)
	}
}
