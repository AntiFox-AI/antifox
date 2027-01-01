package compaction

import (
	"fmt"
	"testing"

	"antifox/engine/llm"
)

func TestMicroCompactClearsAntiFoxReadTools(t *testing.T) {
	c := New(Config{ContextWindow: 80000, MaxOutputTokens: 8000}, nil)

	// Build 7 compactable read-tool turns + 1 non-compactable mutation tool turn.
	// With microKeepRecent == 5, the oldest 2 compactable results must be cleared,
	// the newest 5 preserved, and the non-compactable tool result untouched.
	tools := []string{
		"graph_overview",
		"get_worker_trace",
		"report_finding", // non-compactable mutation tool — must stay intact
		"traffic_get",
		"list_facts",
		"list_assets",
		"node_detail",
		"search_knowledge",
	}

	var msgs []llm.Message
	for i, name := range tools {
		id := fmt.Sprintf("tu_%d", i)
		msgs = append(msgs,
			llm.Message{
				Role: llm.RoleAssistant,
				Content: []llm.ContentBlock{{
					Type:  llm.BlockToolUse,
					ID:    id,
					Name:  name,
					Input: []byte(`{}`),
				}},
			},
			llm.Message{
				Role: llm.RoleUser,
				Content: []llm.ContentBlock{{
					Type:      llm.BlockToolResult,
					ToolUseID: id,
					Content:   []llm.ContentBlock{{Type: llm.BlockText, Text: fmt.Sprintf("body_%d_%s", i, name)}},
				}},
			},
		)
	}

	out, changed := c.microCompact(msgs)
	if !changed {
		t.Fatal("expected microCompact to report changed=true")
	}

	resultText := func(id string) string {
		for _, m := range out {
			for _, b := range m.Content {
				if b.Type == llm.BlockToolResult && b.ToolUseID == id && len(b.Content) > 0 {
					return b.Content[0].Text
				}
			}
		}
		return ""
	}

	// Oldest 2 compactable results (tu_0 graph_overview, tu_1 get_worker_trace) cleared.
	for _, clearedID := range []string{"tu_0", "tu_1"} {
		if got := resultText(clearedID); got != microClearedMessage {
			t.Errorf("%s: got %q, want %q", clearedID, got, microClearedMessage)
		}
	}
	// Non-compactable tool (tu_2 report_finding) preserved.
	if got := resultText("tu_2"); got != "body_2_report_finding" {
		t.Errorf("tu_2 (non-compactable): got %q, want original body", got)
	}
	// Newest 5 compactable results (tu_3..tu_7) preserved.
	for i := 3; i <= 7; i++ {
		id := fmt.Sprintf("tu_%d", i)
		want := fmt.Sprintf("body_%d_%s", i, tools[i])
		if got := resultText(id); got != want {
			t.Errorf("%s: got %q, want %q", id, got, want)
		}
	}
}
