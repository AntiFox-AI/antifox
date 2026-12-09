package server

import (
	"context"
	"encoding/json"

	"antifox/agent"
	"antifox/db"
	actool "antifox/engine/tool"
)

// recon_ledger：覆盖度账本的读取工具。
//
// 为什么要有它（A 方案的核心）：把"某个根域跑到哪了"从模型上下文里挪到数据库里。
// 实测 126 亿 token 的那次收集，1548 个根域只覆盖了 6 个（0.4%），根因是覆盖进度
// 只活在上下文里，跑到后期被压缩丢失，模型不知道还剩什么，只能反复做局部重复劳动。
//
// 有了账本，每个决策单元开局只读摘要（~300 token）就知道：
//   - 全局进度（done/partial/pending/failed 各多少）
//   - 下一批该补哪（失败可重试 > partial 待补 > pending 未跑）
// 于是"下一轮做什么"从"靠记性猜"变成"看数据选"。
func (s *Server) reconLedgerTool() actool.CoreTool {
	return roTool("recon_ledger",
		"读取当前空间的【覆盖度账本】：每个根域每一层（passive/dns/brute/probe/js/dir/wayback/fofa/assets）跑到哪了、"+
			"哪些源失败待重试、产出多少。**决策前先读它**，据 todo 队列选下一批该补的根域，不要凭记忆挑目标。\n"+
			"账本由 recon_* 工具跑完自动写入，不需要你手动登记。",
		objSchema(map[string]any{
			"todo_limit": map[string]any{"type": "integer", "description": "待补队列返回条数（默认 10）"},
			"root":       strParam("只看某个根域的明细（可选；留空则返回全局摘要）"),
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			sid := agent.SpaceFromContext(ctx)
			if sid <= 0 {
				return actool.Errorf("research space required"), nil
			}
			var a struct {
				TodoLimit int    `json:"todo_limit"`
				Root      string `json:"root"`
			}
			_ = json.Unmarshal(in, &a)

			if a.Root != "" {
				rows, err := s.m.pg.CoverageOfRoot(sid, a.Root)
				if err != nil {
					return actool.Errorf("读取账本失败: " + err.Error()), nil
				}
				return jsonResult(map[string]any{"root": a.Root, "layers": rows})
			}

			counts, todo, err := s.m.pg.CoverageSummary(sid)
			if err != nil {
				return actool.Errorf("读取账本失败: " + err.Error()), nil
			}
			if a.TodoLimit > 0 && a.TodoLimit != 10 {
				if todo, err = s.m.pg.CoverageTodo(sid, a.TodoLimit); err != nil {
					return actool.Errorf("读取待办队列失败: " + err.Error()), nil
				}
			}
			out := map[string]any{
				"progress": counts,
				"todo":     todo,
			}
			if counts.Total == 0 {
				out["hint"] = "账本为空：先用 recon_scope 确定范围，把根域登记进账本（工具会自动登记），再按 todo 队列推进。"
			}
			return jsonResult(out)
		})
}

// seedCoverage 把一批根域登记为 pending（幂等）。由 recon_scope 与 recon_passive_subs 调用，
// 让"应覆盖的分母"从一开始就是可度量的——否则覆盖率永远算不出来。
func (s *Server) seedCoverage(ctx context.Context, roots []string, layer db.CoverageLayer) int {
	sid := agent.SpaceFromContext(ctx)
	if sid <= 0 || len(roots) == 0 {
		return 0
	}
	n, err := s.m.pg.SeedPendingCoverage(sid, roots, layer)
	if err != nil {
		return 0
	}
	return n
}