package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"antifox/agent"
	"antifox/db"
	"antifox/engine/llm"
	"antifox/engine/permission"
	actool "antifox/engine/tool"
)

// 本文件实现自定义工具执行器(docs/自定义工具设计.md)。system=false 的 tools 行按
// kind 分派:command(渲染命令→复用 Bash 底层 run)、script(仅 Python;写临时文件、
// stdin=参数 JSON + env TOOL_*、用配置的解释器)、http(原生请求+可设代理)。这些工具
// 像流量/编排工具一样 seed 不需要(它们本就在 tools 表),经 hostTools 注入、按绑定过滤。

// ---------- 自定义工具 CRUD ----------

type customToolReq struct {
	Key         string          `json:"key"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	Agents      []string        `json:"agents"`
	Enabled     bool            `json:"enabled"`
	Kind        string          `json:"kind"` // command | script | http
	Exec        json.RawMessage `json:"exec"`
	Deferred    bool            `json:"deferred"`
}

var reToolKey = reAgentKey // 同 agent key 规则:小写字母开头 + 小写字母/数字/下划线

func (s *Server) pgCreateCustomTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req customToolReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	req.Key = strings.TrimSpace(req.Key)
	if !reToolKey.MatchString(req.Key) {
		writeErr(w, 400, "key 需小写字母开头，仅含小写字母/数字/下划线")
		return
	}
	if req.Kind != "command" && req.Kind != "script" && req.Kind != "http" && req.Kind != "shell" {
		writeErr(w, 400, "kind 需为 command / script / http / shell")
		return
	}
	if hostExecToolKind(req.Kind) && !isAdmin(r) {
		writeErr(w, 403, "仅管理员可创建可在宿主机执行命令/脚本的工具（command/script/shell）")
		return
	}
	if req.Kind == "http" && !hasSchemaProps(req.Schema) {
		writeErr(w, 400, "http 工具必须提供参数 JSON Schema(不能留空)")
		return
	}
	if exist, _ := pg.GetTool(req.Key); exist != nil {
		writeErr(w, 409, "该 key 已存在(内置或自定义工具)")
		return
	}
	if err := pg.CreateCustomTool(&db.Tool{
		Key: req.Key, Description: req.Description, Schema: req.Schema, Agents: req.Agents,
		Enabled: req.Enabled, Kind: req.Kind, Exec: req.Exec, Deferred: req.Deferred,
	}); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"key": req.Key})
}

func (s *Server) pgUpdateCustomTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	key := r.PathValue("key")
	existing, err := pg.GetTool(key)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if existing == nil || existing.System {
		writeErr(w, 400, "只能编辑自定义工具")
		return
	}
	var req customToolReq
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.Kind != "command" && req.Kind != "script" && req.Kind != "http" && req.Kind != "shell" {
		writeErr(w, 400, "kind 需为 command / script / http / shell")
		return
	}
	// 高危类型（宿主机执行）收归 admin：无论改前/改后是否为高危类型，都要求 admin，
	// 防止 operator 把 http 工具改成 command，或改动一个已存在的 command 工具。
	if (hostExecToolKind(req.Kind) || hostExecToolKind(existing.Kind)) && !isAdmin(r) {
		writeErr(w, 403, "仅管理员可管理可在宿主机执行命令/脚本的工具（command/script/shell）")
		return
	}
	if req.Kind == "http" && !hasSchemaProps(req.Schema) {
		writeErr(w, 400, "http 工具必须提供参数 JSON Schema(不能留空)")
		return
	}
	if err := pg.UpdateCustomTool(&db.Tool{
		Key: key, Description: req.Description, Schema: req.Schema, Agents: req.Agents,
		Enabled: req.Enabled, Kind: req.Kind, Exec: req.Exec, Deferred: req.Deferred,
	}); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) pgDeleteCustomTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	key := r.PathValue("key")
	if err := pg.DeleteCustomTool(key); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": key})
}

// testToolReq is a dry-run request from the editor: run the given (possibly unsaved)
// exec spec with sample params, without persisting the tool. Same executor path as a
// real tool call — it runs arbitrary command/script/http on the server, which the
// custom-tool feature already allows, so no new capability is granted.
type testToolReq struct {
	Kind   string          `json:"kind"` // command | script | http
	Exec   json.RawMessage `json:"exec"`
	Params map[string]any  `json:"params"`
}

// pgTestCustomTool executes an exec spec once and returns its raw output + error
// flag, so the editor can debug a tool before saving it. Per-kind timeouts still
// apply from the exec spec (with defaults); the outer ceiling is a hard backstop.
func (s *Server) pgTestCustomTool(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req testToolReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "无效的请求体")
		return
	}
	// 试运行与真实调用走同一执行器，command/script 会在宿主机跑命令——收归 admin。
	if hostExecToolKind(req.Kind) && !isAdmin(r) {
		writeErr(w, 403, "仅管理员可试运行 command/script 类型工具")
		return
	}
	params := req.Params
	if params == nil {
		params = map[string]any{}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	tc := &actool.ToolContext{WorkingDir: s.m.dir} // run in the project dir, like a real call
	var res actool.Result
	switch req.Kind {
	case "command":
		res, _ = s.runCommandTool(ctx, req.Exec, params, tc)
	case "script":
		res, _ = s.runScriptTool(ctx, "test", req.Exec, params, tc)
	case "http":
		res, _ = s.runHTTPTool(ctx, req.Exec, params)
	case "shell":
		writeErr(w, 400, "shell 类型工具是 bash 环境声明，无可执行内容")
		return
	default:
		writeErr(w, 400, "未知工具类型: "+req.Kind)
		return
	}
	writeJSON(w, 200, map[string]any{"output": res.Flatten(), "is_error": res.IsError})
}

// ---------- Python 解释器(检测 + 入库 + 覆盖) ----------

const settingPythonInterp = "python_interpreter"

// detectPython finds a python interpreter absolute path (python3 preferred).
func detectPython() string {
	for _, c := range []string{"python3", "python"} {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	return ""
}

// pythonInterpreter resolves the interpreter: user-set > stored auto-detect > live
// detect. "" only when truly none found.
func (s *Server) pythonInterpreter() string {
	if v, ok, _ := s.m.pg.GetSetting(settingPythonInterp); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return detectPython()
}

// seedPythonInterpreter stores the auto-detected interpreter on startup if unset
// (never clobbers a user-set value).
func (s *Server) seedPythonInterpreter() {
	if v, ok, _ := s.m.pg.GetSetting(settingPythonInterp); ok && strings.TrimSpace(v) != "" {
		return
	}
	if p := detectPython(); p != "" {
		_ = s.m.pg.SetSetting(settingPythonInterp, p)
		log.Printf("[custom-tool] 自动检测到 python 解释器: %s", p)
	}
}

// ---------- exec 规格 ----------

type commandExec struct {
	Command   string `json:"command"`
	TimeoutMs int    `json:"timeout_ms"`
}
type scriptExec struct {
	Code      string `json:"code"`
	TimeoutMs int    `json:"timeout_ms"`
}
type httpExec struct {
	Method            string            `json:"method"`
	URL               string            `json:"url"`
	Headers           map[string]string `json:"headers"`
	Body              string            `json:"body"`
	TimeoutMs         int               `json:"timeout_ms"`
	Proxy             string            `json:"proxy"`
	UseRecordingProxy bool              `json:"use_recording_proxy"`
}

func timeoutOr(ms, def int) time.Duration {
	if ms <= 0 {
		return time.Duration(def) * time.Millisecond
	}
	return time.Duration(ms) * time.Millisecond
}

// ---------- 通用工具构造 ----------

// customTools builds CoreTools for every user-defined (system=false) tool row.
// shell-kind tools are environment hints only — they surface in the Bash tool
// description via ToolResolve and do NOT create callable tool entries here.
func (s *Server) customTools() ([]actool.CoreTool, error) {
	rows, err := s.m.pg.ListCustomTools()
	if err != nil {
		return nil, err
	}
	out := make([]actool.CoreTool, 0, len(rows))
	for _, t := range rows {
		if t.Kind == "shell" {
			continue // shell hints are handled by ToolResolve → Bash description
		}
		out = append(out, s.buildCustomTool(t))
	}
	return out, nil
}

// buildCustomTool turns one custom-tool row into a CoreTool. Empty schema → a thin
// {args:string} (薄壳工具), so command/http templates can use {args}.
func (s *Server) buildCustomTool(t *db.Tool) actool.CoreTool {
	schema := ensureSchema(t.Schema)
	key, kind, execRaw := t.Key, t.Kind, t.Exec
	run := func(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
		var params map[string]any
		if len(in) > 0 {
			_ = json.Unmarshal(in, &params)
		}
		if params == nil {
			params = map[string]any{}
		}
		switch kind {
		case "command":
			res, err := s.runCommandTool(ctx, execRaw, params, tc)
			// 侦察类工具输出预算化（A 方案关键一步）：recon_sweep 一次跑多层、
			// recon_passive_subs 跑 9 个源，输出动辄几十万字符。实测 wolt 任务单步
			// 平均 74.5 万 token 就是它们撑起来的——限制轮次治不了这个，必须限制单次返回。
			// Bash 原生工具不动（漏洞挖掘依赖它看 payload/响应）。
			res = clipReconOutput(key, res, tc)
			// 账本自动写入：脚本在输出末尾打印一行 ##COVERAGE## {json}，这里解析后 upsert。
			// 之所以放在工具层而不是让模型调用登记：模型会忘（跑到后期上下文里早没这段），
			// 工具不会。这是"覆盖率可度量"的地基——漏了它，A 方案就退化成盲跑。
			s.recordCoverage(ctx, key, res)
			return res, err
		case "script":
			return s.runScriptTool(ctx, key, execRaw, params, tc)
		case "http":
			return s.runHTTPTool(ctx, execRaw, params)
		default:
			return actool.Errorf("未知自定义工具类型: " + kind), nil
		}
	}
	return actool.Build(actool.Spec{
		Name: key, Description: t.Description, Schema: schema,
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: run,
	})
}

// hasSchemaProps reports whether raw is a JSON-Schema object with ≥1 property.
// http tools require an explicit schema (the auto {args} shell can't name the
// {param} placeholders in URL/headers/body), so an empty schema is rejected.
func hasSchemaProps(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	props, _ := m["properties"].(map[string]any)
	return len(props) > 0
}

// ensureSchema returns the tool's schema, or a thin {args:string} when none given.
func ensureSchema(raw json.RawMessage) map[string]any {
	var m map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	props, _ := m["properties"].(map[string]any)
	if len(props) > 0 {
		return m
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"args": map[string]any{"type": "string", "description": "命令/参数(自由文本)"},
		},
	}
}

// ---------- command:渲染命令 → 复用 Bash 底层 run ----------

func (s *Server) runCommandTool(ctx context.Context, execRaw json.RawMessage, params map[string]any, tc *actool.ToolContext) (actool.Result, error) {
	var spec commandExec
	_ = json.Unmarshal(execRaw, &spec)
	if strings.TrimSpace(spec.Command) == "" {
		return actool.Errorf("command 为空"), nil
	}
	cmd := renderTemplate(spec.Command, params, shellQuote)
	// 自定义 command 工具按自身 exec.timeout_ms 同步跑完并返回完整输出：
	// 不走交互式 Bash 的 120s 自动转后台或 600s 封顶，否则 xscan_xss / recon_sweep 等
	// 长耗时工具超过 2 分钟会被丢进后台，模型当场拿不到摘要和后续指令。
	return actool.RunCommand(ctx, tc, cmd, timeoutOr(spec.TimeoutMs, 120000))
}

// ---------- script(仅 Python):临时文件 + stdin JSON + env ----------

func (s *Server) runScriptTool(ctx context.Context, key string, execRaw json.RawMessage, params map[string]any, tc *actool.ToolContext) (actool.Result, error) {
	var spec scriptExec
	_ = json.Unmarshal(execRaw, &spec)
	if strings.TrimSpace(spec.Code) == "" {
		return actool.Errorf("script code 为空"), nil
	}
	interp := s.pythonInterpreter()
	if interp == "" {
		return actool.Errorf("未配置且未检测到 python 解释器(在系统配置里设置)"), nil
	}
	workDir := s.m.dir
	var sessionEnv []string
	if tc != nil {
		if tc.WorkingDir != "" {
			workDir = tc.WorkingDir
		}
		sessionEnv = tc.Env
	}
	body, err := execPython(ctx, interp, key, spec.Code, params, workDir, sessionEnv, timeoutOr(spec.TimeoutMs, 120000))
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	return actool.Text(clipOutput(body, tc)), nil
}

// execPython writes the code to a temp .py under workDir/.tools, runs it via interp
// with the params JSON on stdin + scalar params mirrored to TOOL_<NAME> env, and
// returns combined stdout+stderr (with a timeout/exit note). Standalone + testable.
func execPython(ctx context.Context, interp, key, code string, params map[string]any, workDir string, sessionEnv []string, timeout time.Duration) (string, error) {
	toolsDir := filepath.Join(workDir, ".tools")
	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(toolsDir, key+"-*.py")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.WriteString(code); err != nil {
		f.Close()
		return "", err
	}
	f.Close()

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := exec.CommandContext(runCtx, interp, tmp)
	c.Dir = workDir
	c.Env = append(os.Environ(), sessionEnv...) // 会话代理 env
	for k, v := range params {                  // 标量参数镜像成 TOOL_<NAME>
		if sv, ok := scalarStr(v); ok {
			c.Env = append(c.Env, "TOOL_"+strings.ToUpper(k)+"="+sv)
		}
	}
	pj, _ := json.Marshal(params)
	c.Stdin = bytes.NewReader(pj) // 参数 JSON 走 stdin
	out, err := c.CombinedOutput()
	body := string(out)
	if runCtx.Err() == context.DeadlineExceeded {
		body += "\n... [超时终止] ..."
	} else if err != nil {
		body += "\n[exit: " + err.Error() + "]"
	}
	return body, nil
}

// ---------- http:原生请求 + 代理 ----------

func (s *Server) runHTTPTool(ctx context.Context, execRaw json.RawMessage, params map[string]any) (actool.Result, error) {
	var spec httpExec
	_ = json.Unmarshal(execRaw, &spec)
	method := strings.ToUpper(strings.TrimSpace(spec.Method))
	if method == "" {
		method = "GET"
	}
	rawURL := renderTemplate(spec.URL, params, identity)
	if strings.TrimSpace(rawURL) == "" {
		return actool.Errorf("http url 为空"), nil
	}
	var bodyReader io.Reader
	if spec.Body != "" {
		bodyReader = strings.NewReader(renderTemplate(spec.Body, params, identity))
	}
	runCtx, cancel := context.WithTimeout(ctx, timeoutOr(spec.TimeoutMs, 30000))
	defer cancel()
	req, err := http.NewRequestWithContext(runCtx, method, rawURL, bodyReader)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	for k, v := range spec.Headers {
		req.Header.Set(k, renderTemplate(v, params, identity))
	}
	client := &http.Client{Timeout: timeoutOr(spec.TimeoutMs, 30000)}
	if tr := s.httpProxyTransport(spec); tr != nil {
		client.Transport = tr
	}
	resp, err := client.Do(req)
	if err != nil {
		return actool.Errorf("请求失败: " + err.Error()), nil
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	out := map[string]any{"status": resp.StatusCode, "body": string(respBody)}
	b, _ := json.Marshal(out)
	return actool.Text(clipOutput(string(b), nil)), nil
}

// httpProxyTransport builds a Transport for the http tool's proxy config, or nil
// (direct). use_recording_proxy routes through the recording proxy + trusts its CA.
func (s *Server) httpProxyTransport(spec httpExec) *http.Transport {
	proxyStr := strings.TrimSpace(spec.Proxy)
	var caFile string
	if spec.UseRecordingProxy {
		if addr := s.m.ProxyAddr(); addr != "" {
			proxyStr = "http://" + addr
			caFile = s.m.ProxyCACert()
		}
	}
	if proxyStr == "" {
		return nil
	}
	pu, err := url.Parse(proxyStr)
	if err != nil {
		return nil
	}
	tr := &http.Transport{Proxy: http.ProxyURL(pu)}
	if caFile != "" {
		if pem, err := os.ReadFile(caFile); err == nil {
			pool := x509.NewCertPool()
			if pool.AppendCertsFromPEM(pem) {
				tr.TLSClientConfig = &tls.Config{RootCAs: pool}
			}
		}
	}
	return tr
}

// ---------- helpers ----------

func identity(s string) string { return s }

// shellQuote single-quotes a value for safe shell interpolation.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// renderTemplate replaces {name} placeholders with each param's rendered value.
func renderTemplate(tmpl string, params map[string]any, quote func(string) string) string {
	out := tmpl
	for k, v := range params {
		out = strings.ReplaceAll(out, "{"+k+"}", quote(valToStr(v)))
	}
	return out
}

// valToStr renders a param value: scalars as-is, arrays/objects as compact JSON.
func valToStr(v any) string {
	if sv, ok := scalarStr(v); ok {
		return sv
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// scalarStr returns (string, true) for scalar values, ("", false) for arrays/objects.
func scalarStr(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return fmt.Sprintf("%t", x), true
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x)), true
		}
		return fmt.Sprintf("%g", x), true
	case nil:
		return "", true
	default:
		return "", false
	}
}

// clipOutput caps output to the session's MaxOutputChars (or a default).
func clipOutput(s string, tc *actool.ToolContext) string {
	max := 6000
	if tc != nil && tc.MaxOutputChars > 0 {
		max = tc.MaxOutputChars
	}
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("\n... [截断，共 %d 字节] ...", len(s))
}

// coverageLinePrefix 是脚本向工具层回报覆盖度的约定前缀。
// 用独立一行、独立前缀，保证不干扰模型读取正常输出（模型可忽略这行）。
const coverageLinePrefix = "##COVERAGE##"

// recordCoverage 解析工具输出里的 ##COVERAGE## 行并写入账本。
// 只处理 recon_ 前缀的侦察工具；格式错误静默忽略（记账失败不该影响采集本身）。
func (s *Server) recordCoverage(ctx context.Context, key string, res actool.Result) {
	if s.m == nil || s.m.pg == nil || !strings.HasPrefix(key, "recon_") {
		return
	}
	sid := agent.SpaceFromContext(ctx)
	if sid <= 0 {
		return
	}
	text := resultText(res)
	if text == "" {
		return
	}
	// 先看是不是"登记应覆盖根域"的种子行（recon_scope 输出 ##ROOTS##→ 统一用
	// ##COVERAGE## 前缀 + action=seed）。这是账本的分母：没有分母，覆盖率永远是 0，
	// 模型也就无法知道"还有多少没跑"——A 方案会退化成盲跑。
	if roots, ok := parseCoverageSeed(text); ok && len(roots) > 0 {
		if n, err := s.m.pg.SeedPendingCoverage(sid, roots, db.CoveragePassive); err != nil {
			log.Printf("[coverage] 登记根域失败: %v", err)
		} else if n > 0 {
			log.Printf("[coverage] 已登记 %d 个根域为 pending（分母）", n)
		}
	}
	req, ok := parseCoverageLine(text, key)
	if !ok {
		return
	}
	if req.Layer == "" {
		req.Layer = layerFromToolKey(key)
	}
	if req.Layer == "" {
		return // 非侦察工具，不记账
	}
	if err := s.m.pg.UpsertCoverage(sid, &req); err != nil {
		log.Printf("[coverage] %s 写入失败: %v", key, err)
	}
}

// parseCoverageLine 从工具输出里抽出第一条 ##COVERAGE## 行并解析成账本请求。
// 抽成独立函数是为了可测：这条链路一旦解析错，覆盖率就永远是 0，而模型不会发现。
func parseCoverageLine(text, toolKey string) (db.CoverageUpsertReq, bool) {
	var req db.CoverageUpsertReq
	for _, line := range strings.Split(text, "\n") {
		idx := strings.Index(line, coverageLinePrefix)
		if idx < 0 {
			continue
		}
		payload := strings.TrimSpace(line[idx+len(coverageLinePrefix):])
		if err := json.Unmarshal([]byte(payload), &req); err != nil {
			continue
		}
		// 出口处就归一化：解析结果必须"拿来即可用"，否则调用方忘了归一化就会
		// 写进一行 root_domain 为空的账本（表面成功、覆盖率永远是 0）。
		req.NormalizeRoot()
		if req.Layer == "" {
			req.Layer = layerFromToolKey(toolKey)
		}
		return req, true
	}
	return req, false
}

// layerFromToolKey 把工具名映射到账本的层。
func layerFromToolKey(key string) db.CoverageLayer {
	switch key {
	case "recon_passive_subs":
		return db.CoveragePassive
	case "recon_dns":
		return db.CoverageDNS
	case "recon_bruteforce":
		return db.CoverageBrute
	case "recon_probe_http":
		return db.CoverageProbe
	case "recon_js":
		return db.CoverageJS
	case "recon_dir":
		return db.CoverageDir
	case "recon_wayback":
		return db.CoverageWayback
	case "recon_fofa":
		return db.CoverageFOFA
	case "recon_to_assets":
		return db.CoverageAssets
	default:
		return ""
	}
}

// resultText 取工具结果的纯文本（用于解析覆盖度行）。
func resultText(res actool.Result) string {
	var b strings.Builder
	for _, c := range res.Content {
		if c.Type == llm.BlockText {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

// parseCoverageSeed 解析"登记应覆盖根域"的种子行：
//
//	##COVERAGE## {"roots":["a.com","b.com"],"action":"seed"}
//
// 由 recon_scope 输出（范围确定后把根域纳入账本，让覆盖率有分母）。
func parseCoverageSeed(text string) ([]string, bool) {
	for _, line := range strings.Split(text, "\n") {
		idx := strings.Index(line, coverageLinePrefix)
		if idx < 0 {
			continue
		}
		var seed struct {
			Roots  []string `json:"roots"`
			Action string   `json:"action"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(line[idx+len(coverageLinePrefix):])), &seed); err != nil {
			continue
		}
		if seed.Action == "seed" && len(seed.Roots) > 0 {
			return seed.Roots, true
		}
	}
	return nil, false
}

