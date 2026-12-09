package llm

import (
	"fmt"
	"net/http"
	"net/textproto"
	"sort"
	"strings"
)

// 自定义请求头：让用户为单个 LLM 配置追加任意 HTTP 头，用于需要额外鉴权/租户标识/
// 反代标记的网关（如 OpenRouter 的 HTTP-Referer、企业网关的 X-Tenant-ID），
// 以及把 Authorization 换成网关自有的方案。
//
// 作用顺序很重要：协议适配器先设内建头（content-type / authorization / accept …），
// 再 ApplyCustomHeaders 覆盖。所以用户显式配置的同名头会生效——这正是需求所在。
// 唯一例外是动态会话头（agent.Config.SessionHeaderKey），它在 transport 层最后写入，
// 因此头名冲突时会话头优先（会话头是按请求变化的，不能被静态值盖住）。

// ApplyCustomHeaders 把用户配置的头写到 req 上。h 为空时不做任何事。
// 头名请先用 NormalizeCustomHeaders 规整过；这里再兜一层 CanonicalMIMEHeaderKey。
func ApplyCustomHeaders(req *http.Request, h map[string]string) {
	if req == nil || len(h) == 0 {
		return
	}
	for k, v := range h {
		name := strings.TrimSpace(k)
		if name == "" {
			continue
		}
		// Host 不是普通请求头：写进 Header 会被 net/http 忽略，必须改 req.Host。
		if strings.EqualFold(name, "Host") {
			req.Host = v
			continue
		}
		req.Header.Set(textproto.CanonicalMIMEHeaderKey(name), v)
	}
}

// NormalizeCustomHeaders 校验并规整用户填写的请求头。
//
// 语义区分（与配置的 PATCH 语义配合）：
//
//	nil     → nil     = 「本次没提供」，调用方应保留已存值（旧客户端/脚本兼容）
//	空 map  → 空 map  = 「显式清空」
//
// 校验项：
//   - 头名必须是合法 HTTP token（RFC 7230），否则 net/http 会静默丢弃，用户以为生效了
//   - 头值不许含 CR/LF/NUL 等控制字符（防请求头注入）
//   - 头名不区分大小写去重：同时填 X-Foo 和 x-foo 一律报错，绝不悄悄覆盖
func NormalizeCustomHeaders(h map[string]string) (map[string]string, error) {
	if h == nil {
		return nil, nil
	}
	out := make(map[string]string, len(h))
	seen := make(map[string]string, len(h))
	// 排序后遍历，保证同样的输入总是报同一个错（否则报错随 map 迭代顺序漂移）。
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := h[k]
		name := strings.TrimSpace(k)
		if name == "" {
			return nil, fmt.Errorf("自定义请求头存在空的名字")
		}
		if err := validateHeaderName(name); err != nil {
			return nil, err
		}
		if err := validateHeaderValue(v); err != nil {
			return nil, fmt.Errorf("自定义请求头 %s 的值非法（不能含换行或控制字符）: %w", name, err)
		}
		lower := strings.ToLower(name)
		if prev, dup := seen[lower]; dup {
			return nil, fmt.Errorf("自定义请求头 %q 与 %q 重复（头名不区分大小写）", prev, name)
		}
		seen[lower] = name
		out[textproto.CanonicalMIMEHeaderKey(name)] = v
	}
	return out, nil
}

// validateHeaderName 逐字节检查 RFC 7230 的 token 字符集。
func validateHeaderName(name string) error {
	for i := 0; i < len(name); i++ {
		if !isTokenChar(name[i]) {
			return fmt.Errorf("自定义请求头名 %q 含非法字符 %q（只能用字母、数字和 !#$%%&'*+-.^_`|~）", name, string(name[i]))
		}
	}
	return nil
}

// validateHeaderValue 拒绝会破坏报文结构的控制字符。允许 HTAB（RFC 允许），
// 但拒绝 CR/LF/NUL 及其余 C0 控制符和 DEL——这些是请求头注入的入口。
func validateHeaderValue(v string) error {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c == '\t' {
			continue
		}
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("第 %d 字节是控制字符 0x%02x", i+1, c)
		}
	}
	return nil
}

func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}
