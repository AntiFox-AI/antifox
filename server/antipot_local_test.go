package server

import (
	"sort"
	"strings"
	"testing"
)

func TestIsLoopbackHost(t *testing.T) {
	for _, h := range []string{"localhost", "LOCALHOST", "127.0.0.1", "127.0.0.5", "::1", "[::1]"} {
		if !isLoopbackHost(h) {
			t.Errorf("isLoopbackHost(%q) = false, want true", h)
		}
	}
	for _, h := range []string{"example.com", "8.8.8.8", "host.docker.internal", "192.168.1.10", ""} {
		if isLoopbackHost(h) {
			t.Errorf("isLoopbackHost(%q) = true, want false", h)
		}
	}
}

func TestAntipotHost(t *testing.T) {
	if got := antipotHost("localhost", true); got != sandboxProxyHost {
		t.Errorf("antipotHost(localhost,true) = %q, want %q", got, sandboxProxyHost)
	}
	if got := antipotHost("127.0.0.1", true); got != sandboxProxyHost {
		t.Errorf("antipotHost(127.0.0.1,true) = %q, want %q", got, sandboxProxyHost)
	}
	if got := antipotHost("localhost", false); got != "localhost" { // non-anti-pot untouched
		t.Errorf("antipotHost(localhost,false) = %q, want localhost", got)
	}
	if got := antipotHost("example.com", true); got != "example.com" { // remote untouched
		t.Errorf("antipotHost(example.com,true) = %q, want example.com", got)
	}
}

func TestLoopbackTargetPorts(t *testing.T) {
	eq := func(a, b []string) bool {
		sort.Strings(a)
		sort.Strings(b)
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}
	cases := []struct {
		name string
		task Task
		want []string
	}{
		{"glued url + port", Task{AntiPot: true, Description: "测试这个站点http://localhost:8080/"}, []string{"8080"}},
		{"127 ip + port", Task{AntiPot: true, Goal: "对 http://127.0.0.1:9000/ 测试"}, []string{"9000"}},
		{"https no port", Task{AntiPot: true, Goal: "https://localhost/"}, []string{"443"}},
		{"http no port", Task{AntiPot: true, Goal: "http://localhost/"}, []string{"80"}},
		{"remote target", Task{AntiPot: true, Goal: "http://example.com:8080/"}, nil},
		{"not anti-pot", Task{AntiPot: false, Goal: "http://localhost:8080/"}, nil},
	}
	for _, c := range cases {
		if got := loopbackTargetPorts(&c.task); !eq(got, c.want) {
			t.Errorf("%s: loopbackTargetPorts = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestLoopbackEgressDecision pins the B2 fix: through the proxy path, only the task's
// authorized loopback target port is reachable on the host gateway; any other port — most
// importantly the platform's own API :8787 — is blocked, so a sandboxed payload cannot pivot
// to local services even though the gateway host itself is allowed for the firewall.
func TestLoopbackEgressDecision(t *testing.T) {
	loop := map[string]struct{}{"8080": {}} // task authorized localhost:8080
	cases := []struct {
		name                   string
		port                   string
		antiTask               string
		enforceOn              bool
		wantAllow, wantEnforce bool
	}{
		{"authorized target port", "8080", "7", true, true, false},
		{"platform API :8787 blocked (B2)", "8787", "7", true, false, true},
		{"other local service blocked", "5432", "7", true, false, true},
		{"unauthorized port, enforce off → audit only", "8787", "7", false, false, false},
		{"unauthorized port, no anti-pot task → audit only", "8787", "", true, false, false},
	}
	for _, c := range cases {
		gotAllow, gotEnforce := loopbackEgressDecision(c.port, loop, c.antiTask, c.enforceOn)
		if gotAllow != c.wantAllow || gotEnforce != c.wantEnforce {
			t.Errorf("%s: loopbackEgressDecision(%q) = (allow=%v,enforce=%v), want (%v,%v)",
				c.name, c.port, gotAllow, gotEnforce, c.wantAllow, c.wantEnforce)
		}
	}
}

// TestIsHostLocalAddr pins Finding 1: every spelling of "the host's own machine" must be
// recognized so it shares the loopback port whitelist — otherwise a sandbox pivots to the
// host API via a sibling address (literal 127.0.0.1 / localhost / ::1 / 0.0.0.0) instead of
// the host.docker.internal name. Link-local/private/public are NOT host-local (169.254 is
// handled separately as metadata).
func TestIsHostLocalAddr(t *testing.T) {
	for _, h := range []string{"host.docker.internal", "127.0.0.1", "127.0.0.2", "localhost", "::1", "[::1]", "0.0.0.0", "::", "[::]"} {
		if !isHostLocalAddr(h) {
			t.Errorf("isHostLocalAddr(%q) = false, want true (host-local → must share loopback port whitelist)", h)
		}
	}
	for _, h := range []string{"example.com", "8.8.8.8", "169.254.169.254", "192.168.1.10", "10.0.0.5"} {
		if isHostLocalAddr(h) {
			t.Errorf("isHostLocalAddr(%q) = true, want false", h)
		}
	}
}

func TestRedactProxyCred(t *testing.T) {
	if got := redactProxyCred("http://antifox:deadbeef@127.0.0.1:8788"); got != "http://127.0.0.1:8788" {
		t.Errorf("redactProxyCred (with cred) = %q", got)
	}
	if got := redactProxyCred("http://127.0.0.1:8788"); got != "http://127.0.0.1:8788" {
		t.Errorf("redactProxyCred (no cred) = %q", got)
	}
	if got := redactProxyCred(""); got != "" {
		t.Errorf("redactProxyCred (empty) = %q", got)
	}
}

func TestSandboxProxyURL(t *testing.T) {
	if got := sandboxProxyURL("8788"); got != "http://host.docker.internal:8788" {
		t.Errorf("sandboxProxyURL = %q", got)
	}
}

func TestFirewallScriptHostGatewayPorts(t *testing.T) {
	s := firewallScript("8788", []string{"1.2.3.4"}, []string{"8080"})
	if !strings.Contains(s, "--dport 8788 -j ACCEPT") {
		t.Error("firewallScript missing proxy-port allow rule")
	}
	if !strings.Contains(s, "--dport 8080 -j ACCEPT") {
		t.Error("firewallScript missing host-gateway target-port allow rule")
	}
	if !strings.Contains(s, "-d 1.2.3.4 -j ACCEPT") {
		t.Error("firewallScript missing target-IP allow rule")
	}
	if !strings.Contains(s, "iptables -P OUTPUT DROP") {
		t.Error("firewallScript missing default-drop policy")
	}
	if !strings.Contains(s, "ip6tables -P OUTPUT DROP") {
		t.Error("firewallScript missing IPv6 default-drop (v6 beacon path left open)")
	}
	if !strings.Contains(s, "getent ahostsv4") {
		t.Error("firewallScript should resolve host-gateway as IPv4 (getent ahostsv4)")
	}
}
