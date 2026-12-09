package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"

	"antifox/db"
	actool "antifox/engine/tool"
	"antifox/knowledge"
)

// =====================================================================
// Unified asset insertion tools
// =====================================================================

// SetAssetStore wires the asset store and company store onto this ToolSet
// so the insert_assets, add_company_scope, and list_assets tools are active.
func (t *ToolSet) SetAssetStore(as *db.AssetStore, cs *db.CompanyStore) {
	t.as = as
	t.cs = cs
	if t.kb == nil && as != nil { // server-level ToolSet (nil ExplorationStore): wire KB off the asset store's DB
		t.kb = knowledge.NewService(as.DB())
	}
}

// assetInputItem is one element of the insert_assets "assets" array.
type assetInputItem struct {
	Type string `json:"type"` // root_domain|ip|subdomain|app|service|endpoint

	// ---- root_domain / subdomain ----
	Domain      string   `json:"domain"`
	ICP         string   `json:"icp"`
	RecordType  string   `json:"record_type"`
	RecordValue []string `json:"record_value"`

	// ---- ip ----
	IP           string           `json:"ip"`
	BoundDomains []string         `json:"bound_domains"`
	OpenPorts    []db.PortService `json:"open_ports"`

	// ---- app ----
	AppName     string `json:"app_name"`
	BundleID    string `json:"bundle_id"`
	Category    string `json:"category"`
	Description string `json:"description"`
	AppICP      string `json:"app_icp"`
	CompanyID   *int64 `json:"company_id"` // explicit company link (app only; others auto-attribute via scope)

	// ---- service (http) ----
	URL           string           `json:"url"`
	Technologies  []string         `json:"technologies"`
	StatusCode    *int             `json:"status_code"`
	ContentLength *int64           `json:"content_length"`
	PageTitle     string           `json:"page_title"`
	FaviconMMH3   string           `json:"favicon_mmh3"`
	Auth          []map[string]any `json:"auth"`
	ServiceName   string           `json:"service_name"`
	ServiceIP     string           `json:"service_ip"` // optional enrichment IP

	// ---- service (other) ----
	Port  int    `json:"port"`
	Proto string `json:"proto"`

	// ---- endpoint ----
	Method string           `json:"method"`
	Params []map[string]any `json:"params"`

	// ---- 优先级（可选，方案 A）----
	// 采集/渗透阶段若已能判断价值，直接带上，省掉一次回填；
	// 留空则后续用 backfill_priority 工具按站点丰富度批量打分。
	Priority      string `json:"priority"`       // P0|P1|P2|P3|P4
	PriorityScore *int   `json:"priority_score"` // 原始分 0-100（可选）
}

