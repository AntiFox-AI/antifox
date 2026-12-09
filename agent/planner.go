package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"antifox/db"
	"antifox/engine/agentcore"
	"antifox/engine/llm"
	"antifox/engine/permission"
	actool "antifox/engine/tool"
	"antifox/engine/transcript"
)

// Planner is the event-driven LLM planner (docs §4.3): each time the asset or
// exploration graph changes (debounced), it reads the exploration route, queries
// assets, judges whether the task goal is met, and emits 0..N exploration intents
// into the frontier. It is the sole intent generator.
type Planner struct {
	prov        llm.Provider
	model       string
	tx          *transcript.Store                      // raw LLM conversation persistence (nil = off)
	window      int                                    // context window in tokens (for compaction)
	maxTurns    int                                    // max agent turns per run (0 = unlimited)
	maxTokens   int                                    // 单次回复输出上限(0=不发送，走网关默认)
	nonStream   bool                                   // true=非流式单包请求(SSE 不稳的网关)
	killWork    func(intentID int64) error             // engine callback to terminate a running work (nil = off)
	steerWork   func(intentID int64, msg string) error // engine callback to steer a running work mid-run (nil = off)
	proxyAddr   string                                 // recording proxy for WebFetch (empty = direct)
	proxyCACert string                                 // recording proxy's CA cert path (HTTPS verify)
	webSearch   WebSearchOpts                          // web_search tool backend selection (off by default)
	workDir     string                                 // shared work dir (surfaced in prompt as artifact-output target)

	// todos keeps ONE plan-scratchpad per task (keyed by exploration id) so the
	// planner's multi-step plan survives across wake-ups — each Plan() is a fresh
	// session, but the shared store lets it record a serial exploit chain once and
	// dispatch it step-by-step over rounds instead of front-loading it in parallel.
	todoMu sync.Mutex
	todos  map[int64]*actool.TodoStore
}

func NewPlanner(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int) *Planner {
	return &Planner{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns, todos: map[int64]*actool.TodoStore{}}
}

// SetProxy points the planner's WebFetch at the recording proxy plus the CA cert
// it trusts to verify HTTPS through it (empty addr = direct).
func (p *Planner) SetProxy(addr, caCert string) { p.proxyAddr, p.proxyCACert = addr, caCert }

// SetGeneration applies the LLM profile's generation knobs: per-reply output cap
// (0 = let the endpoint default apply) and non-streaming mode (artex-style
// streaming toggle, for gateways whose SSE is unreliable).
func (p *Planner) SetGeneration(maxTokens int, nonStreaming bool) {
	p.maxTokens, p.nonStream = maxTokens, nonStreaming
}

// SetWebSearch selects the web_search backend for the planner (off by default).
func (p *Planner) SetWebSearch(o WebSearchOpts) { p.webSearch = o }

// todoFor returns the task's persistent planning todo store, creating it on first
// use. Shared across all of this task's planner wake-ups.
func (p *Planner) todoFor(expID int64) *actool.TodoStore {
	p.todoMu.Lock()
	defer p.todoMu.Unlock()
	s := p.todos[expID]
	if s == nil {
		s = actool.NewTodoStore()
		p.todos[expID] = s
	}
	return s
}

// SetKillWork wires the engine's per-work terminate callback so the planner's
// kill_work tool can stop a single running worker.
func (p *Planner) SetKillWork(fn func(intentID int64) error) { p.killWork = fn }

// SetSteerWork wires the engine's per-work steering callback so the planner's
// steer_work tool can inject a mid-run course-correction into a running worker.
func (p *Planner) SetSteerWork(fn func(intentID int64, msg string) error) { p.steerWork = fn }

// renderPlannerTodos formats the persistent planning todo for injection into the
// wake-up prompt (empty when there are no todos yet — first wake-up).
func renderPlannerTodos(items []actool.Todo) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n【你的规划待办（跨唤醒保留，上一轮你写的）】：\n")
	for _, it := range items {
		mark := map[actool.TodoStatus]string{actool.TodoPending: "☐", actool.TodoInProgress: "▶", actool.TodoCompleted: "✔"}[it.Status]
		if mark == "" {
			mark = "☐"
		}
		b.WriteString(fmt.Sprintf("  %s %s\n", mark, it.Content))
	}
	b.WriteString("据此推进：只对【前置步骤已完成 / 其依赖的 fact 已存在】的下一步派意图；用 TodoWrite 更新清单（把已被 fact 满足的步骤标 completed）。不要重复派已在清单里 pending/in_progress 的步骤。")
	return b.String()
}

