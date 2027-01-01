package server

import (
	"encoding/json"
	"log"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const egressScopeTTL = 15 * time.Second

// settingAntiPotEgressEnforce toggles anti-pot egress enforcement (default on). Set
// to "off"/"false" to fall back to audit-only even for anti-pot tasks.
const settingAntiPotEgressEnforce = "antipot_egress_enforce"

// egressScopeCheck is the traffic proxy's scope checker (traffic.ScopeCheck). It
// decides, per outbound target host, whether the recording proxy relays the request
// (allowed) and — when it does not — whether to hard-block with a 403 (enforce) or
// merely audit (log-once, still relayed).
//
// 反pot 出口强制: for a host OUTSIDE every running task's authorized scope,
// while an anti-pot task is running and enforcement is on, the proxy no longer just
// audits — it blocks and opens a HITL 出口审批 (reuses intercept_pending). A honeypot
// payload's HTTP beacon to an unknown C2 therefore cannot leave without a human. The
// agent's OWN authorized target is never caught: in-scope hosts always pass untouched.
func (m *Manager) egressScopeCheck(host, port string) (allowed, enforce bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return true, false
	}
	set, loopPorts, antiTask := m.egressState()
	// 0. 宿主本地地址（host.docker.internal / 127.x / localhost / ::1 / 0.0.0.0 / ::）：代理跑在
	//    宿主上，这些写法都指向宿主本机。**只在有反pot 任务在跑时**（即存在隔离沙箱、才有"载荷经代理
	//    回连宿主"的威胁）按回环目标端口白名单裁决——放行该任务授权的目标端口，其它端口（本平台 API
	//    :8787、数据库等）一律拦。端口白名单之前只作用于沙箱防火墙、没作用于代理路径，且
	//    host.docker.internal 只是其中一个写法——127.0.0.1/localhost 直连同样打到宿主，故这里覆盖
	//    全部宿主本地写法。无反pot 任务时落到常规逻辑：非反pot 的 localhost 目标照常 in-scope、零打扰。
	if antiTask != "" && isHostLocalAddr(host) {
		return loopbackEgressDecision(port, loopPorts, antiTask, m.egressEnforceOn())
	}
	// 1. 在授权 scope（goal/描述/目标名 + 已发现资产，含子域）→ 永放行，零打扰。
	if hostInSet(host, set) {
		return true, false
	}
	// 2. 无反pot 任务在跑 / 设置关 → 仅审计（非反pot 用户行为零变化）。
	if antiTask == "" || !m.egressEnforceOn() {
		return false, false
	}
	// 3. enforce：SSRF 兜底——元数据/链路本地地址（169.254/fe80）恒拒（连审批都不开）。
	//    本地回环（127/localhost/::1/0.0.0.0/::）已在 step 0 按端口白名单处理。
	if isMetadataHost(host) {
		return false, true
	}
	// 4. 人已批准该任务对该主机的出口 → 放行。
	if m.egressApprovedFor(antiTask, host) {
		return true, false
	}
	// 5. 真未知出口主机 → 开一张 HITL 出口审批卡（dedup）+ 本次 403 待批。
	m.requestEgressApproval(antiTask, host)
	return false, true
}

// invalidateEgressCache forces the next egressScopeCheck to rebuild the scope set
// immediately (used after editing a task's antipot flag or target description/goal).
func (m *Manager) invalidateEgressCache() {
	m.egressMu.Lock()
	m.egressExpires = time.Time{}
	m.egressMu.Unlock()
}

