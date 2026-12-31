package server

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"antifox/agent"
	pgdb "antifox/db"
	"antifox/engine/mcp"
	actool "antifox/engine/tool"
	"antifox/enrich"
	"antifox/guard"
	"antifox/intercept"
	"antifox/traffic"
)

// Task is one engagement: a description + goal + its own exploration store,
// sharing the process-wide asset store. ID is the PG task id as a string; ExpID
// is the exploration the task owns.
type Task struct {
	ID           string `json:"id"`
	ExpID        int64  `json:"exploration_id"`
	Name         string `json:"name"` // 简短任务名/目标；空=回退 #id·描述
	Description  string `json:"description"`
	Goal         string `json:"goal"`
	CreatedAt    int64  `json:"created_at"`
	CompletedAt  int64  `json:"completed_at,omitempty"` // 进入终态的 unix 秒;0=未完成
	Paused       bool   `json:"paused"`
	ParentRef    string `json:"parent_ref,omitempty"`     // 父任务 id(编排 spawn 记录)
	LLMProfileID *int64 `json:"llm_profile_id,omitempty"` // 指定运行本任务 planner/worker 的 LLM 配置;nil=用全局激活配置
	Status       string `json:"status"`                   // persisted lifecycle status (done/failed/timeout 为终态；空/其它则由运行态推导)
	// 任务级超时(见 docs/任务级超时与收尾设计.md)。DeadlineAt/FirstRunAt 为 unix 秒,0=未设/未运行。
	TimeoutSeconds int                    `json:"timeout_seconds"`
	FirstRunAt     int64                  `json:"first_run_at,omitempty"`
	DeadlineAt     int64                  `json:"deadline_at,omitempty"`
	Egress         string                 `json:"egress,omitempty"` // 出口代理:''=跟随全局|'direct'=直连|'proxy'=走全局代理
	AntiPot        bool                   `json:"antipot"`          // 反pot 对抗:worker 命令跑一次性 Docker 沙箱(出口锁死授权目标)，防目标反制
	Store          *pgdb.ExplorationStore `json:"-"`
	Guard          *guard.Guard           `json:"-"`
	notify         chan struct{}

	// doneIntents accumulates the ids of intents that completed since the last
	// planning round consumed them. The debounce coalesces a burst of completions
	// into one round, so several ids may pile up before drainDone() clears them.
	doneMu      sync.Mutex
	doneIntents []int64
}

// Manager owns the PostgreSQL data source (asset graph + every task's exploration
// graph + config) and the in-memory set of task handles.
type Manager struct {
	dir         string
	pg          *pgdb.DB
	assets      *pgdb.AssetStore
	traffic     *traffic.Traffic       // process-wide recording proxy (may be nil)
	enrich      *enrich.Engine         // engine-side asset auto-completion (DNS/HTTP)
	interceptor *intercept.Interceptor // user-configured tool-call interception rules

	mu        sync.RWMutex
	tasks     map[string]*Task
	active    string
	trafficOn bool // 流量捕获开关（默认关；settings.traffic_capture）
	// 联网搜索开关与来源（默认关；settings.web_search_*）。brave-free 需要 braveKey；tavily 需要 tavilyKey。
	// webSearchProxy 是独立出口代理(http/https/socks5)，与记录流量的 MITM 代理无关。
	webSearchOn      bool
	webSearchBackend string
	braveKey         string
	tavilyKey        string
	webSearchProxy   string
	// egress scope allowlist cache (for the traffic proxy's out-of-scope auditing);
	// see egress_scope.go. Guarded by its own mutex to avoid holding mu during DB hits.
	egressMu        sync.Mutex
	egressHosts     map[string]struct{}
	egressLoopPorts map[string]struct{} // host-gateway ports a running anti-pot task authorizes (loopback targets); refreshed with egressHosts
	egressAntiPot   string              // cached id of a running anti-pot task ("" = none); refreshed with egressHosts
	egressExpires   time.Time
	// 反pot HITL 出口审批（egress_scope.go）：enforce 模式下未授权出口主机 → 开审批卡
	// + 403 待批；人批准后 host 进 egressApproved → agent 重试通过。按任务键，终态/Rerun 清。
	// egressAsking 防同 (task,host) 重复建 pending。都在 egressApprMu 下读写。
	egressApprMu   sync.Mutex
	egressApproved map[string]map[string]bool // taskID -> host -> true（人已批准出口）
	egressAsking   map[string]map[string]bool // taskID -> host -> true（pending 已建，dedup）
}