// insertAssets is the unified insert_assets agent tool.
func (t *ToolSet) insertAssets() actool.CoreTool {
	return writeTool(
		"insert_assets",
		"发现新资产时立即批量插入资产到资产库。支持一次提交多种资产类型：root_domain/ip/subdomain/app/service/endpoint。\n"+
			"每条资产的字段说明：\n"+
			"• root_domain：domain(根域名, 必填)、icp(备案, 可选)\n"+
			"• ip：ip(IP地址, 必填)、bound_domains([域名])、open_ports([{port,service}])\n"+
			"• subdomain：domain(子域名, 必填)、record_type(A/AAAA/CNAME等)、record_value(记录值)、icp(可选)\n"+
			"• app：app_name(应用名, 必填)、bundle_id(bundle id, 可选)、category、description、app_icp、company_id(归属企业 id, 可选)\n"+
			"• service(http)：url(必填)、technologies([指纹])、status_code、content_length、page_title、favicon_mmh3、auth([{type,username,password,...}])、service_ip\n"+
			"• service(other)：service_name(必填)、ip或domain(至少一个)、port(必填)、auth([...])\n"+
			"• endpoint：url(必填)、method(必填)、params([{location,name,value,type}])、service_ip\n"+
			"auth/technologies/params 都是【追加合并】(append)，不会覆盖原有值。\n"+
			"返回：{results:[{index,id,type}], errors:[{index,error}]}",
		obj(map[string]any{
			"task_id": intp("任务 id（可选，用于关联 task_ids）"),
			"assets": map[string]any{
				"type":        "array",
				"description": "资产数组，每个元素对应一条资产记录",
				"items": obj(map[string]any{
					"type": map[string]any{
						"type":        "string",
						"enum":        []string{"root_domain", "ip", "subdomain", "app", "service", "endpoint"},
						"description": "资产类型",
					},
					// root_domain / subdomain
					"domain":      str("根域名或子域名（root_domain/subdomain 必填）"),
					"icp":         str("ICP 备案号（可选）"),
					"record_type": str("DNS 解析类型：A/AAAA/CNAME/MX 等（subdomain 可选）"),
					"record_value": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "DNS 解析值列表（subdomain 可选，如 [\"1.2.3.4\",\"2.3.4.5\"]）",
					},
					// ip
					"ip": str("IP 地址（ip 类型必填；service/endpoint 类型可填，用于关联 IP）"),
					"bound_domains": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "该 IP 绑定的域名列表（ip 类型可选）",
					},
					"open_ports": map[string]any{
						"type":        "array",
						"description": "开放端口列表（ip 类型可选）",
						"items": obj(map[string]any{
							"port":    intp("端口号"),
							"service": str("服务名称，如 http/ssh/mysql 等（可选）"),
						}, "port"),
					},
					// app
					"app_name":    str("应用名称（app 类型必填）"),
					"bundle_id":   str("Bundle ID（app 类型可选）"),
					"category":    str("应用分类（可选）"),
					"description": str("应用描述（可选）"),
					"app_icp":     str("应用 ICP 备案（可选）"),
					"company_id":  intp("归属企业 id（app 类型可选；app 无法靠 scope 自动归因，需显式指定。id 由 add_company_scope 返回）"),
					// service (http)
					"url":         str("完整 URL，含协议和端口（HTTP 服务必填；service_type 自动设为 http）"),
					"status_code": intp("HTTP 响应状态码，如 200/301/403/404（可选）"),
					"content_length": map[string]any{
						"type":        "integer",
						"description": "HTTP 响应体字节数（可选）",
					},
					"page_title":   str("页面 <title> 内容（可选）"),
					"favicon_mmh3": str("favicon MMH3 哈希（可选）"),
					"technologies": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "指纹/技术栈列表，如 [\"Nginx\",\"Vue\",\"Bootstrap\"]（可选）",
					},
					"auth": map[string]any{
						"type":        "array",
						"description": "发现的认证信息列表，每条含 type/username/password 等字段（可选，追加不覆盖）",
						"items":       map[string]any{"type": "object"},
					},
					// service (other，非 HTTP)
					"service_name": str("服务名称，如 ssh/mysql/redis（service 非 HTTP 时必填）"),
					"port":         intp("端口号（service 非 HTTP 时必填）"),
					// endpoint
					"method":         str("HTTP 方法：GET/POST/PUT/PATCH/DELETE 等（endpoint 必填）"),
					"priority":       str("优先级（可选）：P0=最可能出洞(测试环境/管理后台) P1=业务系统/需认证面 P2=普通业务面 P3=能访问但不值得花精力 P4=需绕过才能打(403/404/410/5xx/空白页)。注意 P4 不是废资产：这类面常规测试进不去，绕过后常常直通业务数据，池内越靠前越优先试。已能判断价值就顺手带上，省掉一次回填。"),
					"priority_score": intp("优先级原始分 0-100（可选，配合 priority 记录打分依据）"),
					"params": map[string]any{
						"type":        "array",
						"description": "请求参数列表，每条含 location(query/body/header/path)/name/value/type（可选，追加不覆盖）",
						"items":       map[string]any{"type": "object"},
					},
				}, "type"),
			},
		}, "assets"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("insert_assets 未启用: AssetStore 未初始化"), nil
			}
			var a struct {
				Assets []assetInputItem `json:"assets"`
				TaskID int64            `json:"task_id"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf("invalid input: " + err.Error()), nil
			}
			// use ToolSet.taskID as fallback
			taskID := a.TaskID
			if taskID == 0 {
				taskID = t.taskID
			}

			type result struct {
				Index int    `json:"index"`
				ID    int64  `json:"id"`
				Type  string `json:"type"`
			}
			type errEntry struct {
				Index int    `json:"index"`
				Error string `json:"error"`
			}

			var results []result
			var errs []errEntry
			var filtered []map[string]any

			for i, item := range a.Assets {
				typ := strings.TrimSpace(item.Type)
				var id int64
				var err error

				// 类型与字段内容必须自洽：IP 只能进 ip，域名只能进 root_domain/subdomain。
				// 之前模型常把扫描到的 IP 当 root_domain 提交，污染资产库（腾讯那轮 1548 个
				// 根域里混进 206 条 IP/异常域），这里直接拒掉并告诉它该怎么写。
				if msg := assetTypeFieldMismatch(typ, item); msg != "" {
					errs = append(errs, errEntry{Index: i, Error: msg})
					continue
				}

				switch typ {
				case "root_domain":
					id, err = t.as.UpsertRootDomain(db.UpsertRootDomainReq{
						Domain: item.Domain,
						ICP:    item.ICP,
						TaskID: taskID,
					})

				case "ip":
					id, err = t.as.UpsertIP(db.UpsertIPReq{
						IP:           item.IP,
						BoundDomains: item.BoundDomains,
						OpenPorts:    item.OpenPorts,
						TaskID:       taskID,
					})

				case "subdomain":
					id, err = t.as.UpsertSubdomain(db.UpsertSubdomainReq{
						Domain:      item.Domain,
						RecordType:  item.RecordType,
						RecordValue: item.RecordValue,
						ICP:         item.ICP,
						TaskID:      taskID,
					})

				case "app":
					id, err = t.as.UpsertApp(db.UpsertAppReq{
						Name:        item.AppName,
						BundleID:    item.BundleID,
						Category:    item.Category,
						Description: item.Description,
						ICP:         item.AppICP,
						CompanyID:   item.CompanyID,
						TaskID:      taskID,
					})

				case "service":
					// distinguish HTTP vs other by presence of url
					if item.URL != "" {
						// agent may send "ip" or "service_ip" for the enrichment IP; accept both
						svcIP := item.ServiceIP
						if svcIP == "" {
							svcIP = item.IP
						}
						id, err = t.as.UpsertHTTPService(db.UpsertHTTPServiceReq{
							URL:           item.URL,
							Technologies:  item.Technologies,
							StatusCode:    item.StatusCode,
							ContentLength: item.ContentLength,
							PageTitle:     item.PageTitle,
							FaviconMMH3:   item.FaviconMMH3,
							Auth:          item.Auth,
							IP:            svcIP,
							TaskID:        taskID,
						})
					} else {
						id, err = t.as.UpsertOtherService(db.UpsertOtherServiceReq{
							Domain:      item.Domain,
							IP:          item.IP,
							Port:        item.Port,
							ServiceName: item.ServiceName,
							Auth:        item.Auth,
							TaskID:      taskID,
						})
					}

				case "endpoint":
					id, err = t.as.UpsertEndpoint(db.UpsertEndpointReq{
						URL:    item.URL,
						Method: item.Method,
						Params: item.Params,
						IP:     item.ServiceIP,
						TaskID: taskID,
					})

				default:
					errs = append(errs, errEntry{Index: i, Error: "unknown type: " + typ})
					continue
				}

				if err != nil {
					// 质量闸门拒收（通配假主机/边缘空壳/占位域）：不是失败，是"这条不值得记录"。
					// 单独返回并提示不要重试，避免模型反复提交同一批垃圾。
					if db.IsAssetFiltered(err) {
						filtered = append(filtered, map[string]any{
							"index": i, "type": typ, "reason": err.Error(),
							"hint": "命中资产质量规则，已跳过且不会写入资产库/研究空间；请勿重复提交",
						})
						continue
					}
					errs = append(errs, errEntry{Index: i, Error: err.Error()})
					continue
				}
				results = append(results, result{Index: i, ID: id, Type: typ})
				t.writes.Assets++
				t.anchorOwner(id)
				// 可选优先级：采集/渗透阶段若已判断价值就顺手带上，省掉一次回填。
				// 校验后再写，避免脏值触发 DB 的 CHECK 约束把整批插入搞挂。
				if p := strings.ToUpper(strings.TrimSpace(item.Priority)); p != "" {
					if !validPriority(p) {
						errs = append(errs, errEntry{Index: i, Error: "priority 只能是 P0/P1/P2/P3/P4，已忽略：" + item.Priority})
					} else {
						score := 0
						if item.PriorityScore != nil {
							score = *item.PriorityScore
						}
						if e := t.as.SetAssetPriority(t.as.SpaceID(), id, p, score); e != nil {
							errs = append(errs, errEntry{Index: i, Error: "写优先级失败: " + e.Error()})
						}
					}
				}
			}

			out := map[string]any{
				"results": results,
				"errors":  errs,
			}
			if len(filtered) > 0 {
				out["filtered"] = filtered
			}
			return jsonResult(out)
		},
	)
}

// addCompanyScope writes to company_scope table and triggers asset attribution.
func (t *ToolSet) addCompanyScope() actool.CoreTool {
	return writeTool(
		"add_company_scope",
		"把根域名/IP/IP段(CIDR)加入某公司的【资产范围】——加入后系统自动认领所有命中的资产(现有+未来)。\n"+
			"公司名唯一：company 不存在则新建，已存在则复用(只把范围并进去)。\n"+
			"scope 一行一条，支持：根域名 / 单个 IP / CIDR 网段(如 1.2.3.0/24)。\n"+
			"务必给 reason 说明归属依据(whois/证书/ASN 等)。\n"+
			"护栏：拒绝裸 TLD 与过宽网段(IPv4<=/16、IPv6<=/32)，非法行会被跳过并在 errors 返回。",
		obj(map[string]any{
			"company": str("公司名(不存在则新建、存在则复用；名称唯一)"),
			"scope":   str("资产范围，一行一条：根域名 / IP / CIDR"),
			"reason":  str("归属依据(证据/来源)，务必填写"),
			"logo":    str("公司图标 URL(可选；仅新建公司时生效)"),
		}, "company", "scope"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.cs == nil {
				return actool.Errorf("add_company_scope 未启用: CompanyStore 未初始化"), nil
			}
			var a struct {
				Company string `json:"company"`
				Scope   string `json:"scope"`
				Reason  string `json:"reason"`
				Logo    string `json:"logo"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if strings.TrimSpace(a.Company) == "" {
				return actool.Errorf("company 不能为空"), nil
			}
			companyID, _, err := t.cs.UpsertCompany(a.Company, a.Logo)
			if err != nil {
				return actool.Errorf("创建/获取公司失败: " + err.Error()), nil
			}
			lines := splitLines(a.Scope)
			added, skipped, invalid, errMsgs := t.cs.AddScope(companyID, lines, a.Reason)
			out := map[string]any{
				"company_id": companyID,
				"added":      added,
				"skipped":    skipped,
				"invalid":    invalid,
			}
			if len(errMsgs) > 0 {
				out["errors"] = errMsgs
			}
			return jsonResult(out)
		},
	)
}