// egressState returns the cached union of running tasks' authorized hosts, the set of
// host-gateway ports anti-pot tasks authorize (loopback targets), and the id of a running
// anti-pot task ("" when none), refreshing at most once per egressScopeTTL so the proxy hot
// path takes no per-request DB hit or task lock. The returned maps are never mutated after
// assignment, so callers may read them lock-free.
func (m *Manager) egressState() (map[string]struct{}, map[string]struct{}, string) {
	m.egressMu.Lock()
	defer m.egressMu.Unlock()
	if m.egressHosts != nil && time.Now().Before(m.egressExpires) {
		return m.egressHosts, m.egressLoopPorts, m.egressAntiPot
	}
	// Snapshot non-terminal tasks under the main lock, then query assets without it.
	type tref struct {
		id    int64
		idStr string
		hosts []string
		ports []string
		anti  bool
	}
	var refs []tref
	m.mu.RLock()
	for _, t := range m.tasks {
		if isTerminalStatus(t.Status) {
			continue
		}
		id, err := strconv.ParseInt(t.ID, 10, 64)
		if err != nil {
			continue
		}
		refs = append(refs, tref{id: id, idStr: t.ID, hosts: taskScopeHosts(t), ports: loopbackTargetPorts(t), anti: t.AntiPot})
	}
	m.mu.RUnlock()

	set := map[string]struct{}{}
	loopPorts := map[string]struct{}{}
	antiTask := ""
	for _, r := range refs {
		if r.anti && antiTask == "" {
			antiTask = r.idStr
		}
		for _, p := range r.ports {
			loopPorts[p] = struct{}{}
		}
		for _, h := range r.hosts {
			set[antipotHost(h, r.anti)] = struct{}{}
		}
		if m.assets != nil {
			if hosts, err := m.assets.HostsForTask(r.id); err == nil {
				for _, h := range hosts {
					if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
						set[antipotHost(h, r.anti)] = struct{}{}
					}
				}
			}
		}
	}
	m.egressHosts = set
	m.egressLoopPorts = loopPorts
	m.egressAntiPot = antiTask
	m.egressExpires = time.Now().Add(egressScopeTTL)
	return set, loopPorts, antiTask
}

// taskScopeHosts pulls the hosts a task authorizes from its goal, description AND name
// (not just goal): the authorized target is often only in 描述/目标名 when the goal is
// generic ("尽可能挖掘漏洞"), and a sandbox/enforce that read only the goal would 误杀
// the agent's own target.
func taskScopeHosts(t *Task) []string {
	return extractHosts(t.Goal + " " + t.Description + " " + t.Name)
}

// loopbackEgressDecision decides egress for a host-local address (host.docker.internal or a
// loopback/unspecified literal — see isHostLocalAddr) while an anti-pot task runs: allow ONLY
// a port the task authorized as its local target; any other port — the platform API :8787, a
// DB, other local services — is blocked (hard-blocked when enforcement is on; otherwise
// audit-only, the operator having opted out of blocking). No approval card is opened: a
// host-local port is not a remote target to approve. Pure, for testability. This closes the
// gap where the loopback port whitelist constrained only the sandbox firewall, not the proxy
// path (the proxy dials from the host, bypassing the container's netns firewall) — and the
// sibling gap where the payload reaches the same ports via a literal 127.0.0.1 instead of
// the host.docker.internal name.
func loopbackEgressDecision(port string, loopPorts map[string]struct{}, antiTask string, enforceOn bool) (allowed, enforce bool) {
	if _, ok := loopPorts[port]; ok {
		return true, false
	}
	if antiTask == "" || !enforceOn {
		return false, false
	}
	return false, true
}

// isLoopbackHost reports whether host refers to the local machine's loopback.
func isLoopbackHost(h string) bool {
	h = strings.ToLower(strings.TrimSpace(strings.Trim(h, "[]")))
	if h == "localhost" || h == "::1" {
		return true
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return ip.IsLoopback()
	}
	return false
}

// isHostLocalAddr reports whether host, as seen by the on-host recording proxy, denotes the
// host's own machine: the Docker host-gateway name (host.docker.internal), any loopback
// literal (127/8, localhost, ::1), or the unspecified address (0.0.0.0 / ::, which the OS
// routes to localhost). All of these, when the proxy dials them, reach host-local services,
// so under an anti-pot task they must share ONE loopback target-port whitelist — otherwise a
// sandboxed payload pivots to the host (e.g. the platform API :8787) via a sibling spelling.
func isHostLocalAddr(host string) bool {
	if host == sandboxProxyHost || isLoopbackHost(host) {
		return true
	}
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		return ip.IsUnspecified()
	}
	return false
}

