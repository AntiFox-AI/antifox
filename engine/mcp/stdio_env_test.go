package mcp

import (
	"os"
	"strings"
	"testing"
)

// TestBuildEnvScrubsInheritedSecretsKeepsDeclared verifies the stdio MCP launch
// sanitizes the INHERITED environment (via EnvFilter) while preserving the server's
// explicitly declared env — so a spawned MCP can't read platform secrets but still
// gets, e.g., its proxy CA path.
func TestBuildEnvScrubsInheritedSecretsKeepsDeclared(t *testing.T) {
	t.Setenv("ANTIFOX_PG_DSN_PROBE", "postgres://secret") // inherited secret-shaped var
	t.Setenv("MCP_HARMLESS_PROBE", "keep-me")             // inherited, non-secret

	old := EnvFilter
	t.Cleanup(func() { EnvFilter = old })
	// strip anything containing "DSN" (mirrors scrubSecretEnv's _DSN rule) to keep this
	// package test self-contained (no server import).
	EnvFilter = func(env []string) []string {
		out := env[:0:0]
		for _, kv := range env {
			if strings.Contains(strings.ToUpper(kv[:max(strings.IndexByte(kv, '='), 0)]), "DSN") {
				continue
			}
			out = append(out, kv)
		}
		return out
	}

	got := buildEnv(map[string]string{"NODE_EXTRA_CA_CERTS": "/work/ca.pem"})
	has := func(prefix string) bool {
		for _, kv := range got {
			if strings.HasPrefix(kv, prefix) {
				return true
			}
		}
		return false
	}
	if has("ANTIFOX_PG_DSN_PROBE=") {
		t.Error("inherited DSN-shaped secret must be stripped from MCP env")
	}
	if !has("MCP_HARMLESS_PROBE=keep-me") {
		t.Error("inherited non-secret var should survive")
	}
	if !has("NODE_EXTRA_CA_CERTS=/work/ca.pem") {
		t.Error("declared server env (CA path) must be preserved")
	}
}

func TestBuildEnvNilFilterInheritsAll(t *testing.T) {
	old := EnvFilter
	t.Cleanup(func() { EnvFilter = old })
	EnvFilter = nil
	t.Setenv("MCP_NILFILTER_PROBE", "x")
	got := buildEnv(nil)
	found := false
	for _, kv := range got {
		if kv == "MCP_NILFILTER_PROBE=x" {
			found = true
		}
	}
	if !found {
		t.Error("with no EnvFilter the parent environment should pass through unchanged")
	}
	_ = os.Environ
}
