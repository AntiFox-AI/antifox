import type { TFunction } from "i18next";
import type { Tool } from "@/lib/types";

// Exact model-facing seed descriptions. This table is used only to recognize unchanged defaults.
const DEFAULT_DESCRIPTIONS: Record<string, string> = {
  "add_company_scope": "把根域名/IP/IP段(CIDR)加入某公司的【资产范围】——加入后系统自动认领所有命中的资产(现有+未来)。\n公司名唯一：company 不存在则新建，已存在则复用(只把范围并进去)。\nscope 一行一条，支持：根域名 / 单个 IP / CIDR 网段(如 1.2.3.0/24)。\n务必给 reason 说明归属依据(whois/证书/ASN 等)。\n护栏：拒绝裸 TLD 与过宽网段(IPv4<=/16、IPv6<=/32)，非法行会被跳过并在 errors 返回。", // i18n-allow: exact source-data match
  "add_hint": "把人类/主 agent 的战略提示挂到探索图，规划者下次生成意图时会读到它。\n★优先批量：多条提示放进 hints 数组一次提交（比逐条调用省往返）。返回 ids 数组，与 hints 等长同序（失败项 id=0，详情见 errors）。单条则省略 hints 直接给顶层 text。", // i18n-allow: exact source-data match
  "add_intent": "生成【探索方向】写入 frontier，并连入探索链路。意图是开放的探索方向，不是固定类型——用 summary 一句话自由描述要探索/验证/利用什么。\n★优先批量：一轮筛出的多个新方向放进 intents 数组一次提交（比逐条调用省往返）。返回 ids 数组，与 intents 等长同序（失败项 id=0，详情见 errors）。单条则省略 intents 直接给顶层 summary。", // i18n-allow: exact source-data match
  "add_task_hint": "给指定任务注入战略提示(该任务的 planner 下轮生成意图时会读到)。\n★优先批量：多条提示放进 hints 数组一次提交（返回 ids 数组，与 hints 等长同序，失败项 id=0）；单条则省略 hints 直接给顶层 text。", // i18n-allow: exact source-data match
  "create_custom_tool": "创建一个自定义工具(shell/command/script/http)。shell=bash 环境声明，只需 key+description+agents，无需 exec/schema。", // i18n-allow: exact source-data match
  "create_mcp": "创建一个 MCP 服务器(stdio/http)。创建后其工具需按 agent 可见性授权。", // i18n-allow: exact source-data match
  "create_skill": "创建一个新 skill(写 SKILL.md，agentskills.io 规范)。name 小写字母/数字/连字符。", // i18n-allow: exact source-data match
  "get_worker_output": "取某条意图(work)的最终输出结论。正常结束返回其总结；被终止(stopped)/异常的 work 返回其截至中止时的最后输出(terminated=true)。", // i18n-allow: exact source-data match
  "get_worker_trace": "查看某条意图(work)的【执行过程】（区别于 get_worker_output 只给最终结论）。三种用法：\n① 只传 intent_id → 返回该 work 每一步的摘要流（summary≤100字，含 step_id；只是动作轮廓，不含完整输出）；\n② intent_id + q → 只返回命中关键字的步骤摘要（在摘要和完整输出里都搜；仍只给 summary，要看内容用③）；\n③ intent_id + step_ids（最多5个）→ 返回这些步骤的完整内容(detail)。\n典型流程：先①/②定位可疑步骤的 step_id，再用③取其完整输出。不含思考(thinking)步骤。", // i18n-allow: exact source-data match
  "goal_met": "【立即结束整个任务】——仅当你确认任务的【全部目标都已真正达成、整体收官】时才调（注意是任务【整体】完成；仅仅达成了其中某一个目标/某一个 flag/某一个漏洞【不算】——那种情况用 prove_goal 标记该目标即可）。⚠️它不是用来“结束本轮规划”的：本轮没有新意图要派、或在等 worker 产出，都【直接结束本轮即可，不要调本工具】（0 个意图是完全正常的）。正常判定优先用 prove_goal 逐个证明目标；goal_met 只是绕过逐个证明、直接从全局收官的手段。", // i18n-allow: exact source-data match
  "graph_overview": "(探索链路图)探索态势蒸馏摘要：资产计数、无接口的站点、frontier、发现、hints(人类/主 agent 的战略提示，生成意图时须纳入)。规划时先调它。", // i18n-allow: exact source-data match
  "insert_assets": "发现新资产时立即批量插入资产到资产库。支持一次提交多种资产类型：root_domain/ip/subdomain/app/service/endpoint。\n每条资产的字段说明：\n• root_domain：domain(根域名, 必填)、icp(备案, 可选)\n• ip：ip(IP地址, 必填)、bound_domains([域名])、open_ports([{port,service}])\n• subdomain：domain(子域名, 必填)、record_type(A/AAAA/CNAME等)、record_value(记录值)、icp(可选)\n• app：app_name(应用名, 必填)、bundle_id(bundle id, 可选)、category、description、app_icp、company_id(归属企业 id, 可选)\n• service(http)：url(必填)、technologies([指纹])、status_code、content_length、page_title、favicon_mmh3、auth([{type,username,password,...}])、service_ip\n• service(other)：service_name(必填)、ip或domain(至少一个)、port(必填)、auth([...])\n• endpoint：url(必填)、method(必填)、params([{location,name,value,type}])、service_ip\nauth/technologies/params 都是【追加合并】(append)，不会覆盖原有值。\n返回：{results:[{index,id,type}], errors:[{index,error}]}", // i18n-allow: exact source-data match
  "kill_work": "终止一条正在运行的意图(work)。用于叫停跑偏/无意义的探索；被终止的意图标记为 stopped，不再自动重领。先用 get_worker_output 看看它在干嘛再决定。", // i18n-allow: exact source-data match
  "list_assets": "查询资产库。支持 DSL 表达式搜索、按 id/ids 直接取，分页。\nDSL 语法：field=value 模糊(ILIKE) | field==value 精确 | field!=value 排除 | port>80 数字比较 | 裸词=全文模糊。\n逻辑运算：AND / OR（关键字，AND 优先级高于 OR），括号分组。\n资产类型用独立的 type 参数过滤，DSL 里不含 type 字段。\n约束：未传 id/ids 时 dsl 必须非空——不允许无条件查询全部资产，必须带查询条件。\n字段一览：\n  domain      域名（根域名/子域名/服务域名）\n  root_domain 根域名（仅子域名/服务资产有）\n  ip          IPv4/IPv6 地址\n  url         完整 URL（服务/接口）\n  page_title  页面标题（HTTP 服务）\n  icp         ICP 备案号（根域名）\n  service_name 服务名称（非 HTTP 服务）\n  app_name    应用名称（app 类型）\n  method      HTTP 方法（接口类型，如 GET/POST）\n  service_type HTTP 服务类型：http|other\n  record_type DNS 解析类型（子域名，如 A/CNAME）\n  technology  指纹/技术栈（数组字段，= 模糊 == 精确）\n  port        端口号（整数，支持 > >= < <=）\n  status_code HTTP 状态码（整数，支持 > >= < <=）\n  company_id  归属企业 id（整数）\n  task_id     来源任务 id（整数）\n示例：status_code>=400 AND technology=shiro\n      method==POST AND url=/api/admin\n      icp=京 OR icp=沪\n      (port==80 OR port==443) AND technology=nginx", // i18n-allow: exact source-data match
  "list_companies": "列出资产库中的【企业/公司】及其资产范围(scope)与已归属资产数。用于查看有哪些公司、拿到 company_id（insert_assets 关联 app、list_assets 按 company_id 过滤时用）。可选 search 按公司名模糊过滤(不区分大小写)，留空返回全部。", // i18n-allow: exact source-data match
  "list_facts": "列【探索事实/结论】(紧凑：id+摘要+状态),即 worker 按意图探出的结论(含'端口关闭/不可注入'等否定结论)。详情用 node_detail(id)。漏洞看 list_findings。", // i18n-allow: exact source-data match
  "list_findings": "列【确认漏洞】(紧凑：id+task_id+intent_id+vulnclass+severity+摘要+状态)。task_id=该漏洞所属任务, intent_id=产生它的意图。这里只有漏洞,不含普通探索事实(那是 list_facts)。详情用 node_detail(id)。", // i18n-allow: exact source-data match
  "list_goals": "列出本任务的目标节点及其状态（open/met），用于判断是否达成。", // i18n-allow: exact source-data match
  "list_knowledge_categories": "列出知识库现有分类（全局 + 当前任务）。先看有哪些类，再用 search_knowledge 针对性检索。", // i18n-allow: exact source-data match
  "list_worker_traces": "列出本任务里【已跑过的 work（意图）】索引：intent_id + 一句话方向(summary) + 状态。你(worker)看不到探索图，用它来发现有哪些 work 值得翻看——再用 get_worker_trace(intent_id) 看其步骤、get_worker_trace(intent_id, step_ids=[...]) 取详情。只列已执行的(running/done/exhausted/blocked/stopped)，不含还没跑的 open。注意：你的任务边界仍是你领到的那条意图，看别的 work 只为复用观察/避免重复劳动。", // i18n-allow: exact source-data match
  "node_detail": "按 id 取某个【探索图节点】的完整内容(事实/发现/意图/目标：摘要 + 详情/证据/PoC)。仅限探索图节点 id(来自 list_facts / list_findings / graph_overview 的 recent_facts 返回的 id)。查【资产】请用 list_assets / asset_neighbors——资产 id 不是探索节点 id,不要传进来。", // i18n-allow: exact source-data match
  "pause_task": "暂停指定任务(停止其 planner/worker 循环)。", // i18n-allow: exact source-data match
  "prove_goal": "当你判断某个发现/事实证明了某个目标达成时调用：把证据节点连到目标节点，并标记目标 met。", // i18n-allow: exact source-data match
  "record_fact": "把探索【事实/结论】写入探索图，连到产生它的意图（intent_id）。用于记录探索结果——包括指纹/枚举等【正向结论】，和'端口关闭'/'参数不可注入'/'未发现登录入口'等【否定结论】。\n⚠️一次探索的多个观察要【汇总成一条事实】，不要拆成多条，可以合并成一条事实的就尽量用一条事实表示：summary=对本次结论的总结性一句话，detail=相关细节（可含多个具体项）。例：指纹意图→一条事实 {summary:'识别了 X 站点的技术栈与响应特征', detail:'nginx 1.25 / Vue3 / 200 / title=.. / body_len=..'}，而不是状态码、指纹、标题各记一条。一条意图通常只产出一条事实，拆太碎会让图谱无限膨胀。\n★facts 数组用于一次写多条【彼此不同】的结论（每条可省略 intent_id，默认用顶层 intent_id）。返回 ids 数组，与 facts 等长同序。\n⚠️只写你在工具输出里【真实看到】的结论，不要脑补。evidence 与 confidence 用来防止不准确的结论污染图谱：\n  · evidence=支撑本结论的【一行】关键证据（命令+最能证明的那一两行输出），**务必简洁**——细节已在 detail，这里不要再粘大段输出。\n  · confidence=observed（输出里直接看到）| inferred（据现象推断）。\n  · **否定结论**（不可注入/端口关闭/未发现入口等）尤其要给 evidence 并如实标 confidence——它会让规划者放弃这个方向，错的否定代价很大；只探了一次或证据弱，就标 inferred、别当铁案。", // i18n-allow: exact source-data match
  "report_finding": "发现漏洞、或证实暴露类风险时必须调用该工具!记录一个确认的漏洞、或已证实的暴露/信息泄露风险（未授权可达的敏感/管理/调试接口、Swagger/配置/备份公开、敏感数据泄露等——实际访问到且有响应证据即算已确认）。在任务上下文中 intent_id 必填（当前正在执行的意图 id）；在会话上下文中 intent_id 可不填。", // i18n-allow: exact source-data match
  "search_all_worker_traces": "在【本任务所有 work 的执行过程】里按关键字(q)检索——用于找回某个 worker 见过、却没写进 fact 的东西（某路径/token/报错等）。只返回命中步骤的摘要(summary≤100字)，每条带 intent_id；据此再用 get_worker_trace(intent_id, step_ids=[...]) 取完整内容。不含思考(thinking)步骤。", // i18n-allow: exact source-data match
  "search_knowledge": "检索知识库：全局通用知识(漏洞库/0day/技巧/方法论) + 当前任务专属资料(评分规则/授权范围/目标/检查项)。用自然语言描述你要找什么，返回最相关的知识片段。执行任务时应主动检索相关知识来指导方法选择与判定标准。", // i18n-allow: exact source-data match
  "spawn_task": "新建一个子任务并启动探索引擎，返回 task_id。用于把一件事(如一道题/一个目标)派成独立任务。parent_ref 可选：填当前编排关联的父任务 id 做父子关联。", // i18n-allow: exact source-data match
  "steer_work": "给一条正在运行的意图(work)实时注入纠偏指令，不打断它、不丢已有进展：worker 会在下一步动作前收到你的指令并据此调整。用于'别再走 X、聚焦 Y'这类【意图内】纠偏；若方向整个错了应改用 kill_work 再下新意图。建议先用 get_worker_output 看它在干嘛。", // i18n-allow: exact source-data match
  "traffic_get": "按 id 取一条已抓流量的请求/响应原文（过大会截断）。配合 traffic_search 用，避免重复 curl。", // i18n-allow: exact source-data match
  "traffic_search": "查询记录代理已抓取的目标流量（必须指定 host，可再按 URL 子串过滤）。仅返回极轻量索引(id/method/url/status/resp_len)，不含任何响应内容。默认只返回 3 条、每页最多 10 条；结果多时用 page 翻页（page=0 起）；要看某条的请求/响应原文用 traffic_get(id)。回看已访问资源、找端点先用它，避免重复 curl 同一 URL。", // i18n-allow: exact source-data match
  "update_custom_tool": "修改一个已有的自定义工具(按 key)。", // i18n-allow: exact source-data match
  "update_mcp": "修改一个已有的 MCP 服务器(按 id)。", // i18n-allow: exact source-data match
  "update_skill_file": "写/覆盖某个 skill 内的一个文件(默认 SKILL.md)。用于修改技能内容或加脚本/引用。", // i18n-allow: exact source-data match
  "get_task_graph": "读指定任务的探索图总览(同 graph_overview：资产计数/frontier/发现/覆盖等)，用 task_id 指定任务。", // i18n-allow: exact source-data match
  "get_task_worker_trace": "看指定任务里某个 work(意图)的执行过程：get_task_worker_trace(task_id, intent_id) 看步骤摘要；再带 step_ids=[...] 取那几步完整内容(一次≤5)。", // i18n-allow: exact source-data match
  "list_llm_profiles": "列出可用的 LLM 配置(profile)：id、名称、模型、格式、是否为当前激活配置。用 id 给 spawn_task 的 llm_profile_id 参数指定子任务专属 LLM（如侦察用便宜模型、利用用强模型）。不含 API Key。", // i18n-allow: exact source-data match
  "list_task_findings": "读指定任务的确认漏洞(含 flag/PoC；每条带 id/task_id/intent_id/vulnclass/severity/摘要/状态)，用 task_id 指定任务。", // i18n-allow: exact source-data match
  "list_task_worker_traces": "列出指定任务里跑过哪些 work(意图) + 各自步数，用于发现哪些 work 值得翻看(再用 get_task_worker_trace)。", // i18n-allow: exact source-data match
  "list_tasks": "列出所有任务(id/描述/目标/状态/运行时长/父任务/LLM 配置)，编排 agent 用它掌握全局、看哪些任务卡太久、各自用哪个 LLM。运行时长：运行中=创建→现在，终态=创建→最后活动(秒)。llm_profile：任务 planner/worker 用的配置名，(激活配置)=跟随全局激活。", // i18n-allow: exact source-data match
  "search_task_worker_traces": "在指定任务里按关键字搜索所有 work 的执行过程(返回命中步骤摘要 + intent_id)。", // i18n-allow: exact source-data match
};