// listAssets lets an agent query the asset table.
func (t *ToolSet) listAssets() actool.CoreTool {
	return readTool(
		"list_assets",
		"查询资产库。支持 DSL 表达式搜索、按 id/ids 直接取，分页。\n"+
			"DSL 语法：field=value 模糊(ILIKE) | field==value 精确 | field!=value 排除 | port>80 数字比较 | 裸词=全文模糊。\n"+
			"逻辑运算：AND / OR（关键字，AND 优先级高于 OR），括号分组。\n"+
			"资产类型用独立的 type 参数过滤，DSL 里不含 type 字段。\n"+
			"约束：未传 id/ids 时 dsl 必须非空——不允许无条件查询全部资产，必须带查询条件。\n"+
			"字段一览：\n"+
			"  domain      域名（根域名/子域名/服务域名）\n"+
			"  root_domain 根域名（仅子域名/服务资产有）\n"+
			"  ip          IPv4/IPv6 地址\n"+
			"  url         完整 URL（服务/接口）\n"+
			"  page_title  页面标题（HTTP 服务）\n"+
			"  icp         ICP 备案号（根域名）\n"+
			"  service_name 服务名称（非 HTTP 服务）\n"+
			"  app_name    应用名称（app 类型）\n"+
			"  method      HTTP 方法（接口类型，如 GET/POST）\n"+
			"  service_type HTTP 服务类型：http|other\n"+
			"  record_type DNS 解析类型（子域名，如 A/CNAME）\n"+
			"  technology  指纹/技术栈（数组字段，= 模糊 == 精确）\n"+
			"  port        端口号（整数，支持 > >= < <=）\n"+
			"  status_code HTTP 状态码（整数，支持 > >= < <=）\n"+
			"  company_id  归属企业 id（整数）\n"+
			"  task_id     来源任务 id（整数）\n"+
			"示例：status_code>=400 AND technology=shiro\n"+
			"      method==POST AND url=/api/admin\n"+
			"      icp=京 OR icp=沪\n"+
			"      (port==80 OR port==443) AND technology=nginx",
		obj(map[string]any{
			"dsl":         str(`DSL 查询表达式，参见工具描述。未传 id/ids 时必须非空。例：status_code>=400 technology=shiro / method==POST url=/api/admin`),
			"type":        str("资产类型过滤：root_domain|ip|subdomain|app|service|endpoint（独立字段，可与 dsl 叠加；单独 type 不足以查询，仍需 dsl）"),
			"id":          intp("直接按单个资产 id 取（可选，与 dsl/type 互斥）"),
			"ids":         map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "直接按多个资产 id 取（可选，与 dsl/type 互斥）"},
			"limit":       intp("返回上限，默认 10（可选）"),
			"offset":      intp("分页偏移，默认 0（可选）"),
			"detail":      map[string]any{"type": "boolean", "description": "false(默认)=摘要模式，只返识别字段(id/type/域名/URL/端口/状态码/标题/指纹)，省 token；true=返回全量字段(含 params/auth/extra/open_ports 等，体积大)。需要精读某个资产的完整属性时再开。"},
			"reviewed":    map[string]any{"type": "string", "enum": []string{"", "yes", "no"}, "description": "按【模型测试状态】过滤（reviewed_at）：no=只返还没测过的（用于回答『P0 还剩多少没打』）、yes=只返已测过、留空=不限。配合 dsl=priority==P0 就是『未测的高优先级资产』清单。"},
			"xss_scanned": map[string]any{"type": "string", "enum": []string{"", "yes", "no"}, "description": "按【XSS 基线扫描状态】过滤（xss_scanned_at，与 reviewed 相互独立）：no=只返还没被 xscan 扫过的、yes=只返已扫过的。**最有用的组合是 reviewed=no + xss_scanned=yes**——扫过但还没验证的资产，正是该派意图去验的。"},
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("list_assets 未启用: AssetStore 未初始化"), nil
			}
			var a struct {
				DSL        string  `json:"dsl"`
				Type       string  `json:"type"`
				ID         int64   `json:"id"`
				IDs        []int64 `json:"ids"`
				Limit      int     `json:"limit"`
				Offset     int     `json:"offset"`
				Detail     bool    `json:"detail"`
				Reviewed   string  `json:"reviewed"`
				XSSScanned string  `json:"xss_scanned"`
			}
			_ = json.Unmarshal(in, &a)
			if a.Limit <= 0 {
				a.Limit = 10
			}

			var assets []*db.Asset
			var err error
			switch {
			case a.ID > 0:
				assets, err = t.as.GetByIDs([]int64{a.ID})
			case len(a.IDs) > 0:
				assets, err = t.as.GetByIDs(a.IDs)
			case a.DSL != "" && (a.Reviewed != "" || a.XSSScanned != ""):
				// 两个状态都是 NULL 判断，DSL 表达不了，走独立条件（可单用也可组合）
				assets, err = t.as.QueryDSLFiltered(a.DSL, a.Type, a.Reviewed, a.XSSScanned, a.Limit, a.Offset)
			case a.DSL != "":
				assets, err = t.as.QueryDSL(a.DSL, a.Type, a.Limit, a.Offset)
			default:
				return actool.Errorf("未传 id/ids 时 dsl 不能为空：不允许无条件查询全部资产，请提供查询条件"), nil
			}
			if err != nil {
				return actool.Errorf("DSL 错误: " + err.Error()), nil
			}
			if a.Detail {
				return jsonResult(map[string]any{"count": len(assets), "assets": assets})
			}
			// 摘要模式（默认）：只返识别字段。实测一次信息收集任务 list_assets 被调 887 次、
			// 平均每次 1.6 万字符（含 params/auth/extra 全量），这些进上下文后每一步都要重发，
			// 是 126 亿 token 事故的主要来源之一。识别字段足够模型做判断，精读再按 id 开 detail。
			rows := make([]map[string]any, 0, len(assets))
			for _, as := range assets {
				rows = append(rows, summarizeAsset(as))
			}
			return jsonResult(map[string]any{
				"count":  len(assets),
				"assets": rows,
				"hint":   "摘要模式（省 token）。需要 params/auth/extra/open_ports 等全量字段时，按 id 单个查并传 detail=true。",
			})
		},
	)
}

