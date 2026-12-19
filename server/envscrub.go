package server

import "strings"

// scrubSecretEnv removes platform secrets from an INHERITED environment so that
// agent-run subprocesses (Bash / custom tools / scripts) cannot read them. If a
// target detonates code in our worker, it therefore cannot exfiltrate DB creds,
// LLM keys, the JWT secret, cloud/git tokens, etc. (DB DSN was observed leaking
// via a beacon in counter-exploitation testing). Only the inherited os.Environ is
// scrubbed; explicitly layered vars (proxy/CA, TOOL_* params) are appended after
// filtering by the caller and are never stripped. Installed as tool.EnvFilter.
func scrubSecretEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
		}
		if isSecretEnvKey(k) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// isSecretEnvKey reports whether an env var name looks like a credential that a
// worker subprocess has no business reading. Conservative denylist: covers the
// platform's own secret (ANTIFOX_PG_DSN) plus common credential patterns across
// tools (AWS/GCP/git/LLM/etc.). Non-secret config and the proxy/CA vars are kept.
func isSecretEnvKey(k string) bool {
	u := strings.ToUpper(k)
	if u == "ANTIFOX_PG_DSN" {
		return true
	}
	for _, p := range []string{"PASSWORD", "PASSWD", "SECRET", "TOKEN", "APIKEY", "API_KEY", "CREDENTIAL", "PRIVATE_KEY"} {
		if strings.Contains(u, p) {
			return true
		}
	}
	return strings.HasSuffix(u, "_KEY") || strings.HasSuffix(u, "_DSN")
}
