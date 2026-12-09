package server

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// 扫描器参数的可视化配置。
//
// 为什么要有这一层：xscan 的参数在 config.yaml 里，改一次要登服务器改文件再重启扫描；
// 而"扫得深不深、快不快"恰恰是最需要按目标现调的——靶场想深挖，生产站怕封禁。
//
// 三条设计原则：
//  1. **白名单**：只暴露想清楚了的参数（不是把 yaml 整个摊给用户）。
//  2. **带边界**：并发/深度都有上下限，防止手滑设成 10000 把出口打满、
//     或者设成 0 让扫描变成空转。
//  3. **只覆盖、不重写**：用户改的值单独存 settings，config.yaml 保持原样；
//     这样"恢复默认"就是删掉覆盖，不会把仓库里的基线配置搞脏。

const xscanConfigKey = "xscan_config_overrides"

// xscanConfigField 描述一个可调参数。
type xscanConfigField struct {
	Key     string  `json:"key"`     // 前端/存储用的键，也是 yaml 里的定位点
	Label   string  `json:"label"`   // 看板上的中文名
	Help    string  `json:"help"`    // 一句话说明"调大调小会怎样"
	Type    string  `json:"type"`    // int | bool | enum
	Default any     `json:"default"` // 基线默认值（= config.yaml 里的值）
	Min     float64 `json:"min,omitempty"`
	Max     float64 `json:"max,omitempty"`
	// Enum 的候选值（仅 type=enum）
	Options []string `json:"options,omitempty"`
	// Group 用于前端分组，避免十几项平铺看着晕
	Group string `json:"group"`
	// Danger 提示"调这个有明显代价"
	Danger string `json:"danger,omitempty"`
	// Wrapper=true 表示这是包装器(xss_scan.py)的命令行参数，不写进 xscan 的 config.yaml。
	// 混为一谈会把 --chunk 塞进 yaml 里（那里面没有这个键，改了也没用）。
	Wrapper bool `json:"wrapper,omitempty"`
}