// prune_assets 的硬性上限：单次最多删这么多、保留集合最多扫描这么多。
const (
	maxPruneAssets = 5000
	maxPruneScan   = 200000
)

// pruneAssets 让「给资产列表做减法」的目标可以在任务内闭环：
// 之前只有 list_assets 这类读工具，规划者要"剔除非腾讯资产"只能停在建议阶段。
//
// 安全设计（这是唯一会删数据的工具）：
//   - 默认 dry_run=true，只返回将删除的数量与抽样，不动数据；
//   - 必须显式 confirm=true 才真删；
//   - 同一空间内单次最多删 maxPruneAssets 条，且永不删空整个空间——
//     目标写错时（例如"只保留某集团"却传了空 DSL）宁可报错，也不能把资产库清空。
func (t *ToolSet) pruneAssets() actool.CoreTool {
	return writeTool(
		"prune_assets",
		"按条件【删除】资产库里的资产，用于「只保留某些集团的资产、其它剔除」这类减法目标。\n"+
			"两条路任选其一（对应 list_assets 的 DSL 与查询能力）：\n"+
			"  1) keep_dsl：保留条件（DSL 语法同 list_assets），删除的是它的【补集】。\n"+
			"     例：keep_dsl=\"company_id==1 OR company_id==2 OR company_id==3\" → 保留这三家，其余全删。\n"+
			"  2) ids：直接给要删除的资产 id 列表。\n"+
			"必须先 dry_run（默认）看数量与抽样，确认无误后再传 confirm=true 真正执行。\n"+
			"保护：单次最多删 5000 条；keep_dsl 为空时永远拒绝执行（防止把整个空间清空）；只删本空间资产。"+
			" 删除后不可恢复——不确定就先 dry_run 看清单。",
		obj(map[string]any{
			"keep_dsl": str("保留条件（DSL，语法同 list_assets）。删除其补集。例：company_id==1 OR company_id==2 OR root_domain==tencent.com。与 ids 二选一。"),
			"ids":      map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "要删除的资产 id 列表（与 keep_dsl 二选一）。先用 list_assets 查出来。"},
			"dry_run":  map[string]any{"type": "boolean", "description": "true(默认)=只统计并返回将删除的数量与抽样，不实际删除；false 等价于 confirm=true。"},
			"confirm":  map[string]any{"type": "boolean", "description": "必须显式传 true 才真正删除（dry_run=false 亦可）。缺省或 false → 只预览。"},
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("prune_assets 未启用: AssetStore 未初始化"), nil
			}
			var a struct {
				KeepDSL string  `json:"keep_dsl"`
				IDs     []int64 `json:"ids"`
				DryRun  *bool   `json:"dry_run"`
				Confirm bool    `json:"confirm"`
			}
			_ = json.Unmarshal(in, &a)
			if strings.TrimSpace(a.KeepDSL) == "" && len(a.IDs) == 0 {
				return actool.Errorf("必须提供 keep_dsl（保留条件）或 ids（要删的资产 id）"), nil
			}
			if len(a.IDs) > 0 && strings.TrimSpace(a.KeepDSL) != "" {
				return actool.Errorf("keep_dsl 与 ids 只能二选一"), nil
			}

			// 解析目标集合
			var targets []int64
			base := t.as.CountTotal()
			if strings.TrimSpace(a.KeepDSL) != "" {
				keep, err := t.as.QueryDSL(a.KeepDSL, "", maxPruneScan, 0)
				if err != nil {
					return actool.Errorf("keep_dsl 语法错误: " + err.Error()), nil
				}
				keepIDs := make(map[int64]bool, len(keep))
				for _, k := range keep {
					keepIDs[k.ID] = true
				}
				if len(keep) >= maxPruneScan {
					return actool.Errorf(fmt.Sprintf("保留集合超过 %d 条（扫描上限），请缩小 keep_dsl 范围再试", maxPruneScan)), nil
				}
				all, err := t.as.AllIDs()
				if err != nil {
					return actool.Errorf("读取资产 id 失败: " + err.Error()), nil
				}
				for _, id := range all {
					if !keepIDs[id] {
						targets = append(targets, id)
					}
				}
				if len(targets) >= base && base > 0 && len(keepIDs) == 0 {
					// 防御：keep 一条都没匹配上 → 等于"删光"，拒绝。
					return actool.Errorf("keep_dsl 没有匹配到任何资产，拒绝执行（这会删光整个资产库）。请先 list_assets 核对条件。"), nil
				}
			} else {
				targets = a.IDs
			}
			if len(targets) > maxPruneAssets {
				return actool.Errorf(fmt.Sprintf("一次最多删 %d 条（本次 %d 条），请分批执行", maxPruneAssets, len(targets))), nil
			}

			dry := a.DryRun != nil && *a.DryRun
			if a.DryRun == nil && !a.Confirm {
				dry = true
			}
			sample := targets
			if len(sample) > 20 {
				sample = sample[:20]
			}
			if dry {
				return jsonResult(map[string]any{
					"mode":         "dry_run",
					"total_assets": base,
					"to_delete":    len(targets),
					"would_keep":   base - len(targets),
					"sample_ids":   sample,
					"next":         "确认无误后传 confirm=true 再调用一次才会真正删除。",
				})
			}
			deleted, err := t.as.DeleteByIDs(targets)
			if err != nil {
				return actool.Errorf("删除失败: " + err.Error()), nil
			}
			return jsonResult(map[string]any{
				"mode":         "deleted",
				"deleted":      deleted,
				"total_assets": base,
				"remaining":    base - int(deleted),
			})
		},
	)
}

