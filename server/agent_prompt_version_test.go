package server

import (
	"strings"
	"testing"

	"antifox/agent"
)

// 提示词版本：origin 区分 seed/user，回滚能把 current 指回历史版本。
// reseed 只允许覆盖 seed 版本，用户改过的必须留着 —— 这条保证靠 origin 实现。
func TestAgentPromptOriginAndRestore(t *testing.T) {
	env := newSubscriptionTestEnv(t)
	pg := env.m.pg
	a, err := pg.GetAgentByKey("worker")
	if err != nil || a == nil {
		t.Skipf("worker agent 不存在: %v", err)
	}
	before, _ := pg.CurrentPrompt(a.ID)

	// 代码播种：origin=seed
	seedText := agent.BuiltinPromptSeeds()["worker"]
	if _, err := pg.SavePrompt(a.ID, seedText, "测试播种", "system"); err != nil {
		t.Fatal(err)
	}
	if origin, _ := pg.CurrentPromptOrigin(a.ID); origin != "seed" {
		t.Fatalf("system 写入的 origin = %q, want seed", origin)
	}

	// 用户手改：origin=user，且 reseed 不得覆盖
	userText := seedText + "\n\n【测试】用户自定义段落"
	if _, err := pg.SavePrompt(a.ID, userText, "用户改", "ui"); err != nil {
		t.Fatal(err)
	}
	if origin, _ := pg.CurrentPromptOrigin(a.ID); origin != "user" {
		t.Fatalf("ui 写入的 origin = %q, want user", origin)
	}
	env.s.reseedAgentPrompt("worker", "prompt_test_reseed_guard_"+strings.Repeat("x", 3), "测试覆盖")
	cur, _ := pg.CurrentPrompt(a.ID)
	if !strings.Contains(cur, "【测试】用户自定义段落") {
		t.Fatalf("reseed 覆盖了用户修改: %q", cur[:min(len(cur), 80)])
	}

	// 回滚到 seed 版本
	vers, err := pg.ListPromptVersions(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	var seedVer int
	for _, v := range vers {
		if v.Origin == "seed" {
			seedVer = v.Version
			break
		}
	}
	if seedVer == 0 {
		t.Fatal("没找到 seed 版本")
	}
	if err := pg.RestorePromptVersion(a.ID, seedVer); err != nil {
		t.Fatal(err)
	}
	restored, _ := pg.CurrentPrompt(a.ID)
	if restored != seedText {
		t.Fatalf("回滚后内容不一致")
	}
	if origin, _ := pg.CurrentPromptOrigin(a.ID); origin != "seed" {
		t.Fatalf("回滚后 origin = %q", origin)
	}

	// 恢复现场
	_ = pg.RestorePromptVersion(a.ID, vers[len(vers)-1].Version)
	if before != "" {
		_, _ = pg.SavePrompt(a.ID, before, "测试收尾：还原", "ui")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
