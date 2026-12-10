# AntiFox 二次开发说明

> 本文档记录在原版 AntiFox 之上的**二次开发（二开）**内容：改了哪些需求、动了哪些源码、
> 怎么改的、过程中踩了哪些坑。
>
> 基线版本：`b8d7510`（fix: 修构建文档缺目录 + 澄清授权使用口径）
> 二开周期：2026-11-20 ~ 2026-11-27
> 改动规模：66 个文件修改（+4,426 / −1,185）、44 个新文件（约 7,443 行）
> 其中 Go：+3,267 / −919；前端：+1,128 / −263
> （44 个新文件中含 4 个调试遗留，见 §8 待清理）

---

## 目录

1. [二开背景与目标](#一二开背景与目标)
2. [新增需求清单](#二新增需求清单)
3. [源码结构与改动分布](#三源码结构与改动分布)
4. [核心设计说明](#四核心设计说明)
5. [开发过程与踩坑记录](#五开发过程与踩坑记录)
6. [构建与部署](#六构建与部署)
7. [验证与测试](#七验证与测试)
8. [遗留问题](#八遗留问题)

---

## 一、二开背景与目标

原版 AntiFox 是**单目标、单任务、单空间**的渗透测试系统：一个进程同时只推进一条主线，
资产、漏洞、事实都挂在同一个库里。实际用它做集团级 SRC（面向腾讯这类多主体、多根域、
上万个资产的目标）时暴露了三类硬伤：

| 硬伤 | 具体表现 |
|---|---|
| **无法并行** | 一个集团往往要先摸几十个根域，单线推进 9 小时还在同一条线上打转 |
| **无跨任务记忆** | 任务删了、重置了，之前积累的线索全丢；同一个"条件不具备"的线索被反复重新发现 |
| **无优先级** | 3 万条资产平铺，规划者不知道先打哪个，"哪个值钱"全靠模型现读现猜 |

二开围绕这三条展开，核心是把原版**单线工具**改造成**多空间并行的情报平台**。

### 三个设计原则

1. **空间是唯一隔离边界** —— 一个集团 = 一个空间。换空间就是换目标，资产/线索/漏洞/工作目录全部隔离，不串味。
2. **结论与资产分离** —— 资产走资产图（机器可查、可排序），结论走空间记录（人可读、跨任务留存）。
3. **质量优先于省 token** —— 省的是噪音（重复历史、逐条明细、过期工具结果），绝不省判断依据（分层摘要、失败来源、参数名、认证类型、事实、payload）。

---

## 二、新增需求清单

共 10 个主题，按依赖顺序排列。

### 1. 多空间（研究空间）隔离体系

**需求**：同一实例内并行推进多个集团目标，彼此数据、工作目录、抓包、代理全部隔离。

**实现**：

- 新增 `spaces` 表 + 全局 `space_id` 外键，所有业务表（tasks / assets / findings /
  research_records / coverage / intercept / conversations / knowledge / traffic）按空间分区。
- 每个空间独立目录 `<data>/spaces/<id>/`，recon 产物、抓包、代理配置互不可见。
- HTTP 层强制空间作用域：`X-Space-ID` 请求头 → `withResearchSpace` 中间件 →
  `requestSpaceID()`。研究类接口**没有**空间头直接 400，绝不回退到"全局活动任务"
  （避免 A 集团的数据被 B 集团的请求读到）。
- DB 连接层做 `ForSpace(id)` 作用域包装，SQL 自动带 `space_id` 过滤。

**关键源码**：`db/spaces.go`(467) `db/space_scope.go`(20) `server/spaces.go`(562)
`server/space_scope.go`(146) `traffic/spaces.go`(309) `db/asset_spaces.go`(79)
`db/spaces_schema.sql`(303)

### 2. 情报闭环：线索 / 半条链 / 条件激活

**需求**：把"当前条件不具备、但有价值"的东西存下来，等条件满足时自动浮出来——
这是用户明确提出的核心洞察：

> works 将一些当前条件没办法利用的方向放入空间维度，然后规划者在后续的测试进度下
> 发现了之前没办法利用但是现在条件满足了 可以利用了的漏洞。

**实现**：

- `research_records` 扩展两种结论类型：
  - `chain`（半条链）：已打通哪几步、还缺什么、下一步接哪
  - `clue`（线索）：影子资产、悬空 CNAME、同款系统、未验证入口
- 两个阻断字段区分"等外部"和"欠内部"：
  - `blocked_by`（JSONB）：缺外部条件（凭据/出口 IP/API key/人工授权）→ 挂起不动
  - `remaining`（JSONB）：欠当前任务没干完的活（剩余 N 个 /24）→ 立刻接着干
- `ActivatableClues(limit)` 查询：把 `open` + 有 blocked_by 的线索按"有阻断优先"排序列出，
  注入规划者态势，条件一旦满足就能看到。
- 记录版本化：`research_record_revisions` 保留每次修改，`manually_edited` 标记人工改动不被覆盖。

**关键源码**：`db/research.go`(413) `server/research_tools.go`(148) `db/spaces.go`

### 3. 资产优先级 P0–P4 与打分引擎

**需求**：3 万条资产必须能排出"先打哪个"。移植备份工具 `src_triage_cli.py` 的评分口径。

**分层**：

| 档位 | 分数 | 含义 |
|---|---:|---|
| P0 | ≥80 | 最可能出洞（管理后台/测试环境/支付） |
| P1 | ≥60 | 业务面 / 需认证 |
| P2 | ≥35 | 普通业务面 |
| P3 | <35 | 能访问但不值得花精力 |
| **P4** | — | **需绕过/Fuzz 才能打**（403/404/410/5xx/空白页） |

**P4 的特殊性**（二开后半程重定义，详见 §5 踩坑）：

> P4 不是"打不动"，而是**打法档**。这类面常规业务测试进不去，必须先绕过或 Fuzz 把被遮挡的
> 真实业务挖出来。遮挡本身往往说明后面是一整套业务系统，**比普通 P2 更容易出洞**。

因此 P4 保留基础价值分 + 叠加"绕过收益"权重（403 +30 / 5xx +20 / 空白页 +15 / 404 +10），
用于池内排序：`/admin` 的 403(85) 必须排在随机路径 404(10) 前面。

**打分维度**（移植自原脚本）：

- 系统类型基础分：权限面 35 / 业务系统 35 / 数据面 25 / 登录 20 / 注册 20 / API 20 / 有疑点 20 / 低价值 −40
- 组合加成：登录+权限 +20、登录+业务 +20、API+业务 +15 等 6 组
- 额外加权：测试环境 +25、可访问管理后台 +15、非标端口 +10
- 提档修正：401 且 service → 提到 P1；有 auth 记录 → 提到 P1

**打分时机**：**入库时同步打分**（不是事后回填）。`assets_payload.py` 逐条调用
`score_asset()`，`insert_assets` 落库即带 priority + priority_score，规划者立刻可排序。
`backfill_priority.py` 只用于补救历史数据。

**关键源码**：`data/recon/bin/priority_score.py`(234) `data/recon/bin/assets_payload.py`
`data/recon/bin/backfill_priority.py` `db/asset_dsl.go` `agent/tools_insert.go`

### 4. 覆盖度与复核（review）体系

**需求**：规划者要能判断"P0 清零了没"，而不是靠感觉；同时要能解释"这条资产测过没有、结果如何"。

**实现**：

- `assets` 增加 `reviewed_at`（测过的时间）+ `review_result`
  （`vuln` 有洞 / `clean` 无洞 / `unreachable` 未测透 / `skipped` 跳过）。
- **宽松口径**：意图跑完就算测过，不要求必须写出 finding——否则没洞的资产永远挂在"未测"，
  P0 永远清不了零。
- **但不宽松到失真**：`blocked`（429 限流/网关超时/模型错误）**不标记**，因为资产压根没被碰过，
  标记了会造成"假清零"（详见 §5 踩坑）。
- `coverage_progress` 只读工具：按 P0–P4 输出 总数/未测/有洞/无洞/不可达，P0 有未测时给 ⚠️。
- `coverage` 表：按 `root_domain × 9 个信息收集层`（passive/dns/brute/probe/js/dir/wayback/fofa/assets）
  记录覆盖状态与重试时间，避免重复撒网。

**关键源码**：`db/coverage.go`(293) `db/asset_dsl.go` `agent/tools_insert.go`
`server/engine.go`（`markIntentsAssets`）

### 5. 每空间并发调度

**需求**：原版 `workers` 是"每任务几个 worker"，多任务时并发数 = 任务数 × workers，**无上限**。
实际要的是**每空间**上限。

用户原话：

> 如果我设置 3 个，就是每个空间最多 3 个 works 同时；如果设置是 2 个，那就是每个空间两个。

**实现**：

- `Engine.spaceSlots sync.Map`：`spaceID → chan struct{}`，容量 = 配置的 `workers`，惰性创建。
- **先抢槽位再领意图**（顺序很关键）：若先 claim 再等槽位，意图会被"占着不动"
  （owner 已写但没执行），表现为状态长期停在 running、UI 像空跑。
- 执行体抽成独立方法 `runOneIntent`，用 `defer releaseSpaceSlot` 统一兜住 5 条退出路径
  （暂停/收尾/任务完成/被 kill/空闲）。漏放一处就等于永久漏一个并发额度，同空间任务会逐渐饿死。
- 每个任务仍保留自己的 `workers` 条 loop，槽位只卡"实际执行"，保证后启动的任务不会饿死。

**关键源码**：`server/engine.go`（`spaceSlot` / `acquireSpaceSlot` / `releaseSpaceSlot` / `runOneIntent`）

### 6. 重启恢复

**需求**：服务重启后，所有未完成的渗透任务要自动继续，而不是等用户逐个点开。

**实现**：

- 原版只恢复"当前活动任务"（`ActiveTask()`），其他任务静默停摆。
- 改为遍历 `LoadExisting()` 恢复**所有未终态、未暂停**的任务；用户主动暂停的不动。
- 同时重置残留 `running` 意图为 `open`（无活进程持有），避免永久卡住。

**踩坑**：`LoadExisting()` 会把任务放进 manager map，**第二次调用返回空数组**——
重启恢复循环拿到空列表，`restored=0`，日志里什么都没有。改为复用首次加载结果。

**关键源码**：`server/server.go`

### 7. 数据看板（总览）

**需求**：在「研究空间」之上加一个跨空间总览，一眼看到所有空间的进度。

**实现**：

- 后端 `GET /api/overview/global` → `db.GlobalOverview()`：逐空间聚合后累加
  （空间数量是个位数，比拼巨型 SQL 更易读，也避免三表 join 笛卡尔积）。
- 指标：空间数 / 资产总数 / 已测试 / **未测 P0**（渗透进度最关键单一指标）/ 确认漏洞 /
  运行中任务 / 线索 / 半条链；每空间卡片含覆盖率进度条 + 各档剩余 + 最近 20 条漏洞。
- **刻意不拉明细**：资产动辄三万条，看板若带明细一起拉会把浏览器拖死。
  接口只返回 count 类聚合（几 KB）。

**关键源码**：`db/spaces.go`（`GlobalOverview`）`server/spaces.go`（`globalOverview`）
`web/src/app/(main)/overview/page.tsx`(311)

### 8. 前端多标签页空间隔离

**需求**：复制标签页时能并排看两个不同空间。

**根因**：空间选择存在 `localStorage`（同源共享）+ 监听 `storage` 事件（跨标签页广播），
导致 B 页切换空间，A 页立刻被同步成同一个。

**实现**：改用 `sessionStorage`（每标签页独立），移除跨页 `storage` 监听，只保留本页内
自定义事件同步；兼容迁移旧的 localStorage 值。

**代价**：关浏览器后不记得上次空间（需重选）——换取多标签页并行。

**关键源码**：`web/src/hooks/use-space.ts`

### 9. 信息收集（recon）工具链与 agent

**需求**：把备份项目 `/root/restore-20261124/claude/` 的 src-recon 能力整合成平台原生工具。

**实现**：

- 新增 agent 角色 `recon`（信息收集，assistant 类，只收集不测漏洞）。
- 14 个 recon 自定义工具，全部 `command` 类型，绑定给 `recon` / `worker` / `pentest`：

  ```
  recon_scope  recon_sweep  recon_priority  recon_passive_subs  recon_dns
  recon_bruteforce  recon_probe_http  recon_favicon  recon_fofa
  recon_wayback  recon_js  recon_dir  recon_diff  recon_to_assets
  ```

- 16 个纯 Python 3 标准库脚本（`data/recon/bin/`），不依赖 httpx/nmap/ksubdomain：
  `scope / passive_subs / dns_check / sub_bruteforce / probe_http / favicon_hash / fofa_query /
  wayback_paths / js_harvest / dir_probe / diff / recon_sweep / recon_common /
  assets_payload / priority_score / backfill_priority`
- skill `src-recon` 安装到 `data/skills/`，绑定 4 个 agent（worker/auto/pentest/recon）。

**关键源码**：`data/recon/apply.py`（工具注册）`server/recon_tools.go`(81)
`data/skills/src-recon/SKILL.md`

### 10. Token 优化（上下文压缩）

**需求**：省 token 但保证质量。

**实现**：

- `compactableTools` 白名单 **8 → 25**：原版只覆盖 claude-code 的 8 个文件/shell/web 工具，
  本平台的 `list_assets` / `list_facts` / `recon_*` 等只读查询工具**都不在里面**，
  MicroCompact 清不掉，AutoCompact 又 tripped 后上下文直接爆掉。
  实测：一次信息收集任务里 `list_assets` 调用 887 次×1.6 万字符、`list_facts` 190 万字符。
- 新增 `emergencyKeepToolResults = 24`：硬兜底清最老工具结果时保留更多近期判断依据。
- 自定义工具输出做**结构化剪枝**而非硬截断：保留 `##COVERAGE##` 协议行、`[N/M]` 摘要行、
  失败标记，只丢中间过程。预算 14000 字符。

**关键源码**：`engine/compaction/compaction.go` `server/customtool.go`

---

## 三、源码结构与改动分布

### 后端新增（Go）

| 文件 | 行数 | 职责 |
|---|---:|---|
| `server/spaces.go` | 562 | 空间 CRUD、总览、记录/关系 HTTP API |
| `db/spaces.go` | 467 | 空间/记录的 DB 层 + `GlobalOverview` |
| `db/research.go` | 413 | 记录 CRUD、版本、`ActivatableClues` |
| `db/coverage.go` | 293 | 覆盖度账本（9 层 × 根域） |
| `traffic/spaces.go` | 309 | 抓包按空间分区 |
| `server/space_scope.go` | 146 | 空间作用域中间件 |
| `server/research_tools.go` | 148 | `save_research` 等 agent 工具 |
| `db/asset_spaces.go` | 79 | 资产按空间归并 |
| `server/recon_tools.go` | 81 | recon 工具注册/调用 |
| `db/space_scope.go` | 20 | `ForSpace(id)` 作用域包装 |
| `agent/space.go` | 14 | 空间上下文注入 |
| `agent/space_proxy.go` | 33 | 空间级代理配置 |
| `agent/research_dir.go` | 15 | 空间工作目录解析 |

### 数据层

- `db/spaces_schema.sql`（303 行）：`spaces` / `research_records` / `research_record_revisions` /
  `research_relations` / `coverage` + 优先级与复核相关列与索引。
- `db/asset_spaces_schema.sql`：资产空间归并。
- `db/schema.sql`（修改）：主 schema 加 `space_id`。

### 前端新增

| 文件 | 行数 | 职责 |
|---|---:|---|
| `function/research/page.tsx` | 1,471 | 空间维度页（总览/线索/半条链/发现/关系） |
| `app/(main)/overview/page.tsx` | 311 | 跨空间数据看板 |
| `app/(main)/spaces/page.tsx` | 238 | 研究空间列表/增删改 |
| `app/(main)/spaces/detail/page.tsx` | 30 | 已合并进空间维度，仅做跳转 |
| `_components/function-bar.tsx` | — | 空间内功能栏 |

### 前端修改（主要）

`dashboard/page.tsx`（空间参数支持、资产节点口径）
`function/assets/page.tsx`（优先级徽章、复核状态、app 标签、口径修正）
`function/tasks/page.tsx`、`tasks/detail/_tabs/sessions-tab.tsx`（意图序号展示）
`_components/sidebar/app-sidebar.tsx`（总览入口）
`lib/spaces-api.ts`、`lib/types.ts`、`i18n/locales/{zh-CN,zh-TW,en-US}.json`

### 脚本工具链

`data/recon/apply.py` —— 一键注册 14 个工具 + skill 绑定 + 自检输出
`data/recon/bin/*.py` —— 16 个纯标准库脚本

---

## 四、核心设计说明

### 4.1 双图 + 空间记录

```
资产图 (assets / exploration graph)  ←→  机器可查、可排序、可统计
        ↓ 触发器镜像（已停用）
空间记录 (research_records)         ←→  人能读、跨任务留存、带阻断条件
```

**重要变更：镜像触发器已停用。** 原设计用 DB 触发器把资产/探索节点自动镜像成
`research_records`，结果空间记录被 3 万条资产镜像淹没（31,546 条），结论层完全不可读。
清理后只保留人写的结论（线索/半条链/发现），资产查询走资产图。

回滚方式：从 `research_records_mirror_archive` 回插 + `ALTER TABLE ... ENABLE TRIGGER`。

### 4.2 Agent 角色分工

| key | 角色 | 是否进任务引擎 |
|---|---|---|
| `goals` | 目标拆解 | 否 |
| `planner` | 规划 | ✅ 派意图 |
| `mainagent` | 主（人机接口） | 否 —— **只注入提示/意图，不调度** |
| `worker` | 执行 | ✅ 领意图执行 |
| `auto` | 通用助手 | 否 |
| `pentest` | 渗透测试 | 否（能力型） |
| `recon` | 信息收集 | 否（能力型） |

关键认知：**只有 planner + worker 真正跑任务**。custom recon agent 只在对话里可见、
不会进任务引擎，这是设计而非 bug。

### 4.3 意图生命周期

```
planner 派意图 → worker claimNext 领走 → 执行
   ↓
done       正常完成
exhausted  撞步数上限/运行超时（测了但没测透，值得再派）
blocked    出错/外部条件不具备
stopped    被 kill 或任务完成
```

终态直接决定资产标记：`done` → clean，`exhausted` → unreachable，`blocked` → **不标记**。

---

## 五、开发过程与踩坑记录

按时间线（文件 mtime 佐证）。

### 阶段一：空间骨架（11-20 ~ 11-25）

搭 `spaces` 表、空间作用域中间件、空间工作目录、抓包隔离。
整合备份的 src-recon skill 与 recon 工具链。

**坑**：内置工具种子用 `ON CONFLICT DO NOTHING`，老库永远不会拿到新绑定。
→ 新增 `bindToolToAgentOnce` 迁移机制，按版本号补绑定（`bind_list_assets_to_planner_v1` 等）。

### 阶段二：情报闭环 + 覆盖度（11-26）

`research_records` 加 `blocked_by` / `remaining`，`coverage` 表落地 9 层账本，
`##COVERAGE##` 协议让 worker 结构化回报。

**坑**：镜像触发器把 3 万条资产灌进空间记录，结论层不可读。
→ 停用触发器 + 归档 31,546 条 + 删镜像行。备份 `/tmp/research_records_backup.sql`（84MB）。

### 阶段三：优先级与复核（11-27 上半）

移植打分脚本、资产加 priority/reviewed_at/review_result、`coverage_progress` 工具、
前端优先级徽章。

**坑 1 —— `sql: expected 37 destination arguments in Scan, not 36`**
`assetSelectCols` 加列时用 `strings.Replace` 盲替换，导致 `COALESCE(review_result,'')` 重复一次。
**症状是整个资产页显示"暂无数据"**——所有资产查询全部 Scan 失败。4 处 SELECT 必须同步。

**坑 2 —— planner `unknown tool "list_assets"`**
工具绑定存在 DB 的 `agents` JSONB 里，种子只跑一次。老库的 planner 从来没绑过 `list_assets`，
规划者想查 P0 清单却无工具可用 → 任务 5 卡死 9 小时。补迁移后修复。

**坑 3 —— planner 用 `dsl="priority==P0, reviewed==no"` 查出 0 条**
`reviewed` 是独立参数不是 DSL 字段。写进 dsl 会拼出不存在的列，查不到任何东西。
修正 4 处 prompt 措辞。模型后来自己也纠正了，但 prompt 必须改。

**坑 4 —— 429 限流导致"假清零"**
意图因 `429 routing_cooldown` 失败 → state=blocked → 被错误映射成 `unreachable` →
10 个 P0 资产被永久标记"已测"。这些资产会假装清零，实际一条没打。
→ `blocked` 一律不标记，并回滚已污染的 10 条。

### 阶段四：并发与恢复（11-27 下半）

每空间槽位、重启恢复全部非终态任务、数据看板、多标签页隔离。

**坑 5 —— 槽位顺序**
先 claim 后等槽位 → 意图被占住不执行，UI 看起来空跑。必须**先抢槽位再 claim**。

**坑 6 —— `LoadExisting` 调用两次**
第二次因任务已在 map 中返回空数组，重启恢复拿到空列表，`restored=0` 且无日志。
→ 复用首次结果。

### 阶段五：P4 语义重定义（11-27 晚）

用户指出 P4 理解反了：P4 不是"打不动直接跳过"，而是"需要绕过/Fuzz 才能打，反而容易出洞"。

**修正内容**：

1. P4 不再分数归零，改为 `基础价值分 + 绕过收益权重`，池内可排序
2. planner 从"P4 直接跳过"改为"P4 不能跳过，派绕过类意图"
3. worker 增加按状态分列的具体绕过手法表
4. UI 徽章从灰色删除线改为紫色 + tooltip

**同时发现并修复三个打分缺陷**：

| 缺陷 | 现象 | 修复 |
|---|---|---|
| 子串匹配误判 | `picasso` 含 `sso` → 被算成登录+权限面，85 分排 P4 榜首；同类：`capital`/`rapid` 含 `api`、`device` 含 `dev`、`latest` 含 `test`、`profile` 含 `file`、`steam` 含 `team` | 改前缀/后缀匹配 + 碰撞词黑名单 |
| 驼峰不切词 | `getSsoLoginUrl` 的 `sso`/`login` 识别不到，SSO 接口被降 P3。根因两层：`split_tokens` 不拆驼峰；`score_asset` 提前 `.lower()` 让拆分失效 | 两处都修 |
| 支付品牌词漏判 | `tenpayglobal` 的 `pay` 在中间，前后缀匹配不到 → 支付网关降 P2 | 显式补 tenpay/alipay/unionpay 等 8 个品牌词 |

回填后 P0 190→186，仅 13 条降级且均属合理降级。两空间实测分布：

| 空间 | P0 | P1 | P2 | P3 | P4 | 合计 |
|---|---:|---:|---:|---:|---:|---:|
| 腾讯src (3) | 186 | 411 | 1,801 | 23,112 | 4,356 | 29,866 |
| wolt (4) | 6 | 11 | 39 | 640 | 386 | 1,082 |

P4 池内排序实测（腾讯空间未测 P4 前 5）：

```
100  403  https://staging.themes.pay.riotgames.com     ← 支付+预发+403
100  403  https://xsso.riotgames.com                   ← SSO 被挡
100  403  https://mq.api.unipay.qq.com                 ← 支付 API 被挡
100  500  https://test-na-bfc-shopping.tencent.com     ← 测试环境商城 5xx
100  200  http://sandbox.api.unipay.qq.com:8080        ← 沙箱支付 API 空白页
 45  404  https://prepayconsole.cloud.tencent.com.cn   ← console 404，值得 fuzz
 10  404  https://tj-healthopen.tengmed.com            ← 随机路径 404，最后打
```

### 坑总览

| # | 症状 | 根因 | 教训 |
|---|---|---|---|
| 1 | 资产页全空 | Scan 列数不匹配 | 4 处 SELECT 必须同步；改列用 serena 别盲替换 |
| 2 | planner 无工具 | 种子 `ON CONFLICT DO NOTHING` | 老库要显式迁移 |
| 3 | 查 0 条 | 把独立参数当 DSL 字段 | prompt 与工具签名要对齐 |
| 4 | 假清零 | blocked 被当 unreachable | 基础设施故障 ≠ 测过 |
| 5 | 意图空跑 | 先 claim 后等槽位 | 资源要先抢后取 |
| 6 | 恢复 0 任务 | `LoadExisting` 幂等陷阱 | 读一次复用结果 |
| 7 | 误判 admin 站 | 子串匹配 | 用前后缀 + 黑名单 |
| 8 | SSO 被降级 | 驼峰丢失 | 切词前不要 lower |

---

## 六、构建与部署

### 编译顺序（必须先停服务）

```bash
cd /root/restore-20261124/erkai/antifox

# 1. 停服务（避免编译期间改动二进制被占用/写坏）
systemctl stop antifox

# 2. 前端静态导出
cd web && NEXT_EXPORT=1 npx next build && cd ..

# 3. 产物拷进内嵌目录
rm -rf server/webui/dist && mkdir -p server/webui/dist
cp -a web/out/. server/webui/dist/

# 4. 编译带内嵌前端的后端
CGO_ENABLED=0 /usr/local/go/bin/go build -tags embedui -o antifox.new ./cmd/antifox
mv antifox.new antifox && chmod +x antifox

# 5. 启动
systemctl start antifox
curl -s http://127.0.0.1:3001/api/health
```

### 运行环境

| 项 | 值 |
|---|---|
| 监听 | `127.0.0.1:3001` |
| 数据目录 | `/root/restore-20261124/erkai/antifox/data` |
| 数据库 | PostgreSQL（库名 `antifox`，用户 `antifox`） |
| 抓包代理 | `127.0.0.1:8788` |
| LLM 网关 | `agent2api.service` `:3065` |

### 内存注意

机器 3.8G 无 swap。`next build` 峰值约 1.5G，编译前建议先停服务并确认可用内存 ≥1G。

---

## 七、验证与测试

```bash
# Go 单元测试（5 个包）
/usr/local/go/bin/go test ./agent/... ./db/... ./server/... ./engine/... -count=1
```

二开新增测试文件：

共 15 个新增测试文件：

| 文件 | 覆盖 |
|---|---|
| `agent/priority_e2e_test.go` | `TestInsertAssetsAcceptsPriority`、`TestPrioritySetCoversAllLevels` |
| `agent/asset_type_validation_test.go` | 资产类型字段错位校验 |
| `agent/intent_cap_test.go` | 意图步数上限 |
| `agent/space_proxy_test.go` / `agent/research_dir_test.go` | 空间代理、工作目录解析 |
| `db/spaces_test.go` / `db/asset_spaces_test.go` / `db/business_spaces_test.go` | 空间隔离与校验 |
| `db/research_spaces_integration_test.go` | 记录跨空间隔离（需 PG，无库则跳过） |
| `db/intercept_spaces_test.go` | 拦截数据空间隔离 |
| `server/spaces_test.go` / `server/coverage_parse_test.go` | 空间 API、覆盖度行解析 |
| `traffic/spaces_test.go` / `intercept/intercept_spaces_test.go` | 抓包/拦截空间隔离 |
| `engine/compaction/compaction_verify_test.go` | 压缩白名单 |

### 优先级回填（历史数据）

```bash
PGPASSWORD=... python3 data/recon/bin/backfill_priority.py --space 3 --dry true   # 先看分布
PGPASSWORD=... python3 data/recon/bin/backfill_priority.py --space 3             # 实写
```

---

## 八、遗留问题

### P1 · 测试手机号硬编码进 skill（见 [OPEN-ISSUES.md](./OPEN-ISSUES.md) ISSUE-001）

备份规则 `sms-verification-safety.md` 把"唯一指定测试手机号"写死成一个真实号码，
改写 skill 时保留了这行。号码现已扩散到 25 个 transcript + 6 条 DB 记录。
待决策：抽成占位符 / 删掉 / 只清理扩散数据。

### P2 · 空间维度页面的资产/接口/参数标签变为空

镜像触发器停用后，这三个标签不再有数据（原本靠镜像行）。应改为展示资产图统计 +
跳转资产页，并把「线索/半条链」提为主标签。

### P2 · `graphOverviewData` 未瘦身

原计划减 token，实测不是主要 token 来源（主因是 AutoCompact tripped），暂缓。

### P3 · 覆盖度账本未注入 system prompt

规划者必须主动调 `recon_ledger` 才看得到，容易忘。

### 待清理的临时文件

`i1049/`、`chunk_urls.txt`、`netreq.txt`、`netreq_all.txt` —— 调试遗留，可删。

---

## 附录：文件清单

### 新增（44）

```
OPEN-ISSUES.md  RESEARCH_SPACES.md
agent/space.go  agent/space_proxy.go  agent/research_dir.go
db/spaces.go  db/research.go  db/coverage.go  db/asset_spaces.go  db/space_scope.go
db/spaces_schema.sql  db/asset_spaces_schema.sql
server/spaces.go  server/space_scope.go  server/research_tools.go  server/recon_tools.go
traffic/spaces.go
+ 15 个测试文件
web/src/app/(main)/spaces/{page,detail/page}.tsx
web/src/app/(main)/overview/page.tsx
web/src/app/(main)/function/research/page.tsx
web/src/app/(main)/_components/function-bar.tsx
```

### 修改（66，主要）

```
agent/{planner,worker,tools,tools_insert,mainagent,chat,provider}.go
db/{assets,asset_dsl,exploration,tasks,findings,intercept,knowledge,schema.sql}.go|sql
server/{engine,server,manager,dto,customtool,orchestration,assets,assembly}.go
engine/compaction/compaction.go  engine/llm/{provider,retry,openai}.go
traffic/traffic.go  intercept/intercept.go  report/aigen.go
web/src/**（dashboard / assets / tasks / sidebar / layout / i18n ×3 / types）
```

> `data/recon/**` 与 `data/skills/**` 属运行期数据，未纳入 git。
