<div align="center">

# 🦊 AntiFox

**AI 自主渗透测试平台**

从侦察到报告交付，多智能体自主完成 · 全程可视化 · 可介入 · 可交付

中文 | [English](README.en.md) | [日本語](README.ja.md)

[![License](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/release/AntiFox-AI/antifox?color=success)](https://github.com/AntiFox-AI/antifox/releases/latest)
[![Docker](https://img.shields.io/badge/GHCR-ghcr.io%2Fantifox--ai%2Fantifox-2496ED?logo=docker&logoColor=white)](https://github.com/AntiFox-AI/antifox/pkgs/container/antifox)
[![Go](https://img.shields.io/badge/Go-1.24+-00ADD8?logo=go&logoColor=white)](go.mod)

<img src="screenshots/login.png" alt="AntiFox" width="860" />

</div>

---

## 简介

AntiFox 是一套 AI 自主渗透测试平台：给定授权目标，由规划器 / 工作者 / 主控多智能体围绕**双图架构**（全局资产图 + 每任务探索图）自主完成 侦察 → 攻击面发现 → 利用验证 → 漏洞记录 → **报告交付**，全程可视化、可介入、可交付。

与多数"擅长发现、止于发现"的自动化渗透工具不同，AntiFox 把重心放在**交付**——让 AI 挖到的漏洞，变成工程师看得懂、能复现、带证据、可直接交付客户的报告。

## ✨ v2.0 新特性：证据驱动的交付

v2.0 聚焦一件事——**把"挖得到"做成"交得出"**。agent 在挖洞的同时就把复现过程与证据固定下来，工程师的工作也随之从"从零整理报告"转变为"验证确认"。

<div align="center">
<img src="screenshots/demo.gif" alt="AntiFox 演示" width="880" />
</div>

**① 复现过程就地落库。** agent 执行利用的同时，将每一步的请求、响应、预期结果与验证结论结构化记录入库，而非事后重构，从根本上杜绝复现步骤"拼不全、靠编造"。

**② 发现页按利用链分步呈现。** 漏洞不再是"一条命令加一句结论"，而是从入口点、前置条件到逐步利用的完整链条，每一步以自然语言说明配一个真实请求，工程师打开即可理解漏洞的来源与利用路径。

<div align="center">
<img src="screenshots/finding-steps.png" alt="利用链分步呈现" width="860" />
</div>

**③ 每一步自动关联真实流量包。** agent 作业期间发出的全部请求经 MITM 录制完整落库；在记录漏洞的同时，系统按时间窗口与步骤顺序，将每一步精确关联到其对应的真实数据包。点击即可查看原始请求与响应报文，带语法高亮、正文检索与命中计数，无需再回到代理工具重新构造、重新复测。

<div align="center">
<img src="screenshots/traffic-packet.png" alt="每步关联真实流量包" width="860" />
</div>

**④ 证据即报文。** 对敏感信息泄露这类漏洞，流量报文本身就是证据，不必再事后截图拼凑。

<div align="center">
<img src="screenshots/env-leak.png" alt="流量报文即证据" width="860" />
</div>

**⑤ 人工级三语报告。** AI 叙述 + python-docx 排版成交付级 `.docx`（封面 / 目录 / 页码 / 每漏洞属性表与结构化复现），支持简体 / 繁体 / 英文整份报告。

> 以上界面数据均为本地靶场的合成演示数据。

## 快速开始

依赖 **PostgreSQL**；探索需配置 **LLM**（`ANTHROPIC_API_KEY` 或 `OPENAI_API_KEY`，也可在 UI 的「LLM 配置」页填）。生成 `.docx` 报告需 `python3` + `python-docx`（Docker 镜像已内置）。

### 方式一：Docker 一键部署（推荐）

```bash
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/docker-compose.yml
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/.env.example
cp .env.example .env          # 设 POSTGRES_PASSWORD
docker compose up -d          # 自动拉镜像 + PostgreSQL 并启动
```

打开 **http://localhost:8787**，首次进入 `/setup` 设置管理员密码。

### 方式二：下载预编译二进制

到 [Releases](https://github.com/AntiFox-AI/antifox/releases/latest) 下载对应平台 zip（Linux amd64/arm64 · macOS amd64/arm64 · Windows amd64），解压后：

```bash
cp config.example.json config.json    # 填好 database 连接
./antifox                             # Windows 为 antifox.exe
```

打开 **http://localhost:8787**。

### 方式三：从源码构建

本项目**完整源码开放**（AGPL-3.0）。前置 Go 1.24+ / Node 20+ / PostgreSQL / Python 3（报告渲染）：

```bash
cd web && NEXT_EXPORT=1 npx next build && cd ..           # 前端静态导出
mkdir -p server/webui/dist && cp -r web/out/. server/webui/dist/   # 内嵌前端（dist 是构建产物，git 不跟踪，需先建目录）
CGO_ENABLED=0 go build -tags embedui -o antifox ./cmd/antifox
./antifox
```

完整步骤（含 skill 内嵌、开发热更新）见 [CONTRIBUTING.md](CONTRIBUTING.md)。

> **一键更新**：裸机/源码部署用 `./start.sh` 启动，或用 systemd（见 [`deploy/antifox.service`](deploy/antifox.service)，设 `RestartForceExitStatus=75`），即可在「系统配置」页检查并安装新版本（SHA256 校验 / 原子换装 / 失败回滚，数据不受影响）；Docker 部署用 `docker compose pull`。

## 更多界面

| 仪表盘 | 任务 |
| :---: | :---: |
| ![仪表盘](screenshots/dashboard.png) | ![任务](screenshots/tasks.png) |

## 源起

AntiFox 自开源项目 ARTEX（作者 [@Autumn-27](https://github.com/Autumn-27)）的 **v0.1.1 起二次开发**，此后持续跟进上游演进，期间与上游相互交流借鉴。在此坦诚致谢原作者的奠基性工作。

需要说明的是，"自动发现"与"报告交付"本是两类目标：ARTEX 把发现做得很强，而交付更贴近具体项目、因客户而异。AntiFox 正是在其优秀底座之上，把工程重心补在了"交付"这一环。

## 相对 ARTEX 的改进

在继承其优秀底座（探索图引擎、MITM 流量录制、规则化 HITL 拦截、多智能体编排）的基础上，AntiFox 主要增强：

| 方面 | 说明 |
| --- | --- |
| **证据驱动的交付** | 复现过程就地落库、发现页按利用链分步、每步自动关联真实流量包（语法高亮 / 正文检索 / 命中计数） |
| **人工级报告** | AI 叙述 + python-docx 排版成交付级 .docx（封面 / 目录 / 页码 / 每漏洞属性表），支持简 / 繁 / 英整份 |
| 报告管理 | 组织级设置、命名模版（出具方 / logo / 人员 / CVSS）、按任务生成、勾选收录漏洞子集 |
| 漏洞管理深化 | AI 富化成结构化数据（CVSS / 影响 / 修复 / 结构化复现）、四级严重度、批量富化、会话漏洞补录 |
| 三语国际化 | 全站简体 / 繁体 / 英文 |
| 多用户权限（RBAC） | 可视化权限矩阵自定义角色、系统角色、资源级范围、登录审计 |
| 知识库检索增强 | 全局 + 任务双层 pgvector RAG，为 Agent 提供领域知识 |
| 一键更新 | 系统配置页从 GitHub Release 检查并安装新版本（SHA256 校验 / 原子换装 / 失败自动回滚），升级不影响数据 |

## 项目目标与设计思想

### 原始目标：从"发现"走到"交付"

AntiFox 最初要解决的不只是自动跑扫描器，而是给定**明确授权的测试范围**后，能把侦察、攻击面发现、人工化验证、证据固化和报告交付连成一条可追溯流程。关键验收不是"工具跑过"或"模型说有漏洞"，而是结论能被工程师从真实请求/响应复核，最终转成客户能理解、能复现的报告。

为支撑这一目标，架构采用三种互补实体：

- **全局资产图**：资产、服务、端点、参数等长期真值，跨任务复用；它记录"测的对象是什么"。
- **任务探索图**：目标、意图、事实、漏洞及其血缘；每项结论能追到由哪条意图、基于什么事实产生。
- **真实证据层**：MITM 原始请求/响应、结构化复现步骤、截图与报告；避免事后凭记忆拼 PoC。

### 多轮实践后形成的原则

系统在持续测试中暴露了"发现多、验证少"、失败方向反复重派、上下文被历史材料撑大、多空间数据串线等问题。经过多轮调整，当前思想不是把流程改成僵硬的五阶段串行流水线，而是**保留事件驱动、多智能体并行探索，同时给每次探索增加可审计的状态、证据和收口约束**：

1. **planner 只规划，worker 只执行**：planner 读取全局态势并生成有依据的意图；worker 领取意图、实际操作、将事实/证据写回。图谱变化唤醒下一轮规划，不强制所有任务按同一固定步骤排队。
2. **正结果与负结果都要记**：fact 是"得出了什么结论"，attempt 是"具体试过什么、为什么没成"。失败账本按 host×technique 聚合，让系统知道何时不该原样重试；新证据、新条件或实质不同的手法仍可开新路线。
3. **观测与推断分开**：observed 是直接看到的内容，可作为事实依赖；inferred 是假设，只能指导下一步验证，不能单凭推断把方向判死。
4. **利用原语跨目标复用，但受授权边界约束**：真实发现的凭据、token、SSRF 入口或可写路径可标注为 primitive，支持"认 A 打 B"；使用范围仍必须在本次授权空间内。
5. **阶段标签用于核算，不是强制串行流程**：recon/attack/verify/bypass/consolidate 帮 planner 看出是否"重打轻验"。它们是规划和可观测性的标签，不要求每个任务严格按五段顺序执行。
6. **证据等级约束交付**：默认报告只纳入能从请求行与响应状态行复核的 machine_verified 发现；纯文字或旧数据为 text_only，留在系统里等待补证，需显式 `include_unverified=true` 才导出。
7. **收尾要写回，不要静默结束**：worker 在单轮预算耗尽或整个任务超时时，都要检查未写回的事实、失败尝试、可复用原语和待验证候选。收尾自检由代码固定追加，管理员可定制基础提示但不能移除这道检查。
8. **知识压缩，细节按需取回**：跨任务线索/半条链列表默认用短卡，显示缺少条件与下一步；需要证据和完整上下文时再按 ID 取全文，避免整条历史链占满每轮提示。
9. **空间边界优先于便利性**：资产、任务、探索节点、会话、流量、证据与报告都有明确空间归属。跨空间 ID 必须拒绝或降级，不能凭全局自增 ID 推断归属；空间分区是应用/数据上下文隔离，不冒充 OS 容器安全边界。
10. **结果可控、可复核、可停止**：用户能查看活动和原始流量、介入/暂停任务；系统提供全空间概览与成本汇总，但不会把"工具执行成功"等同于"漏洞已验证"。

### 当前核心闭环

```text
授权空间 / 资产范围
       ↓
planner 读取资产覆盖、目标、已知事实、失败账本、原语、阶段比例
       ↓ 生成锚定在事实/发现上的意图（可并行）
worker 执行测试 → 真实流量录制 → 记录 observed/inferred fact、attempt、primitive
       ↓
候选漏洞必须最小化重放验证 → 保存请求/响应、结构化复现与流量关联
       ↓
event-driven 探索图更新并触发 planner 下一轮
       ↓
目标逐项证明 / worker 收尾自检 / 用户复核
       ↓
默认只导出 machine_verified → 交付级报告
```

全局资产图和每任务探索图仍是这套闭环的核心；R1–R6 是在实践中补上的记忆、证据与终止约束，不是取代双图、合并 planner/worker 或把探索变成固定五阶段脚本。

## 技术架构

Go 单体后端（`go:embed` 内嵌 Next.js 前端）+ PostgreSQL。核心是**双图架构**：全局共享的资产图（跨任务的资产真值库）与每任务独立的探索图（目标 / 意图 / 事实 / 漏洞的推进血缘链），两图靠锚点互连。引擎事件驱动——图一变就唤醒规划器派意图，工作者领意图执行并把结果写回，写回再触发下一轮，直到目标被证明。

```mermaid
flowchart TB
  subgraph FE[前端 Next.js · go:embed 内嵌单二进制]
    UI[仪表盘 · 任务 · 发现 · 资产 · 流量 · 报告 · 知识库]
  end
  subgraph SRV[server · Go net/http]
    API[REST /api · JWT · SSE]
    ENG[engine 事件驱动调度]
  end
  subgraph AG[多智能体编排]
    PL[planner 规划 · 唯一产意图]
    WK[worker 执行 ×N]
    MA[mainagent 人机接口]
  end
  subgraph DB[PostgreSQL]
    AGRAPH[资产图 · 全局共享]
    EGRAPH[探索图 · 每任务独立]
  end
  SUB[MITM 流量录制 · HITL 拦截 · 资产补全 · 报告 · 知识库 RAG]

  UI --> API --> ENG --> PL & WK
  API --> MA
  PL & WK & MA --> DB
  WK --> SUB
```

## 核心能力

- 双图架构：全局共享资产图 + 每任务独立探索图，靠锚点互连
- 多智能体编排：事件驱动引擎，planner 产意图 / N 个 worker 执行 / mainagent 人机接口
- 证据驱动交付：复现就地落库、发现页利用链分步、每步关联真实流量包
- 人工级三语报告：AI 叙述 + python-docx 交付级 .docx
- MITM 流量录制、规则化 HITL 拦截、MCP / Skill 扩展体系、pgvector 知识库

## 关注公众号

更多 AntiFox 的实战复盘、功能解析与版本更新，欢迎关注我们的微信公众号：

<div align="center">
<img src="screenshots/wechat-qr.jpg" alt="AntiFox 公众号" width="200" />
<br/>
<sub>微信扫码关注 · <b>AntiFox</b></sub>
</div>

## 致谢

- ARTEX（作者 [@Autumn-27](https://github.com/Autumn-27)）—— 本项目的技术基座。

## 许可与免责声明

本项目基于 **AGPL-3.0** 协议开源，详见 [LICENSE](LICENSE)。使用、修改与再分发（含以网络服务形式提供）须遵守该协议条款。

**AntiFox 是一款渗透测试工具，仅可用于你拥有、受你控制或已获得明确书面授权的目标。** 下面的使用准则是法律合规提醒与安全使用指引，**不构成 AGPL-3.0 之外的额外许可限制**——AGPL 授予你运行本软件用于任何目的的自由，而对未授权目标进行测试在绝大多数司法辖区本身即属违法，与本项目条款无关。

### 允许使用范围
- 对**你自有或受你控制**的系统、以及已获得**明确授权**的目标进行安全评估与渗透测试；
- 组织内部的安全检查、开发 / 测试 / 预发布环境的授权测试；
- 阅读、学习、研究本项目，以及在本地隔离环境中进行技术原理验证；
- 安全研究、教学与学术用途。

### 禁止事项
- **严禁对任何未获授权的系统、网站或联网服务发起扫描、探测、利用或攻击**；
- 严禁用于非法入侵、数据窃取、勒索、拒绝服务或任何破坏性、犯罪性活动；
- 严禁利用本工具从事违反所在国家 / 地区法律法规的行为。

### 合规责任
进行任何安全测试前，使用者须自行取得目标的合法授权，并遵守所在国家 / 地区关于网络安全、数据保护与计算机犯罪的全部法律法规。因使用本项目产生的一切法律责任与后果，均由使用者自行承担。

### 免责声明
本项目按"现状（AS IS）"提供，不附带任何明示或默示的担保。作者及贡献者不对使用本工具所导致的任何直接或间接损失、数据丢失、系统损坏或法律纠纷承担责任。下载、安装或使用本项目，即表示你已阅读、理解并同意上述全部条款。