// xscanConfigFields 是白名单。每一项都必须在 config.yaml 里真实存在——
// 拼错键名不会报错、只会静默无效，那种"改了没反应"最难排查。
var xscanConfigFields = []xscanConfigField{
	{
		Key: "chunk", Label: "每批站点数", Group: "速度", Wrapper: true,
		Help:   "一次交给扫描器多少个站点。设为 1 时每扫完一个站点就回写进度与候选，看板能实时推进。",
		Danger: "调大能减少进程启动开销，但进度会一次跳 N 个站点；真实站点上单个可能就要几分钟。",
		Type:   "int", Default: 1, Min: 1, Max: 50,
	},
	{
		Key: "site_timeout", Label: "单站点上限(秒)", Group: "速度", Wrapper: true,
		Help:   "单个站点最多扫多久，超时只中止该站点并记为「不可达·可重试」，超时前已产出的命中照样入库。",
		Danger: "设太大会被个别爬不完的站点堵住整个队列（实测有站点跑 42 分钟仍未结束）；设太小会漏掉深层路径。",
		Type:   "int", Default: 3600, Min: 30, Max: 21600,
	},
	{
		Key: "spider.concurrency", Label: "爬虫并发", Group: "速度",
		Help: "同时爬多少个页面。调大扫得快，但更容易触发目标侧限流/封禁。",
		Type: "int", Default: 50, Min: 1, Max: 200,
	},
	{
		Key: "spider.limit", Label: "爬虫限速(每秒请求数)", Group: "速度",
		Help: "整体请求速率。被 WAF 拦的时候调小；内网靶场可以调大。",
		Type: "int", Default: 15, Min: 1, Max: 200,
	},
	{
		Key: "spider.max_depth", Label: "最大爬取深度", Group: "覆盖",
		Help: "从入口往下爬几层。调大能发现更深的路径，但耗时成倍增长。",
		Type: "int", Default: 8, Min: 1, Max: 20,
	},
	{
		Key: "spider.max_page_visit_per_site", Label: "单站点页面上限", Group: "覆盖",
		Help: "同一个站点最多爬多少个页面。大站调小可控制时长，小站可调大挖全。",
		Type: "int", Default: 300, Min: 10, Max: 5000,
	},
	{
		Key:    "spider.similarity_page_dom.use",
		Label:  "相似页面去重",
		Group:  "覆盖",
		Help:   "把 DOM 结构相似的页面当成重复、不再爬。开启省时间，但同一套模板渲染出的不同漏洞页会只扫第一个。",
		Danger: "关闭后覆盖更全，但单个目标可能跑几十分钟仍不结束。",
		Type:   "bool", Default: true,
	},
	{
		Key: "scan.concurrency", Label: "扫描并发", Group: "速度",
		Help: "同时向多少个注入点发包。调大快，但目标容易返回 429/封 IP。",
		Type: "int", Default: 60, Min: 1, Max: 200,
	},
	{
		Key: "scan.limit", Label: "扫描限速(每秒请求数)", Group: "速度",
		Help: "注入测试的请求速率。被拦时优先调小这一项。",
		Type: "int", Default: 15, Min: 1, Max: 200,
	},
	{
		Key: "scan.timeout", Label: "单请求超时(秒)", Group: "稳定性",
		Help: "单个 HTTP 请求最多等多久。目标很慢时调大，避免大量请求被判失败。",
		Type: "int", Default: 20, Min: 3, Max: 120,
	},
	{
		Key: "spider.timeout", Label: "爬虫请求超时(秒)", Group: "稳定性",
		Help: "爬虫抓单个页面的超时。目标响应慢时调大。",
		Type: "int", Default: 15, Min: 3, Max: 120,
	},
	{
		Key: "scan.found_hidden_parameter", Label: "探测隐藏参数", Group: "覆盖",
		Help: "自动发现页面里没显式出现、但后端可能处理的参数。关掉可减少无效请求。",
		Type: "bool", Default: true,
	},
	{
		Key: "scan.found_hidden_parameter_from_js", Label: "从 JS 里找隐藏参数", Group: "覆盖",
		Help: "解析前端 JS 推断参数名。更全但更慢。",
		Type: "bool", Default: true,
	},
	{
		Key: "gau.enable", Label: "启用 gau 采集", Group: "覆盖",
		Help: "用 gau 从公开数据源额外收集该域名的历史 URL，能发现爬虫爬不到的旧接口。",
		Type: "bool", Default: false,
	},
	{
		Key: "spider.only_root_scope", Label: "只爬根域名", Group: "覆盖",
		Help: "限制在根域名内，不跟进子域。想控量时开启。",
		Type: "bool", Default: false,
	},
	{
		Key:   "spider.crawler_priority",
		Label: "爬取优先级",
		Group: "覆盖",
		Help:  "depth-first 先挖深（容易快速打到深层漏洞页），breadth-first 先铺广。",
		Type:  "enum", Default: "depth-first", Options: []string{"depth-first", "breadth-first"},
	},
	{
		Key: "scan.parameter_group_size", Label: "参数分组大小", Group: "覆盖率",
		Help: "一次请求里合并测试多少个参数。调大省请求数，但更容易超出服务器 URL 长度限制。",
		Type: "int", Default: 40, Min: 1, Max: 200,
	},
}

func xscanConfigFieldByKey(key string) (xscanConfigField, bool) {
	for _, f := range xscanConfigFields {
		if f.Key == key {
			return f, true
		}
	}
	return xscanConfigField{}, false
}

// xscanOverrides 是用户覆盖值（key → value），只存与默认值不同的项。
type xscanOverrides map[string]any

// loadXScanOverrides 读设置里的覆盖值。
func (s *Server) loadXScanOverrides() xscanOverrides {
	out := xscanOverrides{}
	v, ok, err := s.m.pg.GetSetting(xscanConfigKey)
	if err != nil || !ok || strings.TrimSpace(v) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(v), &out)
	// 过滤掉已从白名单移除的键，避免陈旧配置继续生效却看不见。
	for k := range out {
		if _, ok := xscanConfigFieldByKey(k); !ok {
			delete(out, k)
		}
	}
	return out
}

// saveXScanOverrides 写回设置。空 map 直接清空（= 全部恢复默认）。
func (s *Server) saveXScanOverrides(ov xscanOverrides) error {
	if len(ov) == 0 {
		return s.m.pg.SetSetting(xscanConfigKey, "")
	}
	b, err := json.Marshal(ov)
	if err != nil {
		return err
	}
	return s.m.pg.SetSetting(xscanConfigKey, string(b))
}

