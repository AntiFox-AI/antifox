package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"antifox/engine/memory"
)

func TestResearchDirMemoryIsolation(t *testing.T) {
	base := t.TempDir()
	legacy := memory.NewStore(filepath.Join(base, "memory"))
	if err := legacy.Save(memory.Memory{Name: "historical", Content: "legacy only"}); err != nil {
		t.Fatal(err)
	}
	one := ResearchDir(base, 1)
	two := ResearchDir(base, 2)
	if one != filepath.Join(base, "spaces", "1") || two != filepath.Join(base, "spaces", "2") {
		t.Fatalf("space paths: %s %s", one, two)
	}
	scopedOne := memory.NewStore(filepath.Join(one, "memory"))
	scopedTwo := memory.NewStore(filepath.Join(two, "memory"))
	if rows, err := scopedOne.Scan(); err != nil || len(rows) != 0 {
		t.Fatalf("legacy memories auto-loaded: %v %v", rows, err)
	}
	if err := scopedOne.Save(memory.Memory{Name: "space-one", Content: "only one"}); err != nil {
		t.Fatal(err)
	}
	if rows, err := scopedTwo.Scan(); err != nil || len(rows) != 0 {
		t.Fatalf("space one memory visible in two: %v %v", rows, err)
	}
}

func TestAgentResearchDirCreationErrors(t *testing.T) {
	spaceProxy.RLock()
	old := spaceProxy.resolve
	spaceProxy.RUnlock()
	SetSpaceProxyResolver(nil)
	defer SetSpaceProxyResolver(old)
	base := filepath.Join(t.TempDir(), "file-not-directory")
	if err := os.WriteFile(base, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := WithSpace(context.Background(), 2)
	worker := NewWorker(nil, "", base, nil, 0, 0)
	if _, _, err := worker.Execute(ctx, "worker", 1, nil, nil, nil, nil, nil, nil); err == nil {
		t.Fatal("worker ignored mkdir error")
	}
	planner := NewPlanner(nil, "", base, nil, 0, 0)
	if _, _, err := planner.Plan(ctx, 1, nil, nil, "", nil, nil); err == nil {
		t.Fatal("planner ignored mkdir error")
	}
	main := NewMainAgent(nil, "", base, nil, 0, 0)
	if _, err := main.Chat(ctx, 1, nil, nil, "", "", nil, nil); err == nil {
		t.Fatal("main agent ignored mkdir error")
	}
	chat := NewChatAgent(nil, "", base, nil, 0)
	if _, err := chat.Chat(ctx, "chat", "session", "", 0, 0, false, nil); err == nil {
		t.Fatal("chat agent ignored mkdir error")
	}
}
