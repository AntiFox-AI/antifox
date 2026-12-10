package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"antifox/db"
)

// specialExecOutcome 是一次 POC 执行的结果（工具侧）。
type specialExecOutcome struct {
	Hit          bool
	Inconclusive bool
	NetworkError bool
	Title        string
	Evidence     string
	Detail       map[string]any
	ExitCode     int
	Stdout       string
	Stderr       string
	DurationMS   int64
	Err          string
}

func effectiveTimeout(t *db.SpecialTest) int {
	if t != nil {
		if v, ok := specialInt(t.POCConfig["timeout_ms"]); ok && v > 0 {
			return v
		}
		if t.TimeoutMS > 0 {
			return t.TimeoutMS
		}
	}
	return 30000
}

// executeSpecialPOC 按 POC 类型分派执行。
func (s *Server) executeSpecialPOC(ctx context.Context, test *db.SpecialTest, asset *db.SpecialTestAsset, target string) specialExecOutcome {
	start := time.Now()
	var out specialExecOutcome
	switch strings.ToLower(strings.TrimSpace(test.POCKind)) {
	case "python", "":
		out = s.runPythonPOC(ctx, test, asset, target)
	case "http_template", "http", "template":
		out = s.runHTTPTemplatePOC(ctx, test, asset, target)
	default:
		out.Err = "不支持的 POC 类型: " + test.POCKind
	}
	out.DurationMS = time.Since(start).Milliseconds()
	return out
}

// ---------- Python 脚本 ----------

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.max <= 0 {
		c.max = 1 << 20
	}
	remain := c.max - c.buf.Len()
	if remain > 0 {
		if len(p) < remain {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:remain])
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string { return c.buf.String() }