// antipotHost maps a host-local target to the Docker host-gateway for anti-pot tasks:
// inside the sandbox container, localhost/127.0.0.1 is the container's own loopback, so
// the operator's local service is reached via host.docker.internal instead. Applied at
// every scope-insertion point so the proxy allowlist, enforcement and firewall agree.
// Non-anti-pot or non-loopback host: identity.
func antipotHost(h string, antipot bool) string {
	if antipot && isLoopbackHost(h) {
		return sandboxProxyHost
	}
	return h
}

// reLoopbackURL matches a loopback http(s) URL anywhere in free text (even glued to
// surrounding characters), capturing scheme (1) and optional port (2).
var reLoopbackURL = regexp.MustCompile(`(?i)(https?)://(?:localhost|127\.\d{1,3}\.\d{1,3}\.\d{1,3}|\[::1\]|::1)(?::(\d{1,5}))?`)

// loopbackTargetPorts returns the TCP port(s) of any host-local target named in an
// anti-pot task's goal/description/name, so the sandbox firewall can allow the Docker
// host-gateway on exactly those ports (nothing else on the host). Defaults to 80/443 for
// a loopback host without an explicit port; nil when there is no loopback target.
func loopbackTargetPorts(t *Task) []string {
	if !t.AntiPot {
		return nil
	}
	ports := map[string]struct{}{}
	for _, mm := range reLoopbackURL.FindAllStringSubmatch(t.Goal+" "+t.Description+" "+t.Name, -1) {
		switch {
		case mm[2] != "":
			ports[mm[2]] = struct{}{}
		case strings.EqualFold(mm[1], "https"):
			ports["443"] = struct{}{}
		default:
			ports["80"] = struct{}{}
		}
	}
	if len(ports) == 0 {
		return nil
	}
	out := make([]string, 0, len(ports))
	for p := range ports {
		out = append(out, p)
	}
	return out
}

