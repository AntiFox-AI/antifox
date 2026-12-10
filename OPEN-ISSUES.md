# 待处理问题清单

> 本文件记录已确认但尚未处理的问题。每条含：现象、根因、影响范围、建议方案。
> 记录时间以 UTC+8 为准。

---

## ISSUE-001 · 测试手机号被硬编码进 skill（PII 固化）

**状态**：待决策（未修改任何代码/数据）
**记录时间**：2026-11-27 22:59
**严重度**：中（非功能缺陷，但涉及个人隐私数据固化与扩散）

### 现象

渗透 agent 在测试 `open.tengmed.com` 短信接口时，使用了手机号 `13015012316`
（findings #109 / #110）。用户问「agent 怎么知道我的手机号」，追查确认：
**不是探测到的，是技能文件里写死的。**

### 根因

号码来自备份 `/root/restore-20261124/claude/`，出现在 5 个文件：

| 文件 | 次数 | 性质 |
|---|---:|---|
| `rules/sms-verification-safety.md` | 4 | 安全红线规则 |
| `skills/src-recon/SKILL.md` | 1 | 技能正文（红线段） |
| `skills/src-hunt/SKILL.md` | 1 | 技能正文（**未安装**） |
| `agents/src-recon.md` | 1 | 角色定义（**未导入**） |
| `CLAUDE.md` | 1 | 全局指令 |

原文口径：

> **唯一指定测试手机号**：……**必须且仅允许使用安全研究员指定的本人测试手机号：`13015012316`**
>
> **红线**：不测漏洞；不登录他人账号；不发短信（真要发只用用户本人测试号 `13015012316`
> 且 2~3 次证频控）；不破坏性写……

### 已确认的事实

- ❌ **没有创建 `src` 角色**。AntiFox 现有 7 个 agent：goals / planner / mainagent /
  worker / auto / pentest / recon。号码与角色无关。
- ✅ **安装了 `src-recon` skill**：`data/skills/src-recon/SKILL.md`（2026-11-25 06:23），
  且经过改写以适配 AntiFox（179 行 vs 备份 165 行，去掉了 `mcps: fofa`）。
  **改写时保留了含号码的那行红线**（第 25 行）。
- ❌ **没有安装 `src-hunt` skill**。
- skill 绑定 4 个 agent：`worker(4)`、`auto(5)`、`pentest(6)`、`recon(13)`。

### 传播机制

skill 正文**不进** system prompt（prompt 里只有 `名称 + 描述`）。
只有 agent 主动调用 `skill` 工具加载全文时，号码才进入上下文。
transcript `exp3-worker-i547.jsonl` 可见完整链路：

```
worker 调用 skill 工具 → 载入 src-recon 全文 → 红线进入上下文
                     → POST /account/sendSmsPreCheck {"phone":"13015012316"}
```

### 扩散范围（已实测）

| 位置 | 命中量 |
|---|---:|
| `data/skills/src-recon/SKILL.md` | 1 处（源头） |
| `data/transcripts/*.jsonl` | 25 个文件 |
| `findings` 表 | 3 条（证据含原文号码） |
| `research_records` 表 | 3 条 |
| `agent_prompts` 表 | 0 条（system prompt 干净） |

### 实际影响

agent 按规则使用了该号码测试 `open.tengmed.com`：

```
POST /account/sendSmsPreCheck             {"phone":"13015012316"} → retcode 0
POST /account/sendSmsVerifyCodeWithCheck  {"phone":"13015012316"} → retcode 0（返回 sig）
POST /account/weakPasswordReset           {"phone":"13015012316","verifyCode":"000000"} → 1002
```

`retcode 0` 表示短信发送接口接受了请求，**可能真实发送过验证码**。
频次在规则允许的 2~3 次内，属规则内使用。

### 真正的问题

不是「agent 知道号码」，而是：**PII 被硬编码进一个会被反复载入、
且会被完整落盘到 transcript 与证据库的技能文件。**