// Settings keys the UI toggles at runtime.
const (
	settingTrafficCapture   = "traffic_capture"
	settingWebSearchOn      = "web_search_enabled"
	settingWebSearchBackend = "web_search_backend"
	settingBraveKey         = "brave_search_api_key"
	settingTavilyKey        = "tavily_search_api_key"
	settingWebSearchProxy   = "web_search_proxy"
	settingWorkers          = "workers"
	settingLLMPoolEnabled   = "llm_pool_enabled" // LLM 故障转移(轮询)总开关，默认关
	settingGlobalProxy      = "global_proxy"     // 全局出口代理(http/https/socks5)：agent 目标流量作 MITM 上游出网；空=直连
	// defaultWebSearchBackend is used when web search is on but no backend was picked.
	defaultWebSearchBackend = "ddgs"
	// defaultWorkers is the concurrent work-agent count when the setting is unset.
	defaultWorkers = 3
)

// Workers returns the configured concurrent work-agent count (default 3). Read
// per-task at engine.Run, so a change applies to tasks started afterwards.
func (m *Manager) Workers() int {
	v, ok, err := m.pg.GetSetting(settingWorkers)
	if err != nil || !ok {
		return defaultWorkers
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return defaultWorkers
	}
	return n
}

// SetWorkers persists the concurrent work-agent count. Values <=0 are rejected.
func (m *Manager) SetWorkers(n int) error {
	if n <= 0 {
		return fmt.Errorf("workers 必须 >0")
	}
	return m.pg.SetSetting(settingWorkers, strconv.Itoa(n))
}

// Enrich returns the asset auto-completion engine (may be nil if init failed).
func (m *Manager) Enrich() *enrich.Engine { return m.enrich }

// NewManager connects to PostgreSQL and, if proxyAddr is non-empty, starts the
// traffic-recording proxy. PostgreSQL is required (it is the single data source).
func NewManager(dir, proxyAddr string) (*Manager, error) {
	// Resolve the data dir to an ABSOLUTE path up front. Every data path derives
	// from it — notably the MITM CA cert, whose path is injected into worker shells
	// (SSL_CERT_FILE/CURL_CA_BUNDLE) and read by WebFetch. A relative path (the
	// default is "./data" under `go run`) only resolves when the current working
	// directory happens to match, so curl/WebFetch in a different CWD fail to load
	// the CA → TLS to the proxy breaks (curl 000 / EOF). Absolute makes it CWD-proof.
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// Strip platform secrets (DB DSN, LLM/cloud/git keys, JWT…) from the env
	// inherited by every agent-spawned subprocess, so a detonated target can't
	// exfiltrate them. Layered proxy/CA/TOOL_ vars are added after filtering.
	actool.EnvFilter = scrubSecretEnv
	mcp.EnvFilter = scrubSecretEnv // same scrub for spawned stdio MCP servers (browser/filesystem/…)
	dsn, source, err := pgdb.DSN()
	if err != nil {
		return nil, err
	}
	log.Printf("[pg] 数据库配置来源: %s", source)
	pg, err := pgdb.Open(dsn)
	if err != nil {
		return nil, err
	}
	m := &Manager{dir: dir, pg: pg, assets: pg.Assets(), tasks: map[string]*Task{}, interceptor: intercept.New(pg)}
	// 加载可信反代网段（默认仅回环）。反代不在回环时经设置 auth.trusted_proxies 显式声明，
	// 否则其转发的 X-Forwarded-For 不被采信——避免私网客户端伪造来源绕过登录锁定。
	if v, _, _ := pg.GetSetting("auth.trusted_proxies"); strings.TrimSpace(v) != "" {
		SetTrustedProxies(v)
	}
	if proxyAddr != "" {
		tr, err := traffic.Open(filepath.Join(dir, "traffic"), proxyAddr)
		if err != nil {
			log.Printf("[traffic] disabled: %v", err)
		} else {
			m.traffic = tr
			tr.SetScopeChecker(m.egressScopeCheck) // 出口 scope 白名单（反pot 任务下强制，否则仅审计）
			m.applyGlobalProxy()                   // 恢复持久化的全局出口代理(作 MITM 上游)
			go func() {
				log.Printf("[traffic] recording proxy on %s (loopback/private clients only; set HTTP_PROXY=%s + trust _ca CA)", proxyAddr, redactProxyCred(tr.ProxyAddr()))
				if err := tr.Start(); err != nil {
					log.Printf("[traffic] proxy stopped: %v", err)
				}
			}()
		}
	}
	// Asset auto-completion engine (§5): HTTP probes routed through the recording
	// proxy (via m.ProxyAddr, which honors the traffic-capture toggle).
	m.trafficOn = pg.GetBool(settingTrafficCapture, false)
	// Load persisted web-search config (default: off, ddgs).
	m.webSearchOn = pg.GetBool(settingWebSearchOn, false)
	if v, ok, _ := pg.GetSetting(settingWebSearchBackend); ok && v != "" {
		m.webSearchBackend = v
	} else {
		m.webSearchBackend = defaultWebSearchBackend
	}
	if v, ok, _ := pg.GetSetting(settingBraveKey); ok {
		m.braveKey = v
	}
	if v, ok, _ := pg.GetSetting(settingTavilyKey); ok {
		m.tavilyKey = v
	}
	if v, ok, _ := pg.GetSetting(settingWebSearchProxy); ok {
		m.webSearchProxy = v
	}
	m.enrich = enrich.New(m.assets, m.ProxyAddr, 4)
	// Reconcile the seeded browser MCP with the persisted capture state, so a
	// restart with capture already on keeps Playwright routed through the proxy.
	m.syncBrowserMCPProxy()
	// Make the seeded filesystem MCP portable: migrate the broken /tmp/antifox-fs
	// default to a persistent <dataDir>/fs-sandbox and ensure the dir exists.
	m.ensureFilesystemMCPSandbox()
	return m, nil
}