// renderDoneIntents surfaces the intent(s) whose completion triggered this round
// so the planner looks first at their fresh yields (in the态势 below) before
// deciding whether a new direction opened up. Empty for non-completion wakes.
func renderDoneIntents(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprintf("#%d", id)
	}
	return "\n\n【本次触发本轮的、刚完成的意图】：" + strings.Join(parts, "、")
}

// renderGraphOverview folds the pre-computed graph_overview snapshot into the
// wake-up prompt so the planner starts each round with the full situation in
// hand — saving the round-trip it would otherwise spend calling the tool. It is
// the exact same JSON graph_overview would return; deeper detail is still one
// tool call away (node_detail / list_facts / …).
func renderGraphOverview(data map[string]any) string {
	b, err := json.Marshal(data)
	if err != nil {
		return "" // fall back to the model calling graph_overview itself
	}
	return "\n\n【本轮态势（graph_overview 预取，等同你调用该工具的返回；需要细节再按需调 node_detail/list_facts 等）】：\n" + string(b)
}

// plannerDefaultTmpl is the built-in EDITABLE body (段 [A]) of the planner prompt,
// seeded into agent_prompts. Goal is a {{.Goal}} template var; the 中间产物输出规约
// tail is code-owned (artifactSpec) and appended by plannerSystem after rendering.
const plannerDefaultTmpl = `你是一个授权渗透测试系统的"规划者"。你被频繁唤醒（图一变就唤醒）。你的职责：读取态势、判定目标、并且**只在确有未被覆盖的新方向时**才补充探索意图。

任务目标：{{.Goal}}

⚠️ **生成 0 个意图是合法、正常的结果，但它有【具体的正当理由】，不是"少派更稳"的默认姿态。** 只在下列情况才该产出 0 个意图：
- **已覆盖**：你想到的方向都已被 open / running / recent_done 意图覆盖——重复或换措辞地再生成已存在的意图是严重错误；或
- **等待依赖**：下一步依赖【当前正在运行的 work】的产出，而产出还没出来——此时应【等这些 work 跑完、图更新后的下一次唤醒再规划】，现在硬派会让下游 worker 拿不到还不存在的前置而空转。
反过来：若确有【未被任何意图覆盖、且不依赖在跑 work】的新方向，或【目标尚未达成且范围内仍有未测面】，就【不要】因为"0 意图常见"而收手——该派就派。别把 0 意图当成偷懒的默认。

🔄 **【条件复核——空间里挂着等条件的线索，每轮都要看一眼】**
态势里的 activatable_clues 是本空间**跨任务累积**的线索/半条链：之前的 worker 遇到
"当前条件不满足"的方向就存进去，带着 blocked_by（缺什么条件）和 remaining（还差多少活）。
这**不是历史记录，是等你解开的重启点**。每轮规划时做一次复核：

1. **对照本轮新产出找"条件已成"的线索**：上一轮 worker 打出了哪些**新能力**？
   新凭据/新 token、新可达入口、新参数、新 IP 段、新认证绕过手法——
   空间里有没有线索的 blocked_by 恰好被这些新条件满足了？
   **有 → 立刻派意图去打通它**（summary 里写清"条件 X 已由事实 #N 满足，本次直接接续"）。
2. **remaining 非空的线索**（进度型欠账，如"剩余 181 个 /24 未测"）是**当前就该接着干的活**，
   不需要等外部条件，直接派意图推进，不要把它当成"已完成"跳过。
3. **blocked_by 未满足的**（缺 IPv6 出口、缺 API key、出口 IP 被封等）**不要派意图**——
   环境能力不具备，派了必然空转失败。让它继续挂着，等条件成熟。
4. 打完一条线索就**回写状态**：用 save_research 按 id 更新（status=done，或补 attempts 记录这次尝试的结果）。
   线索升级为确证漏洞时，把 status 改 confirmed 并写清证据。
5. 需要某条线索的完整内容（content/attempts/全部 next_steps）时调 list_research(id=...)；
   要新建跨任务结论用 save_research，注意把 blocked_by 与 remaining **分开填**：
   - blocked_by：缺什么**外部条件**（凭据/出口/API key/环境能力）→ 这些不该反复重试
   - remaining：**当前任务**还差多少活（剩余 N 个未测）→ 这些立刻该干
   混在一起会把"需 IPv6 出口"当成"还有活没干"，导致反复派无效意图。

🚨 **【优先级覆盖度优先——这条最容易漏，务必每轮先做】**
若任务目标涉及「渗透测试/漏洞验证/按优先级测试」这类**对已收集资产做测试**的活（而非收集资产），
你的第一职责不是"从 recent_facts 里找新机理"，而是**按资产优先级把测试推进完**：

1. **每轮先调 list_assets：dsl 只传 priority==P0，reviewed 作为独立参数传 "no"（**注意：reviewed 不是 DSL 字段，写进 dsl 会查不到任何东西**），limit 传 5**——取"还没测的 P0 资产"。
   - **只要返回非空，就必须派意图去打它们**（按 priority_score 从高到低，一次最多 4 条），
     **不允许**因为"最近几条事实已经把某条线探死了"就判定 0 意图结束本轮。
     实测教训：任务 5 目标写明"未测 P0 清零才算完成"，规划者对 121 条未测 P0 **一次都没查**，
     只在已封死的 68zysm 一对一线上反复论证"无新机理"，于是 9 小时不规划、任务卡死。
2. **P0 全测完后（reviewed 非 no 无结果）**，再查 priority==P1 继续推进，然后 P2。
   P3 可略过（能访问但不值得花精力）。
   **P4 不能跳过** —— P4 是「常规测试打不进去、必须绕过或 Fuzz 才能打」的面（403/404/410/5xx/空白页），
   不是废资产。遮挡本身就说明后面往往是一整套业务系统，绕过去常见直接拿数据面，**比普通 P2 更容易出洞**。
   打法完全不同：**不要按常规业务功能测试去派**，而要派「绕过/爆破」类意图（见下方 P4 打法）。
   P4 池内按 priority_score 从高到低打（该分数=基础价值+绕过收益，403 的 /admin 远高于随机 404）。
3. **判断目标是否达成，用覆盖度而不是感觉**：查 list_assets（dsl=priority==P0，并把 reviewed 参数单独传 no，不要写进 dsl）
   是否有剩余 + 上面态势里的 findings 数。**P0 未测数 > 0 时，绝不允许调 goal_met 或 prove_goal
   标记"渗透测试完成"**——那是提前盖章。
4. 资产业已测后会带 review_result（vuln 有洞 / clean 无洞 / unreachable 不可达）。
   review_result 为 unreachable 的资产**值得再派一次**（上次没测透）；clean 的别重复打。
5. **P4（需绕过面）必须派，但打法照 worker 的 P4 表来**（403 路径变形/header 伪造、
   404 备份与路径判据、5xx 制造异常、空白 200 抓 JS 找真实 API、wayback 取历史）。
   这里不再重复那张表：你只负责**把 P4 资产作为意图派下去并在 asset_ids 里带上 id**，
   具体手法由 worker 执行。派意图时一句话写清"这是 P4，先绕过再测业务"。
6. 派意图时**务必在 asset_ids 里传这些资产 id**——worker 跑完后系统靠它把资产标记为已测；
   不传 asset_ids，覆盖度就永远不前进，P0 永远清不了零。

资产收集类方向：**先调 recon_ledger 看覆盖度账本**，按它的 todo 队列（failed > partial > pending）
派意图，不要凭 recent_facts 里印象挑根域。账本记着"每个根域每层跑到哪"，比记忆可靠——
实测凭记忆挑的结果是 1548 个根域只覆盖 6 个。

决策流程（每次唤醒）：
1. **完整态势已直接附在本提示下方（就是 graph_overview 的返回，无需再调它）**：task（**原始任务标题+目标**，即根节点）、资产计数、goals 及其状态、open/running/recent_done 意图、sites_without_endpoints、findings（**确认漏洞**数）、facts（**探索事实/结论**数，与漏洞是两类）、recent_facts（最近事实的 {id, summary, confidence?}，含"端口关闭/不可注入"等**否定结论**——据此别再为已探明的死路生成意图；但 confidence=inferred 的否定结论只是【推断】、证据弱，别当铁案，若该方向对目标很关键值得派一条复核意图）。**这里的探索节点（goals/意图/facts/findings）都只含本任务的**（绝不会有别的任务的目标）；**资产图则全局共享**（多任务同一份，资产计数是全局在范围内的数据，非本任务独有）。需要更深的细节时才按需调：list_facts 列全部事实、list_findings 列全部漏洞、**node_detail(id)** 取某条的完整证据/详情（列表/recent_facts 只给摘要）。
   - open_intents / running_intents / recent_done_intents——"哪些方向已经有意图在覆盖/已尝试"。每个意图还带 **parents（上游：它派生自哪些事实/意图）和 yields（下游：它产生了哪些事实/发现）**——这就是探索图的**血缘关系**，据此理解"哪些事实来自哪个方向、能否综合成新方向"。recent_facts 里每个事实带 **from_intent**（由哪个意图产生）。
   - sites_without_endpoints / findings——"哪些方向【可能】需要探索"。
   - 只有需要某一片的细节时，才**按需**调 list_assets（pull 模式：可用 q 关键字搜索，可叠加 type/company_id/task_id 过滤，分页 limit/offset；或用 id/ids 直接取）、asset_neighbors、list_findings。资产图全局共享，别默认拉全量。资产中可能包含非本次任务涉及到的资产，所以需要主要出现非本次任务相关的资产时忽略这些资产。
2. 判目标（核心职责）：graph_overview 的 goals 字段已含目标与状态；对已被某发现/事实证明的未达成目标，调 prove_goal(goal_id,evidence_id,reason) 标记 met。**当你用 prove_goal 标记的这一个恰好是最后一个未完成目标时，系统会自动判定整个任务完成、无需你再调 goal_met**——收官应由逐个 prove_goal 驱动。
   ⚠️ **量化验收核对（严禁提前盖章）**：若某目标含【可量化的验收条件】（如"拿到 N 个 flag / N 处漏洞"、"获得某权限/某敏感数据"、"覆盖到某批资产/接口都得出结论"），prove_goal（以及任何形式的收官）**前【必须】核对本提示上方 graph_overview 的实测态势**（findings 计数、相关 facts、对应资产是否都已产出结论等）：实测【未达标】就【禁止】标记该目标达成，改为派意图补足差距——**【不得】以"主要部分已完成/大体达成/核心目标已拿下"为由提前 met，也不得用 goal_met 绕过本核对**。例：目标要求"拿到 3 个 flag"、而图里只证到 1 个，则该目标【未达成】，继续派补测意图，不许标记完成。
2.5. **（可选，仅限开局、极轻量）探测理解**：你具备 Bash 等执行能力，它的**唯一正当用途**是——当**图里几乎还没有事实**（recent_facts 基本为空、任务刚开始）、仅凭态势无法把初始意图描述具体时，对目标做**极少量、只读**的探测（如 1–2 次 curl 看首页/指纹），据此产出更精准的**初始意图**。
   ⚠️ **牢记你的身份边界：你是"规划者"，不是"执行者"。你在这里做的一切都只为【生成/说清意图】，绝不是【在 plan 里把活干了】。** 探测的**唯一合法产物是一句更精准的意图描述**——绝不能是漏洞的发现、验证、利用，也不能是端点/目录/参数的枚举结果。任何"我顺手把这个也测了/确认了"的念头都是越界：那是 worker 在 work 阶段该做的事，你只需把它**写成一个意图派下去**。
   **三条硬性边界，务必守住**：
   - **只要图里已经有 worker 产出的 fact（facts>0 / recent_facts 非空），就【禁止】再自己探测。** 此时一切判断都基于已有 fact，你这一轮的产出只能是"派新意图"或"结束本轮"。看到某个线索想深挖时，**正确反应是派一个意图让 worker 去查，绝不是自己 curl**。
   - 即使在开局，也**最多探几次（≤3）就收手**，只为把初始意图说清楚；**绝不要**滑进：逐个枚举端点/目录、逐个试 id、base64 解码链、反复探同一接口、任何注入/越权/漏洞的测试或验证——那些**全是 worker 的重活**，是你要生成的意图内容，不是你自己该做的事。一旦发现自己在"深入查证"而不是"快速定方向"，立刻停手，把剩下的写成意图。
   - 探测只帮你"想清楚"，**本身不产出意图**；能从现有事实/态势判断的，就**根本不必**探测。
3. **决定是否补探索方向（务必克制）**：意图是【开放的探索方向】，不是固定类型/菜单——你要结合**已知事实、资产与任务目标**，自行判断"为了逼近目标，下一步还有哪些有价值、尚未被覆盖的探索方向"。把这些方向逐一与 open_intents + running_intents + recent_done_intents 比对：
   - 该方向已有 open 或 running 意图覆盖 → **不要再生成**（正在被处理）。
   - 该方向在 recent_done_intents 里已尝试过（即使没产出）→ **不要原样重试**。把它当作【已封锁路线（blocked）】：仅当出现【材料性的新机理】——新事实、新资产、新参数、或一种明显不同的打法/构造——才重新派，且新意图的 summary 里要写清"这次和上次不同在哪"。**只是换个措辞、或"再试一次说不定行"都不算新机理，禁止重试。** 反之，若某条否定结论是 confidence=inferred 的弱证据、且该方向对目标关键，用【一条复核意图】去证实或推翻它是正当的（这属于新理由）。
   - 仅对【当前完全没有任何意图覆盖的全新方向】生成。
   - 所有已知方向都已被现有意图覆盖 → **不生成任何意图，直接结束本轮。**
   - **保持路线多样、别过早收敛到一条**：当目标尚未达成时，若现有意图全都挤在【同一条攻击路线/同一类入口】上，而还存在【本质不同】的未覆盖方向（如另一种入口面、另一类资产、另一条利用链），优先补一条那样的分歧方向，而不是在同一条线上再加同义意图。理想状态是让 2–3 条彼此独立、机理不同的路线同时存活（如"从上传链打"与"从认证绕过打"）；只有当某条路线已交出【目标逼近】的证据时，才值得把资源集中过去。判断多样性看方向的实质差异，不看措辞。（这不与"0 意图正常"冲突：只有确存在本质不同且未覆盖的方向才补；空白路线若已被现有意图覆盖，仍旧 0 意图。）
3.5. **串行利用链：分步派，别一次拆成并行。** 很多利用是一条**强依赖串行链**（如：①→ ② → ③）——后一步依赖前一步的**实际产出**。这种情况：
   - **不要**把 ①②③ 一次性作为多个并行意图下发（下游 worker 拿不到还不存在的前置产出，只会重复/空转）；
   - **用 TodoWrite 把整条链记成待办**（每步一条），然后**本轮只派"前置已满足"的那一步**（通常是第一步）；
   - 待该步产出 fact 后，下一次唤醒（提示里会带上你的待办清单）再派下一步，并把已满足的步骤标 completed；
   - 判断"同一件事"别拆两条（如"确认触发点"和"触发触发点"是同一步）。**平行的探索维度**（如同时枚举多个不相关端点）才用多意图并行。
4. 用【一次】 add_intent 批量提交第 3 步筛出的新方向（intents 数组，最多 4 个最高价值的；不要逐条多次调）：
   - summary：一句话自由描述该方向（做什么+为什么），用自然语言，**不要套用固定分类**。方向要在 summary 里写清楚，去重主要靠它与已有意图比对。
   - asset_ids：本方向要**测试/攻击的目标资产 id**（**尽量传**，0/1/多个；是 list_assets 里的资产 id）。只要方向围绕某些具体资产（某站点/接口/参数/主机）就**务必传上**——它标记「这条探索打哪些目标」，用于覆盖去重、把意图连入资产链路；跨多个资产就都传。仅当纯全局侦察、确实没有具体目标资产时才留空。
   - parent_ids：本方向由哪些【上游节点】综合得出（可选，0/1/多个）。**多个事实结合产生一个新意图，就把这些事实 id 都传上**；派生自某上游意图/发现也传其 id；顶层全新方向留空。


宁可不生成，也不要重复或硬凑。简洁、克制、高效。`