// summarizeAsset 把一条资产压成"识别字段"，用于 list_assets 的默认返回。
// 刻意丢掉 params / auth / extra / open_ports / bound_domains 这些大字段——
// 它们只在精读单个资产时才有用，全量返回会把上下文撑爆。
func summarizeAsset(a *db.Asset) map[string]any {
	m := map[string]any{"id": a.ID, "type": a.Type}
	ident := func(k, v string) {
		if v != "" {
			m[k] = v
		}
	}
	ident("domain", a.Domain)
	ident("root_domain", a.RootDomain)
	ident("url", a.URL)
	ident("ip", a.IP)
	ident("app_name", a.AppName)
	ident("service_name", a.ServiceName)
	ident("method", a.Method)
	if a.Port != nil {
		m["port"] = *a.Port
	}
	if a.StatusCode != nil {
		m["status_code"] = *a.StatusCode
	}
	if a.PageTitle != "" {
		m["page_title"] = clipText(a.PageTitle, 80)
	}
	if len(a.Technologies) > 0 {
		m["technologies"] = a.Technologies
	}
	if a.FaviconMMH3 != "" {
		m["favicon_mmh3"] = a.FaviconMMH3
	}
	// XSS 基线与"模型测过"是两个独立维度，摘要里都要给，否则模型无法判断
	// "扫过了但还没验证"的资产——那正是最该派意图去验的一类。
	if a.XSSScannedAt != "" {
		m["xss_scanned_at"] = a.XSSScannedAt
		m["xss_scan_result"] = a.XSSScanResult
	}
	if a.ReviewedAt != "" {
		m["reviewed_at"] = a.ReviewedAt
		m["review_result"] = a.ReviewResult
	}
	// 参数与认证**保留结构、去掉值**：只给 count 会让模型看不到最关键的判断依据——
	// 参数名（如 orderId 暗示越权面）、认证类型（default/bearer/form 暗示弱口令或泄露凭据）
	// 恰恰是决定"要不要深挖"的信号。值（value/password）体量大且敏感，留给 detail=true。
	if len(a.Params) > 0 {
		names := make([]map[string]any, 0, len(a.Params))
		for _, p := range a.Params {
			one := map[string]any{}
			for _, k := range []string{"location", "name", "type"} {
				if v, ok := p[k]; ok && v != nil && v != "" {
					one[k] = v
				}
			}
			if len(one) > 0 {
				names = append(names, one)
			}
		}
		m["params"] = names // 只含 location/name/type，不含 value
	}
	if len(a.Auth) > 0 {
		auths := make([]map[string]any, 0, len(a.Auth))
		for _, au := range a.Auth {
			one := map[string]any{}
			for _, k := range []string{"type", "username", "role"} {
				if v, ok := au[k]; ok && v != nil && v != "" {
					one[k] = v
				}
			}
			if len(one) > 0 {
				auths = append(auths, one)
			}
		}
		m["auth"] = auths // 只含 type/username/role，不含 password/token
	}
	if len(a.TaskIDs) > 0 {
		m["task_ids"] = a.TaskIDs
	}
	// 优先级与是否已测：这是"先打哪个、还剩多少没打"的直接依据，必须出现在摘要里，
	// 否则模型又得靠猜。
	if a.Priority != "" {
		m["priority"] = a.Priority
	}
	if a.PriorityScore != nil {
		m["priority_score"] = *a.PriorityScore
	}
	m["reviewed"] = a.ReviewedAt != ""
	return m
}

