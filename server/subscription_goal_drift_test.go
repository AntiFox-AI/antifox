package server

import (
	"os"
	"strings"
	"testing"
)

// 订阅的默认任务目标在前端（新建订阅预填）和后端（API 建/未配 goal）各存一份。
// 两处一旦漂移，同一功能在界面上和接口上会让模型收到完全不同的"测什么/禁止什么"。
// 这里直接比对 UI 源码里的同一句文案：缺失则跳过（打包环境没有 web 源码时）。
func TestSubscriptionDefaultGoalMatchesUI(t *testing.T) {
	const uiPath = "../web/src/app/(main)/function/subscriptions/page.tsx"
	raw, err := os.ReadFile(uiPath)
	if err != nil {
		t.Skipf("UI 源码不在当前工作区（%v），跳过漂移检查", err)
	}
	if !strings.Contains(string(raw), defaultSubscriptionGoal) {
		t.Fatalf("订阅默认 goal 与界面预填不一致：\n后端 = %q\n请同步修改 %s 的 blankDraft.task_params.goal", defaultSubscriptionGoal, uiPath)
	}
	// 默认目标必须带资产占位符，否则每条订阅任务的目标都会退化成同一句废话。
	if !strings.Contains(defaultSubscriptionGoal, "{{asset}}") {
		t.Fatalf("默认 goal 缺少 {{asset}} 占位符: %q", defaultSubscriptionGoal)
	}
}