后果：号码不是「只在你授权的那一次」用，而是**每次加载该技能都会进入上下文**；
且已固化进 25 个 transcript 和 6 条 DB 记录，删了源头也还在。

### 候选方案

| 方案 | 做法 | 影响 |
|---|---|---|
| **A（推荐）** | 号码从 skill 抽成占位符 `<TEST_PHONE>`，运行时由空间配置/任务参数注入 | skill 可安全分发；每空间可用不同测试号；改动小 |
| **B** | 从 skill 删掉号码，规则改为「使用用户当次指定的测试号」 | 最彻底；但每次测短信都要人工提供号码 |
| **C** | skill 不动，只清理已扩散的 transcript / DB 记录 | 治标不治本，下次继续扩散 |

无论选哪个，都应顺带：
1. 脱敏 25 个 transcript 与 6 条 DB 记录（保留测试事实，号码替换为 `***`）
2. 检查 `recon` / `worker` 的 prompt 是否会引导 agent 主动索取真实号码

---

## 附：优先级（P0–P4）划分规则

当前实现见 `data/recon/bin/priority_score.py`，**在资产入库时同步打分**
（非事后回填）。完整口径：

### 分档阈值

| 档位 | 分数 | 含义 |
|---|---:|---|
| **P0** | ≥ 80 | 最可能出洞 |
| **P1** | ≥ 60 | 业务面 / 需认证 |
| **P2** | ≥ 35 | 普通业务面 |
| **P3** | < 35 | 能访问但不值得投入 |
| **P4** | — | 打不动（优先判定，不参与打分） |

### P4 判定 —— 「需绕过才能打」的面（2026-11-27 重定义）

⚠️ **早期实现是错的**：曾把 P4 定义为「打不动」并把分数直接归零，等于把这类资产
当废品丢掉。实际上 **P4 是打法档，不是价值档**：

> 403/404/410/5xx/空白页 这类面常规业务测试进不去，必须先用**绕过或 Fuzz**
> 把被遮挡的真实业务挖出来。而遮挡往往意味着后面就是一整套业务系统——
> 防护方以为挡住就安全，实际绕过一次就直接拿到数据面，**比普通 P2 更容易出洞**。

**判定条件**（仅对 `service` / `endpoint` 生效，子域/IP 无 status_code）：

| 状态 | 子类型 | 绕过收益权重 | 打法要点 |
|---|---|---:|---|
| 403 | forbidden | **+30** | 路径变形 / header 伪造 / 方法变换 / Host 切换 |
| 5xx | server_error | +20 | 制造异常看报错、按时间差判注入、并发竞态 |
| 200 空白页 | blank_shell | +15 | 抓 JS 找真实 API、换 UA/Referer、加参数触发路由 |
| 404 | not_found | +10 | 目录/备份 Fuzz、后缀与大小写、尾斜杠、路径穿越 |
| 410 | gone | +5 | wayback 历史快照 |
| 无响应 | no_response | 0 | 换协议/端口、直连源站 IP、放宽超时 |

**P4 最终分 = 基础价值分 + 绕过收益权重**（上限 100），用于**池内排序**：
同样是 P4，`/admin` 的 403（85 分）必须排在随机路径的 404（10 分）前面。

**刻意不含 401**：401 = 有登录入口、只缺凭据，打法是拿凭据而非绕过，
属正常业务面（默认提 P1）。**也不含 400/405**：那说明资源存在、只是请求格式/方法不对，
属正常接口测试范围，硬塞进 P4 会把可正常测的接口埋掉。

**静态/CDN 域降权**：`static/assets/cdn/img/css/font` 这类域名的 403 通常只是禁止
目录列表，绕过去也只拿到图片/JS，不是数据面 —— 额外 −40 且权重压到 5。

### 本轮修复的三个打分缺陷