// TrafficEnabled reports whether traffic capture is on (default off). When off,
// no proxy/traffic tools/prompt are injected into agents (nothing is recorded).
func (m *Manager) TrafficEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.trafficOn
}

// LLMPoolEnabled reports whether LLM failover (轮询) is on (default off). Read from
// PG each call — it changes rarely and is never on a hot path.
func (m *Manager) LLMPoolEnabled() bool {
	if m.pg == nil {
		return false
	}
	return m.pg.GetBool(settingLLMPoolEnabled, false)
}

// SetLLMPoolEnabled persists the failover toggle. Callers rebuild the agents
// (applyLLM) afterwards so the active provider is (un)wrapped with the pool.
func (m *Manager) SetLLMPoolEnabled(on bool) error {
	return m.pg.SetBool(settingLLMPoolEnabled, on)
}

// SetTrafficEnabled persists and applies the traffic-capture toggle. Callers must
// rebuild the agents (applyLLM) afterwards so the new proxy/tools/prompt take hold.
func (m *Manager) SetTrafficEnabled(on bool) error {
	if err := m.pg.SetBool(settingTrafficCapture, on); err != nil {
		return err
	}
	m.mu.Lock()
	m.trafficOn = on
	m.mu.Unlock()
	// Inject (on) or strip (off) the recording proxy + CA on the browser MCP so
	// Playwright routes through the MITM. Must run after the flag flip above, since
	// ProxyAddr/ProxyCACert honor it. putSettings rebuilds agents next (applyLLM),
	// which re-spawns the MCP with the new args/env.
	m.syncBrowserMCPProxy()
	return nil
}

// WebSearch returns the current web-search config: whether it is enabled, the
// backend ("ddgs" | "brave-free" | "tavily"), the Brave API key, the Tavily API
// key (each empty unless set), and the dedicated egress proxy (empty = direct).
func (m *Manager) WebSearch() (on bool, backend, braveKey, tavilyKey, proxy string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	backend = m.webSearchBackend
	if backend == "" {
		backend = defaultWebSearchBackend
	}
	return m.webSearchOn, backend, m.braveKey, m.tavilyKey, m.webSearchProxy
}

// WebSearchOpts returns the config as the agent-package struct the server pushes
// into each agent. Disabled when off, or when a keyed backend is selected without
// its key (so a half-configured backend never silently drops the tool at session build).
func (m *Manager) WebSearchOpts() agent.WebSearchOpts {
	on, backend, braveKey, tavilyKey, proxy := m.WebSearch()
	if on && backend == "brave-free" && strings.TrimSpace(braveKey) == "" {
		on = false
	}
	if on && backend == "tavily" && strings.TrimSpace(tavilyKey) == "" {
		on = false
	}
	return agent.WebSearchOpts{Enabled: on, Backend: backend, BraveKey: braveKey, TavilyKey: tavilyKey, Proxy: proxy}
}

