package harness

import (
	"context"
	"iter"
	"testing"

	"antifox/engine/llm"
)

func TestQueryRecoversFromThinkingOnlyTurn(t *testing.T) {
	calls := 0
	callModel := func(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
		return func(yield func(llm.StreamEvent, error) bool) {
			calls++
			if calls == 1 {
				// Simulate a reasoning model terminating right after thinking with no text or tool_use.
				yield(llm.StreamEvent{Type: llm.SEThinkingDelta, Text: "let me analyze the situation carefully"}, nil)
				yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn", Usage: llm.Usage{OutputTokens: 120}}, nil)
				yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
				return
			}
			// On the nudged retry, the model produces its real summary.
			yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "recovered final plan"}, nil)
			yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn", Usage: llm.Usage{OutputTokens: 20}}, nil)
			yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
		}
	}

	var term *Terminal
	for ev, err := range Query(context.Background(), QueryInput{
		Messages: []llm.Message{llm.UserText("plan next step")},
	}, QueryDeps{CallModel: callModel}) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ev.Kind == KindResult {
			term = ev.Terminal
		}
	}

	if calls != 2 {
		t.Fatalf("model calls = %d, want 2 (initial thinking-only + 1 recovery nudge)", calls)
	}
	if term == nil || term.Reason != ReasonCompleted {
		t.Fatalf("terminal = %+v, want ReasonCompleted", term)
	}
	if term.Text != "recovered final plan" {
		t.Fatalf("terminal text = %q, want %q", term.Text, "recovered final plan")
	}
}

func TestQueryBoundsRepeatedEmptyTurns(t *testing.T) {
	calls := 0
	callModel := func(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
		return func(yield func(llm.StreamEvent, error) bool) {
			calls++
			yield(llm.StreamEvent{Type: llm.SEThinkingDelta, Text: "still thinking..."}, nil)
			yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn", Usage: llm.Usage{OutputTokens: 50}}, nil)
			yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
		}
	}

	var term *Terminal
	for ev, err := range Query(context.Background(), QueryInput{
		Messages: []llm.Message{llm.UserText("plan next step")},
	}, QueryDeps{CallModel: callModel}) {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ev.Kind == KindResult {
			term = ev.Terminal
		}
	}

	wantCalls := 1 + emptyResponseRecoveryLimit
	if calls != wantCalls {
		t.Fatalf("model calls = %d, want %d (bounded retries)", calls, wantCalls)
	}
	if term == nil || term.Reason != ReasonCompleted {
		t.Fatalf("terminal = %+v, want ReasonCompleted", term)
	}
}
