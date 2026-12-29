<div align="center">

# 🦊 AntiFox

**AI 자율 침투 테스트 플랫폼**

정보 수집부터 보고서 산출 및 전달까지, 멀티 에이전트가 자율적으로 수행 · 전 과정 시각화 · 사용자 개입 · 보고서 납품

[中文](README.md) | [English](README.en.md) | [日本語](README.ja.md) | 한국어 | [Português](README.pt.md)

[![License](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/release/AntiFox-AI/antifox?color=success)](https://github.com/AntiFox-AI/antifox/releases/latest)
[![Docker](https://img.shields.io/badge/GHCR-ghcr.io%2Fantifox--ai%2Fantifox-2496ED?logo=docker&logoColor=white)](https://github.com/AntiFox-AI/antifox/pkgs/container/antifox)
[![Go](https://img.shields.io/badge/Go-1.24+-00ADD8?logo=go&logoColor=white)](go.mod)

<img src="screenshots/login.png" alt="AntiFox" width="860" />

</div>

---

## 소개

AntiFox는 AI 자율 침투 테스트 플랫폼입니다. 인가된 대상을 지정하면 플래너 / 워커 / 메인 에이전트로 구성된 멀티 에이전트가 **이중 그래프 아키텍처**(전역 자산 그래프 + 작업별 탐색 그래프)를 기반으로 정보 수집 → 공격 표면 발견 → 취약점 악용 검증 → 취약점 기록 → **보고서 산출 및 전달**을 자율적으로 수행합니다. 전 과정을 시각적으로 확인하고 개입할 수 있으며, 결과물을 납품할 수 있습니다.

발견에는 능숙하지만 발견 단계에서 멈추는 자동화 침투 테스트 도구가 많은 가운데, AntiFox는 **보고서 산출 및 전달**에 중점을 둡니다. AI가 발견한 취약점을 엔지니어가 이해하고 재현할 수 있으며, 증적을 갖추어 고객에게 바로 전달할 수 있는 보고서로 만듭니다.

## ✨ v2.0의 새로운 기능: 증적 기반 보고서 산출 및 전달

v2.0은 **발견한 취약점을 납품 가능한 결과물로 만드는 것**에 집중합니다. 에이전트가 취약점을 찾는 동안 재현 과정과 증적을 함께 기록하므로, 엔지니어의 업무도 보고서를 처음부터 정리하는 일에서 검증하고 확인하는 일로 바뀝니다.

<div align="center">
<img src="screenshots/demo.gif" alt="AntiFox 시연" width="880" />
</div>

**① 재현 과정을 수행 즉시 데이터베이스에 저장합니다.** 에이전트는 취약점 악용을 수행하면서 각 단계의 요청, 응답, 예상 결과와 검증 결론을 구조화하여 저장합니다. 사후에 재구성하지 않으므로 재현 단계가 누락되거나 지어내는 문제를 근본적으로 방지합니다.

**② 발견 내역을 취약점 악용 체인의 단계별로 표시합니다.** 취약점을 명령어 하나와 결론 한 줄로 요약하는 대신, 진입점과 사전 조건부터 단계별 악용에 이르는 전체 체인으로 제시합니다. 각 단계에는 자연어 설명과 실제 요청이 함께 표시되므로, 엔지니어는 취약점의 발견 경위와 악용 경로를 바로 이해할 수 있습니다.

<div align="center">
<img src="screenshots/finding-steps.png" alt="취약점 악용 체인의 단계별 표시" width="860" />
</div>

**③ 각 단계를 실제 트래픽 패킷과 자동으로 연결합니다.** 에이전트가 작업 중 전송하는 모든 요청을 MITM으로 기록하여 데이터베이스에 온전히 저장합니다. 취약점을 기록할 때 시스템은 시간 범위와 단계 순서에 따라 각 단계를 해당 실제 패킷과 연결합니다. 클릭하면 원본 요청과 응답 메시지를 확인할 수 있으며, 구문 강조, 본문 검색과 일치 건수 표시를 지원합니다. 프록시 도구로 돌아가 요청을 다시 구성하고 재검증할 필요가 없습니다.

<div align="center">
<img src="screenshots/traffic-packet.png" alt="각 단계와 실제 트래픽 패킷 연결" width="860" />
</div>

**④ 트래픽 메시지 자체가 증적입니다.** 민감 정보 유출과 같은 취약점에서는 트래픽 메시지 자체가 증적이 되므로, 나중에 스크린샷을 모아 구성할 필요가 없습니다.

<div align="center">
<img src="screenshots/env-leak.png" alt="증적이 되는 트래픽 메시지" width="860" />
</div>

**⑤ 사람이 작성한 수준의 3개 언어 보고서를 제공합니다.** AI가 작성한 서술과 python-docx 조판으로 납품 가능한 `.docx`를 생성합니다(표지 / 목차 / 페이지 번호 / 취약점별 속성 표 및 구조화된 재현 과정). 전체 보고서를 중국어 간체 / 중국어 번체 / 영어로 작성할 수 있습니다.

> 위 화면의 데이터는 모두 로컬 테스트 환경에서 만든 시연용 합성 데이터입니다.

## 빠른 시작

**PostgreSQL**이 필요합니다. 탐색을 수행하려면 **LLM**을 설정해야 합니다(`ANTHROPIC_API_KEY` 또는 `OPENAI_API_KEY`를 사용하거나 UI의 LLM 설정 페이지에서 입력). `.docx` 보고서를 생성하려면 `python3` + `python-docx`가 필요합니다(Docker 이미지에 포함).

### 방법 1: Docker로 간편 배포(권장)

```bash
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/docker-compose.yml
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/.env.example
cp .env.example .env          # 设 POSTGRES_PASSWORD
docker compose up -d          # 自动拉镜像 + PostgreSQL 并启动
```

[http://localhost:8787](http://localhost:8787)에 접속하고, 최초 실행 시 `/setup`에서 관리자 비밀번호를 설정합니다.

### 방법 2: 미리 빌드된 바이너리 다운로드

[Releases](https://github.com/AntiFox-AI/antifox/releases/latest)에서 플랫폼에 맞는 zip 파일(Linux amd64/arm64 · macOS amd64/arm64 · Windows amd64)을 다운로드하여 압축을 푼 뒤 실행합니다.

```bash
cp config.example.json config.json    # 填好 database 连接
./antifox                             # Windows 为 antifox.exe
```

[http://localhost:8787](http://localhost:8787)에 접속합니다.

### 방법 3: 소스에서 빌드

본 프로젝트의 **전체 소스 코드는 공개**되어 있습니다(AGPL-3.0). Go 1.24+ / Node 20+ / PostgreSQL / Python 3(보고서 렌더링용)이 필요합니다.

```bash
cd web && NEXT_EXPORT=1 npx next build && cd ..           # 前端静态导出
mkdir -p server/webui/dist && cp -r web/out/. server/webui/dist/   # 内嵌前端（dist 是构建产物，git 不跟踪，需先建目录）
CGO_ENABLED=0 go build -tags embedui -o antifox ./cmd/antifox
./antifox
```

스킬 내장과 개발 중 핫 리로드를 포함한 전체 절차는 [CONTRIBUTING.md](CONTRIBUTING.md)를 참고하세요.

> **간편 업데이트**: 베어메탈/소스 배포에서는 `./start.sh` 또는 systemd로 실행하면([`deploy/antifox.service`](deploy/antifox.service) 참고, `RestartForceExitStatus=75` 설정), 시스템 설정 페이지에서 새 버전을 확인하고 설치할 수 있습니다(SHA256 검증 / 원자적 교체 / 실패 시 롤백, 데이터에 영향 없음). Docker 배포에서는 `docker compose pull`을 사용합니다.

## 더 많은 화면

| 대시보드 | 작업 |
| :---: | :---: |
| ![대시보드](screenshots/dashboard.png) | ![작업](screenshots/tasks.png) |

## 프로젝트의 시작

AntiFox는 오픈소스 프로젝트 ARTEX(작성자 [@Autumn-27](https://github.com/Autumn-27))의 **v0.1.1을 기반으로 개발을 시작**했습니다. 이후에도 업스트림의 발전을 지속적으로 반영하며 서로 의견과 성과를 교류해 왔습니다. 기반을 마련해 준 원작자에게 감사를 표합니다.

자동 발견과 보고서 산출 및 전달은 서로 다른 목표입니다. ARTEX는 발견 기능에 강점을 갖추고 있으며, 보고서 산출 및 전달은 개별 프로젝트의 상황과 고객의 요구에 따라 달라집니다. AntiFox는 이 훌륭한 기반 위에서 보고서 산출 및 전달 단계에 엔지니어링 역량을 집중했습니다.

## ARTEX 대비 개선 사항

탐색 그래프 엔진, MITM 트래픽 기록, 규칙 기반 HITL 가로채기, 멀티 에이전트 오케스트레이션이라는 우수한 기반을 계승하여 다음 기능을 강화했습니다.

| 분야 | 설명 |
| --- | --- |
| **증적 기반 보고서 산출 및 전달** | 재현 과정의 즉시 DB 저장, 발견 내역의 악용 체인 단계별 표시, 각 단계와 실제 트래픽 패킷의 자동 연결(구문 강조 / 본문 검색 / 일치 건수) |
| **사람이 작성한 수준의 보고서** | AI 서술 + python-docx 조판으로 납품 가능한 .docx 생성(표지 / 목차 / 페이지 번호 / 취약점별 속성 표), 전체 보고서를 중국어 간체 / 중국어 번체 / 영어로 지원 |
| 보고서 관리 | 조직 단위 설정, 이름 지정 템플릿(발행 주체 / 로고 / 담당자 / CVSS), 작업별 생성, 보고서에 포함할 취약점 선택 |
| 취약점 관리 강화 | AI를 통한 구조화된 데이터 보강(CVSS / 영향 / 조치 방안 / 구조화된 재현 과정), 4단계 심각도, 일괄 데이터 보강, 세션 내 취약점 추가 기록 |
| 3개 언어 국제화 | 전체 UI에서 중국어 간체 / 중국어 번체 / 영어 지원 |
| 다중 사용자 권한(RBAC) | 시각적 권한 매트릭스를 이용한 사용자 정의 역할, 시스템 역할, 리소스 단위 범위, 로그인 감사 |
| 지식베이스 검색 증강 | 전역 + 작업별 2계층 pgvector RAG로 에이전트에 도메인 지식 제공 |
| 간편 업데이트 | 시스템 설정 페이지에서 GitHub Release의 새 버전 확인 및 설치(SHA256 검증 / 원자적 교체 / 실패 시 자동 롤백), 업데이트 시 데이터 유지 |

## 기술 아키텍처

Go 단일 백엔드(`go:embed`로 Next.js 프런트엔드 내장) + PostgreSQL로 구성됩니다. 핵심은 **이중 그래프 아키텍처**입니다. 전역으로 공유되는 자산 그래프(작업 간 자산 정보의 기준 저장소)와 작업별로 독립적인 탐색 그래프(목표 / 의도 / 사실 / 취약점의 진행 계보)를 앵커로 연결합니다. 엔진은 이벤트 기반으로 동작합니다. 그래프가 변경되면 플래너가 활성화되어 의도를 생성·전달하고, 워커가 의도를 받아 실행한 뒤 결과를 기록합니다. 이 기록이 다음 주기를 촉발하며, 목표가 입증될 때까지 반복됩니다.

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

## 핵심 기능

- 이중 그래프 아키텍처: 앵커로 연결된 전역 공유 자산 그래프 + 작업별 독립 탐색 그래프
- 멀티 에이전트 오케스트레이션: 이벤트 기반 엔진, 플래너의 의도 생성 / N개 워커의 실행 / 사용자와 소통하는 메인 에이전트
- 증적 기반 보고서 산출 및 전달: 재현 과정의 즉시 DB 저장, 발견 내역의 악용 체인 단계별 표시, 각 단계와 실제 트래픽 패킷 연결
- 사람이 작성한 수준의 3개 언어 보고서: AI 서술 + python-docx로 납품 가능한 .docx 생성
- MITM 트래픽 기록, 규칙 기반 HITL 가로채기, MCP / Skill 확장 체계, pgvector 지식베이스

## WeChat 공식 계정

AntiFox 실전 사례 분석, 기능 해설과 버전 업데이트 소식은 WeChat 공식 계정에서 확인하세요.

<div align="center">
<img src="screenshots/wechat-qr.jpg" alt="AntiFox WeChat 공식 계정" width="200" />
<br/>
<sub>WeChat으로 QR 코드 스캔 · <b>AntiFox</b></sub>
</div>

## 감사의 말

- ARTEX(작성자 [@Autumn-27](https://github.com/Autumn-27)) — 본 프로젝트의 기술적 기반입니다.

## 라이선스 및 면책 조항

본 프로젝트는 **AGPL-3.0** 라이선스로 공개되어 있습니다. 자세한 내용은 [LICENSE](LICENSE)를 참고하세요. 사용, 수정 및 재배포(네트워크 서비스 형태로 제공하는 경우 포함) 시 해당 라이선스 조항을 준수해야 합니다.

**AntiFox는 침투 테스트 도구이며, 자신이 소유하거나 관리하는 대상 또는 명시적인 서면 허가를 받은 대상에만 사용해야 합니다.** 아래 사용 지침은 법규 준수 안내와 안전한 사용을 위한 가이드이며, **AGPL-3.0 이외의 추가적인 라이선스 제한을 부과하지 않습니다.** AGPL은 어떠한 목적으로든 소프트웨어를 실행할 자유를 부여합니다. 허가 없이 대상을 테스트하는 행위는 프로젝트 조항과 별개로 대부분의 관할 지역에서 그 자체로 불법입니다.

### 허용되는 사용 범위
- **자신이 소유하거나 관리하는** 시스템 및 **명시적인 허가**를 받은 대상에 대한 보안 평가와 침투 테스트
- 조직 내부 보안 점검 및 개발 / 테스트 / 사전 운영 환경에서의 인가된 테스트
- 본 프로젝트의 열람, 학습, 연구 및 로컬 격리 환경에서의 기술 원리 검증
- 보안 연구, 교육 및 학술 목적의 사용

### 금지 사항
- **허가받지 않은 시스템, 웹사이트 또는 네트워크 서비스에 대한 스캔, 탐색, 취약점 악용 및 공격을 엄격히 금지합니다.**
- 불법 침입, 데이터 절취, 금품 갈취, 서비스 거부 및 그 밖의 파괴적·범죄적 활동에 사용하는 것을 엄격히 금지합니다.
- 사용자의 국가 / 지역 법규를 위반하는 행위에 본 도구를 사용하는 것을 엄격히 금지합니다.

### 법규 준수 책임
보안 테스트를 수행하기 전에 사용자는 대상에 대한 적법한 허가를 직접 확보하고, 해당 국가 / 지역의 사이버 보안, 데이터 보호 및 컴퓨터 범죄에 관한 모든 법규를 준수해야 합니다. 본 프로젝트의 사용으로 발생하는 모든 법적 책임과 결과는 사용자가 부담합니다.

### 면책 조항
본 프로젝트는 어떠한 명시적·묵시적 보증 없이 현 상태(AS IS)로 제공됩니다. 작성자와 기여자는 본 도구의 사용으로 발생하는 직접적·간접적 손실, 데이터 손실, 시스템 손상 또는 법적 분쟁에 대해 책임을 지지 않습니다. 본 프로젝트를 다운로드, 설치 또는 사용하면 위의 모든 조항을 읽고 이해했으며 이에 동의한 것으로 간주합니다.
