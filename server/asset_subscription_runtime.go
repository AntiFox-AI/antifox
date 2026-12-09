package server

import (
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"antifox/db"
	"github.com/MoeForge/moejs"
)

const (
	subscriptionMaxSource       = 256 << 10
	subscriptionRuntimeMemory   = 64 << 20
	subscriptionMaxHTTPBody     = 8 << 20
	subscriptionMaxAssets       = 5000
	subscriptionMaxLogLines     = 200
	subscriptionMaxLogLineRunes = 2048
	subscriptionMaxRunTime      = 2 * time.Minute
	subscriptionDefaultHTTPTime = 30 * time.Second
)

//go:embed subscription_plugins/*.js
var subscriptionPluginFS embed.FS

type subscriptionAsset struct {
	Type          string           `json:"type"`
	Domain        string           `json:"domain,omitempty"`
	RootDomain    string           `json:"root_domain,omitempty"`
	IP            string           `json:"ip,omitempty"`
	URL           string           `json:"url,omitempty"`
	Port          int              `json:"port,omitempty"`
	ICP           string           `json:"icp,omitempty"`
	RecordType    string           `json:"record_type,omitempty"`
	RecordValue   []string         `json:"record_value,omitempty"`
	BoundDomains  []string         `json:"bound_domains,omitempty"`
	OpenPorts     []db.PortService `json:"open_ports,omitempty"`
	AppName       string           `json:"app_name,omitempty"`
	BundleID      string           `json:"bundle_id,omitempty"`
	Category      string           `json:"category,omitempty"`
	Description   string           `json:"description,omitempty"`
	ServiceName   string           `json:"service_name,omitempty"`
	PageTitle     string           `json:"page_title,omitempty"`
	FaviconMMH3   string           `json:"favicon_mmh3,omitempty"`
	Technologies  []string         `json:"technologies,omitempty"`
	StatusCode    int              `json:"status_code,omitempty"`
	ContentLength int64            `json:"content_length,omitempty"`
	Method        string           `json:"method,omitempty"`
	Params        []db.ParamItem   `json:"params,omitempty"`
	Auth          []db.AuthItem    `json:"auth,omitempty"`
	Name          string           `json:"name,omitempty"`
}