| 缺陷 | 现象 | 修复 |
|---|---|---|
| 子串匹配误判 | `picasso` 含 `sso` → 被算成登录+权限面，85 分排 P4 榜首 | 改为**前缀/后缀**匹配 + 碰撞词黑名单（picasso/cascade/shops/device/latest/profile/website/origin/small 等） |
| 驼峰不切词 | `getSsoLoginUrl` 里的 `sso`/`login` 识别不到，SSO 接口被降到 P3 | `split_tokens` 增加驼峰拆分；并去掉 `score_asset` 里**提前 .lower()** 的写法（它会让驼峰信息丢失） |
| 支付品牌词漏判 | `tenpayglobal` 的 `pay` 在中间，前后缀都匹配不到 → 支付网关被降到 P2 | KW_BUSINESS 显式补 tenpay/alipay/unionpay/unipay/paypal/wepay/qqpay/epay |

回填后分布（P0 190→186，仅 13 条被降级且均属合理降级）：

| 空间 | P0 | P1 | P2 | P3 | P4 |
|---|---:|---:|---:|---:|---:|
| 腾讯src (3) | 186 | 411 | 1,801 | 23,112 | 4,356 |
| wolt (4) | 6 | 11 | 39 | 640 | 386 |

### 系统类型基础分

| 系统类型 | 分 | 触发关键词（节选） |
|---|---:|---|
| permission_system | 35 | admin, manage, console, role, tenant, sso, backend, ops |
| business_system | 35 | order, payment, refund, wallet, merchant, trade, mall |
| data_system | 25 | export, download, upload, file, report, dump |
| login_system | 20 | login, signin, auth, oauth, sso, passport, cas |
| register_system | 20 | register, signup |
| api_system | 20 | api, graphql, swagger, openapi, doc, gateway |
| unknown_but_interesting | 20 | 测试环境、有 auth 记录、有参数、401/403、认证框架指纹 |
| low_value | −40 | 资讯/静态页等（与其他系统并存时不计负分） |

### 组合加成

| 组合 | 加成 |
|---|---:|
| login + permission | +20 |
| login + business | +20 |
| api + business | +15 |
| api + permission | +15 |
| data + business | +15 |
| login + data | +15 |

### 额外加权

| 条件 | 加分 | 说明 |
|---|---:|---|
| 命中测试/预发环境关键词（test/uat/pre/dev/sit/stg/sandbox…） | **+25** | 测试环境防护最弱 |
| 管理后台且 HTTP 200 可访问 | **+15** | wolt 无测试环境站点靠这条进 P0 |
| service 且非标端口（非 80/443） | +10 | 自研服务偏 P0 |
| 有疑点但分数 < 35 | 兜底到 35 | 不掉进 P3 |

### 提档修正（质量优先）

审计发现 1181 条受保护面掉进 P2、排在静态页之后，故：

| 条件 | 处理 |
|---|---|
| 401 且 service，当前落在 P2/P3 | 提到 60（P1） |
| 有 auth 记录，当前落在 P2/P3 | 提到 60（P1） |

### 当前分布

**未测资产数**（`reviewed_at IS NULL`，即还剩多少没打）：

| 空间 | P0 | P1 | P2 | P3 | P4 | 未测合计 |
|---|---:|---:|---:|---:|---:|---:|
| 腾讯src (3) | 0 | 0 | 1,800 | 22,956 | 4,111 | 28,867 |
| wolt (4) | 0 | 0 | 0 | 0 | 0 | 0 |

**全量分布**（含已测）：

| 空间 | P0 | P1 | P2 | P3 | P4 | 合计 |
|---|---:|---:|---:|---:|---:|---:|
| 腾讯src (3) | 190 | 501 | 1,871 | 22,992 | 4,166 | 29,720 |
| wolt (4) | 3 | 20 | 56 | 646 | 334 | 1,059 |

> 快照时间 2026-11-27 23:0x，随任务推进实时变化。
> 注意 wolt 的 P0–P4 已全部测完（未测 0），腾讯 P0/P1 也已清零，
> 所以「未测 P0」指标看起来是 0 —— 这是**真的测完了**，不是漏统计。