// hostInSet reports whether host is in set, as an exact entry or a subdomain of one.
func hostInSet(host string, set map[string]struct{}) bool {
	if _, ok := set[host]; ok {
		return true
	}
	for h := range set {
		if strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

// egressEnforceOn reports whether anti-pot egress enforcement is on (default on).
func (m *Manager) egressEnforceOn() bool {
	if m.pg == nil {
		return true
	}
	v, ok, _ := m.pg.GetSetting(settingAntiPotEgressEnforce)
	if !ok {
		return true
	}
	v = strings.ToLower(strings.TrimSpace(v))
	return v != "off" && v != "false" && v != "0"
}

// isMetadataHost reports whether host is a literal link-local / cloud-metadata address
// (169.254.0.0/16, incl. 169.254.169.254; fe80::/10). A hostname that resolves to one
// is not caught here (it takes the unknown→approval path, where a human can deny it);
// resolve+pin for the rebinding case is a v2 item.
func isMetadataHost(host string) bool {
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	return addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast()
}

// --- HITL 出口审批 state (approved / asking sets, keyed by task) ---

func (m *Manager) egressApprovedFor(taskID, host string) bool {
	m.egressApprMu.Lock()
	defer m.egressApprMu.Unlock()
	return m.egressApproved[taskID][host]
}

// approveEgress records a human-approved egress host for a task so the agent's retry
// passes. Called from the intercept decide hook when an egress_target pending is allowed.
func (m *Manager) approveEgress(taskID, host string) {
	host = strings.ToLower(strings.TrimSpace(host))
	if taskID == "" || host == "" {
		return
	}
	m.egressApprMu.Lock()
	defer m.egressApprMu.Unlock()
	if m.egressApproved == nil {
		m.egressApproved = map[string]map[string]bool{}
	}
	if m.egressApproved[taskID] == nil {
		m.egressApproved[taskID] = map[string]bool{}
	}
	m.egressApproved[taskID][host] = true
}

// markEgressAsking returns true the first time (taskID, host) is seen, so only one
// approval card is opened per task+host even under the proxy's concurrent requests.
func (m *Manager) markEgressAsking(taskID, host string) bool {
	m.egressApprMu.Lock()
	defer m.egressApprMu.Unlock()
	if m.egressAsking == nil {
		m.egressAsking = map[string]map[string]bool{}
	}
	if m.egressAsking[taskID] == nil {
		m.egressAsking[taskID] = map[string]bool{}
	}
	if m.egressAsking[taskID][host] {
		return false
	}
	m.egressAsking[taskID][host] = true
	return true
}

// clearEgressApprovals drops a task's approved/asking egress state (on terminal/Rerun),
// so an approval granted for one engagement never pre-approves the next.
func (m *Manager) clearEgressApprovals(taskID string) {
	m.egressApprMu.Lock()
	defer m.egressApprMu.Unlock()
	delete(m.egressApproved, taskID)
	delete(m.egressAsking, taskID)
}

// requestEgressApproval opens a HITL 出口审批 pending for an unknown egress host (deduped
// per task+host). It is non-blocking: the proxy returns 403 now; the human allows it in
// 审批记录/拦截审批, which calls approveEgress so the agent's retry passes.
func (m *Manager) requestEgressApproval(taskID, host string) {
	if !m.markEgressAsking(taskID, host) {
		return // 已为该 (task,host) 建过卡
	}
	input, _ := json.Marshal(map[string]string{"host": host})
	if _, err := m.pg.CreateInterceptPending(0, 0, taskID, "", "egress_target", input); err != nil {
		log.Printf("[egress] 出口审批建卡失败 task=%s host=%s: %v", taskID, host, err)
		return
	}
	log.Printf("[egress] 反pot 出口审批：task=%s host=%s 已开审批卡，本次 403 待批", taskID, host)
}

// scopeURLRe finds scheme://authority anywhere in free text. It does NOT rely on spaces:
// Chinese task text routinely glues the URL to full-width punctuation or to a word
// (「测试这个站点：http://10.0.0.5:8080/」), which whitespace tokenisation would turn into a
// single unparsable token, leaving the authorized target out of the egress allowlist. The
// authority is limited to ASCII host/port/userinfo characters, so it stops at path/query,
// punctuation and any CJK text glued after the URL; IPv6 [..] is kept intact.
var scopeURLRe = regexp.MustCompile(`(?i)[a-z][a-z0-9+.\-]*://((?:\[[0-9a-f:.]+\]|[a-z0-9.\-_~%:@])+)`)

// scopeBareHostRe finds bare hostnames / IPv4 literals (optionally :port) not adjacent to
// other host characters. The TLD needs ≥2 letters so version strings ("v2.3.0") and
// abbreviations ("e.g") are not mistaken for hosts.
var scopeBareHostRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9.\-_])((?:\d{1,3}\.){3}\d{1,3}|(?:[a-z0-9](?:[a-z0-9\-]*[a-z0-9])?\.)+[a-z][a-z0-9\-]*[a-z0-9])(?::\d{1,5})?`)

// extractHosts pulls hostnames from a free-form string (URLs or bare hosts), in order of
// first appearance, lower-cased and de-duplicated.
func extractHosts(goal string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	// 1) URLs (scheme://authority) — then blank them so their hosts aren't re-matched below.
	rest := scopeURLRe.ReplaceAllStringFunc(goal, func(m string) string {
		if u, err := url.Parse(strings.TrimRight(m, ".")); err == nil && u.Hostname() != "" {
			add(strings.TrimRight(u.Hostname(), "."))
		}
		return " "
	})
	// 2) bare hosts / IPv4 literals in the remaining text.
	for _, mm := range scopeBareHostRe.FindAllStringSubmatch(rest, -1) {
		h := mm[1]
		if _, err := netip.ParseAddr(h); err != nil && strings.Count(h, ".") == 3 && isAllDigitsDots(h) {
			continue // looks like an IPv4 literal but isn't valid (e.g. 999.1.1.1)
		}
		add(h)
	}
	return out
}

func isAllDigitsDots(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && r != '.' {
			return false
		}
	}
	return true
}
