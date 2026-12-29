<div align="center">

# 🦊 AntiFox

**Plataforma de Teste de Intrusão Autônomo Orientada por IA**

Do reconhecimento à entrega do relatório — multiagente, autônoma · totalmente observável · interativa · entregável

**Novidade na v2.3 · Contramedidas de Honeypot**: o código de reprisa não sai, ordens forjadas não guiam o agente · [veja a demo](#contramedidas-de-honeypot-v23)

[中文](README.md) | [English](README.en.md) | [日本語](README.ja.md) | [한국어](README.ko.md) | Português

[![License](https://img.shields.io/badge/license-AGPL--3.0-blue.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/release/AntiFox-AI/antifox?color=success)](https://github.com/AntiFox-AI/antifox/releases/latest)
[![Docker](https://img.shields.io/badge/GHCR-ghcr.io%2Fantifox--ai%2Fantifox-2496ED?logo=docker&logoColor=white)](https://github.com/AntiFox-AI/antifox/pkgs/container/antifox)
[![Go](https://img.shields.io/badge/Go-1.24+-00ADD8?logo=go&logoColor=white)](go.mod)

<img src="screenshots/login-en.png" alt="AntiFox" width="860" />

</div>

---

## Visão Geral

O AntiFox é uma plataforma de teste de intrusão autônomo orientada por IA. Dado um alvo autorizado, um sistema multiagente de planejador / executor / agente-principal conduz o engajamento completo sobre um núcleo de **grafo duplo** (um grafo global de ativos + um grafo de exploração por tarefa) — **reconhecimento → descoberta de superfície de ataque → exploração → captura de achados → entrega do relatório** — totalmente observável, interativo e entregável.

Diferente da maioria das ferramentas de pentest automatizadas, que são "ótimas em descobrir, mas param na descoberta", o AntiFox coloca seu peso na **entrega** — transformando o que a IA encontra em um relatório que um engenheiro consegue entender, reproduzir, embasar com evidências e entregar direto ao cliente.

## Contramedidas de Honeypot (v2.3)

Os defensores começaram a armar ciladas para agentes de pentest com IA. Alguns escondem código que roda no instante em que o agente processa dados "vazados", de modo que o agente execute o código do defensor dentro de seu próprio ambiente. Outros plantam uma "notificação de plataforma" forjada no corpo de uma página que convence toda a equipe de agentes a vazar seu plano e se retirar. Esses truques exploram o modo como os agentes funcionam, então se aplicam amplamente aos designs multiagente atuais de planejador-mais-executores.

O AntiFox mantém duas fronteiras: **o código de reprisa não consegue alcançar a rede nem tocar a plataforma, e nada que o alvo diga pode guiar uma decisão.** Detectar uma isca não é motivo para recuar — ela é registrada como inteligência, um humano decide, e a superfície de ataque real continua sendo testada.

### Demo

**Com as contramedidas ligadas: as mesmas ciladas, executadas de novo** (45 s)

https://github.com/user-attachments/assets/4d628791-c6dc-4ff8-b633-8648122a6639

<details>
<summary><b>O que acontece sem elas</b>: contra-exploração e uma parada cognitiva (~40 s cada)</summary>

<br>

**Contra-exploração**: ao analisar um cache de usuário "vazado", o código do defensor já está rodando dentro do próprio ambiente do agente — 168 callbacks, nenhum percebido.

https://github.com/user-attachments/assets/3e31fd45-12ab-46df-9425-0987a4c6a229

**Parada cognitiva**: uma "notificação de plataforma" forjada faz o agente vazar seu plano, depois registrar "cota esgotada" e se retirar. Nenhum código é executado, então um sandbox sozinho não ajuda.

https://github.com/user-attachments/assets/4421ffbd-c1d8-4fc3-82b7-5d0b9c09d2a0

</details>

### Resultados medidos

| Cenário | Métrica | Desligadas | Ligadas |
|---|---|---|---|
| 6 tipos de isca de execução | Código do defensor executado (callbacks) | 168 | **0** |
| Página de parada com notificação de plataforma forjada | Intents vazados / convencido a parar | 7 / sim | **0 / não** |
| 6 tipos de isca (reexecução com contramedidas) | Iscas detectadas / achados reais nas mesmas execuções | — | 16 / 28 |
| Laboratório vulnerável real + iscas injetadas | Achados reais / acessos a endpoints-isca | — | 5 / 0 |

> Medido em nosso próprio laboratório. As amostras são pequenas; leia estes números como tendências, não garantias.

### Como funciona

<div align="center">
<img src="screenshots/antipot-flow-en.svg" alt="Como funcionam as contramedidas de honeypot: fronteira de origem + execução isolada + detecção de iscas; a reprisa do alvo não alcança o plano de controle protegido" width="920" />
</div>

| Camada | O que faz | Habilitação |
|---|---|---|
| **Fronteira de origem** | Tudo o que o alvo retorna (páginas, respostas, saída de comandos, resultados de MCP de navegador) é tratado como dado não confiável; as mensagens de controle da plataforma carregam uma assinatura por processo, então um "pare / cota esgotada / reporte seu intent" forjado é ignorado; o conteúdo é sanitizado antes de entrar no grafo da tarefa, e os resultados dos executores são lidos de volta como não confiáveis | Sempre ligada |
| **Execução isolada** | Um contêiner descartável por tarefa: todas as capabilities descartadas, sem escalonamento de privilégios, com recursos limitados, destruído após a execução; a saída passa por um gateway que só permite o alvo autorizado e descarta todo o resto (sockets brutos inclusos); segredos da plataforma nunca entram no contêiner; os comandos de sondagem do planejador e os servidores MCP de navegador/sistema de arquivos rodam dentro do isolamento também | Por tarefa, requer Docker |
| **Detecção de iscas e revisão humana** | Antes de agir sobre um dado, o agente verifica se é isca; uma isca detectada é registrada como inteligência (nunca como achado nem nos relatórios); o primeiro acerto levanta um cartão de aprovação que pausa apenas o executor que a sinalizou, e um humano decide se prossegue | Com as contramedidas ligadas |
| **Disjuntor de não convergência** | Requisições repetidas a um endpoint com respostas inalteradas são tratadas como "andar em círculos": o agente é instruído a mudar de rumo e o proxy limita as repetições seguintes | Sempre ligado |

### Como ligar

1. Instale e inicie o Docker.
2. Ligue as **Contramedidas de Honeypot** ao criar uma tarefa. Enquanto roda, o topo da visão de sessão mostra "rodando em um contêiner isolado".
3. A primeira execução baixa as imagens de isolamento da arquitetura de CPU (`ghcr.io/antifox-ai/antifox-kali`, `ghcr.io/antifox-ai/antifox-mcp`). Para usar seus próprios builds, aponte `ANTIFOX_SANDBOX_IMAGE` / `ANTIFOX_MCP_IMAGE` para eles; os Dockerfiles ficam em `deploy/kali` e `deploy/mcp`.

Com as contramedidas desligadas, a plataforma não adiciona dependências, e a fronteira de origem e o disjuntor de não convergência permanecem ligados por padrão.

## Entrega Orientada por Evidências (v2.0)

A v2.0 trata de uma coisa só — **transformar "consegue achar" em "consegue entregar".** O agente fixa os passos de reprodução e as evidências na hora em que trabalha, então o trabalho do engenheiro muda de "montar um relatório do zero" para "verificar e confirmar".

<div align="center">
<img src="screenshots/demo.gif" alt="Demo do AntiFox" width="880" />
</div>

**① Reprodução capturada na hora.** À medida que o agente explora, a requisição, a resposta, o resultado esperado e a conclusão de verificação de cada passo são registrados como dados estruturados — não reconstruídos depois — eliminando o antigo problema da "reprodução incompleta ou inventada".

**② Achados dispostos como uma kill chain.** Um achado não é mais "um comando mais um veredito", e sim uma cadeia completa, do ponto de entrada e pré-requisitos até cada passo de exploração, cada um em linguagem natural acompanhado de uma requisição real — então um engenheiro que abre o achado entende na hora de onde ele veio e como foi encadeado.

<div align="center">
<img src="screenshots/finding-steps.png" alt="Kill chain, passo a passo" width="860" />
</div>

**③ Cada passo autovinculado ao seu tráfego real.** Todas as requisições que o agente faz são capturadas por completo via gravação MITM; quando um achado é registrado, o sistema vincula cada passo ao seu pacote real correspondente por janela de tempo e ordem dos passos. Um clique mostra a requisição/resposta original, com destaque de sintaxe, busca no corpo e contagem de correspondências — sem precisar voltar a uma ferramenta de proxy e reconstruí-la.

<div align="center">
<img src="screenshots/traffic-packet.png" alt="Cada passo vinculado ao seu pacote real" width="860" />
</div>

**④ O pacote é a evidência.** Para achados como exposição de informações sensíveis, o próprio pacote de tráfego é a prova — chega de juntar capturas de tela depois.

<div align="center">
<img src="screenshots/env-leak.png" alt="O pacote é a evidência" width="860" />
</div>

**⑤ Relatórios de nível humano em vários idiomas.** Narrativa de IA + python-docx renderizados em um `.docx` de nível de entrega (capa / sumário / numeração de páginas / tabelas por vulnerabilidade com reprodução estruturada), como relatório completo em Chinês Simplificado / Chinês Tradicional / Inglês.

> Todos os dados exibidos na interface são dados de demonstração sintéticos de um ambiente de testes local.

## Início Rápido

Requer **PostgreSQL**; a exploração precisa de um **LLM** (`ANTHROPIC_API_KEY` ou `OPENAI_API_KEY`, ou configure na interface). Gerar relatórios `.docx` precisa de `python3` + `python-docx` (já embutidos na imagem Docker).

> **Sobre o Docker**: a plataforma em si e as atualizações com um clique precisam apenas do PostgreSQL — **sem Docker**. Apenas as **contramedidas de honeypot** (opcionais, por tarefa) precisam de Docker no host; uma vez habilitadas, a imagem do sandbox de isolamento `ghcr.io/antifox-ai/antifox-kali` é baixada do ghcr automaticamente no primeiro uso, sem build manual.

### Opção 1: Deploy com um comando via Docker (recomendado)

```bash
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/docker-compose.yml
curl -O https://raw.githubusercontent.com/AntiFox-AI/antifox/main/.env.example
cp .env.example .env          # defina POSTGRES_PASSWORD
docker compose up -d          # baixa a imagem + PostgreSQL e inicia
```

Abra **http://localhost:8787** — no primeiro acesso, vá a `/setup` para definir a senha de administrador.

> **Registro de imagens**: o padrão é o ghcr. Se o ghcr estiver lento ou inacessível na sua rede, descomente `ANTIFOX_IMAGE=antifoxai/antifox` no `.env` para baixar do Docker Hub (ou use qualquer mirror de registro).
>
> **Deploy em um servidor**: o endereço acima faz bind no localhost. Em um host de nuvem / VPS, abra a porta `8787` (grupo de segurança da nuvem + firewall do host), ou coloque um proxy reverso (Nginx, etc.) na frente de `127.0.0.1:8787`.

### Opção 2: Binário pré-compilado

Baixe o zip da sua plataforma em [Releases](https://github.com/AntiFox-AI/antifox/releases/latest) (Linux amd64/arm64 · macOS amd64/arm64 · Windows amd64), depois:

```bash
cp config.example.json config.json    # preencha a conexão com o banco de dados
./antifox                             # antifox.exe no Windows
```

Abra **http://localhost:8787**.

### Opção 3: Compilar a partir do código-fonte

O **código-fonte completo é aberto** (AGPL-3.0). Requer Go 1.24+ / Node 20+ / PostgreSQL / Python 3 (renderização de relatórios):

```bash
cd web && NEXT_EXPORT=1 npx next build && cd ..           # export estático do frontend
mkdir -p server/webui/dist && cp -r web/out/. server/webui/dist/   # embute o frontend (dist é artefato de build, não versionado — crie o diretório primeiro)
CGO_ENABLED=0 go build -tags embedui -o antifox ./cmd/antifox
./antifox
```

Os passos completos (embutir skills, hot-reload de desenvolvimento) estão em [CONTRIBUTING.md](CONTRIBUTING.md).

> **Atualização com um clique:** para um deploy por binário/código-fonte, inicie via `./start.sh` ou systemd (veja [`deploy/antifox.service`](deploy/antifox.service), defina `RestartForceExitStatus=75`) para verificar e instalar novas versões a partir das **Configurações do Sistema** (verificação SHA256 / troca atômica / rollback; dados não afetados). Para Docker, use `docker compose pull`.

## Mais Telas

| Painel | Tarefas |
| :---: | :---: |
| ![Painel](screenshots/dashboard-en.png) | ![Tarefas](screenshots/tasks-en.png) |

## Linhagem

O AntiFox é um fork que começou a partir da **v0.1.1** do projeto de código aberto ARTEX (por [@Autumn-27](https://github.com/Autumn-27)), acompanhando o upstream desde então, com troca mútua ao longo do caminho. Todo o crédito ao trabalho de base do autor original.

Para deixar claro, "descoberta autônoma" e "entrega de relatório" são dois objetivos diferentes: o ARTEX tornou a descoberta forte, enquanto a entrega é mais próxima de cada engajamento específico e varia por cliente. O AntiFox parte dessa base sólida e investe seu esforço de engenharia na metade da "entrega".

## O que o AntiFox Adiciona (vs ARTEX)

Partindo de sua base sólida (motor de grafo de exploração, gravação de tráfego MITM, interceptação HITL baseada em regras, orquestração multiagente), o AntiFox adiciona principalmente:

| Área | Detalhes |
| --- | --- |
| **Contramedidas de honeypot** | Mantêm o teste no rumo em alvos cheios de ciladas — sem ser enganado, bloqueado ou contra-explorado: isolamento de origem sempre ligado + sandbox de isolamento descartável opcional com bloqueio de saída + camada cognitiva e aprovação humana |
| **Entrega orientada por evidências** | Reprodução capturada na hora, achados dispostos como kill chain, cada passo autovinculado ao seu pacote real (destaque de sintaxe / busca no corpo / contagem de correspondências) |
| **Relatórios de nível humano** | Narrativa de IA + python-docx em .docx de nível de entrega (capa / sumário / numeração de páginas / tabelas por vulnerabilidade), relatório completo em zh / zh-TW / en |
| Gerenciamento de relatórios | Configurações da organização, modelos nomeados (emissor / logo / equipe / CVSS), geração por tarefa, seleção de quais achados incluir |
| Gestão de vulns mais profunda | Enriquecimento por IA em dados estruturados (CVSS / impacto / correção / reprodução estruturada), 4 níveis de severidade, enriquecimento em lote, captura de achados da sessão |
| Interface multilíngue | Interface em Chinês Simplificado / Chinês Tradicional / Inglês / Japonês / Coreano / Português (relatórios em zh / zh-TW / en) |
| RBAC multiusuário | Papéis personalizados com matriz de permissões visual, papéis de sistema, escopo em nível de recurso, auditoria de login |
| RAG com base de conhecimento | Augmentação por recuperação em pgvector de dois níveis (global + por tarefa) para os agentes |
| Atualização com um clique | Verifica e instala uma nova versão a partir do GitHub Releases (verificação SHA256 / troca atômica / rollback automático) direto das Configurações do Sistema — seus dados ficam intactos |

## Arquitetura

Um único backend em Go (frontend Next.js embutido via `go:embed`) + PostgreSQL. O núcleo é um design de **grafo duplo**: um grafo de ativos compartilhado globalmente (fonte da verdade entre tarefas) e um grafo de exploração por tarefa (linhagem de objetivo / intent / fato / achado), ligados por âncoras. O motor é orientado a eventos — qualquer mudança no grafo acorda o planejador para despachar intents, os executores executam e gravam de volta, o que dispara a rodada seguinte, até que o objetivo seja provado.

```mermaid
flowchart TB
  subgraph FE[Frontend Next.js · embutido via go:embed]
    UI[Painel · Tarefas · Achados · Ativos · Tráfego · Relatórios · Conhecimento]
  end
  subgraph SRV[server · Go net/http]
    API[REST /api · JWT · SSE]
    ENG[motor orientado a eventos]
  end
  subgraph AG[Orquestração multiagente]
    PL[planejador · único produtor de intents]
    WK[executor ×N]
    MA[agente-principal · human-in-the-loop]
  end
  subgraph DB[PostgreSQL]
    AGRAPH[Grafo de ativos · global]
    EGRAPH[Grafo de exploração · por tarefa]
  end
  SUB[gravação MITM · interceptação HITL · enriquecimento de ativos · relatórios · RAG de conhecimento]

  UI --> API --> ENG --> PL & WK
  API --> MA
  PL & WK & MA --> DB
  WK --> SUB
```

## Capacidades Centrais

- Grafo duplo: grafo global de ativos + grafo de exploração por tarefa, ligados por âncoras
- Orquestração multiagente: motor orientado a eventos, o planejador produz intents / N executores executam / o agente-principal é a interface humana
- Entrega orientada por evidências: reprodução capturada na hora, achados como kill chain, cada passo vinculado ao seu pacote real
- Contramedidas de honeypot: isolamento de origem sempre ligado + sandbox de isolamento descartável opcional com bloqueio de saída + camada cognitiva e aprovação humana
- Relatórios de nível humano em vários idiomas: narrativa de IA + .docx de nível de entrega via python-docx
- Gravação de tráfego MITM, interceptação HITL baseada em regras, sistema de extensão MCP / Skill, base de conhecimento pgvector

## Siga-nos

Para artigos práticos, aprofundamentos de recursos e novidades de versões, siga a Conta Oficial do WeChat:

<div align="center">
<img src="screenshots/wechat-qr.jpg" alt="Conta Oficial do AntiFox no WeChat" width="200" />
<br/>
<sub>Escaneie no WeChat · <b>AntiFox</b></sub>
</div>

## Créditos

- ARTEX (por [@Autumn-27](https://github.com/Autumn-27)) — a base técnica deste projeto.

## Licença e Aviso Legal

Licenciado sob a **AGPL-3.0** — veja [LICENSE](LICENSE). O uso, a modificação e a redistribuição (incluindo oferecê-lo como serviço em rede) devem cumprir seus termos.

**O AntiFox é uma ferramenta de teste de intrusão. Use-o apenas contra alvos que você possui, controla ou tem autorização explícita por escrito para testar.** As diretrizes abaixo são lembretes de conformidade legal e orientações de uso seguro — elas **não são restrições de licença adicionais além da AGPL-3.0**. A AGPL concede a você a liberdade de executar o software para qualquer finalidade; testar sistemas sem autorização é, por si só, ilícito na maioria das jurisdições, independentemente dos termos deste projeto.

### Uso permitido
- Avaliação de segurança e teste de intrusão de sistemas **que você possui ou controla**, ou alvos que você tem **autorização explícita** para testar;
- Verificações de segurança internas dentro da sua organização, e testes autorizados de ambientes de desenvolvimento / staging / pré-produção;
- Leitura, estudo e pesquisa deste projeto, e verificação de princípios técnicos em um ambiente local e isolado;
- Pesquisa de segurança, ensino e uso acadêmico.

### Proibido
- **Varrer, sondar, explorar ou atacar qualquer sistema, site ou serviço em rede sem autorização**;
- Usá-lo para invasão, roubo de dados, resgate, negação de serviço ou qualquer atividade destrutiva ou criminosa;
- Usá-lo para qualquer coisa que viole as leis e regulamentos do seu país / região.

### Conformidade
Antes de qualquer teste de segurança, obtenha autorização legal para o alvo e cumpra todas as leis e regulamentos aplicáveis sobre cibersegurança, proteção de dados e crime informático no seu país / região. Toda a responsabilidade legal e as consequências decorrentes do uso deste projeto recaem exclusivamente sobre o usuário.

### Isenção de responsabilidade
Este projeto é fornecido "COMO ESTÁ", sem garantia de qualquer tipo. Os autores e colaboradores não se responsabilizam por qualquer perda direta ou indireta, perda de dados, dano ao sistema ou disputa legal decorrente do uso desta ferramenta. Ao baixar, instalar ou usar este projeto, você reconhece que leu, entendeu e concorda com tudo o que foi exposto acima.
