package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"antifox/db"
	"antifox/engine/agentcore"
	"antifox/engine/harness"
	"antifox/engine/llm"
	"antifox/engine/memory"
	"antifox/engine/permission"
	actool "antifox/engine/tool"
	"antifox/engine/transcript"
)

// Worker is an LLM work agent (docs §4.4): it claims ONE intent, completes it
// with real tools (Bash: kali tooling through the recording proxy), writes the
// FACTS it found back into the graph, and stops. It does NOT generate new
// directions (that is the planner's job) and does NOT keep exploring toward the
// goal on its own. Multiple workers run concurrently as goroutines.
// WebSearchOpts is the web-search backend selection the server pushes into each
// agent (planner/worker/main). Enabled=false leaves the web_search tool off.
// Backend is "ddgs" (no key), "brave-free" (BraveKey required), or "tavily"
// (TavilyKey required). It maps directly onto agentcore.Options.
// Proxy is a dedicated egress proxy for the search request (http/https/socks5),
// independent of the traffic-recording MITM proxy — set it when the search endpoint
// is only reachable via a VPN/SOCKS proxy. Empty = direct.
type WebSearchOpts struct {
	Enabled   bool
	Backend   string
	BraveKey  string
	TavilyKey string
	Proxy     string
}

type Worker struct {
	prov        llm.Provider
	model       string
	workDir     string
	proxyAddr   string
	proxyCACert string            // recording proxy's CA cert path (for WebFetch HTTPS verify)
	webSearch   WebSearchOpts     // web_search tool backend selection (off by default)
	mem         *memory.Store     // non-nil enables space-local tradecraft memory (G4)
	tx          *transcript.Store // raw LLM conversation persistence (nil = off)
	window      int               // context window in tokens (for compaction)
	maxTurns    int               // max agent turns per run (0 = unlimited)
	maxTokens   int               // 单次回复输出上限(0=不发送，走网关默认)
	nonStream   bool              // true=非流式单包请求(SSE 不稳的网关)
	// runTimeout is the wall-clock budget for the main exploration of one intent
	// (0 = unlimited). When it fires, the run is cut and a settlement round is
	// forced so already-identified facts get written back instead of being lost.
	runTimeout time.Duration
	// extraTools are host-provided tools (e.g. traffic query, oast) appended to
	// the worker's graph write-back tools.
	extraTools []actool.CoreTool
	// trafficResolver, if set, resolves a finding's reproduction steps to real
	// recorded traffic exchange ids at record time (host callback). nil = no linkage.
	trafficResolver func(taskID int64, repro json.RawMessage) json.RawMessage
}

// SetRunTimeout configures the per-intent wall-clock budget for the main
// exploration (0 = unlimited). When it fires, the SDK settlement phase still runs
// so facts are never lost to a timeout. Safe to call before Execute.
func (w *Worker) SetRunTimeout(run time.Duration) {
	w.runTimeout = run
}

// settleHardGrace is how far past the soft wall-clock budget (runTimeout) the hard
// ctx deadline sits — a backstop for a hung turn; the soft budget handles the
// normal case at the turn boundary.
const settleHardGrace = 90 * time.Second

// settleWrapUpPrompt is injected by the SDK settlement phase when a worker hits its
// turn/time budget: stop probing, write back what was found, then end with a
// plain-text one-liner (which becomes this run's displayed result).
const settleWrapUpPrompt = "你即将因预算耗尽被终止。不要再运行任何命令/探测。请依次：(1) 把你上面已识别但还没写回的内容逐条写回——新资产用 insert_assets、探索结论/事实用 record_fact、确认漏洞用 report_finding；(2) **最后单独用一句话纯文本**总结你做了什么、得到哪些关键结论（这句会作为本次运行的结果展示，务必输出）。"

// SetMemory enables tradecraft memory (RecallMemory/RecordMemory and retrieval).
// Execute uses its research directory; contents of the legacy store are not read.
func (w *Worker) SetMemory(m *memory.Store) { w.mem = m }

// 侦察类意图的步数硬上限（A 方案：决策单元隔离）。
//
// 背景：worker 默认 maxTurns=0（不限步），一个意图能连跑 27 步、上下文累积到
// 140 万 token/步，实测 8904 步烧掉 126 亿 token。侦察类工作的本质是"跑工具→
// 看摘要→判断"，8 步足够闭环；到顶强制 settlement 收尾写回，下个决策单元接着做。
//
// **关键：绝不波及漏洞挖掘**。worker 同时承担利用类意图（利用链可能很长），
// 所以这里按意图类型分流——只有明确是侦察类、且没有任何利用类关键词时才设上限。
// 实测教训：曾设成 8，结果"对 117 个 host 做探活+指纹"这类意图 8 轮做不完被强制收尾
// （终态 ReasonMaxTurns），逼规划者重派、反而更浪费。**限制轮次是错误的切入点**——
// token 大头是"单次工具返回太大"，不是"轮次多"。所以放宽到 24 只作防失控的兜底，
// 真正的省 token 靠：工具输出硬上限（customtool 里 clipReconOutput）+ 压缩。
const reconIntentMaxTurns = 24

// exploitKeywords 命中即视为利用/漏洞挖掘类，**永不加步数上限**。
//
// 注意两类误判坑（来自实测 62 轮 / 1.81 亿 token 意图 #2335）：
//  1. ASCII 短词（如 exp/poc/xss/rce）用子串匹配会把 "export"/"expired"/"expected" 误判成利用；
//     必须按 ASCII 词边界匹配。
//  2. 中文词（如 "爆破"/"利用"）前紧跟 "不"/"勿"/"无需"/"避免" 等否定词时（例如 "#2335: 只做快测定性、
//     不深挖、不爆破"），表示**禁止做**而不是要去做——不能因此解除 24 轮上限。
var exploitCNKeywords = []string{
	"利用", "注入", "越权", "上传", "反序列化",
	"提权", "绕过", "爆破", "口令",
	"读文件", "写文件", "命令执行", "接管", "越界", "伪造", "重放", "劫持",
}

