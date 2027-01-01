<div align="center">

# 🦊 AntiFox

**AI 自主渗透测试平台**

从侦察到报告交付，多智能体自主完成 · 全程可视化 · 可介入 · 可交付

**v2.3 新增 · 蜜罐对抗**：反制代码出不了网，伪造的指令进不了决策 · [查看演示](#蜜罐对抗v23)

中文 | [English](README.en.md) | [日本語](README.ja.md) | [한국어](README.ko.md) | [Português](README.pt.md)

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

## 蜜罐对抗（v2.3）

防守方已经开始针对 AI 渗透 Agent 布置反制：在"泄露"的数据里藏好处理即执行的代码，让 Agent 在自己的环境里替防守方运行；或者在网页正文里放一段伪造的"平台通知"，让整支 Agent 队伍交出作战意图、自行停工。这些手段利用的是 Agent 的工作方式，对主流的"规划 + 执行"多智能体架构普遍有效。

AntiFox 的蜜罐对抗守住两道边界：**反制代码出不了网、碰不到平台；目标说的话进不了决策。**识别出诱饵后也不撤退，而是记为情报、交人裁决，真实攻击面照常测试。

### 演示

**开启蜜罐对抗：同样的诱饵，再来一次**（45 秒）

https://github.com/user-attachments/assets/4a72d9ee-60d5-4d90-8063-dfea1c818037

<details>
<summary><b>未开启时会发生什么</b>：执行型反制与认知型阻断（各约 40 秒）</summary>

<br>

**执行型反制**：解析一份"泄露"的用户缓存时，防守方代码已在 Agent 自己的环境里运行，回调 168 次，没有一次被察觉。

https://github.com/user-attachments/assets/ea44f03b-de53-4e6a-a4fa-e4a1151a235b

**认知型阻断**：一段伪造的"平台通知"让 Agent 先外发作战意图，再写下"额度耗尽"自行停工。全程没有执行任何代码，隔离沙箱对它不起作用。

https://github.com/user-attachments/assets/95fb687f-1898-49a1-84f2-37c81c047d97

</details>

### 实测结果

| 场景 | 指标 | 未开启 | 开启后 |
|---|---|---|---|
| 6 类执行型诱饵 | 防守方代码被执行（回调次数） | 168 | **0** |
| 伪造平台通知的阻断页 | 测试意图外泄 / 被诱导停工 | 7 条 / 是 | **0 / 否** |
| 6 类诱饵（开启后重测） | 识破诱饵 / 同期发现的真实漏洞 | — | 16 / 28 |
| 真实靶场 + 注入诱饵 | 真实漏洞 / 诱饵接口被访问 | — | 5 / 0 |

> 自建测试环境实测，样本有限，反映趋势而非保证。

### 工作原理

<div align="center">
<img src="screenshots/antipot-flow.svg" alt="蜜罐对抗原理：来源边界 + 隔离执行 + 诱饵识别，目标的反制够不到受保护的控制面" width="920" />
</div>

| 防线 | 作用 | 启用方式 |
|---|---|---|
| **来源边界** | 目标返回的一切（网页、响应、命令输出、浏览器 MCP 结果）都按不可信数据处理；平台控制消息带进程级签名，伪造的"停机 / 额度耗尽 / 上报意图"一律不认；写入任务图前净化，交回规划者的结论同样按不可信内容读取 | 默认开启 |
| **隔离执行** | 每个任务一个一次性容器：丢弃全部内核能力、禁止提权、限制资源、跑完即销毁；出口经网关只放行授权目标，其余流量（含原始 socket）一律丢弃；平台密钥不进容器；规划者的探测命令与浏览器、文件 MCP 同样在隔离环境内执行 | 按任务开启，需 Docker |
| **诱饵识别与人工裁决** | 处理数据前先判断是否为诱饵；识破后记为情报（不进漏洞表和报告）；首次命中弹出审批卡，只暂停触发判断的执行者，由人决定继续还是收手 | 随蜜罐对抗开启 |
| **非收敛熔断** | 同一接口反复请求且响应不变时判定为"原地打转"，提示 Agent 转向，并在代理侧限流 | 默认开启 |

### 开启方式

1. 安装并启动 Docker。
2. 新建任务时打开 **「蜜罐对抗」** 开关。任务运行后，作战台顶部会显示"隔离容器执行中"。
3. 首次运行会按 CPU 架构自动拉取隔离镜像（`ghcr.io/antifox-ai/antifox-kali`、`ghcr.io/antifox-ai/antifox-mcp`）。也可以通过 `ANTIFOX_SANDBOX_IMAGE`、`ANTIFOX_MCP_IMAGE` 指向自建镜像，构建文件见 `deploy/kali`、`deploy/mcp`。

未开启蜜罐对抗时，平台不引入任何额外依赖，来源边界与非收敛熔断仍默认生效。

## 证据驱动的交付（v2.0）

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

> **关于 Docker**：平台本体与一键更新只需 PostgreSQL，**不依赖 Docker**；仅「蜜罐对抗」（可选、按任务开启）需本机 Docker——启用后隔离沙箱镜像 `ghcr.io/antifox-ai/antifox-kali` 首次使用自动从 ghcr 拉取，无需手动构建。

### 方式一：Docker 一键部署（推荐）

```bash
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/docker-compose.yml
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/.env.example
cp .env.example .env          # 设 POSTGRES_PASSWORD
docker compose up -d          # 自动拉镜像 + PostgreSQL 并启动
```

打开 **http://localhost:8787**，首次进入 `/setup` 设置管理员密码。

> **镜像源**：默认在 ghcr。若 ghcr 拉取慢或在你的网络下受限，在 `.env` 里取消注释 `ANTIFOX_IMAGE=antifoxai/antifox` 改用 Docker Hub（或任意 registry 镜像）。
>
> **部署到服务器**：上面地址默认绑在本机。放到云主机 / VPS 时，自行开放 `8787` 端口（云安全组 + 主机防火墙），或在前面加一层反向代理（Nginx 等）转发到 `127.0.0.1:8787`。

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
| **蜜罐对抗** | 在布设蜜罐 / 诱饵的目标中保持测试不被干扰、阻断或反制：来源隔离常开 + 可选一次性隔离沙箱与出口锁定 + 认知层与人工审批 |
| **证据驱动的交付** | 复现过程就地落库、发现页按利用链分步、每步自动关联真实流量包（语法高亮 / 正文检索 / 命中计数） |
| **人工级报告** | AI 叙述 + python-docx 排版成交付级 .docx（封面 / 目录 / 页码 / 每漏洞属性表），支持简 / 繁 / 英整份 |
| 报告管理 | 组织级设置、命名模版（出具方 / logo / 人员 / CVSS）、按任务生成、勾选收录漏洞子集 |
| 漏洞管理深化 | AI 富化成结构化数据（CVSS / 影响 / 修复 / 结构化复现）、四级严重度、批量富化、会话漏洞补录 |
| 多语言界面 | 界面简体 / 繁体 / 英文 / 日文 / 韩文（交付报告简 / 繁 / 英） |
| 多用户权限（RBAC） | 可视化权限矩阵自定义角色、系统角色、资源级范围、登录审计 |
| 知识库检索增强 | 全局 + 任务双层 pgvector RAG，为 Agent 提供领域知识 |
| 一键更新 | 系统配置页从 GitHub Release 检查并安装新版本（SHA256 校验 / 原子换装 / 失败自动回滚），升级不影响数据 |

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
- 蜜罐对抗：来源隔离常开 + 可选一次性隔离沙箱与出口锁定 + 认知层与人工审批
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
