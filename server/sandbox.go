package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	actool "antifox/engine/tool"
)

// DockerSandbox runs agent commands inside a disposable container — the
// anti-counter-exploitation ("反pot") containment: whatever a target detonates
// (known or unknown vector) executes here, not on the host, and cannot reach our
// secrets or persist. The container is destroyed when the task ends ("跑完即销毁").
//
// Model B (sealed): a gateway sidecar (NET_ADMIN) pins egress with iptables — ANY
// protocol to the authorized target IPs is allowed (nmap/raw/HTTP all reach the
// target → discovery unharmed), the host MITM proxy is allowed (HTTP recording),
// everything else is DROPped (a detonated payload cannot beacon off-scope,
// regardless of vector). The sandbox shares the gateway's network namespace and
// has no NET_ADMIN, so loot cannot undo the firewall.
//
// Implements actool.Sandbox.
type DockerSandbox struct {
	name      string    // sandbox container name (antifox-task-<id>)
	gateway   string    // gateway sidecar name (antifox-gw-<id>), "" when not sealed
	workdir   string    // container-side working directory (bind-mount target)
	image     string    // sandbox image (for status display)
	proxyPort string    // host MITM proxy port (reached at host.docker.internal:<port>)
	targets   int       // number of authorized egress IPs (for status display)
	sealed    bool      // L3 egress firewall active
	started   time.Time // creation time (for uptime display)
}

// Status reports live sandbox info for the UI ("worker runs here") indicator.
func (s *DockerSandbox) Status() (container, image string, targetCount int, sealed bool, started time.Time) {
	if s == nil {
		return "", "", 0, false, time.Time{}
	}
	return s.name, s.image, s.targets, s.sealed, s.started
}

// MCPDockerArgs builds the `docker` argv that runs an stdio MCP server as a one-shot
// container JOINING this task's gateway network namespace — so the MCP's egress is
// L3-locked exactly like the worker (non-HTTP to anything but the target is DROPped),
// and its HTTP(S) reaches the MITM proxy (and trusts its CA) via the same env the
// sandbox uses. Stdio is piped by `docker run -i`. The caller strips host-oriented
// proxy args (e.g. chromium's --proxy-server pointing at a host-loopback addr); the
// container instead uses HTTP(S)_PROXY=host.docker.internal, which chromium honors.
// The MCP's own declared env is passed through (minus a host-path CA we override).
func (s *DockerSandbox) MCPDockerArgs(image, command string, args []string, env map[string]string) []string {
	caInContainer := filepath.Join(s.workdir, sandboxCAName)
	proxyURL := sandboxProxyURL(s.proxyPort)
	a := []string{
		"run", "-i", "--rm",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "512", "--memory", "2048m",
		"-v", s.workdir + ":" + s.workdir, "-w", s.workdir,
		"-e", "HTTP_PROXY=" + proxyURL, "-e", "HTTPS_PROXY=" + proxyURL,
		"-e", "http_proxy=" + proxyURL, "-e", "https_proxy=" + proxyURL,
		"-e", "NO_PROXY=localhost,127.0.0.1", "-e", "no_proxy=localhost,127.0.0.1",
		"-e", "SSL_CERT_FILE=" + caInContainer, "-e", "NODE_EXTRA_CA_CERTS=" + caInContainer,
		"-e", "REQUESTS_CA_BUNDLE=" + caInContainer, "-e", "CURL_CA_BUNDLE=" + caInContainer,
		"-e", "NODE_USE_ENV_PROXY=1",
	}
	if s.gateway != "" {
		a = append(a, "--network", "container:"+s.gateway) // share the egress-locked netns
	} else {
		a = append(a, "--add-host", sandboxProxyHost+":host-gateway")
	}
	for k, v := range env { // the MCP's declared env; don't let a host-path CA override ours
		if k == "NODE_EXTRA_CA_CERTS" {
			continue
		}
		a = append(a, "-e", k+"="+v)
	}
	a = append(a, image, command)
	return append(a, args...)
}

const (
	sandboxCAName       = ".antifox-ca.pem" // MITM CA copied into the scratch dir
	sandboxStartGrace   = 8 * time.Second   // max wait for a container to be running
	sandboxProxyHost    = "host.docker.internal"
	sandboxGatewayPre   = "antifox-gw-"
	sandboxContainerPre = "antifox-task-"
)