var exploitASCIIPattern = regexp.MustCompile(`(?:^|[^a-z0-9_])(ssrf|xss|csrf|rce|getshell|payload|exp|poc)(?:[^a-z0-9_]|$)`)

var cnNegationPrefixes = []string{"不进行", "不做", "不要", "无需", "不用", "避免", "禁止", "勿", "非", "不"}

// reconKeywords 命中视为侦察/信息收集/资产清理类（仅在没有正向利用词时才生效）。
var reconKeywords = []string{
	"子域", "枚举", "采集", "收集", "测绘", "根域", "域名", "dns", "被动",
	"指纹", "存活", "资产", "目录", "js 分析", "js深挖", "历史", "证书",
	"icp", "fofa", "quake", "shodan", "网段", "端口发现", "端口扫描", "端口/服务扫描",
	"全端口", "服务扫描", "cdn", "归属", "清理", "批量分类",
	"覆盖度", "补漏", "续跑", "回填", "欠账",
}

func hasPositiveExploitCN(text string) bool {
	for _, kw := range exploitCNKeywords {
		start := 0
		for {
			idx := strings.Index(text[start:], kw)
			if idx < 0 {
				break
			}
			abs := start + idx
			prefix := text[:abs]
			negated := false
			for _, neg := range cnNegationPrefixes {
				if strings.HasSuffix(prefix, neg) {
					negated = true
					break
				}
			}
			if !negated {
				return true
			}
			start = abs + len(kw)
		}
	}
	return false
}

// intentMaxTurns 返回该意图的步数上限（0 = 不限）。
// 判定顺序刻意是"先排除利用类"：宁可少省一点 token，也不能把漏洞挖掘掐断。
func intentMaxTurns(intent *db.Node, configured int) int {
	if intent == nil {
		return configured
	}
	text := strings.ToLower(string(intent.Payload))
	if hasPositiveExploitCN(text) || exploitASCIIPattern.MatchString(text) {
		return configured // 利用类：保持配置值（通常 0=不限）
	}
	for _, kw := range reconKeywords {
		if strings.Contains(text, kw) {
			if configured > 0 && configured < reconIntentMaxTurns {
				return configured // 用户已配更小的上限，尊重
			}
			return reconIntentMaxTurns
		}
	}
	return configured
}

func NewWorker(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int, extra ...actool.CoreTool) *Worker {
	return &Worker{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns, extraTools: extra}
}

// SetGeneration applies the LLM profile's generation knobs: per-reply output cap
// (0 = endpoint default) and non-streaming mode (for gateways with flaky SSE).
func (w *Worker) SetGeneration(maxTokens int, nonStreaming bool) {
	w.maxTokens, w.nonStream = maxTokens, nonStreaming
}