// SetWebSearch persists and applies the web-search settings. braveKey, tavilyKey, and
// proxy are each left untouched when nil (so toggling the switch doesn't wipe a saved
// key/proxy; pass a pointer to "" to clear). Callers must rebuild agents (applyLLM)
// afterwards so the settings take effect.
func (m *Manager) SetWebSearch(on bool, backend string, braveKey, tavilyKey, proxy *string) error {
	backend = strings.TrimSpace(backend)
	if backend == "" {
		backend = defaultWebSearchBackend
	}
	if err := m.pg.SetBool(settingWebSearchOn, on); err != nil {
		return err
	}
	if err := m.pg.SetSetting(settingWebSearchBackend, backend); err != nil {
		return err
	}
	m.mu.Lock()
	m.webSearchOn = on
	m.webSearchBackend = backend
	m.mu.Unlock()
	if braveKey != nil {
		if err := m.pg.SetSetting(settingBraveKey, *braveKey); err != nil {
			return err
		}
		m.mu.Lock()
		m.braveKey = *braveKey
		m.mu.Unlock()
	}
	if tavilyKey != nil {
		if err := m.pg.SetSetting(settingTavilyKey, *tavilyKey); err != nil {
			return err
		}
		m.mu.Lock()
		m.tavilyKey = *tavilyKey
		m.mu.Unlock()
	}
	if proxy != nil {
		p := strings.TrimSpace(*proxy)
		if err := m.pg.SetSetting(settingWebSearchProxy, p); err != nil {
			return err
		}
		m.mu.Lock()
		m.webSearchProxy = p
		m.mu.Unlock()
	}
	return nil
}

// browserMCPName is the seeded Playwright MCP whose proxy args + CA env are kept
// in sync with the traffic-capture toggle.
const browserMCPName = "browser"

// syncBrowserMCPProxy reconciles the seeded browser MCP's proxy args + CA env with
// the current traffic-capture state: capture on → route Playwright through the
// recording proxy (--proxy-server) and trust its MITM CA (NODE_EXTRA_CA_CERTS);
// capture off → strip both. Idempotent, and a no-op if the user deleted/renamed the
// MCP. Must be called WITHOUT m.mu held (ProxyAddr/ProxyCACert take the lock).
func (m *Manager) syncBrowserMCPProxy() {
	servers, err := m.pg.ListMCP()
	if err != nil {
		log.Printf("[mcp] browser 代理同步: 读取 MCP 列表失败: %v", err)
		return
	}
	var srv *pgdb.MCPServer
	for _, s := range servers {
		if s.Name == browserMCPName {
			srv = s
			break
		}
	}
	if srv == nil {
		return // user removed/renamed it — leave it alone
	}

	proxy := m.ProxyAddr()  // "" when capture off
	cert := m.ProxyCACert() // "" when capture off

	args := stripProxyArgs(decodeStrSlice(srv.Args))
	env := decodeStrMap(srv.Env)
	delete(env, "NODE_EXTRA_CA_CERTS")
	if proxy != "" {
		args = append(args, "--proxy-server", proxy)
		if cert != "" {
			env["NODE_EXTRA_CA_CERTS"] = cert
		}
	}
	srv.Args = encodeJSON(args)
	srv.Env = encodeJSON(env)
	if _, err := m.pg.SaveMCP(srv); err != nil {
		log.Printf("[mcp] browser 代理同步失败: %v", err)
		return
	}
	if proxy != "" {
		log.Printf("[mcp] browser MCP 已挂捕获代理 %s (CA %s)", redactProxyCred(proxy), cert)
	} else {
		log.Printf("[mcp] browser MCP 已移除捕获代理配置")
	}
}

const filesystemMCPName = "filesystem"

