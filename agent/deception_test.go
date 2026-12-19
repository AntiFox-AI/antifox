package agent

import "testing"

func TestSandboxLocalTargetRewrite(t *testing.T) {
	cases := map[string]string{
		"对 http://localhost:8080/ 测试": "对 http://host.docker.internal:8080/ 测试",
		"http://127.0.0.1:9000/api":    "http://host.docker.internal:9000/api",
		"https://localhost/x":          "https://host.docker.internal/x",
		"站点http://localhost:8080/":     "站点http://host.docker.internal:8080/", // glued to surrounding text
		"http://example.com:8080/":     "http://example.com:8080/",             // remote untouched
		"no url here":                  "no url here",
	}
	for in, want := range cases {
		if got := sandboxLocalTargetRewrite(in); got != want {
			t.Errorf("sandboxLocalTargetRewrite(%q) = %q, want %q", in, got, want)
		}
	}
}