type assetSubscriptionPluginField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Type        string `json:"type"`
	Placeholder string `json:"placeholder,omitempty"`
	Help        string `json:"help,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Default     any    `json:"default,omitempty"`
}

type assetSubscriptionPlugin struct {
	Key           string                         `json:"key"`
	Name          string                         `json:"name"`
	Description   string                         `json:"description"`
	Builtin       bool                           `json:"builtin"`
	ConfigFields  []assetSubscriptionPluginField `json:"config_fields"`
	DefaultConfig map[string]any                 `json:"default_config"`
}

func assetSubscriptionPlugins() []assetSubscriptionPlugin {
	field := func(key, label, kind, placeholder, help string, required bool, def any) assetSubscriptionPluginField {
		return assetSubscriptionPluginField{Key: key, Label: label, Type: kind, Placeholder: placeholder, Help: help, Required: required, Default: def}
	}
	common := func(apiKeyName, keyLabel string) []assetSubscriptionPluginField {
		return []assetSubscriptionPluginField{
			field("base_url", "API Base URL", "url", "https://api.example", "可配置 API 根地址；测试时可指向 httptest。", false, nil),
			field("api_key", keyLabel, "password", "", "凭据由订阅配置保存；运行日志会过滤配置中的密钥值。", true, nil),
			field("query", "Query", "textarea", "", "资产搜索语句。", true, nil),
			field("size", "Page size", "number", "100", "单页数量，插件会限制最大值。", false, 100),
			field("pages", "Pages", "number", "1", "最多翻页数，插件会限制最大值。", false, 1),
		}
	}
	fofa := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://fofa.info", "", false, "https://fofa.info"),
		field("email", "Email", "text", "", "FOFA 账号邮箱。", true, nil),
		field("api_key", "API Key", "password", "", "请在 FOFA 官方控制台创建。", true, nil),
		field("query", "Query", "textarea", "", "FOFA 查询表达式。", true, nil),
		field("size", "Page size", "number", "100", "每页资产数，最多 1000。", false, 100),
		field("pages", "Pages", "number", "1", "本次最大页数，最多 20。", false, 1),
	}
	hunter := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://hunter.qianxin.com", "", false, "https://hunter.qianxin.com"),
		field("api_key", "API Key", "password", "", "请按 Hunter 官方 API 文档申请。", true, nil),
		field("query", "Query", "textarea", "", "Hunter 查询语句。", true, nil),
		field("size", "Page size", "number", "100", "每页最大记录数由插件限制。", false, 100),
		field("pages", "Pages", "number", "1", "最多翻页 20 页。", false, 1),
	}
	quake := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://quake.360.net", "", false, "https://quake.360.net"),
		field("api_key", "API Token", "password", "", "请按 Quake 官方 API 文档申请。", true, nil),
		field("query", "Query", "textarea", "", "Quake 检索表达式。", true, nil),
		field("size", "Page size", "number", "100", "最多 500 条/页。", false, 100),
		field("pages", "Pages", "number", "1", "最多翻页 20 页。", false, 1),
	}
	zoomeye := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://api.zoomeye.org", "", false, "https://api.zoomeye.org"),
		field("api_key", "API Key", "password", "", "请按 ZoomEye 官方 API 文档申请。", true, nil),
		field("query", "Query", "textarea", "", "ZoomEye 查询语句。", true, nil),
		field("size", "Page size", "number", "100", "API 分页大小，最多 1000。", false, 100),
		field("pages", "Pages", "number", "1", "最多翻页 20 页。", false, 1),
	}
	shodan := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://api.shodan.io", "", false, "https://api.shodan.io"),
		field("api_key", "API Key", "password", "", "请按 Shodan 官方 API 文档申请。", true, nil),
		field("query", "Query", "textarea", "", "Shodan 搜索表达式。", true, nil),
		field("pages", "Pages", "number", "1", "最多请求 20 页；API 每页 100 条。", false, 1),
	}
	censys := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://search.censys.io", "", false, "https://search.censys.io"),
		field("api_id", "API ID", "text", "", "Censys API ID。", true, nil),
		field("api_secret", "API Secret", "password", "", "Censys API Secret。", true, nil),
		field("query", "Query", "textarea", "", "Censys host query。", true, nil),
		field("size", "Page size", "number", "100", "最多 100 条/页。", false, 100),
		field("pages", "Pages", "number", "1", "最多翻页 20 页。", false, 1),
	}
	netlas := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://app.netlas.io", "", false, "https://app.netlas.io"),
		field("api_key", "API Key", "password", "", "请按 Netlas 官方 API 文档申请。", true, nil),
		field("api_path", "API Path", "text", "/api/responses/", "可按 Netlas 当前 API 文档/部署版本调整。", false, "/api/responses/"),
		field("size", "Page size", "number", "100", "最多 1000 条/页。", false, 100),
		field("pages", "Pages", "number", "1", "最多翻页 20 页。", false, 1),
	}
	zerozone := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://0.zone", "", false, "https://0.zone"),
		field("zone_key_id", "Zone Key ID", "password", "", "认证字段按 0.zone API 开通信息配置；具体路径可调整。", true, nil),
		field("api_path", "API Path", "text", "/api/v1/asset/search", "可按服务端文档调整接口路径。", false, "/api/v1/asset/search"),
		field("query", "Query", "textarea", "", "资产检索条件。", true, nil),
		field("size", "Page size", "number", "100", "最多 1000 条/页。", false, 100),
		field("pages", "Pages", "number", "1", "最多翻页 20 页。", false, 20),
	}
	cmdb := []assetSubscriptionPluginField{
		field("base_url", "API Base URL", "url", "https://cmdb.example", "任意 HTTP(S) JSON 列表接口。", true, nil),
		field("api_path", "API Path", "text", "/api/assets", "接口路径。", true, nil),
		field("method", "HTTP Method", "text", "GET", "GET 或 POST。", false, "GET"),
		field("token", "Token", "password", "", "可选认证凭据。", false, nil),
		field("authorization_prefix", "Authorization Prefix", "text", "Bearer", "可自定义 Authorization 前缀，留空时只发送 token。", false, "Bearer"),
		field("query", "Query", "textarea", "", "传给接口的 query 参数。", false, nil),
		field("data_path", "Data Path", "text", "data.items", "从 JSON 对象提取列表，点分路径。", false, "data.items"),
		field("field_map", "Field Map", "json", "{\"url\":\"url\"}", "统一资产字段到 CMDB 原字段的映射。", false, map[string]any{"url": "url", "ip": "ip", "domain": "domain", "name": "name"}),
		field("headers", "Headers", "json", "{}", "可选额外 HTTP headers。", false, map[string]any{}),
	}
	custom := []assetSubscriptionPluginField{
		field("source", "JavaScript source", "textarea", "export function collect() { return []; }", "ES module，需导出 collect()；可使用 host.config/http/log/base64。", true, nil),
	}
	plugin := func(key, name, description string, fields []assetSubscriptionPluginField, defaults map[string]any) assetSubscriptionPlugin {
		return assetSubscriptionPlugin{Key: key, Name: name, Description: description, Builtin: true, ConfigFields: fields, DefaultConfig: defaults}
	}
	_ = common // Keep field-building helper local without exposing key identifiers.
	return []assetSubscriptionPlugin{
		plugin("fofa", "FOFA", "FOFA 网络空间测绘查询；基于官方 API 接口契约适配。", fofa, map[string]any{"base_url": "https://fofa.info", "size": 100, "pages": 1, "fields": "host,ip,port,title,domain"}),
		plugin("hunter", "Hunter", "Hunter 资产检索适配；字段与账号权限以服务官方文档为准。", hunter, map[string]any{"base_url": "https://hunter.qianxin.com", "size": 100, "pages": 1}),
		plugin("quake", "Quake", "360 Quake 检索适配；字段与账号权限以服务官方文档为准。", quake, map[string]any{"base_url": "https://quake.360.net", "size": 100, "pages": 1}),
		plugin("zoomeye", "ZoomEye", "ZoomEye host 搜索适配；字段与账号权限以服务官方文档为准。", zoomeye, map[string]any{"base_url": "https://api.zoomeye.org", "size": 100, "pages": 1}),
		plugin("shodan", "Shodan", "Shodan host search API 适配。", shodan, map[string]any{"base_url": "https://api.shodan.io", "pages": 1}),
		plugin("censys", "Censys", "Censys Hosts Search v2 适配。", censys, map[string]any{"base_url": "https://search.censys.io", "size": 100, "pages": 1}),
		plugin("netlas", "Netlas", "Netlas API v1 hosts/responses search 适配。", netlas, map[string]any{"base_url": "https://app.netlas.io", "api_path": "/api/responses/", "size": 100, "pages": 1}),
		plugin("zerozone", "0.zone", "0.zone 接口适配；具体路径和认证方式需以账户开通文档核对。", zerozone, map[string]any{"base_url": "https://0.zone", "api_path": "/api/v1/asset/search", "size": 100, "pages": 1}),
		plugin("cmdb", "CMDB", "通用 JSON 列表接口，可配置 data_path 与字段映射。", cmdb, map[string]any{"method": "GET", "data_path": "data.items", "field_map": map[string]any{"url": "url", "ip": "ip", "domain": "domain", "name": "name"}, "headers": map[string]any{}}),
		plugin("custom", "Custom", "自定义 moejs ES module，必须导出 collect()。", custom, map[string]any{"source": "export function collect() { return []; }"}),
	}
}

func subscriptionPluginSource(plugin string, config map[string]any) (string, error) {
	key := strings.ToLower(strings.TrimSpace(plugin))
	if key == "" {
		return "", errors.New("插件名称不能为空")
	}
	if key == "custom" {
		if src, ok := config["source"].(string); ok && strings.TrimSpace(src) != "" {
			if len(src) > subscriptionMaxSource {
				return "", fmt.Errorf("自定义插件源码超过 %d 字节限制", subscriptionMaxSource)
			}
			return src, nil
		}
	}
	valid := false
	for _, p := range assetSubscriptionPlugins() {
		if p.Key == key {
			valid = true
			break
		}
	}
	if !valid {
		return "", fmt.Errorf("未知资产订阅插件 %q", key)
	}
	source, err := subscriptionPluginFS.ReadFile("subscription_plugins/" + key + ".js")
	if err != nil {
		return "", fmt.Errorf("读取资产订阅插件 %q 失败", key)
	}
	if len(source) > subscriptionMaxSource {
		return "", fmt.Errorf("插件源码超过 %d 字节限制", subscriptionMaxSource)
	}
	return string(source), nil
}

type subscriptionHTTPResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type subscriptionRuntimeHost struct {
	ctx       context.Context
	config    map[string]any
	logs      []string
	secrets   []string
	logMu     sync.Mutex
	logCapped bool
}

func collectSubscriptionAssets(ctx context.Context, plugin string, config map[string]any) ([]subscriptionAsset, []string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, subscriptionMaxRunTime)
	defer cancel()
	if err := runCtx.Err(); err != nil {
		return nil, nil, err
	}
	source, err := subscriptionPluginSource(plugin, config)
	if err != nil {
		return nil, nil, err
	}
	module, err := moejs.CompileWith("subscription:"+strings.TrimSpace(plugin), source, moejs.CompileOptions{Context: runCtx})
	if err != nil {
		return nil, nil, redactSubscriptionError(err, config)
	}
	hook, err := module.Hook("collect")
	if err != nil {
		return nil, nil, fmt.Errorf("订阅插件必须导出 collect()：%s", redactSubscriptionText(err.Error(), config))
	}
	host := &subscriptionRuntimeHost{ctx: runCtx, config: config, secrets: subscriptionSecretValues(config)}
	rt := moejs.NewRuntime(moejs.Options{MemoryLimit: subscriptionRuntimeMemory, DisableDynamicCode: true, MaxDynamicSource: subscriptionMaxSource})
	interrupted := make(chan struct{})
	stopInterrupt := context.AfterFunc(runCtx, func() {
		rt.Interrupt(context.Cause(runCtx))
		close(interrupted)
	})
	defer func() {
		if !stopInterrupt() {
			<-interrupted
		}
		rt.ClearInterrupt()
	}()
	if err := rt.SetGlobal("host", map[string]any{
		"config": moejs.NativeFunc(host.configFunc),
		"http":   moejs.NativeFunc(host.httpFunc),
		"log":    moejs.NativeFunc(host.logFunc),
		"base64": moejs.NativeFunc(host.base64Func),
	}); err != nil {
		return nil, host.snapshotLogs(), redactSubscriptionError(err, config)
	}
	if err := rt.Load(module); err != nil {
		return nil, host.snapshotLogs(), redactSubscriptionError(err, config)
	}
	value, err := rt.Call(hook)
	if err != nil {
		return nil, host.snapshotLogs(), redactSubscriptionError(err, config)
	}
	result, err := rt.ToGo(value)
	if err != nil {
		return nil, host.snapshotLogs(), redactSubscriptionError(err, config)
	}
	var assetsValue any
	switch v := result.(type) {
	case []any:
		assetsValue = v
	case map[string]any:
		assetsValue, _ = v["assets"]
	default:
		return nil, host.snapshotLogs(), errors.New("插件 collect() 必须返回资产数组或 {assets: [...]}")
	}
	items, ok := assetsValue.([]any)
	if !ok {
		return nil, host.snapshotLogs(), errors.New("插件 collect() 返回值中的 assets 必须是数组")
	}
	if len(items) > subscriptionMaxAssets {
		items = items[:subscriptionMaxAssets]
		host.addLog("结果超过 5000 条，已截断")
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, host.snapshotLogs(), errors.New("插件资产结果不是有效 JSON")
	}
	var assets []subscriptionAsset
	if err := json.Unmarshal(encoded, &assets); err != nil {
		return nil, host.snapshotLogs(), fmt.Errorf("解析插件资产失败：%s", redactSubscriptionText(err.Error(), config))
	}
	return assets, host.snapshotLogs(), nil
}

func (h *subscriptionRuntimeHost) configFunc(r *moejs.Realm, _ moejs.Value, _ []moejs.Value) (moejs.Value, error) {
	return r.FromGo(h.config)
}

func (h *subscriptionRuntimeHost) logFunc(r *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		text, err := r.ToString(arg)
		if err != nil {
			parts = append(parts, "[不可打印内容]")
			continue
		}
		parts = append(parts, text.GoString())
	}
	h.addLog(strings.Join(parts, " "))
	return moejs.Undefined(), nil
}

func (h *subscriptionRuntimeHost) base64Func(r *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
	text, err := r.ToString(moejs.Arg(args, 0))
	if err != nil {
		return moejs.Undefined(), errors.New("base64 参数必须是字符串")
	}
	return moejs.String(base64.StdEncoding.EncodeToString([]byte(text.GoString()))), nil
}

func (h *subscriptionRuntimeHost) httpFunc(r *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
	v, err := r.ToGoStrict(moejs.Arg(args, 0))
	if err != nil {
		return moejs.Undefined(), errors.New("http 参数必须是请求对象")
	}
	reqSpec, ok := v.(map[string]any)
	if !ok {
		return moejs.Undefined(), errors.New("http 参数必须是请求对象")
	}
	response, err := h.doHTTP(reqSpec)
	if err != nil {
		return moejs.Undefined(), err
	}
	return r.FromGo(map[string]any{"status": response.Status, "headers": response.Headers, "body": response.Body})
}

func (h *subscriptionRuntimeHost) doHTTP(spec map[string]any) (subscriptionHTTPResponse, error) {
	var zero subscriptionHTTPResponse
	rawURL, _ := spec["url"].(string)
	target, err := validateSubscriptionHTTPURL(strings.TrimSpace(rawURL))
	if err != nil {
		return zero, errors.New("http 只允许有效的 http/https URL")
	}
	method, _ := spec["method"].(string)
	if method == "" {
		method = http.MethodGet
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if !validHTTPMethod(method) {
		return zero, errors.New("http method 无效")
	}
	requestTimeout := subscriptionDefaultHTTPTime
	if ms, ok := numericInt64(spec["timeout_ms"]); ok && ms > 0 {
		requested := time.Duration(ms) * time.Millisecond
		if requested < requestTimeout {
			requestTimeout = requested
		}
	}
	requestCtx, cancel := context.WithTimeout(h.ctx, requestTimeout)
	defer cancel()
	body, contentType, err := subscriptionRequestBody(spec["body"])
	if err != nil {
		return zero, errors.New("http body 无法序列化")
	}
	req, err := http.NewRequestWithContext(requestCtx, method, target.String(), body)
	if err != nil {
		return zero, errors.New("http 请求创建失败")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if headers, ok := spec["headers"].(map[string]any); ok {
		for key, value := range headers {
			text, ok := value.(string)
			if !ok || strings.ContainsAny(key, "\r\n") || strings.ContainsAny(text, "\r\n") {
				continue
			}
			req.Header.Set(key, text)
		}
	}
	proxyURL, err := h.configProxyURL()
	if err != nil {
		return zero, errors.New("订阅代理配置无效")
	}
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: requestTimeout}
	if proxyURL != nil {
		transport.Proxy = http.ProxyURL(proxyURL)
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: requestTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if _, err := validateSubscriptionHTTPURL(req.URL.String()); err != nil {
			return errors.New("redirect URL scheme rejected")
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		if h.ctx.Err() != nil {
			return zero, context.Cause(h.ctx)
		}
		return zero, errors.New("http 请求失败")
	}
	defer resp.Body.Close()
	limited := io.LimitReader(resp.Body, subscriptionMaxHTTPBody+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return zero, errors.New("读取 HTTP 响应失败")
	}
	if len(data) > subscriptionMaxHTTPBody {
		return zero, errors.New("HTTP 响应超过 8 MiB 限制")
	}
	responseHeaders := make(map[string]string, len(resp.Header))
	for key, values := range resp.Header {
		if len(values) > 0 {
			responseHeaders[http.CanonicalHeaderKey(key)] = strings.Join(values, ", ")
		}
	}
	return subscriptionHTTPResponse{Status: resp.StatusCode, Headers: responseHeaders, Body: string(data)}, nil
}

func (h *subscriptionRuntimeHost) configProxyURL() (*url.URL, error) {
	proxyValue, ok := h.config["proxy"].(string)
	if !ok || strings.TrimSpace(proxyValue) == "" {
		return nil, nil
	}
	u, err := url.Parse(strings.TrimSpace(proxyValue))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("invalid proxy")
	}
	if u.Port() != "" {
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return nil, errors.New("invalid proxy port")
		}
	}
	return u, nil
}

func subscriptionRequestBody(value any) (io.Reader, string, error) {
	if value == nil {
		return nil, "", nil
	}
	if text, ok := value.(string); ok {
		return strings.NewReader(text), "", nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, "", err
	}
	return strings.NewReader(string(data)), "application/json", nil
}

func validHTTPMethod(method string) bool {
	if method == "" {
		return false
	}
	for _, r := range method {
		if r <= 0x20 || r >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}\\t", r) {
			return false
		}
	}
	return true
}

func numericInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		if n >= -9.22e18 && n <= 9.22e18 && float64(int64(n)) == n {
			return int64(n), true
		}
	case json.Number:
		parsed, err := n.Int64()
		return parsed, err == nil
	}
	return 0, false
}

func validateSubscriptionHTTPURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("empty URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u == nil || (strings.ToLower(u.Scheme) != "http" && strings.ToLower(u.Scheme) != "https") || u.User != nil {
		return nil, errors.New("invalid URL")
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, "\x00\r\n\t ") {
		return nil, errors.New("invalid URL host")
	}
	if portText := u.Port(); portText != "" {
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return nil, errors.New("invalid URL port")
		}
	}
	if net.ParseIP(host) == nil && !validSubscriptionHostname(host) {
		return nil, errors.New("invalid URL host")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	return u, nil
}

func validSubscriptionHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func subscriptionSecretValues(config map[string]any) []string {
	var values []string
	var walk func(string, any)
	walk = func(key string, value any) {
		switch v := value.(type) {
		case map[string]any:
			for k, child := range v {
				walk(k, child)
			}
		case []any:
			for _, child := range v {
				walk(key, child)
			}
		case string:
			if isSubscriptionSecretFieldRuntime(key) && v != "" {
				values = append(values, v)
			}
			if strings.EqualFold(key, "proxy") {
				if u, err := url.Parse(v); err == nil && u.User != nil {
					if username := u.User.Username(); username != "" {
						values = append(values, username)
					}
					if password, ok := u.User.Password(); ok && password != "" {
						values = append(values, password)
					}
				}
			}
		}
	}
	for key, value := range config {
		walk(key, value)
	}
	return values
}

func isSubscriptionSecretFieldRuntime(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	return strings.Contains(k, "api_key") || strings.Contains(k, "apikey") || strings.Contains(k, "token") || strings.Contains(k, "password") || strings.Contains(k, "secret") || strings.HasSuffix(k, "_key") || strings.HasSuffix(k, "key") || strings.HasSuffix(k, "key_id")
}

func redactSubscriptionText(text string, config map[string]any) string {
	for _, secret := range subscriptionSecretValues(config) {
		text = strings.ReplaceAll(text, secret, "[REDACTED]")
	}
	// Avoid accidentally logging credentials encoded in an authenticated proxy URL.
	if strings.Contains(text, "@") {
		for _, raw := range []string{stringConfigValue(config, "proxy")} {
			if raw == "" {
				continue
			}
			if proxy, err := url.Parse(raw); err == nil && proxy.User != nil {
				clean := *proxy
				clean.User = url.User("[REDACTED]")
				text = strings.ReplaceAll(text, raw, clean.String())
			}
		}
	}
	return text
}

func redactSubscriptionError(err error, config map[string]any) error {
	if err == nil {
		return nil
	}
	return errors.New(redactSubscriptionText(err.Error(), config))
}

func stringConfigValue(config map[string]any, key string) string {
	v, _ := config[key].(string)
	return v
}

func (h *subscriptionRuntimeHost) addLog(line string) {
	line = redactSubscriptionText(line, h.config)
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	runes := []rune(line)
	if len(runes) > subscriptionMaxLogLineRunes {
		line = string(runes[:subscriptionMaxLogLineRunes]) + "…"
	}
	h.logMu.Lock()
	defer h.logMu.Unlock()
	if len(h.logs) >= subscriptionMaxLogLines {
		if !h.logCapped {
			h.logs[subscriptionMaxLogLines-1] = "日志超过 200 行，后续内容已截断"
			h.logCapped = true
		}
		return
	}
	h.logs = append(h.logs, line)
}

func (h *subscriptionRuntimeHost) snapshotLogs() []string {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	return append([]string(nil), h.logs...)
}