// clipText 截断长文本，避免标题/描述类字段把上下文撑大。
func clipText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// listCompanies lets an agent enumerate companies (企业) with their scope + asset count.
func (t *ToolSet) listCompanies() actool.CoreTool {
	return readTool(
		"list_companies",
		"列出资产库中的【企业/公司】及其资产范围(scope)与已归属资产数。用于查看有哪些公司、"+
			"拿到 company_id（insert_assets 关联 app、list_assets 按 company_id 过滤时用）。"+
			"可选 search 按公司名模糊过滤(不区分大小写)，留空返回全部。",
		obj(map[string]any{
			"search": str("按公司名模糊过滤(可选，不区分大小写)；留空返回全部"),
		}),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			if t.cs == nil {
				return actool.Errorf("list_companies 未启用: CompanyStore 未初始化"), nil
			}
			var a struct {
				Search string `json:"search"`
			}
			_ = json.Unmarshal(in, &a)
			cos, err := t.cs.ListCompanies()
			if err != nil {
				return actool.Errorf("查询公司失败: " + err.Error()), nil
			}
			q := strings.ToLower(strings.TrimSpace(a.Search))
			type companyOut struct {
				ID         int64    `json:"id"`
				Name       string   `json:"name"`
				AssetCount int      `json:"asset_count"`
				Scope      []string `json:"scope"`
			}
			out := make([]companyOut, 0, len(cos))
			for _, c := range cos {
				if q != "" && !strings.Contains(strings.ToLower(c.Name), q) {
					continue
				}
				scope := make([]string, 0, len(c.Scope))
				for _, r := range c.Scope {
					scope = append(scope, r.Raw)
				}
				out = append(out, companyOut{ID: c.ID, Name: c.Name, AssetCount: c.AssetCount, Scope: scope})
			}
			return jsonResult(map[string]any{"count": len(out), "companies": out})
		},
	)
}