func (s *Server) runPythonPOC(ctx context.Context, test *db.SpecialTest, asset *db.SpecialTestAsset, target string) specialExecOutcome {
	out := specialExecOutcome{Detail: map[string]any{}}
	if strings.TrimSpace(test.POCScriptPath) == "" {
		out.Err = "未上传 POC 脚本"
		return out
	}
	cfg := test.POCConfig
	interp := specialStr(cfg["interpreter"], "python3")
	inputMode := specialStr(cfg["input_mode"], "url")
	scriptTarget := target
	if inputMode == "host" || inputMode == "hostport" {
		scriptTarget = asset.Host
		if asset.Port > 0 {
			scriptTarget = fmt.Sprintf("%s:%d", asset.Host, asset.Port)
		}
	}
	args := []string{}
	template := strings.TrimSpace(specialStr(cfg["arg_template"], ""))
	if template == "" {
		args = append(args, scriptTarget)
	} else {
		for _, f := range strings.Fields(template) {
			switch f {
			case "{script}", "{poc}":
				continue
			}
			f = strings.NewReplacer(
				"{target}", scriptTarget, "{url}", target, "{host}", asset.Host,
				"{root_domain}", asset.RootDomain, "{target_host}", asset.Host,
			).Replace(f)
			args = append(args, f)
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(effectiveTimeout(test))*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(runCtx, interp, append([]string{test.POCScriptPath}, args...)...)
	if dir := specialStr(cfg["workdir"], ""); dir != "" {
		cmd.Dir = dir
	} else {
		cmd.Dir = filepathDir(test.POCScriptPath)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	env := os.Environ()
	env = append(env,
		"SPECIAL_TEST_TARGET="+target,
		"SPECIAL_TEST_HOST="+asset.Host,
		"SPECIAL_TEST_ROOT_DOMAIN="+asset.RootDomain,
	)
	if extra, ok := cfg["env"].(map[string]any); ok {
		for k, v := range extra {
			env = append(env, fmt.Sprintf("%s=%v", k, v))
		}
	}
	cmd.Env = env
	var stdout, stderr cappedBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if specialBool(cfg["use_stdin"], false) {
		payload, _ := json.Marshal(map[string]any{
			"target": target, "url": target, "host": asset.Host, "root_domain": asset.RootDomain,
		})
		cmd.Stdin = bytes.NewReader(payload)
	}
	runErr := cmd.Run()
	out.Stdout = stdout.String()
	out.Stderr = stderr.String()
	if cmd.ProcessState != nil {
		out.ExitCode = cmd.ProcessState.ExitCode()
	}
	if runCtx.Err() != nil {
		// CommandContext 只杀父进程，脚本再拉起子进程会变孤儿：整组杀掉。
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		out.Err = "执行超时"
		out.DurationMS = 0
		return out
	}

	mode := specialStr(cfg["output_mode"], "json")
	switch mode {
	case "exit_code":
		hitCode := 0
		if v, ok := specialInt(cfg["exit_code_hit"]); ok {
			hitCode = v
		}
		out.Hit = out.ExitCode == hitCode
		out.Evidence = fmt.Sprintf("退出码 %d", out.ExitCode)
	case "regex":
		pattern := specialStr(cfg["regex"], "")
		if pattern == "" {
			out.Inconclusive = true
			break
		}
		if re, err := regexp.Compile(pattern); err == nil {
			out.Hit = re.MatchString(out.Stdout)
			if loc := re.FindStringIndex(out.Stdout); loc != nil {
				out.Evidence = specialSnippet(out.Stdout, loc[0], loc[1]-loc[0])
			}
		} else {
			out.Err = "正则无效: " + err.Error()
		}
	default: // json
		obj := extractJSONObject(out.Stdout)
		if obj == nil {
			out.Inconclusive = true
			out.Evidence = "脚本未输出可解析的 JSON"
			if runErr != nil && out.ExitCode != 0 {
				out.Err = "执行失败: " + clipSpecial(out.Stderr, 500)
				if looksNetworkError(out.Stderr + out.Stdout) {
					out.NetworkError = true
				}
			}
			return out
		}
		out.Hit = jsonHit(obj, cfg)
		out.Title = firstNonEmpty(
			jsonStringPath(obj, specialStr(cfg["json_title_path"], "title")),
			jsonStringPath(obj, "title"),
			jsonStringPath(obj, "name"),
		)
		out.Evidence = firstNonEmpty(
			jsonStringPath(obj, specialStr(cfg["json_evidence_path"], "evidence")),
			jsonStringPath(obj, "evidence"),
			jsonStringPath(obj, "reason"),
			jsonStringPath(obj, "message"),
		)
		if d, ok := obj["detail"].(map[string]any); ok {
			out.Detail = d
		} else {
			out.Detail = obj
		}
	}
	return out
}

// jsonHit 从脚本输出对象里判断是否命中：支持 hit(bool)、vuln(bool)、verdict(string)。
func jsonHit(obj map[string]any, cfg map[string]any) bool {
	path := specialStr(cfg["json_hit_path"], "hit")
	if v, ok := jsonValuePath(obj, path); ok {
		switch t := v.(type) {
		case bool:
			return t
		case string:
			s := strings.ToLower(strings.TrimSpace(t))
			return s == "true" || s == "1" || s == "vuln" || s == "hit" || s == "vulnerable" || s == "yes"
		}
	}
	for _, k := range []string{"hit", "vuln", "vulnerable"} {
		if b, ok := obj[k].(bool); ok {
			return b
		}
	}
	for _, k := range []string{"verdict", "status", "result"} {
		if s, ok := obj[k].(string); ok {
			s = strings.ToLower(strings.TrimSpace(s))
			if s == "vuln" || s == "hit" || s == "vulnerable" || s == "success" {
				return true
			}
		}
	}
	return false
}

// ---------- HTTP 模板 ----------

func (s *Server) runHTTPTemplatePOC(ctx context.Context, test *db.SpecialTest, asset *db.SpecialTestAsset, target string) specialExecOutcome {
	out := specialExecOutcome{Detail: map[string]any{}}
	cfg := test.POCConfig
	method := strings.ToUpper(specialStr(cfg["method"], "GET"))
	path := specialStr(cfg["path"], "")
	reqURL := target
	if path != "" {
		if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
			reqURL = path
		} else if u, err := url.Parse(target); err == nil {
			if !strings.HasPrefix(path, "/") {
				path = "/" + path
			}
			u.Path = path
			if i := strings.Index(path, "?"); i >= 0 {
				u.Path = path[:i]
				u.RawQuery = path[i+1:]
			}
			reqURL = u.String()
		}
	}
	body := specialStr(cfg["body"], "")
	req, err := http.NewRequestWithContext(ctx, method, reqURL, strings.NewReader(body))
	if err != nil {
		out.Err = "构造请求失败: " + err.Error()
		return out
	}
	if headers, ok := cfg["headers"].(map[string]any); ok {
		for k, v := range headers {
			req.Header.Set(k, fmt.Sprint(v))
		}
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; AntiFox-SpecialTest/1.0)")
	}
	maxBody := 262144
	if v, ok := specialInt(cfg["max_body"]); ok && v > 0 {
		maxBody = v
	}
	client := &http.Client{
		Timeout:   time.Duration(effectiveTimeout(test)) * time.Millisecond,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if specialBool(cfg["follow_redirects"], true) {
				if len(via) >= 5 {
					return http.ErrUseLastResponse
				}
				return nil
			}
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		out.Err = err.Error()
		out.NetworkError = looksNetworkError(err.Error())
		return out
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, int64(maxBody)))
	respBody := string(bodyBytes)
	out.Detail = map[string]any{"status_code": resp.StatusCode, "url": reqURL, "body_len": len(bodyBytes), "method": method}

	matchers, _ := cfg["matchers"].([]any)
	if len(matchers) == 0 {
		out.Inconclusive = true
		out.Evidence = "未配置匹配规则"
		return out
	}
	mode := specialStr(cfg["match"], "all")
	matched := 0
	var firstEvidence string
	for _, m := range matchers {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		okMatch, ev := matchSpecialRule(mm, resp, respBody)
		if okMatch {
			matched++
			if firstEvidence == "" {
				firstEvidence = ev
			}
		} else if mode != "any" {
			// all 模式下失败即整体失败
			out.Hit = false
			out.Evidence = "匹配规则未全部满足"
			return out
		}
	}
	out.Detail["matched"] = matched
	if mode == "any" {
		out.Hit = matched > 0
	} else {
		out.Hit = matched == len(matchers)
	}
	out.Evidence = firstEvidence
	if out.Evidence == "" {
		out.Evidence = fmt.Sprintf("命中 %d/%d 条规则", matched, len(matchers))
	}
	return out
}

