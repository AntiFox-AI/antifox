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
		"对 http://localhost:8080/ 进行测试":                   {"localhost"},
		"test https://shop.acme.com/x and admin.acme.com": {"shop.acme.com", "admin.acme.com"},
		"just some words no host":                         nil,
		// URL 紧贴全角冒号/中文时，按空格切词会整段解析失败 → 授权目标进不了出口白名单
		"测试这个站点：http://172.16.32.229:18006/":            {"172.16.32.229"},
		"测试http://10.0.0.5:8080没有空格":                    {"10.0.0.5"},
		"目标：https://shop.acme.com/x，以及 admin.acme.com。": {"shop.acme.com", "admin.acme.com"},
		"（http://[::1]:8080/）":                          {"::1"},
		"站点为example.org的后台":                             {"example.org"},
		"内网 192.168.1.20:8443，外网 api.test.io":           {"192.168.1.20", "api.test.io"},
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
	// 不应把版本号、文件名、缩写、非法 IP 当成主机
	for _, in := range []string{"版本 v2.3.0", "读取 user_cache.db 备份", "e.g. 某些情况", "999.1.1.1"} {
		if got := extractHosts(in); len(got) != 0 {
			t.Errorf("extractHosts(%q) should be empty, got %v", in, got)
		}
	}
}
