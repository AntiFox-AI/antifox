package server

import (
	"context"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"antifox/db"
)

// sandboxImage returns the container image for anti-pot sandboxes. Overridable via
// ANTIFOX_SANDBOX_IMAGE (e.g. a local image for testing); defaults to the published
// Kali-based image with pentest tools + iptables + our CA.
func sandboxImage() string {
	if v := strings.TrimSpace(os.Getenv("ANTIFOX_SANDBOX_IMAGE")); v != "" {
		return v
	}
	return "ghcr.io/antifox-ai/antifox-kali:latest"
}

// proxyPortOf extracts the port from a proxy URL like "http://127.0.0.1:8788".
func proxyPortOf(u string) string {
	u = strings.TrimSpace(u)
	if i := strings.LastIndexByte(u, ':'); i >= 0 && i+1 < len(u) {
		return u[i+1:]
	}
	return "8788"
}

// sandboxConfigFor builds the per-task sandbox config: a FRESH scratch dir (never
// the global dataDir), the MITM CA + proxy port, and the L3 egress allowlist
// (authorized target IPs resolved from the task scope).
func (m *Manager) sandboxConfigFor(t *Task) (SandboxConfig, error) {
	scratch := filepath.Join(m.dir, "sandbox", "task-"+t.ID)
	_ = os.RemoveAll(scratch) // fresh each run
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return SandboxConfig{}, err
	}
	ca, port := "", "8788"
	if m.traffic != nil {
		ca = m.traffic.CACertPath()
		port = proxyPortOf(m.traffic.ProxyAddr())
	}
	ips, hosts := m.resolveScope(t)
	return SandboxConfig{
		TaskID:           t.ID,
		Image:            sandboxImage(),
		ScratchDir:       scratch,
		CACertPath:       ca,
		ProxyPort:        port,
		Sealed:           true, // model B: L3 egress firewall
		TargetIPs:        ips,
		AddHosts:         hosts,
		HostGatewayPorts: loopbackTargetPorts(t), // host-local target → allow $HOSTGW on the target port only
	}, nil
}

// resolveScope resolves a task's authorized hosts (goal + discovered asset hosts)
// to IPs for the egress firewall allowlist, plus a host->IP map for --add-host (so
// the sandbox resolves targets without an external DNS egress path).
func (m *Manager) resolveScope(t *Task) ([]string, map[string]string) {
	hostset := map[string]struct{}{}
	for _, h := range taskScopeHosts(t) { // goal + 描述 + 目标名（不只 goal），避免授权目标漏进出口白名单
		hostset[antipotHost(h, t.AntiPot)] = struct{}{} // 反pot: 本地回环目标→host.docker.internal，与 egressState/防火墙一致
	}
	if n, err := strconv.ParseInt(t.ID, 10, 64); err == nil {
		if hs, err := m.assets.HostsForTask(n); err == nil {
			for _, h := range hs {
				if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
					hostset[antipotHost(h, t.AntiPot)] = struct{}{}
				}
			}
		}
	}
	var ips []string
	addHosts := map[string]string{}
	seen := map[string]struct{}{}
	add := func(ip string) {
		if _, ok := seen[ip]; !ok {
			seen[ip] = struct{}{}
			ips = append(ips, ip)
		}
	}
	for h := range hostset {
		if h == sandboxProxyHost {
			// Host-local target (localhost→host.docker.internal). The host can't resolve
			// this Docker-internal name; the sandbox reaches it via the gateway's $HOSTGW
			// firewall rule on the target port(s) (see HostGatewayPorts), not a TargetIP.
			continue
		}
		if net.ParseIP(h) != nil { // already an IP
			add(h)
			continue
		}
		if resolved, err := net.LookupHost(h); err == nil {
			for _, ip := range resolved {
				add(ip)
			}
			if len(resolved) > 0 {
				addHosts[h] = resolved[0]
			}
		}
	}
	return ips, addHosts
}

// failAntiPotSandbox marks an anti-pot task failed AND surfaces WHY in the task
// transcript (not just the server log) — so a user whose Docker is missing/not running,
// or whose sandbox image can't be pulled, sees an actionable reason in the UI instead of
// a silent 6-second failure.
func (e *Engine) failAntiPotSandbox(t *Task, err error) {
	log.Printf("[sandbox] task %s 反pot 沙箱创建失败(反pot 任务不在宿主机裸跑→标记失败): %v", t.ID, err)
	msg := "「蜜罐对抗」已启用，但隔离沙箱启动失败，任务未运行（反pot 任务绝不在宿主机裸跑，以免被目标反制）。\n\n原因：" + err.Error() +
		"\n\n请确认本机已安装并启动 Docker；首次运行会自动按架构拉取隔离镜像（ghcr.io/antifox-ai/antifox-kali）。"
	_, _ = e.appendActivity(t, db.Activity{Worker: "mainagent", Kind: "text", IsError: true, Summary: msg})
	_ = e.m.SetTaskStatus(t.ID, "failed")
}

// ensureSandbox creates the per-task disposable sandbox for an anti-pot task
// (idempotent). Returns an error if Docker/sandbox setup fails — the caller fails
// the task rather than running an anti-pot task unsealed on the host.
func (e *Engine) ensureSandbox(ctx context.Context, t *Task) error {
	if !t.AntiPot {
		return nil
	}
	if _, ok := e.sandboxes.Load(t.ID); ok {
		return nil
	}
	cfg, err := e.m.sandboxConfigFor(t)
	if err != nil {
		return err
	}
	sb, err := NewDockerSandbox(ctx, cfg)
	if err != nil {
		return err
	}
	e.sandboxes.Store(t.ID, sb)
	log.Printf("[sandbox] task %s 反pot 沙箱就绪(镜像 %s，授权出口 %d 个 IP)", t.ID, cfg.Image, len(cfg.TargetIPs))
	return nil
}

// sandboxFor returns the task's sandbox, or nil.
func (e *Engine) sandboxFor(taskID string) *DockerSandbox {
	if v, ok := e.sandboxes.Load(taskID); ok {
		if sb, ok := v.(*DockerSandbox); ok {
			return sb
		}
	}
	return nil
}

// SandboxStatus reports the live sandbox state for a task's UI "worker runs here"
// indicator: whether a disposable sandbox is currently active and its details.
func (e *Engine) SandboxStatus(taskID string) (container, image string, targets int, sealed bool, startedUnix int64, active bool) {
	sb := e.sandboxFor(taskID)
	if sb == nil {
		return "", "", 0, false, 0, false
	}
	c, img, t, sl, st := sb.Status()
	return c, img, t, sl, st.Unix(), true
}

// reapSandbox destroys a task's sandbox (container + gateway) and its scratch dir.
// Idempotent; safe to call for non-anti-pot tasks (no-op).
func (e *Engine) reapSandbox(taskID string) {
	e.m.clearEgressApprovals(taskID) // 反pot 出口审批放行集随任务销毁（终态/Rerun/删除都经此），避免跨 engagement 预批准
	if v, ok := e.sandboxes.LoadAndDelete(taskID); ok {
		if sb, ok := v.(*DockerSandbox); ok {
			scratch := sb.WorkDir()
			_ = sb.Close()
			if scratch != "" {
				_ = os.RemoveAll(scratch)
			}
			log.Printf("[sandbox] task %s 反pot 沙箱已销毁", taskID)
		}
	}
}