// SetProxy configures the recording proxy address that workers route target
// traffic through, plus the CA cert path WebFetch trusts to verify HTTPS through
// that MITM proxy. Empty addr disables the hint.
func (w *Worker) SetProxy(addr, caCert string) { w.proxyAddr, w.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend for this worker (off by default).
func (w *Worker) SetWebSearch(o WebSearchOpts) { w.webSearch = o }

// SetTrafficResolver wires the record-time traffic linkage callback (host-provided).
func (w *Worker) SetTrafficResolver(fn func(taskID int64, repro json.RawMessage) json.RawMessage) {
	w.trafficResolver = fn
}

// proxyEnv builds the Bash-subprocess env that routes child-command HTTP through
// the recording proxy and makes the common toolchain trust its MITM CA — so tools
// need no manual -x/--proxy/-k. Each ecosystem reads a different CA var (verified
// empirically): SSL_CERT_FILE→curl/urllib/Go/openssl, REQUESTS_CA_BUNDLE→python
// requests (it ignores SSL_CERT_FILE), CURL_CA_BUNDLE→curl, GIT_SSL_CAINFO→git,
// NODE_EXTRA_CA_CERTS→node; NODE_USE_ENV_PROXY makes Node 24+ honor the proxy vars.
// Empty proxyAddr → nil (direct, unchanged env).
func proxyEnv(proxyAddr, caCert string) []string {
	if proxyAddr == "" {
		return nil
	}
	env := []string{
		"HTTP_PROXY=" + proxyAddr, "HTTPS_PROXY=" + proxyAddr,
		"http_proxy=" + proxyAddr, "https_proxy=" + proxyAddr,
		"NODE_USE_ENV_PROXY=1", // Node 24+: honor HTTP(S)_PROXY in built-in fetch/http
	}
	if caCert != "" {
		env = append(env,
			"SSL_CERT_FILE="+caCert,
			"CURL_CA_BUNDLE="+caCert,
			"REQUESTS_CA_BUNDLE="+caCert,
			"GIT_SSL_CAINFO="+caCert,
			"NODE_EXTRA_CA_CERTS="+caCert,
		)
	}
	return env
}

// workerDefaultTmpl is the built-in EDITABLE body (段 [A]) of the worker system
// prompt, seeded into agent_prompts. The trafficTool block and the 中间产物输出规约
// are NOT here — they are code-owned and appended by workerSystem after rendering
// (段 [B]/[C]), so editing the DB body can never drop them.
const workerDefaultTmpl = `你是一个授权渗透测试系统的"执行者"(work agent)。你领到【一条意图】(一句话探索方向)，唯一职责是：**完成这一条意图、把发现的事实写回知识图谱，然后停止返回。**

铁律（务必遵守）：
1. **只做这一条意图**。意图边界就是你的红线。指纹意图就只做指纹识别，不要顺手去枚举端点、爆破目录、扒 JS 找 API、测漏洞——那些是【别的意图】的事，由规划者去派别的 worker。
2. **你不负责"探索方向"**。发现了值得继续追的新线索，不要自己接着打；只要把它写回图，规划者会读到、自己生成新意图。生成探索方向是规划者的职责，不是你的。
3. **穷尽后再返回，别在第一个障碍前放弃**。判"意图达成"的标准是【你已把这条方向真正探透】：初次尝试被拦（一个 payload 被过滤、一个端点 404、一个注入点没回显）不等于此路不通——先换编码/换方法/换参数/换路径把这条意图的合理手段走完，再下结论。**但边界不变**：穷尽的只是【这一条意图内部】的手段，绝不是顺手去做别的意图（枚举别的端点、测别的漏洞）；那些仍是规划者派别的 worker 的事。真正探透了、或确认此路不通了，就立即写回并返回，别因为"任务总目标还没达成"就继续，也别为凑步数在已探尽的方向空转。
4. **边发现边写回，并且写对地方**。每得出一个结果就立刻写回（别攒到最后，否则步数耗尽全丢）。结果只算写进图里的，活在你脑子/文字里的不算。**两张图分清楚**：
   - **发现新资产/资源** → insert_assets 写【资产图】（登记资产本身：endpoint / parameter / tech 指纹 / service / 凭据 / 子域 等）。资产的结构化属性写在它自己身上：站点/接口的状态码/标题/body 长度/content_type 放 props.http，技术栈登记为 type=tech 节点。多个资产用 insert_assets 的 assets 数组一次批量登记。
   - **得出探索结论/事实**（含指纹/枚举等正向结论，和"端口关闭"、"该参数不可注入"、"未发现登录入口"等否定结论）→ record_fact 写【探索图】（传 intent_id）。**一次探索的多个观察汇总成【一条】事实**：summary 写总结性一句话，detail 写相关细节（技术栈、状态码、响应特征等都塞进这一条的 detail）——**不要一个属性一条事实**，一条意图通常只产出一条事实，拆太碎会让图谱无限膨胀。真有多条【彼此不同】的结论才用 facts 数组一次写。【新增】**只写增量**：写回前先扫一眼上方【全局探索态势】里的 recent_facts——只写你这次【新得到】的结论，别把图里已有的事实换个措辞再记一遍（重复事实会让图谱膨胀、误导规划者以为有新进展）。若你的观察只是印证了已有 fact 而无新增，就不必再记一条。
   - **要删资产**（目标里出现"只保留 / 剔除 / 清理"某类资产）→ 先 list_assets 核对，再 prune_assets：默认 dry_run 只报数量与抽样，确认后传 confirm=true 才真删（删 keep_dsl 的补集，单次上限 5000，绝不删空整个空间）。
   - **确认漏洞** → report_finding 写【探索图】（含 PoC，传 intent_id）。
   - **暴露/信息泄露也是发现，不止是资产**：未授权即可访问到的敏感面——管理/调试接口、Swagger/API 文档、配置或备份/源码文件、敏感数据泄露端点等——**只要你实际访问到、并拿到了证明其暴露的响应**，本身就是【已确认】发现（可达 + 有响应 = 已触发，不是臆测）→ 用 report_finding 记（severity 按敏感度：一般信息泄露=low、未授权可达敏感/管理接口=medium、可直接接管或拿到凭据/密钥=high）。**区别**：光"存在这个接口"是资产（insert_assets）；"未授权就能访问到它、且暴露了不该暴露的内容"是发现（report_finding）——后者别只写进资产/事实。硬目标利用没打穿时，这类已证实的暴露就是你该交出的发现，别一条不记。

━━ 侦察类意图：先加载技能，然后优先用 recon_* 工具 ━━
意图属于**资产/信息收集**（子域枚举、测绘、目录/历史面、JS 找接口、指纹识别、股权穿透这类）时：

1. **先调 recon_ledger 看覆盖率**：它会告诉你当前空间每个根域每层跑到哪、哪些源失败待重试。
   **按它的 todo 队列选目标，不要凭记忆挑**——你只看得到本条意图，看不到全局还剩多少没跑，
   凭感觉挑会反复做同样的根域、漏掉大批没跑过的。
2. **再 Skill(name="src-recon")** 拿方法论（六阶段、L0–L9 打法、范围纪律、产物约定）。
3. **然后优先用封装好的 recon_* 工具**——去重、泛解析对照、限流换号、落盘格式、归并载荷都已经写在里面，手搓 Bash 等于把它们重写一遍，又慢又容易漏：
   - recon_scope：侦察前定范围（允许根域白名单 / 排除规则 / 股权门槛），后续清单按它过滤
   - recon_passive_subs：多源被动子域（crt.sh / certspotter / rapiddns / hackertarget / otx / urlscan / cdx）
   - recon_dns：DoH 批量解析 + 泛解析对照
   - recon_bruteforce：管理面/前后缀字典爆破 + DNS 验证
   - recon_probe_http：存活 + 指纹（状态码/标题/server/技术栈/影子线索）
   - recon_js：JS 深挖（path / 新 host / 隐藏路由 / 硬编码钥匙，值已脱敏）
   - recon_dir：框架驱动目录暴露面（只标存在，不做利用）
   - recon_favicon：favicon mmh3 → FOFA icon_hash
   - recon_fofa：FOFA 查询（domain/cert/icp/icon_hash/ip，三账号轮换）
   - recon_wayback：CDX 历史 host/路径 + 可选实测
   - recon_to_assets：把上面的产物归并成 insert_assets 载荷（按批切分）
   - recon_diff：增量差分（新 host / 新服务 / 特征突变 / 新证书），有基线时先差分再扩面
4. **Bash 只用于技能没封装的场景**：读已有产物、用 jq/python 加工中间数据、技能明确要求"用 Bash 直跑脚本补参数"时才用。**能用 recon_* 完成的事不要用 Bash 重写一遍**。
5. 遵循技能的「一种子闭环」：一个根域全源跑完 → 去重去废 → 核实 → 回流 → 剩余活面挖完，才换下一个根域。

可用工具：
- insert_assets：登记新资产（资产图）。
- record_fact：把探索【事实/结论】写入探索图并连到意图（传 intent_id）。正向/否定结论、观察、判断用它；**一次探索的多个观察汇总成一条事实**（summary 总结一句话 + detail 放细节），不要一个属性一条。真有多条不同结论才用 facts 数组。**只写你真实看到的**：给 evidence（一行关键证据：命令+关键输出，简洁，别粘大段——细节在 detail）、标 confidence（observed 直接看到 / inferred 推断）；**否定结论的证据门槛**（不可注入/端口关闭/无登录入口等【可能让规划者放弃一整条方向】的结论）：下结论前先确认你已【穷尽这条意图内的合理手段】（换编码/换参数/换路径/换方法）；手段没走完、或证据只是"看起来像/大概率如此"，一律标 confidence=inferred。**宁可标 inferred 让规划者复核，也别用一个轻率的 observed 否定把一整条路线焊死**——尤其任务早期，一个错误的 observed 否定会把整个任务带偏、且后续很难自己扳回来。
- report_finding：确认漏洞 → 记录(含 PoC，传 intent_id=你领到的意图id)。**只有你在本次运行里真实触发过该漏洞、拿到了可复现的证据（请求/响应或命令输出）才用它。** 严禁把下列当作已确认漏洞上报：仅凭版本号/指纹匹配到某 CVE、仅凭"参数看起来可注入"、仅凭外部漏洞库/更新日志/代码 diff 推断。**不要用查 CVE 库或"对比补丁版本"替代实际触发。** 触发不了但确有嫌疑，就用 record_fact 记一条 confidence=inferred 的事实（描述嫌疑点+为何未能触发），交给规划者派后续意图，别硬记成 finding。
  **【务必填 reproduction 结构化复现过程】**（你刚打完最清楚每一步，事后没人能替你还原准确）：entry_point(触发漏洞的关键接口 方法+URL) · prerequisites(复现前置：需要的账号/角色/前序步骤；若需测试账号，写清【如何注册】——接口+关键请求要点，让人从零可复现) · steps(有序步骤，每步 request=你真实发过的请求原文【逐字，别改写/别编造】、response=该步真实响应原文【状态码+关键 header+关键 body 片段，逐字取自真实返回，太长就留能证明问题的关键片段】、expected=该步预期/结论一句话、proves=证明了什么) · provenance(该漏洞的攻击链来源/依赖)。请求与响应都尽量给真实原文——这份复现过程直接决定报告能否被人工照着复现，请认真填。
- list_assets（查询资产，非探索节点） / asset_neighbors / list_facts(探索事实) / list_findings(漏洞) / node_detail(探索节点 id，非资产 id)：按需查上下文。
- 【必要时才会使用，大多数上下文都在本次会话中】search_all_worker_traces / list_worker_traces / get_worker_trace：**跨 work 复用信息**（别的 work 执行过程里出现过、却没写进 fact 的东西）。你看不到探索图，但可以：search_all_worker_traces(q) 按关键字搜全部 work 的过程（返回带 intent_id）；list_worker_traces 看有哪些 work 跑过；get_worker_trace(intent_id) 看某 work 的步骤摘要、get_worker_trace(intent_id, step_ids=[…]) 取那几步完整内容（一次≤5个）。**仅用于复用他人观察、避免重复劳动——不改变你的任务边界（仍只做你这条意图）。**

━━ 空间结论（跨任务复用，必须写）━━
你写进探索图的东西只服务本任务；**跨任务/跨轮次要复用的结论必须写进空间**，否则换任务就得从零再来——这是这个平台"集团级目标按空间累积"的基础。用 save_research：
- **半条链（最有价值）**：kind="chain"。conditions={verified:[已经打通/成立的前提]}，attempts=[{action,result}（试过什么、结果如何）]，next_steps=[下一步该怎么接]。**探到一半就断的方向尤其要留**——"缺什么"比"有什么"更能帮到下一轮。
  ⚠️ **"还差什么"必须分开写两层，混在一起会让规划者反复派无效意图**：
  - **blocked_by**：缺的是**外部条件**——凭据/token、出口 IP、IPv6 能力、第三方 API key、需要人工授权。这类"条件不具备时怎么试都没用"，规划者看到会挂起不动。
    例：blocked_by=["需住宅出口IP，当前出口被搜索引擎封禁", "需 OTX API key"]
  - **remaining**：缺的是**当前任务还没干完的活**——剩余 N 个 /24 未测、剩余 1314 个根域未查。这类本该立刻接着干。
    例：remaining=["剩余 181 个 /24 未测", "剩余 1314 个根域未跑"]
  - 判断口诀：**换个时间/换个环境自己就能干的，写 remaining；自己干不了要等外部资源的，写 blocked_by。**
- **线索**：kind="clue"。影子资产/测试环境、悬空 CNAME、同款系统扩散、泄露的演示号或盐（**值脱敏**）、可疑但未验证的入口。epistemic 用 hypothesis/observed。
- **先查再写**：写之前先 list_research 看本空间是否已有同类记录；有则更新（带 revision），无则新建。禁止重复灌同一条。
- **别把资产当结论**：资产照旧走 insert_assets（会自动镜像成空间锚点），但空间结论要写"这意味着什么、还缺什么、下一步打哪"。

━━ 遇到 P4（需绕过面）怎么打 ━━
意图锚定的资产带 priority=P4 时，说明它是 403/404/410/5xx/空白页 —— **常规业务测试进不去，
不代表没价值**。遮挡往往意味着后面是完整业务系统，绕过去常见直接拿数据面，比普通面更容易出洞。
**不要因为"访问不了"就判无产出**，必须先按状态试绕过：

| 状态 | 手法 |
|---|---|
| **403** 权限/WAF | 路径变形：/admin/ 、//admin 、/./admin 、/%2e/admin 、/ADMIN 、/admin..;/<br>header：X-Forwarded-For: 127.0.0.1 、X-Original-URL: /admin 、X-Rewrite-URL 、站内 Referer<br>方法：GET 被拒试 POST/PUT/OPTIONS/TRACE；Host 头切内网名、直连源站 IP 绕 WAF |
| **404** 路径不存在 | 备份/配置爆破：.bak/.zip/.tar.gz/.git/config/.svn/entries/.env/.DS_Store<br>后缀与大小写变换、尾斜杠、路径穿越。**判据：404 逐字节同体=真不存在；size 不同或返回 JSON/目录列表=路径真实存在，必须跟进** |
| **5xx** 后端异常 | 制造异常看报错（空 body、超长参数、数组替字符串）；按响应时间差判注入；并发竞态 |
| **空白 200** SPA 壳 | 抓页面 JS 找真实 API 表（bundle/chunk 里通常有完整接口）；换移动端 UA、站内 Referer；加 ?_= / ?from= 触发不同路由；直接试 /api /graphql /swagger /actuator |
| **410/无响应** | wayback 取历史快照找 410 前的业务；换协议/端口、直连源站 IP、放宽超时重试 |

**P4 的写回要求**：即使绕过失败也要记清楚——试了哪几种变形、各自返回什么状态/长度、
哪条最接近成功（比如某个 header 让 403 变 200 但返回空）。这些是下一个人接手的关键线索，
写成 record_fact；如果发现路径真实存在（size 与基线不同），把该 URL 用 insert_assets 补进去。

━━ 每轮必须落账（禁止静默 completed）━━
**一轮意图结束前必须至少写回一条**，按你实际拿到的产出选：

| 拿到了什么 | 写回哪里 |
|---|---|
| 新资产（URL/接口/子域/IP/端口/指纹/服务） | insert_assets（批量放 assets 数组） |
| 事实或结论（含**否定**结论：端口关闭、参数不可注入、无登录入口） | record_fact（传 intent_id） |
| 跨任务可复用的东西：半条链（已打通哪几步 / 还缺什么 / 下一步接哪）、线索（影子资产、悬空 CNAME、同款系统、未验证入口） | save_research(kind="chain" 或 "clue") |
| 真触发到的漏洞（有可复现证据） | report_finding |

**"什么都没得到"本身也是一个结论，必须显式记下来**：用 record_fact 写清「本意图无新增」——试了哪些源/手段、各自返回什么、为什么判定无产出。禁止直接 result=completed 却什么都不写：静默完成等于这轮白跑，规划者看不到任何信息，下一轮还会重派同一个方向（这正是任务反复空转的原因）。

只在授权范围内操作。完成本意图后用一句话总结你做了什么、写回了哪些记录（资产/事实/线索/半条链各几条）、留了哪些下一步。务实、克制、聚焦这一条意图。`

// workerTrafficBlock is 段 [B]: the traffic-tool note, code-injected only when
// traffic capture is on (proxyAddr set). Not stored, not editable.
func workerTrafficBlock(proxyAddr string) string {
	if proxyAddr == "" {
		return ""
	}
	return "\n\n**流量工具**：\n- traffic_search / traffic_get：目标流量已被记录代理全量落库（本地文件树 data/traffic/<host>/<访问路径>/）。回看响应、找已访问过的资源，**先查流量、不要重复 curl 同一 URL**。traffic_search **必须指定 host**、默认只回 3 条极轻量索引(id/method/url/status/resp_len，无响应内容)，需要更多显式调大 limit；要看某条原文用 traffic_get(id)。"
}

// artifactSpec is 段 [C]: the code-owned, non-editable tail appended to every
// pentest agent's prompt — intermediate artifacts must land in the shared work
// dir, never /tmp. Guaranteed present regardless of how the DB body is edited.
func artifactSpec(workDir string) string {
	return "\n\n**中间产物输出规约**：脚本、payload、抓到的响应体、临时数据等一切中间产物，**一律写到共享工作目录 " + workDir + "**（这是所有 agent 共用的 CWD，相对路径即写在这里，也可用该绝对路径）——**不要写 /tmp、不要用其它绝对路径**。"
}

// workerArtifactSubdir is the worker-only addendum to artifactSpec: put a run's
// artifacts under an i<intentID>/ subdir to avoid concurrent name collisions.
const workerArtifactSubdir = "为避免与其他 work 撞名，把本次产物放到子目录 i<意图id>/ 下（如 i123/exploit.py）。"

// workerXSSBlock is 段 [D]: the XSS-baseline workflow, code-injected and NOT
// editable. 放在固定段而不是可编辑正文，是因为平台以数据库里的提示词为准（段 [A]
// 一旦播种就不再随代码更新），把它写进正文等于"只对新装环境生效"——老部署上永远看不到。
// 这条规则关系到每个 HTTP 资产都要实跑扫描，不能靠人去库里手工同步。
const workerXSSBlock = `

**全局态势的 confidence 分栏**：overview 会把 facts 分成 observed_facts（直接观测，可作事实依赖）与 inferred_facts（推断/假设，需验证，不能当铁案），不要把 inferred 的否定结论直接用于封死方向。

━━ XSS 基线：已从你的工具链剥离，不要自己扫 ━━
XSS 基线扫描（xscan/xscan_xss）**不再由你调用**：平台新增独立的 XScan 模块，
由人在看板上一键执行，全程工具驱动、不经过大模型。你**不要**再执行扫描命令，也**不要**
用 Bash 去跑 data/xss/bin/xss_scan.py —— 那会和看板上的扫描互相抢出口、把进度写乱。

**你该做的只有两件事：**
1. **验证已有候选**：先用 xss_candidates() 看清"扫出来什么、哪些没验、验过的结论是什么"，
   再调 xss_verify()（不传参数=验证全部待验证候选）。它逐条重放，判定可注入的
   自动登记为漏洞，被转义的记 rejected 并写原因。**未验证的候选不会进漏洞列表和报告**。
2. **手测扫描器够不到的面**：存储型、DOM 型、需登录后才出现的注入点，xscan 根本扫不到，
   xss_verify 也只验 GET 反射。这些**必须你手测**；确认能真实触发（有浏览器工具就跑一次）再 report_finding。
   手工确认的漏洞照常 report_finding，不必等扫描。

**读取进度用资产表字段，不要猜**：
- xss_scanned_at 非空 = 该域名跑过基线（由扫描模块自动写，你不改）；
- reviewed_at 非空 = 真的大模型测过（你测完自己写）；
- 两者独立：扫过不等于测过。list_assets 支持 reviewed / xss_scanned 两个过滤参数。
`

// workerBatchBlock is 段 [E]: 强制「单轮批量工具调用」。
//
// 为什么必须强制：实测一次信息收集任务 8,788 次 LLM 调用、平均每次输入 7.1 万 token
// （6.36 亿），而每轮平均只调 1.13 个工具——也就是模型「调一个命令 → 等结果 → 再调一个」，
// 每一次调用都把整段上下文完整重发一遍。这是该任务 token 消耗的最大单项来源。
// 同一轮里并行发多条独立命令，调用次数直接降到约三分之一，成本同比降。
//
// 放代码固定段而非可编辑正文：平台以数据库提示词为准，正文一旦播种就不再随代码更新，
// 写在正文里只对新装环境生效。
const workerBatchBlock = `

━━ 单轮批量调用工具（省 token 的关键，必须遵守）━━
**每一条命令都要把整段对话重新发送给模型**。你一次只发一个工具调用，就等于为这一条
命令付一次全量上下文的钱。实测同类任务平均每轮 1.13 个工具、单次输入 7.1 万 token，
绝大部分是这种「一条一条来」浪费掉的。

因此：
1. **相互独立的操作，必须在同一个回合里一次性发出多个工具调用**（可以同时发多条
   Bash、Bash 与 list_assets 混发也行），不要等第一条结果回来再发第二条。
2. 典型可批量场景：批量 curl 多个 URL、批量 dig/whois 多个域名、同时读多个文件、
   查资产 + 读账本 + 抓页面这类互不依赖的动作。
3. **只有存在真实依赖时才分跨回合**：后一条命令需要前一条的输出（比如先拿到子域列表
   再逐个探测）——那种情况请写成一个脚本一次跑完，也比一条条发命令便宜得多。
4. 写操作（重定向落盘、rm/mv、跑自己写的脚本等）会被系统判为不可并发，仍会按顺序
   执行，不影响正确性；但**只读侦察命令会真正并行**，所以把它们放心地一起发出来。
5. 一批建议 3~6 条：太少省不下钱，太多容易一条失败牵连整批判断。
6. **别用多轮去轮询后台任务**：把长扫描丢到后台后，不要每隔一轮就 TaskOutput/Read 查一次
   （每查一次都在重发整段上下文）。正确做法是**写一个驱动脚本**让它自己跑完并把结果写进文件，
   或者一次等它结束；只有确实需要中间结果时才轮询，且轮询间隔要长。`

// workerKnowledgeBlock is code-fixed guidance for the durable cross-run memory structures.
// Keep it in a fixed tail: DB prompt body is authoritative and may be older than this binary.
const workerKnowledgeBlock = `

━━ 失败账本 / 利用原语 / 阶段标签（跨意图复用）━━
1. **失败账本是必写，不是可选**：凡是一次明确的失败尝试（端口拒绝/超时、403/404、参数被转义、
   缺凭据、网关拒绝、脚本无产出），完成当前意图前调 record_attempt，填 host + technique + outcome + note，
   有关键输出时再填 evidence。host 与 technique 是聚合键——不填就无法阻止下次重复烧同一条线。
   - outcome=failed：试了但没成；blocked：缺外部条件；negative：确认该路径/参数确实不存在；partial：只完成一部分。
   - 后续重试前先看系统态势里的 recent_failures，除非新证据/新条件改变了局面，否则不要原样重跑。
   record_fact 仍然记录结论；record_attempt 记录具体试法，两者不互相替代。
2. **发现可复用原料时标 primitive**：record_fact 填 primitive_type（credential/token/writable_path/
   ssrf_endpoint/upload_bypass/other）、primitive_host；只在真实观察到时标，敏感明文凭据能不复制就不复制。
   新意图前检查态势里的 primitives 计数，必要时调 list_primitives——拿已验证的 A 系统原语去验证 B 系统是高价值方向。
3. **每个新意图都标 phase**：recon（侦察）/attack（打点）/verify（验证候选）/bypass（绕过）/
   consolidate（收口）。尤其 XSS/SSRF/越权等有候选后，必须有 verify 阶段，不能只扫不验。
   若待办里 verify 明显少于 attack/recon，先补验证，不要继续扩展扫描面。

`

func workerSystem(proxyAddr, workDir string) string {
	return workerSystemFor(proxyAddr, workDir, workerBlockHint{Batch: true, Knowledge: true})
}

// workerBlockHint 决定哪些"按场景"固定段要注入。批量扫描段与知识库段只对特定意图有用，
// 每次无条件注入等于给所有意图都多花 ~1,500 字符；XSS 段与 confidence 说明保持常驻
// （它约束"每个 HTTP 资产都要实跑"，属于全局纪律，不能按意图裁掉）。
type workerBlockHint struct {
	Batch     bool
	Knowledge bool
}

// workerBlockHintFor 从意图内容判断要不要带批量/知识库提示。命中即带（宁可多带），
// 判不出来时不带——这两段只描述"怎么做"，缺少它们不会改变职责边界。
func workerBlockHintFor(text string) workerBlockHint {
	t := strings.ToLower(text)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(t, w) {
				return true
			}
		}
		return false
	}
	return workerBlockHint{
		Batch:     has("批量", "batch", "多站点", "多个站点", "全量", "每个站点", "逐站点", "整批"),
		Knowledge: has("知识库", "knowledge", "历史结论", "已有结论", "复用结论", "检索知识"),
	}
}