func matchSpecialRule(mm map[string]any, resp *http.Response, body string) (bool, string) {
	typ := strings.ToLower(specialStr(mm["type"], ""))
	val := specialStr(mm["value"], "")
	switch typ {
	case "status", "status_code", "status_eq":
		want, _ := strconv.Atoi(val)
		ok := resp.StatusCode == want
		return ok, fmt.Sprintf("status=%d", resp.StatusCode)
	case "contains", "body_contains":
		if i := strings.Index(body, val); i >= 0 {
			return true, specialSnippet(body, i, len(val))
		}
		return false, ""
	case "regex", "body_regex":
		if re, err := regexp.Compile(val); err == nil {
			if loc := re.FindStringIndex(body); loc != nil {
				return true, specialSnippet(body, loc[0], loc[1]-loc[0])
			}
		}
		return false, ""
	case "header_contains":
		name := specialStr(mm["header"], "")
		v := resp.Header.Get(name)
		return v != "" && strings.Contains(v, val), fmt.Sprintf("%s: %s", name, v)
	case "header_regex":
		name := specialStr(mm["header"], "")
		if re, err := regexp.Compile(val); err == nil {
			return re.MatchString(resp.Header.Get(name)), fmt.Sprintf("%s: %s", name, resp.Header.Get(name))
		}
		return false, ""
	}
	return false, ""
}

// ---------- 通用工具 ----------

func specialStr(v any, def string) string {
	if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	return def
}

func specialBool(v any, def bool) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true") || t == "1"
	}
	return def
}

func specialInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	case json.Number:
		n, err := t.Int64()
		return int(n), err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	}
	return 0, false
}

func firstNonEmpty(items ...string) string {
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func filepathDir(p string) string {
	i := strings.LastIndex(p, "/")
	if i <= 0 {
		return "."
	}
	return p[:i]
}

func looksNetworkError(s string) bool {
	s = strings.ToLower(s)
	for _, k := range []string{"connection refused", "no route to host", "i/o timeout", "timed out", "timeout",
		"no such host", "name resolution", "temporary failure in name resolution", "network is unreachable",
		"connection reset", "tls handshake", "certificate", "unreachable", "dial tcp"} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

func specialSnippet(text string, idx, span int) string {
	const pad = 100
	start := idx - pad
	if start < 0 {
		start = 0
	}
	end := idx + span + pad
	if end > len(text) {
		end = len(text)
	}
	return clipSpecial(strings.ReplaceAll(text[start:end], "\n", " "), 400)
}

// extractJSONObject 从脚本输出里尽力提取一个 JSON 对象（允许日志混在前后）。
func extractJSONObject(stdout string) map[string]any {
	s := strings.TrimSpace(stdout)
	if s == "" {
		return nil
	}
	var obj map[string]any
	if json.Unmarshal([]byte(s), &obj) == nil {
		return obj
	}
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
			var o map[string]any
			if json.Unmarshal([]byte(line), &o) == nil {
				return o
			}
		}
	}
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start >= 0 && end > start {
		var o map[string]any
		if json.Unmarshal([]byte(s[start:end+1]), &o) == nil {
			return o
		}
	}
	return nil
}

func jsonValuePath(obj map[string]any, path string) (any, bool) {
	if path == "" {
		return nil, false
	}
	parts := strings.Split(path, ".")
	var cur any = obj
	for _, p := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[p]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func jsonStringPath(obj map[string]any, path string) string {
	v, ok := jsonValuePath(obj, path)
	if !ok {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func jsonMarshalPretty(v any) ([]byte, error) {
	return json.MarshalIndent(v, "", "  ")
}