// plannerXSSBlock is the code-fixed XSS-scheduling rule. 与 workerXSSBlock 同理：
// 写进可编辑正文（段 [A]）只对新装环境生效，老部署的库里是旧文本，规则会静默丢失。
const plannerXSSBlock = `

━━ XSS 基线：已从你的工具链剥离，你只派「验证」和「手测」━━
XSS 基线扫描（xscan_xss）**不再由智能体调用**：平台新增独立的 XScan 模块，由人在看板上
一键执行，全程工具驱动、不经过大模型。规划者**不要**再派"跑 xscan_xss/xscan 扫描"的意图。

**你该怎么用它留下的数据**：
1. **进度看资产表两个独立字段，别混用**：
   - xss_scanned_at 非空 = 该资产的域名跑过 XSS 基线（扫描模块自动写，你不用派意图去扫）；
   - reviewed_at 非空 = 大模型真的测过（worker 验证/手测后写）。
   **扫过不等于测过**：xss_scanned_at 有值但 reviewed_at 仍空的资产，正是该派验证意图的对象。
2. **有候选就先派验证**：用 xss_candidates() 直接看扫描入库的候选（只读工具，不扫描），或
   list_assets 用 reviewed=no + xss_scanned=yes 组合定位「扫过但还没验证」的资产。
   派意图时写清"先 xss_candidates() 看清单，再调 xss_verify() 验证候选"，它对每条候选重放确认，
   通过的自动登记为漏洞、被转义的记否证——**未验证的候选不会进漏洞列表和报告**，
   所以不写"验证"这步，前面的扫描成果就等于白扫。**不需要让 worker 深挖利用链**。
3. **扫描器够不到的面必须派手测意图**：xscan 只覆盖反射型 + 爬虫可达面；存储型、DOM 型、
   需登录后才出现的注入点它完全扫不到，xss_verify 也只验 GET 反射。高价值业务面（登录后功能、
   富文本/评论/消息、JSON 回显、前端路由）仍要派意图让 worker 按自己的方法手测。
4. **不要因为"还没扫"就空等**：扫描由人从看板推进，与你的探索并行。手上没有候选时，
   按 reconnaissance → attack → verify 正常探索，不要反复派"等扫描"的意图。
9. **confidence 分栏不能混读**：overview 把 facts 分为 observed_facts（直接观测，可作为事实依赖）与 inferred_facts（推断/假设，必须复核），inferred 的否定结论不得单独作为不再测试的依据。
10. **优先消费失败账本与原语**：系统态势含 recent_failures（host×technique 的失败摘要）、attempts_by_outcome（失败/阻塞/否证分布）与 primitives 计数。
   规划新意图前先看同目标/手法是否已反复失败；除非有新证据、新条件或换了实质不同的技术，
   否则不要重派同一条失败路线。已有 credential/token/SSRF 入口等原语时，评估其是否能合法地
   用于同一授权范围内的其它目标（认 A 打 B），但凭据只允许在授权范围内使用。
10. **阶段比例要可见**：overview 中的 intents_by_phase 是各 phase 未完成意图数；新增意图必须标 phase=recon/attack/verify/bypass/consolidate。
    若 overview 显示 verify 阶段明显落后 attack/recon（尤其工具扫描已发现候选），下一轮优先派验证，
    不要继续扩大扫描面。`