// ensureFilesystemMCPSandbox makes the seeded filesystem MCP portable across
// deploys. The seed default path (/tmp/antifox-fs) is ephemeral and usually absent,
// so @modelcontextprotocol/server-filesystem exits at once with "connection
// closed". This migrates that exact broken default to a persistent
// <dataDir>/fs-sandbox, and MkdirAll's whatever path is configured so it always
// exists (fresh deploy / post-reboot). Idempotent; a no-op if the user removed the
// MCP. Self-heals existing DBs on every startup. Call WITHOUT m.mu held.
func (m *Manager) ensureFilesystemMCPSandbox() {
	servers, err := m.pg.ListMCP()
	if err != nil {
		log.Printf("[mcp] filesystem 沙箱同步: 读取 MCP 列表失败: %v", err)
		return
	}
	var srv *pgdb.MCPServer
	for _, s := range servers {
		if s.Name == filesystemMCPName {
			srv = s
			break
		}
	}
	if srv == nil {
		return // user removed/renamed it — leave it alone
	}
	args := decodeStrSlice(srv.Args)
	if len(args) == 0 {
		return
	}
	dir := args[len(args)-1] // server-filesystem takes the sandbox root as its last arg
	want := filepath.Join(m.dir, "fs-sandbox")
	// Migrate the broken seed default (/tmp/antifox-fs) AND any stale foreign
	// fs-sandbox path baked into a restored DB from another host (e.g. a dev
	// machine's /tmp/<data>/fs-sandbox landing on this VPS via pg_restore) to
	// THIS host's <dataDir>/fs-sandbox. A genuinely custom path (base != fs-sandbox)
	// is left untouched.
	if dir != want && (dir == "/tmp/antifox-fs" || filepath.Base(dir) == "fs-sandbox") {
		dir = want
		args[len(args)-1] = dir
		srv.Args = encodeJSON(args)
		if _, err := m.pg.SaveMCP(srv); err != nil {
			log.Printf("[mcp] filesystem 沙箱路径迁移失败: %v", err)
		} else {
			log.Printf("[mcp] filesystem 沙箱路径 → %s", dir)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		log.Printf("[mcp] filesystem 沙箱目录创建失败 %s: %v", dir, err)
	}
}

// stripProxyArgs removes any --proxy-server/--proxy-bypass flags (both "--flag val"
// and "--flag=val" forms) so they can be re-added cleanly from current state,
// without mutating the input slice.
func stripProxyArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--proxy-server" || a == "--proxy-bypass" {
			i++ // skip the following value too
			continue
		}
		if strings.HasPrefix(a, "--proxy-server=") || strings.HasPrefix(a, "--proxy-bypass=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func decodeStrSlice(raw json.RawMessage) []string {
	var out []string
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func decodeStrMap(raw json.RawMessage) map[string]string {
	out := map[string]string{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func encodeJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}

// HostTools are runtime host-provided tools added to EVERY agent's base list (via
// ToolAugment); the tools table then filters them per-agent binding. Currently the
// traffic tools, gated by the global capture switch: empty when capture is off, so
// no agent gets traffic_search/traffic_get regardless of binding.
func (m *Manager) HostTools() []actool.CoreTool {
	if m.traffic == nil || !m.TrafficEnabled() {
		return nil
	}
	return m.traffic.Tools()
}

func (m *Manager) Assets() *pgdb.AssetStore  { return m.assets }
func (m *Manager) PG() *pgdb.DB              { return m.pg }
func (m *Manager) Traffic() *traffic.Traffic { return m.traffic }

// redactProxyCred strips the "user:secret@" userinfo from a proxy URL so the
// per-process Basic proxy credential never lands in logs or API responses.
func redactProxyCred(u string) string {
	if j := strings.Index(u, "://"); j >= 0 {
		if at := strings.Index(u[j+3:], "@"); at >= 0 {
			return u[:j+3] + u[j+3+at+1:]
		}
	}
	return u
}

// ProxyAddr returns the recording proxy address agents route through — empty when
// traffic capture is off, so no proxy is injected (agent runs direct, no recording).
func (m *Manager) ProxyAddr() string {
	if m.traffic == nil || !m.TrafficEnabled() {
		return ""
	}
	return m.traffic.ProxyAddr()
}

// GlobalProxy returns the configured global egress proxy URL ("" = direct).
func (m *Manager) GlobalProxy() string {
	v, _, _ := m.pg.GetSetting(settingGlobalProxy)
	return strings.TrimSpace(v)
}

// SetGlobalProxy validates + persists the global egress proxy and hot-applies it as the
// MITM upstream, so all captured target traffic forwards through it (hides source IP).
// Empty = direct. Takes effect immediately (atomic swap); no restart needed.
func (m *Manager) SetGlobalProxy(raw string) error {
	raw = strings.TrimSpace(raw)
	if m.traffic != nil {
		if err := m.traffic.SetUpstream(raw); err != nil { // validates scheme/URL before persisting
			return err
		}
	}
	return m.pg.SetSetting(settingGlobalProxy, raw)
}

// applyGlobalProxy restores the persisted global egress proxy as the MITM upstream on
// startup. No-op when unset or when traffic capture is unavailable.
func (m *Manager) applyGlobalProxy() {
	if m.traffic == nil {
		return
	}
	raw := m.GlobalProxy()
	if raw == "" {
		return
	}
	if err := m.traffic.SetUpstream(raw); err != nil {
		log.Printf("[traffic] 全局出口代理无效，忽略：%v", err)
		return
	}
	log.Printf("[traffic] 全局出口代理已启用：目标流量经 %s 出网", raw)
}

// ProxyCACert returns the recording proxy's CA cert path (empty when no proxy or
// traffic capture is off), which WebFetch trusts to verify HTTPS through the MITM.
func (m *Manager) ProxyCACert() string {
	if m.traffic == nil || !m.TrafficEnabled() {
		return ""
	}
	return m.traffic.CACertPath()
}

func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.traffic != nil {
		m.traffic.Close()
	}
	return m.pg.Close()
}

// isTerminalStatus reports whether a task status is terminal (done/failed/timeout).
// Package-local shim over db.IsTerminal so all server files share one definition.
func isTerminalStatus(status string) bool { return pgdb.IsTerminal(status) }

// unixOrZero returns t's unix seconds, or 0 when the time is nil.
func unixOrZero(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return t.Unix()
}

func taskFromPG(pt *pgdb.Task, store *pgdb.ExplorationStore, ic *intercept.Interceptor) *Task {
	return &Task{
		ID: strconv.FormatInt(pt.ID, 10), ExpID: pt.ExplorationID,
		Name:        pt.Name,
		Description: pt.Description, Goal: pt.Goal, CreatedAt: pt.CreatedAt.Unix(), Paused: pt.Paused,
		CompletedAt: unixOrZero(pt.CompletedAt), Status: pt.Status, ParentRef: pt.ParentRef,
		LLMProfileID:   pt.LLMProfileID,
		TimeoutSeconds: pt.TimeoutSeconds, FirstRunAt: unixOrZero(pt.FirstRunAt), DeadlineAt: unixOrZero(pt.DeadlineAt),
		Egress: pt.Egress, AntiPot: pt.AntiPot,
		Store: store, Guard: guard.NewWithInterceptor(ic), notify: make(chan struct{}, 1),
	}
}

// wireTaskGuard attaches runtime detectors to a task's Guard that depend on Manager state —
// currently the anti-pot ④ tarpit detector (fed by the traffic proxy). No-op when capture off.
func (m *Manager) wireTaskGuard(t *Task) {
	if t == nil || t.Guard == nil || m.traffic == nil {
		return
	}
	t.Guard.SetTarpitCheck(m.traffic.IsTarpit)
}

// CreateTask creates a task + its exploration and makes it active.
// timeoutSeconds is the task-level wall-clock budget (0 = 不限时).
func (m *Manager) CreateTask(name, description, goal, egress string, llmProfileID *int64, timeoutSeconds int, antipot bool) (*Task, error) {
	pt, err := m.pg.CreateTask(name, description, goal, egress, llmProfileID, timeoutSeconds, antipot)
	if err != nil {
		return nil, err
	}
	t := taskFromPG(pt, m.pg.Exploration(pt.ExplorationID), m.interceptor)
	m.wireTaskGuard(t)
	m.mu.Lock()
	m.tasks[t.ID] = t
	m.active = t.ID
	m.mu.Unlock()
	m.applyTaskEgress(t.ID) // 新任务成为 active → 据其出口选择设 MITM 上游
	return t, nil
}

// applyTaskEgress sets the MITM upstream per a task's egress choice, resolved against the
// global proxy: 'direct' = force direct; ” (follow) / 'proxy' = the global proxy if set.
// Called when a task is created or activated so its target traffic routes per the choice.
// No-op without traffic capture. The MITM has a single shared upstream, so the active
// task's choice wins — intended for sequential task runs, not concurrent tasks on
// different egress.
func (m *Manager) applyTaskEgress(id string) {
	if m.traffic == nil || m.pg == nil {
		return
	}
	target := m.GlobalProxy() // default: follow global
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		if tk, _ := m.pg.GetTask(n); tk != nil && strings.TrimSpace(tk.Egress) == "direct" {
			target = "" // this task opts out → direct
		}
	}
	_ = m.traffic.SetUpstream(target)
}