// reconOutputBudget 是 recon_* 工具单次返回给模型的字符上限。
//
// ⚠️ 原则：省 token 是为了**减少噪音**，不是为了减少判断依据。
// 所以这里做**结构化裁剪**而不是字符硬切——按行的"决策价值"分层保留：
//
//	P0 必留：##COVERAGE##（账本）、[N/M] 层汇总行（跑了哪几层、各多少）
//	P0 必留：任何含失败/错误/超时/限流的行（失败源直接决定下一轮要不要重试）
//	P1 尽量留：汇总段、样例行之前的结构行
//	P2 折叠：大量逐条明细（host 列表、服务清单）——这些原文已落盘，模型需要时读文件
//
// 字符硬切最糟的后果是"把第 4 层的摘要和失败源切掉"，模型于是误判任务已跑完。
const reconOutputBudget = 14000

// reconCriticalMarkers 是"必须保留"的行特征：失败信号 + 层摘要 + 账本。
var reconCriticalMarkers = []string{
	coverageLinePrefix, // 账本
	"失败", "错误", "超时", "限流", "ERROR", "FAIL", "error", "超时",
	"429", "403", "502", "503", "504",
}

// clipReconOutput 结构化裁剪侦察工具输出：保留全部"决策信号"，只折叠明细噪音。
func clipReconOutput(key string, res actool.Result, tc *actool.ToolContext) actool.Result {
	if !strings.HasPrefix(key, "recon_") || len(res.Content) == 0 {
		return res
	}
	budget := reconOutputBudget
	if tc != nil && tc.MaxOutputChars > 0 && tc.MaxOutputChars > budget {
		// 会话上限更宽时不额外收紧（配置语义是"最多给多少"，不是"必须给这么多"）
		budget = tc.MaxOutputChars
	}
	var b strings.Builder
	for _, c := range res.Content {
		if c.Type == llm.BlockText {
			b.WriteString(c.Text)
		}
	}
	text := b.String()
	if len(text) <= budget {
		return res
	}

	lines := strings.Split(text, "\n")
	var keep []string // 按优先级保留的行（保序）
	var dropped int
	// 第一遍：P0 必留（层摘要 / 失败信号 / 账本）
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		critical := strings.HasPrefix(t, "[") && strings.Contains(t, "/") // [1/4] …
		if !critical {
			for _, m := range reconCriticalMarkers {
				if strings.Contains(ln, m) {
					critical = true
					break
				}
			}
		}
		if critical {
			keep = append(keep, ln)
		} else {
			dropped++
		}
	}
	// 第二遍：预算还有余量时，按原序回补普通行（含样例/首几条明细）
	kept := make(map[string]int, len(keep))
	for _, ln := range keep {
		kept[ln]++
	}
	used := 0
	for _, ln := range keep {
		used += len(ln) + 1
	}
	if used < budget {
		var merged []string
		ki := 0
		seen := map[string]int{}
		for _, ln := range lines {
			t := strings.TrimSpace(ln)
			if t == "" {
				continue
			}
			// 命中去重后的 keep 行：按出现顺序插入
			if seen[ln] < kept[ln] {
				seen[ln]++
				for ki < len(keep) {
					merged = append(merged, keep[ki])
					ki++
					if keep[ki-1] == ln {
						break
					}
				}
				continue
			}
			if used+len(ln)+1 <= budget {
				merged = append(merged, ln)
				used += len(ln) + 1
			}
		}
		for ki < len(keep) {
			merged = append(merged, keep[ki])
			ki++
		}
		keep = merged
	}

	body := strings.Join(keep, "\n")
	if len(body) > budget {
		body = body[:budget] // 极端情况兜底（P0 行本身就超长）
	}
	if dropped > 0 {
		body += fmt.Sprintf("\n\n[已折叠 %d 行明细噪音：完整结构与全部数据已落盘，需要时用 Bash/Read 读 recon/ 下对应文件。"+
			"上面的层汇总、失败源与账本就够判断下一步。]", dropped)
	}
	return actool.Text(body)
}
