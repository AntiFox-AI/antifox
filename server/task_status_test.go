package server

import (
	"testing"

	"antifox/agent"
)

// Ready 只反映**全局** LLM 是否配置；ReadyFor 才反映「这个任务有没有可用 LLM」。
//
// 这是本次修复的核心：绑定专属 LLM 配置的任务（tasks.llm_profile_id）走
// snapshotFor(t) → resolver 拿自己的 planner/worker，全局未配置时它们照样能跑。
// 若状态判定用 Ready()，这类任务明明在消耗 token，UI 却永远显示「已创建」。
func TestReadyForUsesPerTaskProviders(t *testing.T) {
	e := &Engine{}

	// 全局未配置 + 无专属配置 → 没有可用 LLM
	if e.ReadyFor(&Task{ID: "1"}) {
		t.Fatal("全局未配置且无专属配置时 ReadyFor 应为 false")
	}
	if e.Ready() {
		t.Fatal("全局未配置时 Ready 应为 false")
	}

	// 给任务 2 装一对专属 planner/worker，任务 3 不给
	p2, w2 := &agent.Planner{}, &agent.Worker{}
	e.SetAgentResolver(func(t *Task) (*agent.Planner, *agent.Worker) {
		if t.ID == "2" {
			return p2, w2
		}
		return nil, nil
	})

	if !e.ReadyFor(&Task{ID: "2"}) {
		t.Fatal("绑定了专属 LLM 配置的任务应 ReadyFor=true（即便全局未配置）")
	}
	if e.ReadyFor(&Task{ID: "3"}) {
		t.Fatal("未绑专属配置且全局未配置的任务应 ReadyFor=false")
	}
	// 关键：全局 Ready 仍然 false —— 证明两个判据确实不同，不能互相替代
	if e.Ready() {
		t.Fatal("全局 Ready 不应因为某任务有专属配置而变成 true")
	}
}

// 没有专属配置的任务回退到全局 pair：全局一旦可用，它就 ReadyFor=true。
func TestReadyForFallsBackToGlobal(t *testing.T) {
	e := &Engine{}
	e.UseLLM(&agent.Planner{}, &agent.Worker{})

	if !e.Ready() {
		t.Fatal("UseLLM 之后 Ready 应为 true")
	}
	if !e.ReadyFor(&Task{ID: "9"}) {
		t.Fatal("未绑专属配置的任务应回退到全局 pair")
	}
	// 绑了配置但 resolver 返回 nil（配置不可用）也要回退到全局，而不是判死
	e.SetAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return nil, nil })
	if !e.ReadyFor(&Task{ID: "9"}) {
		t.Fatal("resolver 返回 nil 时应回退到全局 pair")
	}
	if e.ReadyFor(nil) != e.Ready() {
		t.Fatal("ReadyFor(nil) 应与 Ready() 一致")
	}
}

// 状态派生必须走 ReadyFor，但「有可用 LLM + loop 存在」只说明**具备条件**，
// 不等于正在干活：真实执行以 in_flight（planner.Plan/worker.Execute 在途）或
// 已领取的意图为准。否则信息收集任务已经干完，空间仍会显示运行中。
func TestDeriveTaskStatusUsesReadyFor(t *testing.T) {
	e := &Engine{}
	p, w := &agent.Planner{}, &agent.Worker{}
	e.SetAgentResolver(func(t *Task) (*agent.Planner, *agent.Worker) {
		if t.ID == "15" {
			return p, w
		}
		return nil, nil
	})
	e.started.Store("15", true) // 模拟 engine.Run 已为该任务建 loop

	s := &Server{engine: e}
	task := &Task{ID: "15", Status: "created"}
	// 有 loop、有 LLM，但没有任何执行在途 → 不能声称运行中
	if got := s.deriveTaskStatus(task); got != "created" {
		t.Fatalf("deriveTaskStatus = %q, want created（有 loop 但没有实际执行）", got)
	}
	// 真有一轮规划/执行在途 → running
	e.incInflight("15")
	if got := s.deriveTaskStatus(task); got != "running" {
		t.Fatalf("deriveTaskStatus = %q, want running（存在在途执行）", got)
	}
	e.decInflight("15")
	if got := s.deriveTaskStatus(task); got != "created" {
		t.Fatalf("在途执行结束后 deriveTaskStatus = %q, want created", got)
	}

	// 终态优先级最高：已 done 的任务即便 loop 还在也不能显示 running
	done := &Task{ID: "15", Status: "done"}
	if got := s.deriveTaskStatus(done); got != "done" {
		t.Fatalf("终态任务 status = %q, want done", got)
	}

	// 暂停优先于 running
	paused := &Task{ID: "15", Status: "created", Paused: true}
	if got := s.deriveTaskStatus(paused); got != "paused" {
		t.Fatalf("暂停任务 status = %q, want paused", got)
	}

	// 没有专属配置、全局也没有 → created（而不是 running）
	other := &Task{ID: "99", Status: "created"}
	e.started.Store("99", true)
	if got := s.deriveTaskStatus(other); got != "created" {
		t.Fatalf("无可用 LLM 的任务 status = %q, want created", got)
	}
}