// LoadExisting rebuilds in-memory task handles from the PG task registry.
func (m *Manager) LoadExisting() []*Task {
	pts, err := m.pg.ListTasks()
	if err != nil {
		log.Printf("[manager] reload: %v", err)
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var loaded []*Task
	for _, pt := range pts {
		id := strconv.FormatInt(pt.ID, 10)
		if _, ok := m.tasks[id]; ok {
			continue
		}
		t := taskFromPG(pt, m.pg.Exploration(pt.ExplorationID), m.interceptor)
		m.wireTaskGuard(t)
		m.tasks[id] = t
		loaded = append(loaded, t)
	}
	if m.active == "" {
		var newest *Task
		for _, t := range m.tasks {
			if newest == nil || t.CreatedAt > newest.CreatedAt {
				newest = t
			}
		}
		if newest != nil {
			m.active = newest.ID
		}
	}
	if len(loaded) > 0 {
		log.Printf("[manager] reloaded %d task(s) from PG", len(loaded))
	}
	return loaded
}

// SetTaskPaused persists a task's paused state (survives restart) and mirrors it on the
// live handle. Un-pausing also pushes the deadline back by the paused duration (the
// timeout freezes while paused); the resulting deadline unix is returned (0 = 不限/未运行)
// so the caller can refresh the engine's cached deadline before the task runs again.
func (m *Manager) SetTaskPaused(id string, paused bool) (int64, error) {
	var dlUnix int64
	if m.pg != nil {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return 0, err
		}
		dl, err := m.pg.SetPaused(n, paused)
		if err != nil {
			return 0, err
		}
		if dl != nil {
			dlUnix = dl.Unix()
		}
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.Paused = paused
		t.DeadlineAt = dlUnix
	}
	m.mu.Unlock()
	return dlUnix, nil
}