// splitLines splits a multi-line free-text argument into non-empty trimmed lines.
func splitLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// assetTypeFieldMismatch 校验「资产类型」与「字段内容」是否自洽。
// 返回空串表示通过；否则返回给模型看的错误说明（写进 insert_assets 的 errors[]）。
//
// 背景：任务里的模型倾向把扫描到的 IP 直接当 root_domain 提交，也会把 URL/带端口
// 的 host 当域名提交，资产库因此混入脏数据（腾讯那轮 1548 个根域里 206 条是 IP 或
// 非域名串）。这里在写库前拦掉，并明确告诉它正确的 type 该怎么填。
func assetTypeFieldMismatch(typ string, item assetInputItem) string {
	isIP := func(v string) bool { return net.ParseIP(strings.TrimSpace(v)) != nil }
	hostOf := func(v string) string {
		v = strings.TrimSpace(v)
		v = strings.TrimPrefix(strings.TrimPrefix(v, "http://"), "https://")
		return strings.ToLower(strings.TrimSuffix(v, "/"))
	}
	validDomain := func(v string) bool {
		// 必须是 host 形态：字母数字/连字符/点，且含至少一个点，不能是 IP。
		if v == "" || len(v) > 253 || isIP(v) {
			return false
		}
		if strings.ContainsAny(v, " /@:?#") {
			return false
		}
		for _, label := range strings.Split(v, ".") {
			if label == "" || len(label) > 63 {
				return false
			}
			for _, r := range label {
				if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
					return false
				}
			}
		}
		return true
	}

	switch typ {
	case "root_domain":
		d := hostOf(item.Domain)
		if d == "" {
			return "root_domain 缺少 domain"
		}
		if isIP(d) {
			return "root_domain 不接受 IP：" + d + " 应改用 type=\"ip\"（ip 字段），或若它是某个域名解析出的地址，先查它的域名再提交"
		}
		if !validDomain(d) {
			return "root_domain.domain 不是合法域名：" + item.Domain + "（去掉协议/端口/路径，只填 example.com 这样的注册根域）"
		}
		if strings.Count(d, ".") > 2 {
			return "root_domain 只填注册根域，不要带子域：" + d + "（子域请用 type=\"subdomain\"）"
		}
	case "subdomain":
		d := hostOf(item.Domain)
		if d == "" {
			return "subdomain 缺少 domain"
		}
		if isIP(d) {
			return "subdomain 不接受 IP：" + d + " 应改用 type=\"ip\""
		}
		if !validDomain(d) {
			return "subdomain.domain 不是合法子域名：" + item.Domain + "（不要带协议/端口/路径）"
		}
	case "ip":
		if strings.TrimSpace(item.IP) == "" {
			return "ip 缺少 ip 字段"
		}
		if !isIP(item.IP) {
			return "ip.ip 不是合法 IP：" + item.IP + "（域名请用 type=\"subdomain\" 或 \"root_domain\"）"
		}
	case "service":
		if strings.TrimSpace(item.URL) == "" && strings.TrimSpace(item.ServiceName) == "" {
			return "service 需要 url（http 服务）或 service_name（其他服务）"
		}
	}
	return ""
}