const GROUPS: Record<string, string> = {
  "graph_overview": "inspect",
  "list_findings": "inspect",
  "list_facts": "inspect",
  "node_detail": "inspect",
  "list_goals": "inspect",
  "get_worker_output": "inspect",
  "get_worker_trace": "inspect",
  "search_all_worker_traces": "inspect",
  "list_worker_traces": "inspect",
  "list_assets": "inspect",
  "list_companies": "inspect",
  "add_intent": "record",
  "prove_goal": "record",
  "goal_met": "record",
  "report_finding": "record",
  "record_fact": "record",
  "add_hint": "record",
  "insert_assets": "record",
  "add_company_scope": "record",
  "kill_work": "control",
  "steer_work": "control",
  "search_knowledge": "knowledge",
  "list_knowledge_categories": "knowledge",
  "spawn_task": "task",
  "pause_task": "task",
  "add_task_hint": "task",
  "create_skill": "skill",
  "update_skill_file": "skill",
  "create_custom_tool": "customTool",
  "update_custom_tool": "customTool",
  "create_mcp": "mcp",
  "update_mcp": "mcp",
  "traffic_search": "traffic",
  "traffic_get": "traffic",
  "get_task_graph": "inspect",
  "get_task_worker_trace": "inspect",
  "list_llm_profiles": "llmProfiles",
  "list_task_findings": "inspect",
  "list_task_worker_traces": "inspect",
  "list_tasks": "inspect",
  "search_task_worker_traces": "inspect",
};

/** UI-only summary for unchanged built-in descriptions. Never use for model input or editing. */
export function systemToolDisplayDescription(tool: Tool, t: TFunction): string {
  const guide = systemToolDisplayGuide(tool, t);
  return guide ? guide.split(".")[0].trim() : tool.description;
}

export function systemToolDisplayGuide(tool: Tool, t: TFunction): string | null {
  const group = GROUPS[tool.key];
  if (!tool.system || !group || tool.description !== DEFAULT_DESCRIPTIONS[tool.key]) return null;
  return t(`systemToolDetails.${tool.key}`, {
    defaultValue: t(`systemToolGuides.${group}`, { defaultValue: tool.description }),
  });
}