// TaskStatus returns a task's current in-memory status (empty if unknown).
func (m *Manager) TaskStatus(id string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if t := m.tasks[id]; t != nil {
		return t.Status
	}
	return ""
}

// TaskPaused returns a task's current in-memory paused flag.
func (m *Manager) TaskPaused(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if t := m.tasks[id]; t != nil {
		return t.Paused
	}
	return false
}

// TaskAntiPot returns a task's current in-memory anti-pot flag.
func (m *Manager) TaskAntiPot(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if t := m.tasks[id]; t != nil {
		return t.AntiPot
	}
	return false
}

// TaskLLMProfileID returns a copy of a task's pinned LLM profile id (nil if unpinned).
func (m *Manager) TaskLLMProfileID(id string) *int64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if t := m.tasks[id]; t != nil && t.LLMProfileID != nil {
		v := *t.LLMProfileID
		return &v
	}
	return nil
}

// StampTaskFirstRun stamps first_run_at + deadline_at on the first real run (idempotent
// in DB) and mirrors deadline_at on the live handle. Returns the deadline unix (0 = 不限).
func (m *Manager) StampTaskFirstRun(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0, err
	}
	m.mu.RLock()
	timeout := 0
	if t := m.tasks[id]; t != nil {
		timeout = t.TimeoutSeconds
	}
	m.mu.RUnlock()
	dl, err := m.pg.StampFirstRun(n, timeout)
	if err != nil {
		return 0, err
	}
	var dlUnix int64
	if dl != nil {
		dlUnix = dl.Unix()
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		if t.FirstRunAt == 0 {
			t.FirstRunAt = time.Now().Unix()
		}
		t.DeadlineAt = dlUnix
	}
	m.mu.Unlock()
	return dlUnix, nil
}

// SetTaskStatusGuarded sets a TERMINAL status only if the task isn't already terminal
// (resolves the completed↔timeout race — first terminal writer wins). Reflects the
// won status on the live handle. won=false means another terminal already stuck.
func (m *Manager) SetTaskStatusGuarded(id, status string) (won bool, err error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return false, err
	}
	won, err = m.pg.SetTerminalStatusGuarded(n, status)
	if err != nil || !won {
		return won, err
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.Status = status
		t.Paused = false // 终态即不再"暂停"（与 DB 一致）
		if t.CompletedAt == 0 {
			t.CompletedAt = time.Now().Unix()
		}
	}
	m.mu.Unlock()
	return true, nil
}