// WorkerTools returns the tool set for a work agent.
func (t *ToolSet) WorkerTools() []actool.CoreTool {
	return []actool.CoreTool{
		t.listFindings(), t.listFacts(), t.nodeDetail(),
		t.addFinding(), t.recordFact(),
		// R1 失败账本：记录/查询"试过但没成"，避免重复探测。
		t.recordAttempt(), t.listAttempts(),
		// R2 利用原语（认 A 打 B 的原料）。
		t.listPrimitives(),
		// XSS 候选：只读查看扫描结果 + 验证（验证通过才登记为漏洞）。
		t.xssCandidatesTool(), t.verifyXSSTool(),
		// cross-work retrieval
		t.searchAllWorkerTraces(), t.listWorkerTraces(), t.getWorkerTrace(),
		// asset management (handlers guard nil store internally)
		t.insertAssets(), t.addCompanyScope(), t.listAssets(), t.listCompanies(),
		t.pruneAssets(),      // 资产减法（剔除非目标集团等）：默认 dry_run，需 confirm 才真删
		t.coverageProgress(), // 覆盖进度：planner 判"P0 清零没"、worker 自查还剩多少
		// knowledge base (global + this task); nil store guarded internally
		t.searchKnowledge(), t.listKnowledgeCategories(),
	}
}

// MainAgentTools returns the human-interface tool set.
func (t *ToolSet) MainAgentTools() []actool.CoreTool {
	return []actool.CoreTool{
		t.graphOverview(), t.listFindings(), t.listFacts(), t.nodeDetail(),
		t.getWorkerOutput(), t.getWorkerTrace(), t.searchAllWorkerTraces(), t.addHint(), t.addIntent(),
		// asset management (handlers guard nil store internally)
		t.insertAssets(), t.addCompanyScope(), t.listAssets(), t.pruneAssets(), t.coverageProgress(),
		// knowledge base (global + this task)
		t.searchKnowledge(), t.listKnowledgeCategories(),
		// R1/R2：主 Agent 可查看失败账本与利用原语。
		t.listAttempts(), t.listPrimitives(),
	}
}

// AllDomainTools returns the union of all domain tools across all agent types,
// deduped by name (mainagent order wins). Used by the server to build a registry
// for injecting domain tools into agents (Auto, custom) that don't own a per-task
// ToolSet. The caller provides real stores; tools are callable at taskID=0 scope.
func (t *ToolSet) AllDomainTools() []actool.CoreTool {
	seen := map[string]bool{}
	var out []actool.CoreTool
	all := append(append(t.MainAgentTools(), t.PlannerTools()...), t.WorkerTools()...)
	for _, tool := range all {
		if !seen[tool.Name()] {
			seen[tool.Name()] = true
			out = append(out, tool)
		}
	}
	return out
}

// coverageProgress 是 readTool：按优先级返回测试覆盖进度。
// 规划器每轮用它判断"P0 清零了没"，比逐条 list_assets 更省 token 且不会漏。
func (t *ToolSet) coverageProgress() actool.CoreTool {
	return readTool("coverage_progress",
		"按优先级(P0-P4)统计资产测试覆盖进度：每档总数/未测数/有洞/无洞/不可达/跳过。\n"+
			"规划器判断「未测 P0 清零才算完成」就靠它——比反复 list_assets 更省 token，也不会漏。\n"+
			"返回里 untested 是还没测的，vuln 是测出漏洞的，unreachable 值得再派一次。\n"+
			"P4 是「需绕过才能打」的面（403/404/410/5xx/空白页），不是废资产，也要推进——"+
			"但要派绕过/爆破类意图，不是常规业务测试。",
		obj(map[string]any{}),
		func(_ context.Context, _ json.RawMessage) (actool.Result, error) {
			if t.as == nil {
				return actool.Errorf("coverage_progress 未启用: AssetStore 未初始化"), nil
			}
			rows, err := t.as.ReviewProgress()
			if err != nil {
				return actool.Errorf(fmt.Sprintf("查询覆盖进度失败: %v", err)), nil
			}
			if len(rows) == 0 {
				return actool.Text("暂无带优先级的资产（先跑 recon_priority 打分）。"), nil
			}
			var b strings.Builder
			b.WriteString("优先级覆盖进度：\n")
			b.WriteString("档位  总数    未测   有洞   无洞  不可达  跳过\n")
			totalUntestedP0 := 0
			for _, r := range rows {
				b.WriteString(fmt.Sprintf("%-4s  %6d %6d %6d %6d %7d %5d\n",
					r.Priority, r.Total, r.Untested, r.Vuln, r.Clean, r.Unreach, r.Skipped))
				if r.Priority == "P0" {
					totalUntestedP0 = r.Untested
				}
			}
			if totalUntestedP0 > 0 {
				b.WriteString(fmt.Sprintf("\n⚠️ P0 还有 %d 条未测——【未清零，不得判定渗透完成】。取清单时 dsl 只传 priority==P0，reviewed 参数单独传 no（reviewed 不是 DSL 字段）。\n", totalUntestedP0))
			} else {
				b.WriteString("\n✅ P0 已全部测过。可推进 P1（dsl=priority==P1，reviewed 参数单独传 no）。\n")
			}
			return actool.Text(b.String()), nil
		})
}

// validPriority 校验优先级取值。DB 侧有同名 CHECK 约束，但约束报错会中断整批插入，
// 所以在写入前先挡一道，把问题降级为单条 errors 返回。
func validPriority(p string) bool {
	switch p {
	case "P0", "P1", "P2", "P3", "P4":
		return true
	}
	return false
}
