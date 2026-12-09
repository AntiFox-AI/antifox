package agent

import (
	"strings"
	"testing"

	"antifox/engine/harness"
)

// 平台以数据库里的提示词为准：段 [A]（可编辑正文）一旦播种就不再随代码更新。
// 所以 XSS 规则必须住在代码固定段里——写进 [A] 等于只对新装环境生效。
//
// 契约已变更：XSS 基线扫描从大模型工具链剥离，改由平台的 XScan 模块（看板）工具驱动执行。
// 因此这里的断言从"模型必须知道怎么扫"反过来变成"模型必须知道不要扫、只消费结果"。
// 这两条测试守的是新契约不会因为提示词改动而静默回退。
func TestWorkerSystemForbidsScanningAndRequiresVerification(t *testing.T) {
	got := workerSystem("127.0.0.1:8788", "/data/spaces/3")

	for _, want := range []string{
		"不再由你调用",       // 明确：扫描不是你的活
		"独立的 XScan 模块", // 由谁执行
		"xss_verify()", // 你仍然要验证候选
		"未验证的候选不会进漏洞列表和报告",
		"自动登记为漏洞",
		"存储型", // 扫描器覆盖不到的面
		"DOM 型",
		"report_finding", // 手测发现的漏洞仍要自己上报
		"xss_scanned_at", // 进度读资产字段，不要猜
		"reviewed_at",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("worker system prompt 缺少新 XSS 契约要求 %q", want)
		}
	}
	// 反向断言：不能再教模型去调扫描工具。
	if strings.Contains(got, "xscan_xss(space=") {
		t.Fatal("worker prompt 仍在教模型调用 xscan_xss(space=...)，扫描已剥离给 XScan 模块")
	}
}

// 规划者需要的是**消费扫描结果的口径**（扫过≠测过、有候选先派验证、够不到的面派手测），
// 而不是"派意图去扫"。
func TestPlannerSystemConsumesScanResultsInsteadOfScanning(t *testing.T) {
	got := plannerSystem("拿到 3 个 flag", "/data/spaces/3")

	for _, want := range []string{
		"不再由智能体调用",
		"XScan 模块",
		"扫过不等于测过",
		"xss_scanned_at",
		"reviewed_at",
		"xss_verify()",
		"未验证的候选不会进漏洞列表和报告",
		"手测",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("planner system prompt 缺少新 XSS 契约要求 %q", want)
		}
	}
	if strings.Contains(got, "派一条意图让 worker 调 xscan_xss") {
		t.Fatal("planner prompt 仍在教模型派扫描意图，扫描已剥离给 XScan 模块")
	}
}

// 固定段必须真的拼进最终 prompt，而不是只在常量里躺着。
//
// 断言用 Contains 而不是 HasSuffix：后面还会有别的固定段接在它后面
// （比如强制批量调用的 workerBatchBlock），"必须是结尾"会把正常追加判成失败。
func TestXSSBlocksAreAppendedNotOrphaned(t *testing.T) {
	if !strings.Contains(workerSystem("", "/w"), workerXSSBlock) {
		t.Fatal("workerXSSBlock 没有被拼进 worker system prompt")
	}
	if !strings.Contains(plannerSystem("g", "/w"), plannerXSSBlock) {
		t.Fatal("plannerXSSBlock 没有被拼进 planner system prompt")
	}
}

// 单轮批量工具调用是省 token 的最大杠杆（实测同类任务 8,788 次调用、7.1 万 token/次，
// 每轮却只调 1.13 个工具）。规则必须住在代码固定段里，否则老部署的库提示词不含它，
// 批量规则必须真被拼进去，但 workerSystem 后来还会追加 R1/R2/R4 固定段，故不能要求它是绝对末尾。
func TestWorkerSystemRequiresBatchToolCalls(t *testing.T) {
	got := workerSystem("", "/w")
	for _, want := range []string{
		"单轮批量调用工具",
		"同一个回合里一次性发出多个工具调用",
		"只有存在真实依赖时才分跨回合",
		"3~6 条",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("worker system prompt 缺少批量调用要求 %q", want)
		}
	}
	// 必须真的拼进去，而不是只在常量里躺着
	if !strings.Contains(workerSystem("", "/w"), workerBatchBlock) {
		t.Fatal("workerBatchBlock 没有被拼进 worker system prompt")
	}
}

// 多站点清单型目标必须拆子目标逐项 prove，否则单个死站点会让整任务永远收不了口
// （实测空间 5 任务 #7：19 个漏洞、132 个意图、6.24 亿 token，goal 仍 0/1）。
func TestPlannerSystemHasMultiSiteGoalGuidance(t *testing.T) {
	got := plannerSystem("payment.a.com、reco.a.com 测试", "/w")
	for _, want := range []string{
		"多站点清单型目标",
		"按站点（或按批次）的子目标",
		"逐项 prove",
		"不要让一个死站点阻塞整个任务",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("planner system prompt 缺少多站点收口要求 %q", want)
		}
	}
	if !strings.Contains(got, plannerGoalBlock) {
		t.Fatal("plannerGoalBlock 没有被拼进 planner system prompt")
	}
}

