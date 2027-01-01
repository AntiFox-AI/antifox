package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// TestAnthropicStreamRetriesEmptyCompletion verifies that an Anthropic SSE
// response ending with end_turn and zero content blocks is retried transparently
// without duplicating metadata events downstream.
func TestAnthropicStreamRetriesEmptyCompletion(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = w.Write([]byte(`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n"))
			_, _ = w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":0}}` + "\n\n"))
			_, _ = w.Write([]byte(`data: {"type":"message_stop"}` + "\n\n"))
			return
		}
		_, _ = w.Write([]byte(`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hello"}}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"type":"message_stop"}` + "\n\n"))
	}))
	defer srv.Close()

	p, err := NewProvider(Config{Format: FormatAnthropic, BaseURL: srv.URL, APIKey: "test-key", Model: "test-model"})
	if err != nil {
		t.Fatal(err)
	}

	var gotText string
	var msgStarts int
	for ev, serr := range p.Stream(context.Background(), CompletionRequest{
		Messages:  []Message{{Role: RoleUser, Content: []ContentBlock{{Type: BlockText, Text: "ping"}}}},
		MaxTokens: 16,
	}) {
		if serr != nil {
			t.Fatalf("unexpected stream error: %v", serr)
		}
		if ev.Type == SEMessageStart {
			msgStarts++
		}
		if ev.Type == SETextDelta {
			gotText += ev.Text
		}
	}

	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if gotText != "hello" {
		t.Fatalf("text = %q, want %q", gotText, "hello")
	}
	if msgStarts != 1 {
		t.Fatalf("SEMessageStart count = %d, want 1 (first empty attempt metadata must not leak)", msgStarts)
	}
}
