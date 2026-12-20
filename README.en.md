<div align="center">

# 🦊 AntiFox

**AI-Driven Autonomous Penetration Testing Platform**

From recon to report delivery — multi-agent, autonomous · fully observable · interactive · deliverable

[中文](README.md) | English | [日本語](README.ja.md) | [한국어](README.ko.md)

[![License](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/release/AntiFox-AI/antifox?color=success)](https://github.com/AntiFox-AI/antifox/releases/latest)
[![Docker](https://img.shields.io/badge/GHCR-ghcr.io%2Fantifox--ai%2Fantifox-2496ED?logo=docker&logoColor=white)](https://github.com/AntiFox-AI/antifox/pkgs/container/antifox)
[![Go](https://img.shields.io/badge/Go-1.24+-00ADD8?logo=go&logoColor=white)](go.mod)

<img src="screenshots/login-en.png" alt="AntiFox" width="860" />

</div>

---

## Overview

AntiFox is an AI-driven autonomous penetration testing platform. Given an authorized target, a planner / worker / main-agent multi-agent system runs the full engagement over a **dual-graph** core (a global asset graph + a per-task exploration graph) — **recon → attack-surface discovery → exploitation → finding capture → report delivery** — fully observable, interactive, and deliverable.

Unlike most automated pentest tools that are "great at discovery, but stop at discovery," AntiFox puts its weight on **delivery** — turning what the AI finds into a report that an engineer can understand, reproduce, back with evidence, and hand straight to the client.

## Honeypot Countermeasures (new in v2.3)

In red-team engagements and authorized penetration tests, target environments increasingly carry honeypots, decoys, and traps built to derail automated agents. These rarely rely on a specific bug — they exploit an agent's built-in habit of acting on whatever it fetches and obeying whatever it reads: at the mild end they skew its judgment, lure it onto worthless fake attack surfaces, and burn its budget; at the worse end they push it into shutting itself down, or into being manipulated while it processes what the target returned — turning an assessment that should run cleanly into one that gets sidetracked or stalls. Honeypot countermeasures exist for exactly this: to keep the platform steady in trap-laden targets — not misled, not blocked, and not turned against itself — so it stays locked on the real attack surface. The defense has two layers.

<div align="center">
<img src="screenshots/antipot-flow-en.svg" alt="How honeypot countermeasures work: provenance isolation + isolation sandbox + cognitive layer; the target's reprisal can't reach the protected control plane" width="920" />
</div>

**Provenance isolation (always on, zero impact on normal testing).** Everything the target returns is treated as data and never reaches the agent's control plane (shutdown, authorized scope, task termination, finding verdicts). The platform's own control messages carry a per-process signature, and target content is sanitized before it enters the exploration graph — so a "platform-sounding" stop or out-of-scope order hidden in a page body is not believed, and the agent's plan cannot leak out over a request.

**Honeypot sandbox (per task, off by default, requires Docker).** When enabled, that task's workers run inside a disposable isolated container: egress is locked through a gateway to the authorized target (any protocol to the target, everything else dropped), secret environment variables never enter the container, and MCP servers are confined there too. Even if the target really is a honeypot, its counter-code can neither reach the network nor touch the host.

On top of these sits a cognitive layer: the agent reasons about whether something is a decoy before acting on it, and on spotting one it does not retreat — it records intel and keeps testing the real attack surface; a confirmed honeypot goes to human approval, where a person decides whether to press on or pull back. Whether to enable honeypot countermeasures is left to human judgment — with it off, the main path pulls in no extra dependencies and keeps only the always-on provenance-isolation baseline.

## Evidence-Driven Delivery (v2.0)

v2.0 is about one thing — **turning "can find it" into "can deliver it."** The agent fixes the reproduction steps and evidence in place while it works, so the engineer's job shifts from "assembling a report from scratch" to "verify and confirm."

<div align="center">
<img src="screenshots/demo.gif" alt="AntiFox demo" width="880" />
</div>

**① Reproduction captured in place.** As the agent exploits, each step's request, response, expected outcome, and verification conclusion are recorded as structured data — not reconstructed after the fact — eliminating the old "incomplete or fabricated reproduction" problem.

**② Findings laid out as a kill chain.** A finding is no longer "one command plus a verdict," but a full chain from entry point and preconditions through each exploitation step, each in plain language paired with a real request — so an engineer opening the finding immediately grasps where it came from and how it was chained.

<div align="center">
<img src="screenshots/finding-steps.png" alt="Kill chain, step by step" width="860" />
</div>

**③ Every step auto-linked to its real traffic.** All requests the agent makes are captured in full via MITM recording; when a finding is recorded, the system links each step to its corresponding real packet by time window and step order. One click shows the original request/response, with syntax highlighting, body search, and match counts — no need to go back to a proxy tool and reconstruct it.

<div align="center">
<img src="screenshots/traffic-packet.png" alt="Each step linked to its real packet" width="860" />
</div>

**④ The packet is the evidence.** For findings like sensitive-information disclosure, the traffic packet itself is the proof — no more stitching together screenshots afterwards.

<div align="center">
<img src="screenshots/env-leak.png" alt="The packet is the evidence" width="860" />
</div>

**⑤ Human-grade trilingual reports.** AI narrative + python-docx rendered into a delivery-grade `.docx` (cover / TOC / page numbers / per-vuln tables with structured reproduction), as a full report in Simplified Chinese / Traditional Chinese / English.

> All UI data shown is synthetic demo data from a local test range.

## Quick Start

Requires **PostgreSQL**; exploration needs an **LLM** (`ANTHROPIC_API_KEY` or `OPENAI_API_KEY`, or configure it in the UI). Generating `.docx` reports needs `python3` + `python-docx` (bundled in the Docker image).

> **About Docker**: the platform itself and one-click updates need only PostgreSQL — **no Docker required**. Only **honeypot countermeasures** (optional, per-task) needs Docker on the host; once enabled, the isolation sandbox image `ghcr.io/antifox-ai/antifox-kali` is pulled from ghcr automatically on first use, with no manual build.

### Option 1: One-command Docker deploy (recommended)

```bash
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/docker-compose.yml
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/.env.example
cp .env.example .env          # set POSTGRES_PASSWORD
docker compose up -d          # pulls the image + PostgreSQL and starts
```

Open **http://localhost:8787** — on first run, go to `/setup` to set the admin password.

> **Image registry**: defaults to ghcr. If ghcr is slow or unreachable on your network, uncomment `ANTIFOX_IMAGE=antifoxai/antifox` in `.env` to pull from Docker Hub instead (or use any registry mirror).
>
> **Deploying on a server**: the address above binds to localhost. On a cloud host / VPS, open port `8787` (cloud security group + host firewall), or put a reverse proxy (Nginx, etc.) in front of `127.0.0.1:8787`.

### Option 2: Prebuilt binary

Download the zip for your platform from [Releases](https://github.com/AntiFox-AI/antifox/releases/latest) (Linux amd64/arm64 · macOS amd64/arm64 · Windows amd64), then:

```bash
cp config.example.json config.json    # fill in the database connection
./antifox                             # antifox.exe on Windows
```

Open **http://localhost:8787**.

### Option 3: Build from source

The **full source is open** (AGPL-3.0). Requires Go 1.24+ / Node 20+ / PostgreSQL / Python 3 (report rendering):

```bash
cd web && NEXT_EXPORT=1 npx next build && cd ..           # frontend static export
mkdir -p server/webui/dist && cp -r web/out/. server/webui/dist/   # embed the frontend (dist is a build artifact, untracked — create the dir first)
CGO_ENABLED=0 go build -tags embedui -o antifox ./cmd/antifox
./antifox
```

Full steps (skill embedding, dev hot-reload) are in [CONTRIBUTING.md](CONTRIBUTING.md).

> **One-click update:** for a binary/source deploy, launch via `./start.sh` or systemd (see [`deploy/antifox.service`](deploy/antifox.service), set `RestartForceExitStatus=75`) to check for and install new versions from **System Settings** (SHA256 verify / atomic swap / rollback; data unaffected). For Docker, use `docker compose pull`.

## More Screens

| Dashboard | Tasks |
| :---: | :---: |
| ![Dashboard](screenshots/dashboard-en.png) | ![Tasks](screenshots/tasks-en.png) |

## Lineage

AntiFox is a fork that started from **v0.1.1** of the open-source project ARTEX (by [@Autumn-27](https://github.com/Autumn-27)), tracking upstream ever since, with mutual exchange along the way. Full credit to the original author's foundational work.

To be clear, "autonomous discovery" and "report delivery" are two different goals: ARTEX made discovery strong, while delivery is closer to each specific engagement and varies by client. AntiFox builds on that solid foundation and invests its engineering effort in the "delivery" half.

## What AntiFox Adds (vs ARTEX)

Building on its solid foundation (exploration-graph engine, MITM traffic recording, rule-based HITL interception, multi-agent orchestration), AntiFox mainly adds:

| Area | Details |
| --- | --- |
| **Honeypot countermeasures** | Keep testing on track in trap-laden targets — not misled, blocked, or counter-exploited: always-on provenance isolation + optional disposable isolation sandbox with egress lockdown + cognitive layer and human approval |
| **Evidence-driven delivery** | Reproduction captured in place, findings laid out as a kill chain, every step auto-linked to its real packet (syntax highlight / body search / match counts) |
| **Human-grade reports** | AI narrative + python-docx into delivery-grade .docx (cover / TOC / page numbers / per-vuln tables), full report in zh / zh-TW / en |
| Report management | Org settings, named templates (issuer / logo / personnel / CVSS), per-task generation, select which findings to include |
| Deeper vuln management | AI enrichment into structured data (CVSS / impact / fix / structured reproduction), 4 severity levels, batch enrichment, session finding capture |
| Multilingual UI | UI in Simplified Chinese / Traditional Chinese / English / Japanese / Korean (reports in zh / zh-TW / en) |
| Multi-user RBAC | Visual permission-matrix custom roles, system roles, resource-level scope, login audit |
| Knowledge-base RAG | Global + per-task two-tier pgvector retrieval augmentation for agents |
| One-click update | Check for and install a new version from GitHub Releases (SHA256 verify / atomic swap / auto-rollback) right from System Settings — your data is untouched |

## Architecture

A single Go backend (Next.js frontend embedded via `go:embed`) + PostgreSQL. The core is a **dual-graph** design: a globally shared asset graph (cross-task source of truth) and a per-task exploration graph (goal / intent / fact / finding lineage), linked by anchors. The engine is event-driven — any graph change wakes the planner to dispatch intents, workers execute and write back, which triggers the next round, until the goal is proven.

```mermaid
flowchart TB
  subgraph FE[Frontend Next.js · embedded via go:embed]
    UI[Dashboard · Tasks · Findings · Assets · Traffic · Reports · Knowledge]
  end
  subgraph SRV[server · Go net/http]
    API[REST /api · JWT · SSE]
    ENG[event-driven engine]
  end
  subgraph AG[Multi-agent orchestration]
    PL[planner · sole intent producer]
    WK[worker ×N]
    MA[mainagent · human-in-the-loop]
  end
  subgraph DB[PostgreSQL]
    AGRAPH[Asset graph · global]
    EGRAPH[Exploration graph · per-task]
  end
  SUB[MITM recording · HITL interception · asset enrichment · reports · knowledge RAG]

  UI --> API --> ENG --> PL & WK
  API --> MA
  PL & WK & MA --> DB
  WK --> SUB
```

## Core Capabilities

- Dual-graph: global asset graph + per-task exploration graph, linked by anchors
- Multi-agent orchestration: event-driven engine, planner produces intents / N workers execute / mainagent is the human interface
- Evidence-driven delivery: reproduction captured in place, findings as a kill chain, every step linked to its real packet
- Honeypot countermeasures: always-on provenance isolation + optional disposable isolation sandbox with egress lockdown + cognitive layer and human approval
- Human-grade trilingual reports: AI narrative + python-docx delivery-grade .docx
- MITM traffic recording, rule-based HITL interception, MCP / Skill extension system, pgvector knowledge base

## Follow Us

For hands-on write-ups, feature deep-dives, and release updates, follow our WeChat Official Account:

<div align="center">
<img src="screenshots/wechat-qr.jpg" alt="AntiFox WeChat Official Account" width="200" />
<br/>
<sub>Scan on WeChat · <b>AntiFox</b></sub>
</div>

## Credits

- ARTEX (by [@Autumn-27](https://github.com/Autumn-27)) — the technical foundation of this project.

## License & Disclaimer

Licensed under **AGPL-3.0** — see [LICENSE](LICENSE). Use, modification, and redistribution (including offering it as a networked service) must comply with its terms.

**AntiFox is a penetration-testing tool. Use it only against targets you own, control, or have explicit written authorization to test.** The guidelines below are legal-compliance reminders and safe-use guidance — they are **not additional license restrictions beyond AGPL-3.0**. AGPL grants you the freedom to run the software for any purpose; testing systems without authorization is itself unlawful in most jurisdictions, independent of this project's terms.

### Permitted use
- Security assessment and penetration testing of systems **you own or control**, or targets you have **explicit authorization** to test;
- Internal security checks within your organization, and authorized testing of dev / staging / pre-production environments;
- Reading, studying, and researching this project, and verifying technical principles in a local, isolated environment;
- Security research, teaching, and academic use.

### Prohibited
- **Scanning, probing, exploiting, or attacking any system, website, or networked service without authorization**;
- Using it for intrusion, data theft, ransom, denial of service, or any destructive or criminal activity;
- Using it for anything violating the laws and regulations of your country / region.

### Compliance
Before any security testing, obtain lawful authorization for the target, and comply with all applicable laws and regulations on cybersecurity, data protection, and computer crime in your country / region. All legal responsibility and consequences arising from use of this project rest solely with the user.

### Disclaimer
This project is provided "AS IS", without warranty of any kind. The authors and contributors are not liable for any direct or indirect loss, data loss, system damage, or legal dispute arising from use of this tool. By downloading, installing, or using this project, you acknowledge that you have read, understood, and agree to all of the above.