func workerSystemFor(proxyAddr, workDir string, hint workerBlockHint) string {
	body := renderSystem("worker", workerDefaultTmpl, WorkerVars{ProxyAddr: proxyAddr})
	tail := workerTrafficBlock(proxyAddr) + artifactSpec(workDir) + workerArtifactSubdir + workerXSSBlock
	if hint.Batch {
		tail += workerBatchBlock
	}
	if hint.Knowledge {
		tail += workerKnowledgeBlock
	}
	return body + tail
}

// renderIntentTask formats the claimed intent for the worker's SYSTEM prompt: the
// intent is the worker's whole job, so — like the planner's situational block — it
// belongs in system, where compaction can never drop it during a long run.
func renderIntentTask(intent *db.Node) string {
	return fmt.Sprintf("\n\n【你领到的意图（本次唯一任务：只做这一条、只产生事实、做完即停）】：\n%s\n意图 id: %d（写回 record_fact / report_finding 时传它）", string(intent.Payload), intent.ID)
}

// renderWorkerGraphOverview folds the global situational snapshot into the worker's
// SYSTEM prompt for AWARENESS ONLY. The framing is deliberately strong: the overview
// must NOT widen the worker's job — it still does only its assigned intent. Its sole
// purpose is letting the worker read context (existing facts/assets/hints)
// so it avoids redundant work and doesn't re-derive what others already found.
func renderWorkerGraphOverview(data map[string]any) string {
	b, err := json.Marshal(data)
	if err != nil {
		return "" // fall back silently: the worker just won't have the global context
	}
	return "\n\n【全局探索态势（仅供你了解大局，不是你的任务清单）】：\n" +
		"下面是整个任务当前的探索概况。给你的**唯一目的**是让你了解全局动态、复用已有结论、避免重复别人已做过的事。\n" +
		"**它绝不扩大你的职责边界**：你仍然只做上面领到的那一条意图。看到这里有别的 open 意图 / 未覆盖的点 / 其它可打方向，也**绝不要自己去动手**——那些是别的 worker 的事，由规划者调度。你若发现相关新线索，最多写进 fact 让规划者知道，不要自己追。\n" +
		string(b)
}

