package server

import (
	"strings"
	"testing"
)

func TestScrubSecretEnv(t *testing.T) {
	in := []string{
		"ANTIFOX_PG_DSN=postgres://u:p@h/db",
		"ANTIFOX_I18N_LLM_KEY=sk-xxx",
		"AWS_SECRET_ACCESS_KEY=xxx",
		"GITHUB_TOKEN=ghp_xxx",
		"DB_PASSWORD=hunter2",
		"MY_PRIVATE_KEY=abc",
		"PATH=/usr/bin",
		"HOME=/root",
		"LANG=en_US.UTF-8",
		"HTTP_PROXY=http://127.0.0.1:8788",
		"HTTPS_PROXY=http://127.0.0.1:8788",
		"SSL_CERT_FILE=/ca.pem",
		"REQUESTS_CA_BUNDLE=/ca.pem",
		"CURL_CA_BUNDLE=/ca.pem",
		"NODE_EXTRA_CA_CERTS=/ca.pem",
	}
	got := map[string]bool{}
	for _, kv := range scrubSecretEnv(in) {
		got[strings.SplitN(kv, "=", 2)[0]] = true
	}
	for _, k := range []string{"ANTIFOX_PG_DSN", "ANTIFOX_I18N_LLM_KEY", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "DB_PASSWORD", "MY_PRIVATE_KEY"} {
		if got[k] {
			t.Errorf("secret %q was NOT stripped", k)
		}
	}
	for _, k := range []string{"PATH", "HOME", "LANG", "HTTP_PROXY", "HTTPS_PROXY", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "NODE_EXTRA_CA_CERTS"} {
		if !got[k] {
			t.Errorf("non-secret %q was wrongly dropped (would break worker tooling)", k)
		}
	}
}

func TestExtractHosts(t *testing.T) {
	cases := map[string][]string{
		"对 http://localhost:8080/ 进行测试": {"localhost"},
		"test https://shop.acme.com/x and admin.acme.com": {"shop.acme.com", "admin.acme.com"},
		"just some words no host":                          nil,
	}
	for in, want := range cases {
		got := extractHosts(in)
		gm := map[string]bool{}
		for _, h := range got {
			gm[h] = true
		}
		for _, w := range want {
			if !gm[w] {
				t.Errorf("extractHosts(%q) missing %q, got %v", in, w, got)
			}
		}
	}
}