// validateOverride 校验单个覆盖值是否在白名单与边界内。
//
// 这里的严格不是官僚：并发 10000 会把出口打满并导致所有目标被你封 IP，
// 而那种后果在扫描日志里看不出来（只会表现为"扫不到东西"）。
func validateOverride(f xscanConfigField, raw any) (any, error) {
	switch f.Type {
	case "int":
		var n float64
		switch v := raw.(type) {
		case float64:
			n = v
		case int:
			n = float64(v)
		case string:
			p, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return nil, fmt.Errorf("%s 需要整数", f.Label)
			}
			n = float64(p)
		default:
			return nil, fmt.Errorf("%s 需要整数", f.Label)
		}
		if math.Trunc(n) != n {
			return nil, fmt.Errorf("%s 需要整数", f.Label)
		}
		if n < f.Min || n > f.Max {
			return nil, fmt.Errorf("%s 必须在 %g ~ %g 之间", f.Label, f.Min, f.Max)
		}
		return int(n), nil
	case "bool":
		switch v := raw.(type) {
		case bool:
			return v, nil
		case string:
			return strings.EqualFold(strings.TrimSpace(v), "true"), nil
		}
		return nil, fmt.Errorf("%s 需要布尔值", f.Label)
	case "enum":
		str, _ := raw.(string)
		str = strings.TrimSpace(str)
		for _, o := range f.Options {
			if str == o {
				return str, nil
			}
		}
		return nil, fmt.Errorf("%s 只能是 %s", f.Label, strings.Join(f.Options, "/"))
	}
	return nil, fmt.Errorf("未知参数类型 %q", f.Type)
}

// XScanConfigPayload 是生效中的配置快照：字段定义 + 当前值 + 哪些被改过。
type XScanConfigPayload struct {
	Fields    []xscanConfigField `json:"fields"`
	Effective map[string]any     `json:"effective"` // 当前生效值（默认 + 覆盖）
	Overrides map[string]any     `json:"overrides"` // 仅被覆盖的项
}

func (s *Server) xscanConfigPayload() XScanConfigPayload {
	ov := s.loadXScanOverrides()
	eff := make(map[string]any, len(xscanConfigFields))
	for _, f := range xscanConfigFields {
		if v, ok := ov[f.Key]; ok {
			eff[f.Key] = v
		} else {
			eff[f.Key] = f.Default
		}
	}
	return XScanConfigPayload{Fields: xscanConfigFields, Effective: eff, Overrides: ov}
}

// ---------- HTTP ----------

// xscanConfigGet 返回可调项、当前生效值与覆盖值。
func (s *Server) xscanConfigGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.xscanConfigPayload())
}

// xscanConfigSet 保存覆盖值。
//
// 请求体两种形式：
//
//	{"overrides": {"spider.concurrency": 80}}   整份替换（前端保存时用）
//	{"reset": true}                              全部恢复默认
func (s *Server) xscanConfigSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Overrides map[string]any `json:"overrides"`
		Reset     bool           `json:"reset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if req.Reset {
		if err := s.saveXScanOverrides(nil); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, s.xscanConfigPayload())
		return
	}
	clean := xscanOverrides{}
	// 排序后校验：报错信息稳定，测试与用户复现都方便。
	keys := make([]string, 0, len(req.Overrides))
	for k := range req.Overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f, ok := xscanConfigFieldByKey(k)
		if !ok {
			writeErr(w, 400, fmt.Sprintf("不支持的参数 %q（只能从看板提供的选项里选）", k))
			return
		}
		v, err := validateOverride(f, req.Overrides[k])
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		clean[k] = v
	}
	if err := s.saveXScanOverrides(clean); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, s.xscanConfigPayload())
}

// overridesForScan 返回本次扫描要注入的覆盖值（供包装器改 yaml）。
// 只返回 yaml 类的键：wrapper 参数（如 chunk）走命令行，不能塞进 config.yaml。
func (m *XScanManager) overridesForScan() xscanOverrides {
	all := m.srv.loadXScanOverrides()
	out := xscanOverrides{}
	for k, v := range all {
		if f, ok := xscanConfigFieldByKey(k); ok && f.Wrapper {
			continue
		}
		out[k] = v
	}
	return out
}

// wrapperInt 读一个 wrapper 类整数参数（带默认值与边界校验）。
func (m *XScanManager) wrapperInt(key string, def int) int {
	f, ok := xscanConfigFieldByKey(key)
	if !ok {
		return def
	}
	if v, exists := m.srv.loadXScanOverrides()[key]; exists {
		if n, err := validateOverride(f, v); err == nil {
			return n.(int)
		}
	}
	if d, ok := f.Default.(int); ok {
		return d
	}
	return def
}

// wrapperChunk 返回"每批站点数"：默认用字段定义里的 Default（1）。
func (m *XScanManager) wrapperChunk() int {
	ov := m.srv.loadXScanOverrides()
	f, ok := xscanConfigFieldByKey("chunk")
	if !ok {
		return 1
	}
	if v, exists := ov["chunk"]; exists {
		if n, err := validateOverride(f, v); err == nil {
			return n.(int)
		}
	}
	return f.Default.(int)
}
