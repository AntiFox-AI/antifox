package db

import (
	"encoding/json"
	"testing"
)

func TestResearchValidation(t *testing.T) {
	for _, r := range []ResearchRecord{{Kind: "bad", Title: "a"}, {Kind: "fact", Title: "process record"}, {Kind: "clue", Title: ""}, {Kind: "clue", Title: "a", Epistemic: "guessed"}, {Kind: "clue", Title: "a", Context: json.RawMessage(`{`)}} {
		if validateRecord(&r) == nil {
			t.Fatalf("invalid record accepted: %+v", r)
		}
	}
	r := ResearchRecord{Kind: "chain", Title: "partial chain"}
	if e := validateRecord(&r); e != nil {
		t.Fatal(e)
	}
	if r.Epistemic != "hypothesis" || r.Status != "open" || string(r.Attempts) != "[]" {
		t.Fatal("defaults")
	}
	if l, o := normalizePage(-1, -2); l != 50 || o != 0 {
		t.Fatalf("page %d %d", l, o)
	}
}
