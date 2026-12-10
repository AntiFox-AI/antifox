package server

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// 专项测试：根域语法解析、host 规范化与范围判断。
// 语法：逗号/换行/分号分隔；`!` 前缀为排除项；`#` 开头为注释；支持 `*.example.com`。

type specialScopeRule struct {
	Base    string // 去掉 *. 与 ! 后的基础域
	Exclude bool
}

func parseSpecialScope(syntax string) []specialScopeRule {
	s := strings.ReplaceAll(syntax, ";", "\n")
	s = strings.ReplaceAll(s, ",", "\n")
	lines := strings.Split(s, "\n")
	out := make([]specialScopeRule, 0, len(lines))
	seen := map[string]bool{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		exclude := false
		if strings.HasPrefix(line, "!") {
			exclude = true
			line = strings.TrimSpace(strings.TrimPrefix(line, "!"))
		}
		line = strings.TrimPrefix(line, "*.")
		line = strings.TrimPrefix(line, ".")
		line = strings.TrimSuffix(line, ".")
		line = strings.ToLower(line)
		if line == "" {
			continue
		}
		key := line
		if exclude {
			key = "!" + key
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, specialScopeRule{Base: line, Exclude: exclude})
	}
	return out
}

func specialScopeBases(rules []specialScopeRule, exclude bool) []string {
	out := make([]string, 0, len(rules))
	for _, r := range rules {
		if r.Exclude == exclude {
			out = append(out, r.Base)
		}
	}
	return out
}

// hostMatchesBase 判断 host 是否属于 base（含其子域）。
func hostMatchesBase(host, base string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	base = strings.ToLower(strings.TrimSpace(base))
	if host == "" || base == "" {
		return false
	}
	if host == base {
		return true
	}
	return strings.HasSuffix(host, "."+base)
}

func hostInBases(host string, bases []string) bool {
	if len(bases) == 0 {
		return true // 未配置范围时不限制（收集器自行决定的查询范围）
	}
	for _, b := range bases {
		if hostMatchesBase(host, b) {
			return true
		}
	}
	return false
}

func hostInAnyBase(host string, bases []string) bool {
	for _, b := range bases {
		if hostMatchesBase(host, b) {
			return true
		}
	}
	return false
}

// normalizeSpecialHost 把各种输入（URL/域名/host:port/IP）规范成 host + port + 可用 URL。
// URL 为空表示输入自带 scheme；执行阶段按 https→http 探测。
func normalizeSpecialHost(raw string) (host string, port int, rawURL string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0, ""
	}
	if strings.HasPrefix(raw, "#") {
		return "", 0, ""
	}
	// 无 scheme 但含路径：按 http 解析
	if !strings.Contains(raw, "://") && strings.Contains(raw, "/") {
		raw = "http://" + raw
	}
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return "", 0, ""
		}
		host = strings.ToLower(u.Hostname())
		if p := u.Port(); p != "" {
			port, _ = strconv.Atoi(p)
		}
		return host, port, u.String()
	}
	if h, p, err := net.SplitHostPort(raw); err == nil {
		port, _ = strconv.Atoi(p)
		return strings.ToLower(h), port, ""
	}
	return strings.ToLower(strings.TrimSuffix(raw, ".")), 0, ""
}

// specialAssetKey host 级去重键：默认端口(80/443)归一为 host，其余保留端口。
func specialAssetKey(host string, port int) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return ""
	}
	if port > 0 && port != 80 && port != 443 {
		return fmt.Sprintf("%s:%d", host, port)
	}
	return host
}

// specialRootDomain 计算 host 的注册域（用于展示；失败时退回 host）。
func specialRootDomain(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return ""
	}
	if net.ParseIP(h) != nil {
		return h
	}
	if d, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil {
		return d
	}
	parts := strings.Split(h, ".")
	if len(parts) >= 2 {
		return strings.Join(parts[len(parts)-2:], ".")
	}
	return h
}

func validSpecialHost(host string) bool {
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	if len(host) > 253 || strings.Contains(host, "..") {
		return false
	}
	for _, r := range host {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return !strings.HasPrefix(host, ".") && !strings.HasSuffix(host, ".")
}