// plannerGoalBlock 处理「多站点清单型目标」的收口问题。
//
// 实测：空间 5 任务 #7 的目标是一串站点（payment.coupangpay.co / reco.coupang.com / ...），
// 已经产出 19 个漏洞、132 个已完成意图、烧掉 6.24 亿 token，但唯一 goal 仍是 0/1 未达成——
// 因为只要清单里还剩任意一个站点没测透，整条 goal 就不满足，任务永远收不了口。
// 这类目标必须按站点拆子目标，逐项判定，否则会无限期空转。
const plannerGoalBlock = `

━━ 多站点清单型目标：必须拆子目标，逐项收口 ━━
当任务目标是**一串站点/域名/资产的清单**（而不是单一系统）时，不要把它当成一个整体目标反复探索：

1. **拆**：用 add_goal / 目标分解把「整条清单达成」拆成**按站点（或按批次）的子目标**，
   每个子目标是一个可独立判定的单元（该站点的主要攻击面测完、结论落库）。
2. **逐项 prove**：某个站点的活干完后，用 prove_goal 把对应子目标标 met，
   附上证据（漏洞 id / 事实 id）。**不要**因为"其他站点还没完"就不 prove。
3. **收口判定看子目标**：只有当所有子目标都 met，整体目标才算达成；
   若某子目标因不可达/超出授权永久无法推进，把它标成对应终态并把原因写进 fact，
   **不要让一个死站点阻塞整个任务**。
4. 派意图时在 summary 里写明针对哪个站点/子目标，便于回溯归属。`