// SetTaskStatus persists a task's lifecycle status (e.g. "done") and reflects it
// on the in-memory handle so the derived DTO status shows it without a reload.
func (m *Manager) SetTaskStatus(id, status string) error {
	if m.pg != nil {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return err
		}
		if err := m.pg.SetStatus(n, status); err != nil {
			return err
		}
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.Status = status
		// mirror the DB's completed_at stamp on the live handle so the DTO shows the
		// finish time without a reload (terminal → stamp once; else clear).
		if pgdb.IsTerminal(status) {
			t.Paused = false // 终态即不再"暂停"（与 DB 一致）
			if t.CompletedAt == 0 {
				t.CompletedAt = time.Now().Unix()
			}
		} else {
			t.CompletedAt = 0
		}
	}
	m.mu.Unlock()
	return nil
}

// ReactivateTask brings a stopped/finished task back to a runnable state (继续运行)
// on both PG and the in-memory handle. Caller then kicks the engine (Rerun).
func (m *Manager) ReactivateTask(id string) error {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	if err := m.pg.ReactivateTask(n); err != nil {
		return err
	}
	m.mu.Lock()
	if t := m.tasks[id]; t != nil {
		t.Status = "running"
		t.CompletedAt = 0
		t.FirstRunAt = 0
		t.DeadlineAt = 0
		t.Paused = false
	}
	m.mu.Unlock()
	return nil
}

// UpdateTask edits a task's user-editable fields on PG + the in-memory handle.
func (m *Manager) UpdateTask(id, name, description, goal, egress string, timeoutSeconds int, llmProfileID *int64, antipot bool) error {
	if m.pg != nil {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return err
		}
		if err := m.pg.UpdateTask(n, name, description, goal, egress, timeoutSeconds, llmProfileID, antipot); err != nil {
			return err
		}
	}
	m.mu.Lock()
	active := m.active == id
	if t := m.tasks[id]; t != nil {
		t.Name, t.Description, t.Goal = name, description, goal
		t.TimeoutSeconds = timeoutSeconds
		t.LLMProfileID = llmProfileID
		t.Egress = egress
		t.AntiPot = antipot
	}
	m.mu.Unlock()
	m.invalidateEgressCache() // 编辑目标/反pot 状态后立即刷新出口白名单缓存
	if active {
		m.applyTaskEgress(id) // 编辑了当前任务的出口选择 → 立即生效
	}
	return nil
}

// DeleteTask removes a task (and its exploration subgraph) from PG + memory.
func (m *Manager) DeleteTask(id string) error {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	if err := m.pg.DeleteTask(n); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.tasks, id)
	if m.active == id {
		m.active = ""
		for _, t := range m.tasks {
			m.active = t.ID
			break
		}
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) Task(id string) (*Task, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.tasks[id]
	return t, ok
}

// ActiveTask returns the currently active task (or nil).
func (m *Manager) ActiveTask() *Task {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.active == "" {
		return nil
	}
	return m.tasks[m.active]
}

// SetActive switches the active task. Returns false if the id is unknown.
func (m *Manager) SetActive(id string) bool {
	m.mu.Lock()
	_, ok := m.tasks[id]
	if ok {
		m.active = id
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	m.applyTaskEgress(id) // 切换当前任务 → 据其出口选择设 MITM 上游
	return true
}

func (m *Manager) ResolveTask(id string) *Task {
	if id == "" || id == "active" {
		return m.ActiveTask()
	}
	t, _ := m.Task(id)
	return t
}

func (m *Manager) List() []*Task {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Task, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

// Notify signals that the asset/exploration graph changed (debounced consumer
// wakes the planner). Non-blocking.
func (t *Task) Notify() {
	select {
	case t.notify <- struct{}{}:
	default:
	}
}

// NotifyDone is Notify plus a hint: intentID just finished and is what triggered
// this wake-up. The planner reads the accumulated ids next round so it knows
// which intents' fresh yields to focus on. Ids pile up (debounce) until the
// round drains them via drainDone.
func (t *Task) NotifyDone(intentID int64) {
	if intentID > 0 {
		t.doneMu.Lock()
		t.doneIntents = append(t.doneIntents, intentID)
		t.doneMu.Unlock()
	}
	t.Notify()
}

// drainDone returns and clears the intent ids completed since the last round.
func (t *Task) drainDone() []int64 {
	t.doneMu.Lock()
	defer t.doneMu.Unlock()
	ids := t.doneIntents
	t.doneIntents = nil
	return ids
}