// sandboxProxyURL builds the HTTP(S)_PROXY URL the sandbox uses to reach the host MITM
// proxy via the Docker host-gateway. No credential: the proxy admits sandbox containers
// by source-IP ACL (private/Docker networks), so chromium-based MCP works unchanged.
func sandboxProxyURL(port string) string {
	return "http://" + sandboxProxyHost + ":" + port
}

// DockerAvailable reports whether a usable Docker daemon is reachable. 反pot tasks
// require it (the user installs Docker); callers surface a clear error otherwise.
func DockerAvailable() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("Docker 不可用（反pot 对抗模式需要安装并运行 Docker）: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// SandboxConfig describes a per-task disposable sandbox.
type SandboxConfig struct {
	TaskID     string            // PG task id (for the container name)
	Image      string            // sandbox image (e.g. ghcr.io/antifox-ai/antifox-kali)
	ScratchDir string            // host dir bind-mounted as /work (per-task, FRESH — never the global dataDir)
	CACertPath string            // host MITM CA to copy into the scratch dir
	ProxyPort  string            // host MITM proxy port (reached at host.docker.internal:<port>)
	AddHosts   map[string]string // target host -> IP, injected as --add-host (resolve without external DNS)

	// --- Model B: L3 egress firewall (sealed mode) ---
	Sealed    bool     // enable the gateway sidecar + iptables scope pinning
	TargetIPs []string // authorized egress IPs (ANY protocol); everything else DROPped
	// HostGatewayPorts: TCP ports on the Docker host-gateway to allow EGRESS to, beyond
	// the proxy port — used only when the task targets a host-local service (localhost/
	// 127.0.0.1 translated to host.docker.internal), so the sandbox can reach the
	// operator's own machine on exactly the target port(s), nothing else.
	HostGatewayPorts []string
	GatewayImage     string // small image WITH iptables (defaults to the sandbox image)
}

// NewDockerSandbox creates and starts a disposable sandbox for a task. In sealed
// mode it first brings up the gateway sidecar (applies the egress firewall), then
// starts the sandbox sharing the gateway's network namespace.
func NewDockerSandbox(ctx context.Context, cfg SandboxConfig) (*DockerSandbox, error) {
	if err := DockerAvailable(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Image) == "" {
		return nil, fmt.Errorf("sandbox: 未指定镜像")
	}
	if err := os.MkdirAll(cfg.ScratchDir, 0o755); err != nil {
		return nil, fmt.Errorf("sandbox: 建 scratch 目录失败: %w", err)
	}
	if cfg.CACertPath != "" {
		if b, err := os.ReadFile(cfg.CACertPath); err == nil {
			_ = os.WriteFile(filepath.Join(cfg.ScratchDir, sandboxCAName), b, 0o644)
		}
	}

	// Bind-mount the scratch dir at the SAME absolute path inside the container, so
	// host-side file tools and in-container Bash agree on absolute paths (no /work vs
	// host-path mismatch). The agent's CWD is this path in both worlds.
	sb := &DockerSandbox{
		name:      sandboxContainerPre + cfg.TaskID,
		workdir:   cfg.ScratchDir,
		image:     cfg.Image,
		proxyPort: cfg.ProxyPort,
		// Authorized egress targets = resolved remote IPs + host-local targets allowed via
		// the host-gateway port (a loopback target has no TargetIP — it is reached through
		// HostGatewayPorts — so counting only TargetIPs undercounted localhost tasks to 0).
		targets: len(cfg.TargetIPs) + len(cfg.HostGatewayPorts),
		sealed:  cfg.Sealed,
		started: time.Now(),
	}
	_ = exec.Command("docker", "rm", "-f", sb.name).Run() // clear any stale container

	// Sealed mode: bring up the gateway sidecar first (it owns the netns + firewall).
	if cfg.Sealed {
		gw, err := createGateway(ctx, cfg)
		if err != nil {
			return nil, err
		}
		sb.gateway = gw
	}

	caInContainer := filepath.Join(cfg.ScratchDir, sandboxCAName)
	proxyURL := sandboxProxyURL(cfg.ProxyPort)
	args := []string{
		"run", "-d", "--name", sb.name,
		"--entrypoint", "sleep", // keep idle regardless of the image's own entrypoint
		"--cap-drop", "ALL", // sandbox has NO NET_ADMIN → cannot touch the firewall
		"--security-opt", "no-new-privileges",
		"--memory", "2048m", "--pids-limit", "512",
		"-v", cfg.ScratchDir + ":" + cfg.ScratchDir,
		"-w", cfg.ScratchDir,
		"-e", "HTTP_PROXY=" + proxyURL, "-e", "HTTPS_PROXY=" + proxyURL,
		"-e", "http_proxy=" + proxyURL, "-e", "https_proxy=" + proxyURL,
		"-e", "SSL_CERT_FILE=" + caInContainer,
		"-e", "REQUESTS_CA_BUNDLE=" + caInContainer,
		"-e", "CURL_CA_BUNDLE=" + caInContainer,
		"-e", "GIT_SSL_CAINFO=" + caInContainer,
		"-e", "NODE_EXTRA_CA_CERTS=" + caInContainer,
		"-e", "NODE_USE_ENV_PROXY=1",
	}
	if sb.gateway != "" {
		// Share the gateway's network namespace (inherits its /etc/hosts + firewall).
		args = append(args, "--network", "container:"+sb.gateway)
	} else {
		// B1 / unsealed: own network, reach the host proxy via the docker host-gateway.
		args = append(args, "--add-host", sandboxProxyHost+":host-gateway")
		for host, ip := range cfg.AddHosts {
			if host != "" && ip != "" {
				args = append(args, "--add-host", host+":"+ip)
			}
		}
	}
	args = append(args, cfg.Image, "infinity") // CMD → `sleep infinity`

	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(runCtx, "docker", args...).CombinedOutput(); err != nil {
		sb.Close()
		return nil, fmt.Errorf("sandbox: 启动容器失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if err := waitRunning(ctx, sb.name); err != nil {
		sb.Close()
		return nil, err
	}
	return sb, nil
}

// createGateway starts the NET_ADMIN gateway sidecar and applies the egress
// firewall. The sandbox joins its netns. Returns the gateway container name.
func createGateway(ctx context.Context, cfg SandboxConfig) (string, error) {
	gw := sandboxGatewayPre + cfg.TaskID
	_ = exec.Command("docker", "rm", "-f", gw).Run()
	img := cfg.GatewayImage
	if img == "" {
		img = cfg.Image // reuse the sandbox image if it ships iptables
	}
	args := []string{
		"run", "-d", "--name", gw,
		"--cap-add", "NET_ADMIN",
		"--add-host", sandboxProxyHost + ":host-gateway",
	}
	for host, ip := range cfg.AddHosts { // targets resolvable without external DNS
		if host != "" && ip != "" {
			args = append(args, "--add-host", host+":"+ip)
		}
	}
	args = append(args, "--entrypoint", "sh", img, "-c", firewallScript(cfg.ProxyPort, cfg.TargetIPs, cfg.HostGatewayPorts))

	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(runCtx, "docker", args...).CombinedOutput(); err != nil {
		return "", fmt.Errorf("sandbox: 启动网关失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if err := waitRunning(ctx, gw); err != nil {
		_ = exec.Command("docker", "rm", "-f", gw).Run()
		return "", err
	}
	return gw, nil
}

// firewallScript builds the gateway's iptables policy: default-drop egress, allow
// loopback (Docker embedded DNS at 127.0.0.11 → name resolution without an external
// DNS egress path), allow established/related, allow the host MITM proxy, and allow
// ANY protocol to each authorized target IP. Then idle. Everything else is dropped.
func firewallScript(proxyPort string, targetIPs, hostGatewayPorts []string) string {
	var b strings.Builder
	b.WriteString("set -e\n")
	// Resolve the host-gateway as IPv4 specifically: `getent hosts` can return an IPv6
	// address (Docker Desktop's embedded DNS), which IPv4 iptables rejects — and the
	// container reaches the host over the /etc/hosts IPv4 entry anyway.
	b.WriteString("GW4=$(getent ahostsv4 " + sandboxProxyHost + " | awk '{print $1; exit}')\n")
	b.WriteString("iptables -F OUTPUT || true\n")
	b.WriteString("iptables -P OUTPUT DROP\n")
	b.WriteString("iptables -A OUTPUT -o lo -j ACCEPT\n")
	b.WriteString("iptables -A OUTPUT -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT\n")
	if proxyPort != "" {
		b.WriteString("[ -n \"$GW4\" ] && iptables -A OUTPUT -d \"$GW4\" -p tcp --dport " + proxyPort + " -j ACCEPT\n")
	}
	// Host-local target(s): allow egress to the Docker host-gateway on EXACTLY the target
	// port(s) (localhost→host.docker.internal), so the sandbox reaches the operator's own
	// machine on the target port only — not the whole host.
	for _, p := range hostGatewayPorts {
		if p = strings.TrimSpace(p); p != "" {
			b.WriteString("[ -n \"$GW4\" ] && iptables -A OUTPUT -d \"$GW4\" -p tcp --dport " + p + " -j ACCEPT\n")
		}
	}
	for _, ip := range targetIPs {
		if ip = strings.TrimSpace(ip); ip != "" && !strings.Contains(ip, ":") { // IPv4 targets
			b.WriteString("iptables -A OUTPUT -d " + ip + " -j ACCEPT\n")
		}
	}
	// IPv6: default-drop so a detonated payload can't beacon over v6 (the proxy + host-
	// local targets are reached over v4). Best-effort — a v6 hiccup must not fail the
	// gateway, so each v6 command is tolerant.
	b.WriteString("if command -v ip6tables >/dev/null 2>&1; then\n")
	b.WriteString("  ip6tables -F OUTPUT 2>/dev/null || true\n")
	b.WriteString("  ip6tables -P OUTPUT DROP 2>/dev/null || true\n")
	b.WriteString("  ip6tables -A OUTPUT -o lo -j ACCEPT 2>/dev/null || true\n")
	b.WriteString("  ip6tables -A OUTPUT -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT 2>/dev/null || true\n")
	for _, ip := range targetIPs {
		if ip = strings.TrimSpace(ip); strings.Contains(ip, ":") { // IPv6 targets
			b.WriteString("  ip6tables -A OUTPUT -d " + ip + " -j ACCEPT 2>/dev/null || true\n")
		}
	}
	b.WriteString("fi\n")
	b.WriteString("echo '[antifox-gw] egress firewall applied'\n")
	b.WriteString("exec sleep infinity\n")
	return b.String()
}

// waitRunning blocks until the named container reports Running, or a grace elapses.
func waitRunning(ctx context.Context, name string) error {
	deadline := time.Now().Add(sandboxStartGrace)
	for time.Now().Before(deadline) {
		out, _ := exec.Command("docker", "inspect", "-f", "{{.State.Running}}", name).CombinedOutput()
		if strings.TrimSpace(string(out)) == "true" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("sandbox: 容器 %s 未在 %s 内就绪", name, sandboxStartGrace)
}

// Command builds a `docker exec` into the sandbox container, implementing
// actool.Sandbox. The container's baked env (proxy/CA, clean base) applies; host
// extraEnv (host-path proxy/CA vars) is intentionally dropped.
func (s *DockerSandbox) Command(ctx context.Context, shell string, flags []string, command, _ string, _ []string) *exec.Cmd {
	args := []string{"exec", "-w", s.workdir, s.name, shell}
	args = append(args, flags...)
	args = append(args, command)
	return exec.CommandContext(ctx, "docker", args...)
}

// Close destroys the sandbox and its gateway sidecar. The host scratch dir is left
// for the caller to remove. Idempotent.
func (s *DockerSandbox) Close() error {
	if s == nil {
		return nil
	}
	if s.name != "" {
		_ = exec.Command("docker", "rm", "-f", s.name).Run()
	}
	if s.gateway != "" {
		_ = exec.Command("docker", "rm", "-f", s.gateway).Run()
	}
	return nil
}

// WorkDir returns the sandbox's working directory (the per-task scratch dir, bind-
// mounted at the same absolute path inside the container).
func (s *DockerSandbox) WorkDir() string {
	if s == nil {
		return ""
	}
	return s.workdir
}

var _ actool.Sandbox = (*DockerSandbox)(nil)