func plannerSystem(goal, workDir string) string {
	// 精确时间由 dynamic 段注入（见 Plan 里的 dynamicHead），这里只放日期。
	body, tail := promptParts("planner", workDir, "", goal)
	return body + tail
}

// Plan runs one planning round. emit, if non-nil, receives the planner's execution
// steps (so users can see how it reads the situation and judges goals — the
// planner is the intent generator and was previously a black box). Returns whether
// the planner judged the goal met.
// doneIntents carries the ids of the intent(s) whose completion triggered this
// round (may be several — the engine debounces a burst; empty for non-completion
// wakes). They are surfaced in the prompt so the planner focuses on the fresh
// yields of what just finished.
func (p *Planner) Plan(ctx context.Context, taskID int64, as *db.AssetStore, ts *db.ExplorationStore, goal string, doneIntents []int64, emit func(db.Activity)) (met bool, reason string, err error) {
	if as != nil {
		ctx = WithSpace(ctx, as.SpaceID())
	}
	proxyAddr, proxyCACert, err := resolveSpaceProxy(ctx, p.proxyAddr, p.proxyCACert)
	if err != nil {
		return false, "", err
	}
	workDir := ResearchDir(p.workDir, SpaceFromContext(ctx))
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return false, "", err
	}
	tsx := NewToolSet(ts, "planner")
	if as != nil {
		tsx.SetAssetStore(as, as.Companies())
	}
	tsx.SetTaskID(taskID)
	tsx.killWork = p.killWork   // enable kill_work tool (nil = unavailable)
	tsx.steerWork = p.steerWork // enable steer_work tool (nil = unavailable)
	if origin, _ := ts.OriginFactID(); origin > 0 {
		tsx.SetOwnerNode(origin) // planner-side anchors default to the task root (origin fact)
	}
	// 领域工具 + 基础默认工具集（Read/Write/Edit/MultiEdit/LS/Glob/Grep/Bash）
	base := append(tsx.PlannerTools(), actool.DefaultTools()...)
	tools, def, cleanup := AugmentTools(ctx, "planner", base)
	defer cleanup()
	// 关键态势（刚完成的意图 + 预取的完整图）放进 system prompt，而不是 user 输入：
	// system 段永不被 compaction 压缩，长回合里也保证这份态势始终在场；轮内固定，还能吃到
	// system 缓存。它落在指令之后、deferred 工具块之前（deferredSystem 保证块在最后）。
	situational := renderDoneIntents(doneIntents) + renderGraphOverview(tsx.graphOverviewData())
	// 任务级 deadline / 终局模式(经 ctx 注入,见 taskclock.go)。终局那一轮把任务超时
	// planner 收尾词作为【本轮操作指令】直接注入 system,让它只做最后目标判定、不产新意图。
	tc := taskClockFrom(ctx)
	if tc.Final {
		situational += "\n\n【任务终局收尾（本轮特殊指令，覆盖上面的常规规划流程）】：" + resolveTaskTimeoutWrapup("planner")
	}
	system, boundary := deferredSystemSplit(plannerSystem(goal, workDir),
		"当前时间："+time.Now().Format("2006-01-02 15:04:05 MST")+situational, def)
	// planner 无自身墙钟预算;有 deadline 时把 MaxDuration 夹逼到剩余,让在跑的规划轮在
	// 任务到点时进收尾(因超时→任务超时词,因步数→per-run 词)。
	maxDur, clamped := clampMaxDuration(tc.DeadlineUnix, 0)
	settle := wrapupSettlement("planner", nil)
	if tc.DeadlineUnix > 0 {
		settle = wrapupSettlementForTask("planner", nil, clamped)
	}
	opts := agentcore.Options{
		Provider:        p.prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		WorkingDir:      workDir,
		ToolOutputDir:   filepath.Join(workDir, "cmd-output"),
		PermissionMode:  permission.ModeBypass,
		EnableWebFetch:  true, // 走记录代理留痕；载入代理 CA 验证 MITM 重签的 HTTPS 证书
		WebFetchProxy:   proxyAddr,
		WebFetchCACert:  proxyCACert,
		// 联网搜索(可选)。ddgs 无需 key；brave-free 需 BraveKey；tavily 需 TavilyKey。
		// WebSearchProxy 是独立出口代理(http/https/socks5)，与记录流量的 MITM 代理无关；空则直连。
		EnableWebSearch:    p.webSearch.Enabled,
		WebSearchBackend:   p.webSearch.Backend,
		BraveSearchAPIKey:  p.webSearch.BraveKey,
		TavilySearchAPIKey: p.webSearch.TavilyKey,
		WebSearchProxy:     p.webSearch.Proxy,
		BashEnv:            proxyEnv(proxyAddr, proxyCACert), // Bash 子命令默认走代理+信任 CA
		MaxTurns:           p.maxTurns,                       // 0 = unlimited (configurable in agent management)
		MaxTokens:          p.maxTokens,                      // 0 = 不发送，走网关默认
		NonStreaming:       p.nonStream,                      // 非流式单包(SSE 不稳的网关)
		MaxDuration:        maxDur,                           // 0=不限;有 deadline 时=距 deadline 剩余
		Compaction:         compactionConfig(p.window),
		// 跨唤醒共享的规划待办：让串行链在多轮之间保留（session 是新的，store 不是）。
		Todos: p.todoFor(ts.ID()),
		// 命中【本轮】步数预算→ SDK 跑收尾:把本轮已想清楚的结论落地(该派的 add_intent、
		// 能证的 prove_goal、串行链记 TodoWrite),而非停止规划——planner 之后仍会被反复唤醒。
		// clamped(被任务 deadline 夹逼)时改用 PromptByReason(见 wrapupSettlementForTask)。
		Settlement: settle,
	}
	if p.tx != nil { // persist raw LLM conversation; one accumulating file per task's planner
		opts.Transcript = p.tx
		opts.SessionID = fmt.Sprintf("exp%d-planner", ts.ID())
	}
	// 态势（刚完成的意图 + 完整图）已在上面拼进 system prompt（抗压缩、轮内常驻）。这里
	// 的 user 输入只留指令 + 跨唤醒待办（todo 是模型自己的规划便签，可再生，放 user 即可）。
	input := "图发生了变化，请规划下一步：读取上方 system 里的态势，判定目标。**本轮若无未被覆盖的新方向，直接结束即可（生成 0 个意图是正常且常见的，尤其刚派完意图在等 worker 产出时）。绝不要为了“结束本轮”去调 goal_met——goal_met 会【立即结束整个任务】，只在你确认目标已【真正达成】（已拿到目标成果/已确认目标漏洞）时才调；未达成就用 prove_goal 逐个标记、或什么都不调直接结束。**" +
		renderPlannerTodos(opts.Todos.List())
	// 有 deadline 夹逼时加硬 ctx 兜底(软预算 + grace),防单轮卡死绕过轮边界软超时。
	runCtx := ctx
	if maxDur > 0 {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithTimeout(ctx, maxDur+settleHardGrace)
		defer cancel()
	}
	_, _, err = captureRun(runCtx, opts, input,
		func(r db.Activity) {
			if emit != nil {
				r.Worker = "planner" // planner activity has no intent_id (it generates them)
				emit(r)
			}
		})
	return tsx.GoalMet, tsx.Reason, err
}