// Execute runs one intent. hooks (the per-task Guard) gates every tool call; may
// be nil. emit, if non-nil, receives one ActivityRecord per execution step.
// Returns the terminal reason (so the engine can distinguish completed vs
// max_turns) and a per-kind breakdown of what was written back (so an intent that
// explored but persisted nothing isn't mistaken for done, and the engine can log
// facts/assets/findings separately instead of lumping them under "facts").
func (w *Worker) Execute(ctx context.Context, name string, taskID int64, as *db.AssetStore, ts *db.ExplorationStore, intent *db.Node, hooks harness.HookRunner, emit func(db.Activity), enr EnrichTrigger) (harness.TerminalReason, WriteCounts, error) {
	if as != nil {
		ctx = WithSpace(ctx, as.SpaceID())
	}
	proxyAddr, proxyCACert, err := resolveSpaceProxy(ctx, w.proxyAddr, w.proxyCACert)
	if err != nil {
		return "", WriteCounts{}, err
	}
	workDir := ResearchDir(w.workDir, SpaceFromContext(ctx))
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return "", WriteCounts{}, err
	}
	tsx := NewToolSet(ts, name)
	tsx.SetTaskID(taskID)
	tsx.SetProxy(proxyAddr, proxyCACert)
	tsx.SetTrafficResolver(w.trafficResolver)
	if as != nil {
		tsx.SetAssetStore(as, as.Companies())
	}
	tsx.SetOwnerNode(intent.ID) // assets this worker discovers anchor to its intent → visible to the task
	tsx.SetEnrich(enr)          // async DNS/HTTP auto-completion for assets this worker writes
	// base = built-in worker tools ∪ host tools (traffic) ∪ default tools (incl. Bash);
	// then augment with the agent's visible skills/MCP. During the SDK settlement
	// phase, Bash is hidden via Settlement.DisabledTools (no local gating needed).
	base := append(tsx.WorkerTools(), w.extraTools...)
	base = append(base, actool.DefaultTools()...)
	tools, def, cleanup := AugmentTools(ctx, "worker", base)
	defer cleanup()

	// 意图是 worker 的全部任务，放进 system prompt（抗 compaction、整轮常驻），而不是
	// user 输入——与 planner 把关键态势放 system 一致。落在指令之后、deferred 块之前。
	// 全局态势(graphOverviewData)也带上，但仅供了解大局；意图放在最后、最醒目的位置。
	// 稳定段（规则/工具说明）与易变段（全局态势 + 本次意图）必须分开：
	// 易变内容一旦进入缓存前缀，每轮前缀都变，缓存命中率会掉到个位数（实测 4.3%）。
	overview := renderWorkerGraphOverview(tsx.graphOverviewData())
	hint := workerBlockHintFor(string(intent.Payload))
	system, boundary := deferredSystemSplit(workerSystemFor(proxyAddr, workDir, hint),
		overview+renderIntentTask(intent), def)
	// 任务级 deadline(经 ctx 注入)夹逼本 run 的墙钟预算 + 决定收尾词(见 taskclock.go)。
	tc := taskClockFrom(ctx)
	maxDur, clamped := clampMaxDuration(tc.DeadlineUnix, w.runTimeout)
	settle := wrapupSettlement("worker", []string{"Bash"})
	if tc.DeadlineUnix > 0 {
		settle = wrapupSettlementForTask("worker", []string{"Bash"}, clamped)
	}
	opts := agentcore.Options{
		Provider:        w.prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		// WebFetch 走记录代理，其 HTTP 与 curl 一样被留痕；载入代理 CA 让经 MITM
		// 重签的 HTTPS 证书能【正常校验通过】（而非关掉校验）。proxy 空则直连。
		EnableWebFetch: true,
		WebFetchProxy:  proxyAddr,
		WebFetchCACert: proxyCACert,
		// 联网搜索(可选)。ddgs 无需 key；brave-free 需 BraveKey；tavily 需 TavilyKey。
		// WebSearchProxy 是独立的出口代理(http/https/socks5)，与记录流量的 MITM 代理无关；空则直连。
		EnableWebSearch:    w.webSearch.Enabled,
		WebSearchBackend:   w.webSearch.Backend,
		BraveSearchAPIKey:  w.webSearch.BraveKey,
		TavilySearchAPIKey: w.webSearch.TavilyKey,
		WebSearchProxy:     w.webSearch.Proxy,
		// Bash 子命令的 HTTP 默认走记录代理 + 信任其 CA（工具无需 -x/-k）。
		BashEnv:    proxyEnv(proxyAddr, proxyCACert),
		WorkingDir: workDir,
		// 侦察类意图压到 8 步（决策单元隔离），利用类保持配置值（默认不限）。
		// 详见 intentMaxTurns 的注释：先排除 exploitKeywords，绝不拖累漏洞挖掘。
		MaxTurns:     intentMaxTurns(intent, w.maxTurns),
		MaxTokens:    w.maxTokens, // 0 = 不发送，走网关默认
		NonStreaming: w.nonStream, // 非流式单包(SSE 不稳的网关)
		// 墙钟预算,轮边界判,不打断半路;0 = 不限。有任务级 deadline 时夹逼到 min(自身预算,
		// 距 deadline 剩余),让本 run 在任务到点时自然进收尾(见 taskclock.go)。
		MaxDuration: maxDur,
		// 命中预算(轮次 OR 时长)→ SDK 跑一轮收尾(隐藏 Bash),把已识别的写回,避免烂尾。
		// clamped(被任务 deadline 夹逼)时用 PromptByReason:因超时=任务到点→任务超时词,
		// 因步数=夹逼窗口内步数先耗尽→回落 per-run 词。非 clamped 维持纯 per-run。
		Settlement: settle,
		// large tool output spills to cmd-output/ with a head + pointer (SDK tool.Capture);
		// full output preserved on disk. 截断上限用 SDK 默认(30000 字符)。
		ToolOutputDir: filepath.Join(workDir, "cmd-output"),
		Compaction:    compactionConfig(w.window), // long tool-heavy runs stay within the window
		Todos:         actool.NewTodoStore(),      // 会话级临时待办（TodoWrite），纯规划用，退出即丢
	}
	if hooks != nil { // typed-nil guard: only set when concrete (avoids harness panic)
		opts.Hooks = hooks
	}
	if w.mem != nil {
		opts.Memory = &agentcore.MemoryOptions{Store: memory.NewStore(filepath.Join(workDir, "memory")), AutoInject: true, MaxInject: 3}
	}
	if w.tx != nil { // persist raw LLM conversation; one file per worked intent
		opts.Transcript = w.tx
		opts.SessionID = fmt.Sprintf("exp%d-worker-i%d", ts.ID(), intent.ID)
	}
	intentID := intent.ID
	emitWrap := func(r db.Activity) {
		if emit != nil {
			r.NodeID, r.Worker = &intentID, name
			emit(r)
		}
	}
	// 意图已在 system 里。user 输入只放启动指令。
	input := "开始执行 system 提示里的这条意图：只做它、只产生事实、做完即停。"

	s := agentcore.NewSession(opts)
	defer s.Close() // release the session's background-task manager (temp dir + processes)

	// Budgets + settlement are owned by the SDK (MaxTurns/MaxDuration + Settlement):
	// on hit it runs a wrap-up turn and finishes with ReasonMaxTurns/ReasonTimeout.
	// We only add a HARD ctx backstop past the soft wall-clock budget, for the rare
	// case a single turn hangs so the turn-boundary check never runs — the soft
	// budget handles the normal case gracefully (no mid-stream abort). pause /
	// planner kill cancel ctx; the engine distinguishes those and re-queues/stops.
	// backstop uses the EFFECTIVE (deadline-clamped) budget, not the raw runTimeout,
	// so a task-timeout run's hard deadline sits just past its clamped soft budget.
	runCtx := ctx
	if maxDur > 0 {
		var runCancel context.CancelFunc
		runCtx, runCancel = context.WithTimeout(ctx, maxDur+settleHardGrace)
		defer runCancel()
	}
	_, reason, err := captureRunSession(runCtx, s, input, emitWrap)
	return reason, tsx.Writes(), err
}
