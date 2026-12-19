package server

import (
	"strings"
	"testing"
)

// TestMCPDockerArgs verifies the anti-pot MCP container launch: it joins the task's
// gateway netns (egress-locked), is hardened, reaches the MITM proxy + CA via env, and
// places image/command/args after the flags with the declared env passed through.
func TestMCPDockerArgs(t *testing.T) {
	sb := &DockerSandbox{gateway: "antifox-gw-42", workdir: "/data/sb/task-42", proxyPort: "8788"}
	argv := sb.MCPDockerArgs("antifox-mcp:local", "npx", []string{"-y", "@mcp/fs", "/work"},
		map[string]string{"FOO": "bar", "NODE_EXTRA_CA_CERTS": "/host/should/be/ignored"})
	joined := strings.Join(argv, " ")

	for _, w := range []string{
		"run -i --rm",
		"--cap-drop ALL",
		"--security-opt no-new-privileges",
		"--network container:antifox-gw-42", // egress-locked netns
		"-v /data/sb/task-42:/data/sb/task-42",
		"HTTP_PROXY=http://host.docker.internal:8788",
		"NODE_EXTRA_CA_CERTS=/data/sb/task-42/.antifox-ca.pem", // our CA, not the host one
		"FOO=bar",
	} {
		if !strings.Contains(joined, w) {
			t.Errorf("MCPDockerArgs missing %q\n got: %s", w, joined)
		}
	}
	// the host-path CA from declared env must NOT appear (overridden by the container CA)
	if strings.Contains(joined, "/host/should/be/ignored") {
		t.Errorf("declared host-path CA should be dropped, got: %s", joined)
	}
	// image/command/args must come AFTER the flags, in order
	img := indexOfStr(argv, "antifox-mcp:local")
	if img < 0 || img+3 >= len(argv) || argv[img+1] != "npx" || argv[img+2] != "-y" {
		t.Errorf("image/command/args ordering wrong: %v", argv)
	}
}

// TestMCPDockerArgsUnsealed: without a gateway, the container owns its network and reaches
// the proxy via the docker host-gateway add-host (the unsealed/B1 fallback path).
func TestMCPDockerArgsUnsealed(t *testing.T) {
	sb := &DockerSandbox{workdir: "/w", proxyPort: "8788"} // no gateway
	joined := strings.Join(sb.MCPDockerArgs("img", "cmd", nil, nil), " ")
	if !strings.Contains(joined, "--add-host host.docker.internal:host-gateway") {
		t.Errorf("unsealed MCP should add-host the proxy gateway, got: %s", joined)
	}
	if strings.Contains(joined, "--network container:") {
		t.Errorf("unsealed MCP must not join a gateway netns, got: %s", joined)
	}
}

func indexOfStr(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}
