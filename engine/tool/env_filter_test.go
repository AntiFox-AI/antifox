package tool

import (
	"os"
	"strings"
	"testing"
)

// TestWithEnvAppliesFilter proves the exec env path strips secrets from the
// INHERITED environment while preserving explicitly layered extras (proxy/CA vars).
func TestWithEnvAppliesFilter(t *testing.T) {
	os.Setenv("ANTIFOX_PG_DSN", "postgres://secret")
	defer os.Unsetenv("ANTIFOX_PG_DSN")

	old := EnvFilter
	defer func() { EnvFilter = old }()
	EnvFilter = func(env []string) []string {
		out := make([]string, 0, len(env))
		for _, kv := range env {
			if strings.HasPrefix(kv, "ANTIFOX_PG_DSN=") {
				continue
			}
			out = append(out, kv)
		}
		return out
	}

	got := withEnv([]string{"HTTP_PROXY=http://127.0.0.1:8788"})
	for _, kv := range got {
		if strings.HasPrefix(kv, "ANTIFOX_PG_DSN=") {
			t.Fatal("inherited secret leaked into child env")
		}
	}
	var hasExtra bool
	for _, kv := range got {
		if kv == "HTTP_PROXY=http://127.0.0.1:8788" {
			hasExtra = true
		}
	}
	if !hasExtra {
		t.Fatal("layered extra (proxy var) was dropped")
	}

	// With a filter set but no extra, we must still return the filtered env
	// (not nil, which would make the child inherit the unfiltered parent env).
	if withEnv(nil) == nil {
		t.Fatal("withEnv(nil) returned nil despite an active EnvFilter → child would inherit secrets")
	}
}