func TestWorkerSystemIncludesCrossIntentMemoryRules(t *testing.T) {
	got := workerSystem("", "/w")
	for _, want := range []string{"record_attempt", "host + technique", "list_primitives", "primitive_type", "每个新意图都标 phase", "consolidate（收口）"} {
		if !strings.Contains(got, want) {
			t.Fatalf("worker system 缺少跨意图记忆规则 %q", want)
		}
	}
	if !strings.Contains(got, workerKnowledgeBlock) {
		t.Fatal("workerKnowledgeBlock 未拼入最终 system")
	}
}

func TestPlannerSystemIncludesFailureAndPhaseRules(t *testing.T) {
	got := plannerSystem("goal", "/w")
	for _, want := range []string{"recent_failures", "primitives", "attempts_by_outcome", "observed_facts", "inferred_facts", "confidence 分栏", "phase=recon/attack/verify/bypass/consolidate", "不要重派同一条失败路线"} {
		if !strings.Contains(got, want) {
			t.Fatalf("planner system 缺少调度规则 %q", want)
		}
	}
	if !strings.Contains(got, plannerGoalBlock) {
		t.Fatal("plannerGoalBlock 未拼入最终 system")
	}
}

func TestWorkerWrapupIncludesR6Check(t *testing.T) {
	if !strings.Contains(effectiveWrapup("worker"), "收尾自检") ||
		!strings.Contains(effectiveWrapup("worker"), "record_attempt") {
		t.Fatal("worker 收尾提示缺少固定自检清单")
	}
	if strings.Contains(effectiveWrapup("planner"), "收尾自检") {
		t.Fatal("R6 worker 自检不应污染 planner 收尾提示")
	}
}

func TestR1R2R4WorkerPromptIsCodeFixed(t *testing.T) {
	got := workerSystem("", "/w")
	for _, want := range []string{"record_attempt", "host + technique", "list_primitives", "primitive_type", "每个新意图都标 phase", "consolidate（收口）"} {
		if !strings.Contains(got, want) {
			t.Fatalf("worker 固定段缺少 %q", want)
		}
	}
	if !strings.Contains(got, workerKnowledgeBlock) {
		t.Fatal("workerKnowledgeBlock 没有拼入 system")
	}
}

func TestR1R2R4PlannerPromptIsCodeFixed(t *testing.T) {
	got := plannerSystem("goal", "/w")
	for _, want := range []string{"recent_failures", "primitives", "phase=recon/attack/verify/bypass/consolidate", "不要重派同一条失败路线"} {
		if !strings.Contains(got, want) {
			t.Fatalf("planner 固定段缺少 %q", want)
		}
	}
}

func TestWorkerWrapupHasR6Checklist(t *testing.T) {
	got := effectiveWrapup("worker")
	for _, want := range []string{"收尾自检", "record_attempt", "primitive_type", "不要开新批次/新扫描"} {
		if !strings.Contains(got, want) {
			t.Fatalf("worker 收尾段缺少 %q", want)
		}
	}
}

// R6 必须覆盖"任务超时"这条最容易烂尾的路径：它走 PromptByReason，
// 不经过 effectiveWrapup，早前实现漏掉了自检清单。
func TestWorkerTaskTimeoutSettlementCarriesR6Check(t *testing.T) {
	st := wrapupSettlementForTask("worker", nil, true)
	if st.PromptByReason == nil {
		t.Fatal("clamped 的 worker 收尾应带 PromptByReason")
	}
	tt, ok := st.PromptByReason[harness.ReasonTimeout]
	if !ok {
		t.Fatal("缺少 ReasonTimeout 收尾词")
	}
	if !strings.Contains(tt, "收尾自检") {
		t.Fatalf("任务超时收尾词缺少 R6 自检：%q", tt)
	}
	// planner 不应该被塞 worker 的自检清单。
	pst := wrapupSettlementForTask("planner", nil, true)
	if p, ok := pst.PromptByReason[harness.ReasonTimeout]; ok && strings.Contains(p, "收尾自检") {
		t.Fatal("R6 worker 自检不应污染 planner 任务超时收尾词")
	}
}

// DB 里配置的收尾词不能把 R6 自检"覆盖掉"。
func TestR6CheckSurvivesDBWrapupOverride(t *testing.T) {
	prevO, prevT := WrapupOverride, WrapupTaskTimeoutOverride
	t.Cleanup(func() { WrapupOverride, WrapupTaskTimeoutOverride = prevO, prevT })

	WrapupOverride = func(k string) (string, bool) {
		if k == "worker" {
			return "自定义收尾：只写结论", true
		}
		return "", false
	}
	WrapupTaskTimeoutOverride = func(k string) (string, bool) {
		if k == "worker" {
			return "自定义任务超时收尾", true
		}
		return "", false
	}

	if got := effectiveWrapup("worker"); !strings.Contains(got, "自定义收尾") || !strings.Contains(got, "收尾自检") {
		t.Fatalf("per-run 收尾被 DB 覆盖后仍须保留自检，got %q", got)
	}
	if got := effectiveTaskTimeoutWrapup("worker"); !strings.Contains(got, "自定义任务超时收尾") || !strings.Contains(got, "收尾自检") {
		t.Fatalf("任务超时收尾被 DB 覆盖后仍须保留自检，got %q", got)
	}
}
