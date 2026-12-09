package server

// 资产导出（Excel）。
//
// 为什么自己写 xlsx 而不是引第三方库：xlsx 就是一个 zip 包里放几份 XML，
// 这里只需要"多工作表 + 表头 + 文本单元格 + 冻结首行/自动列宽"，
// 用标准库 archive/zip 拼出来即可，不新增依赖、不扩大发布体积。
//
// 设计取舍：
//   - 每类资产一个工作表（企业/根域名/IP/子域名/服务/接口/应用），与看板卡片一一对应；
//   - 数值列（端口/状态码/长度/评分/任务号）写成数字，方便在 Excel 里筛选排序；
//   - 长文本（证据/描述/参数）保留原文，不做截断——导出就是为了离线看全量；
//   - 凭据（auth）按类型输出，密码/令牌不脱敏：这份文件是给内部人员交付资产台账用的，
//     但要在 API 层记录审计，且前端会提示"含凭据"。

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"

	"antifox/db"
)

// xlsxSheet 是一张工作表：表头 + 数据行（全部按字符串/数字原样写入）。
type xlsxSheet struct {
	Name    string
	Columns []xlsxColumn
	Rows    [][]any
}

type xlsxColumn struct {
	Header string
	// Num 为 true 时按数字单元格写入（Excel 里可排序、可求和）。
	Num bool
	// Width 是最小列宽（字符数），实际取内容最长者。
	Width int
}

// sheetType 决定某类资产写进哪张表，顺序即工作簿里的顺序。
var assetSheetOrder = []struct {
	Type  string
	Title string
}{
	{"root_domain", "企业根域名"},
	{"ip", "IP"},
	{"subdomain", "子域名"},
	{"service", "服务"},
	{"endpoint", "接口"},
	{"app", "应用"},
}

// assetSheetDefs 返回每张表的列定义。
func assetSheetDefs(typ string) []xlsxColumn {
	switch typ {
	case "root_domain":
		return []xlsxColumn{
			{Header: "ID", Num: true, Width: 8},
			{Header: "企业", Width: 20},
			{Header: "根域名", Width: 28},
			{Header: "ICP备案", Width: 18},
			{Header: "优先级", Width: 8},
			{Header: "优先级分", Num: true, Width: 10},
			{Header: "大模型测试", Width: 12},
			{Header: "测试结论", Width: 10},
			{Header: "XSS扫描", Width: 12},
			{Header: "XSS结果", Width: 10},
			{Header: "关联任务", Width: 16},
			{Header: "最近发现", Width: 20},
		}
	case "ip":
		return []xlsxColumn{
			{Header: "ID", Num: true, Width: 8},
			{Header: "企业", Width: 20},
			{Header: "IP", Width: 20},
			{Header: "C段", Width: 16},
			{Header: "绑定域名", Width: 36},
			{Header: "开放端口", Width: 40},
			{Header: "优先级", Width: 8},
			{Header: "优先级分", Num: true, Width: 10},
			{Header: "大模型测试", Width: 12},
			{Header: "测试结论", Width: 10},
			{Header: "XSS扫描", Width: 12},
			{Header: "关联任务", Width: 16},
			{Header: "最近发现", Width: 20},
		}
	case "subdomain":
		return []xlsxColumn{
			{Header: "ID", Num: true, Width: 8},
			{Header: "企业", Width: 20},
			{Header: "子域名", Width: 32},
			{Header: "根域名", Width: 24},
			{Header: "解析类型", Width: 10},
			{Header: "解析值", Width: 24},
			{Header: "IP", Width: 18},
			{Header: "ICP备案", Width: 16},
			{Header: "优先级", Width: 8},
			{Header: "优先级分", Num: true, Width: 10},
			{Header: "大模型测试", Width: 12},
			{Header: "测试结论", Width: 10},
			{Header: "XSS扫描", Width: 12},
			{Header: "XSS结果", Width: 10},
			{Header: "关联任务", Width: 16},
			{Header: "最近发现", Width: 20},
		}
	case "service":
		return []xlsxColumn{
			{Header: "ID", Num: true, Width: 8},
			{Header: "企业", Width: 20},
			{Header: "URL", Width: 44},
			{Header: "域名", Width: 26},
			{Header: "IP", Width: 18},
			{Header: "端口", Num: true, Width: 8},
			{Header: "服务类型", Width: 10},
			{Header: "服务名", Width: 14},
			{Header: "状态码", Num: true, Width: 8},
			{Header: "响应长度", Num: true, Width: 10},
			{Header: "标题", Width: 32},
			{Header: "技术栈", Width: 22},
			{Header: "favicon MMH3", Width: 14},
			{Header: "认证信息", Width: 28},
			{Header: "优先级", Width: 8},
			{Header: "优先级分", Num: true, Width: 10},
			{Header: "大模型测试", Width: 12},
			{Header: "测试结论", Width: 10},
			{Header: "XSS扫描", Width: 12},
			{Header: "XSS结果", Width: 10},
			{Header: "关联任务", Width: 16},
			{Header: "最近发现", Width: 20},
		}
	case "endpoint":
		return []xlsxColumn{
			{Header: "ID", Num: true, Width: 8},
			{Header: "企业", Width: 20},
			{Header: "URL", Width: 46},
			{Header: "方法", Width: 8},
			{Header: "参数", Width: 40},
			{Header: "IP", Width: 18},
			{Header: "认证信息", Width: 26},
			{Header: "优先级", Width: 8},
			{Header: "优先级分", Num: true, Width: 10},
			{Header: "大模型测试", Width: 12},
			{Header: "测试结论", Width: 10},
			{Header: "关联任务", Width: 16},
			{Header: "最近发现", Width: 20},
		}
	case "app":
		return []xlsxColumn{
			{Header: "ID", Num: true, Width: 8},
			{Header: "企业", Width: 20},
			{Header: "应用名", Width: 24},
			{Header: "包名/BundleID", Width: 28},
			{Header: "分类", Width: 14},
			{Header: "描述", Width: 40},
			{Header: "ICP备案", Width: 16},
			{Header: "优先级", Width: 8},
			{Header: "优先级分", Num: true, Width: 10},
			{Header: "关联任务", Width: 16},
			{Header: "最近发现", Width: 20},
		}
	}
	return nil
}

// flatten 把 JSON 数组/对象压成一行可读文本（Excel 单元格里不换行，才好看）。
func flattenAny(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case []any:
		parts := make([]string, 0, len(x))
		for _, e := range x {
			if s := flattenAny(e); s != "" {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, "; ")
	case map[string]any:
		parts := make([]string, 0, len(x))
		for _, k := range sortedKeys(x) {
			if s := flattenAny(x[k]); s != "" {
				parts = append(parts, k+"="+s)
			}
		}
		return strings.Join(parts, "; ")
	default:
		return fmt.Sprint(x)
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// 稳定顺序：固定字段优先，其余按字典序。
	pref := []string{"port", "service", "type", "username", "password", "token", "description", "location", "name", "value"}
	out := make([]string, 0, len(keys))
	for _, p := range pref {
		if _, ok := m[p]; ok {
			out = append(out, p)
			delete(m, p)
		}
	}
	for _, k := range keys {
		if _, ok := m[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

func numOrEmpty[T int | int64](v *T) any {
	if v == nil {
		return ""
	}
	return *v
}

func tasksText(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, "#"+strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ", ")
}

// buildAssetExport 把资产分组成工作表。companies 用于把 company_id 翻成企业名。
func buildAssetExport(assets []*db.Asset, companies map[int64]string) []xlsxSheet {
	byType := map[string][][]any{}
	for _, a := range assets {
		company := ""
		if a.CompanyID != nil {
			company = companies[*a.CompanyID]
			if company == "" {
				company = "#" + strconv.FormatInt(*a.CompanyID, 10)
			}
		}
		common := func() []any { return nil }
		switch a.Type {
		case "root_domain":
			byType[a.Type] = append(byType[a.Type], []any{
				a.ID, company, a.Domain, a.ICP, a.Priority, numOrEmpty(a.PriorityScore),
				a.ReviewedAt, a.ReviewResult, a.XSSScannedAt, a.XSSScanResult,
				tasksText(a.TaskIDs), a.LastSeen,
			})
		case "ip":
			byType[a.Type] = append(byType[a.Type], []any{
				a.ID, company, a.IP, a.CSegment,
				strings.Join(a.BoundDomains, "; "), flattenAny(portsToAny(a.OpenPorts)),
				a.Priority, numOrEmpty(a.PriorityScore), a.ReviewedAt, a.ReviewResult, a.XSSScannedAt,
				tasksText(a.TaskIDs), a.LastSeen,
			})
		case "subdomain":
			byType[a.Type] = append(byType[a.Type], []any{
				a.ID, company, a.Domain, a.RootDomain, a.RecordType,
				strings.Join(a.RecordValue, "; "), a.IP, a.ICP,
				a.Priority, numOrEmpty(a.PriorityScore), a.ReviewedAt, a.ReviewResult,
				a.XSSScannedAt, a.XSSScanResult, tasksText(a.TaskIDs), a.LastSeen,
			})
		case "service":
			byType[a.Type] = append(byType[a.Type], []any{
				a.ID, company, a.URL, a.Domain, a.IP, numOrEmpty(a.Port), a.ServiceType, a.ServiceName,
				numOrEmpty(a.StatusCode), numOrEmpty(a.ContentLength), a.PageTitle,
				strings.Join(a.Technologies, "; "), a.FaviconMMH3, flattenAny(authToAny(a.Auth)),
				a.Priority, numOrEmpty(a.PriorityScore), a.ReviewedAt, a.ReviewResult,
				a.XSSScannedAt, a.XSSScanResult, tasksText(a.TaskIDs), a.LastSeen,
			})
		case "endpoint":
			byType[a.Type] = append(byType[a.Type], []any{
				a.ID, company, a.URL, a.Method, flattenAny(paramsToAny(a.Params)), a.IP,
				flattenAny(authToAny(a.Auth)),
				a.Priority, numOrEmpty(a.PriorityScore), a.ReviewedAt, a.ReviewResult,
				tasksText(a.TaskIDs), a.LastSeen,
			})
		case "app":
			byType[a.Type] = append(byType[a.Type], []any{
				a.ID, company, a.AppName, a.BundleID, a.Category, a.AppDescription, a.AppICP,
				a.Priority, numOrEmpty(a.PriorityScore), tasksText(a.TaskIDs), a.LastSeen,
			})
		default:
			_ = common
		}
	}
	sheets := make([]xlsxSheet, 0, len(assetSheetOrder)+1)
	for _, def := range assetSheetOrder {
		sheets = append(sheets, xlsxSheet{
			Name:    def.Title,
			Columns: assetSheetDefs(def.Type),
			Rows:    byType[def.Type],
		})
	}
	return sheets
}

func portsToAny(in []map[string]any) any {
	out := make([]any, 0, len(in))
	for _, e := range in {
		out = append(out, e)
	}
	return out
}

func authToAny(in []map[string]any) any {
	out := make([]any, 0, len(in))
	for _, e := range in {
		out = append(out, e)
	}
	return out
}

func paramsToAny(in []map[string]any) any {
	out := make([]any, 0, len(in))
	for _, e := range in {
		out = append(out, e)
	}
	return out
}

// ---------- 极简 xlsx 写入 ----------

// xlsxTheme 是 Office 默认主题的极简版。Excel 不强制要求 theme，但标准产物都带，
// 部分解析器（WPS、在线预览）缺 theme 时判定更严，补上可消除这一变量。
const xlsxTheme = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Office Theme"><a:themeElements><a:clrScheme name="Office"><a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1><a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1><a:dk2><a:srgbClr val="44546A"/></a:dk2><a:lt2><a:srgbClr val="E7E6E6"/></a:lt2><a:accent1><a:srgbClr val="4472C4"/></a:accent1><a:accent2><a:srgbClr val="ED7D31"/></a:accent2><a:accent3><a:srgbClr val="A5A5A5"/></a:accent3><a:accent4><a:srgbClr val="FFC000"/></a:accent4><a:accent5><a:srgbClr val="5B9BD5"/></a:accent5><a:accent6><a:srgbClr val="70AD47"/></a:accent6><a:hlink><a:srgbClr val="0563C1"/></a:hlink><a:folHlink><a:srgbClr val="954F72"/></a:folHlink></a:clrScheme><a:fontScheme name="Office"><a:majorFont><a:latin typeface="Calibri Light"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont><a:minorFont><a:latin typeface="Calibri"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont></a:fontScheme><a:fmtScheme name="Office"><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst><a:lnStyleLst><a:ln><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln></a:lnStyleLst><a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst><a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:bgFillStyleLst></a:fmtScheme></a:themeElements></a:theme>`

const xlsxStyles = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
<fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>
<fills count="2"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill></fills>
<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>
<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>
<cellXfs count="3">
<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"><alignment vertical="center"/></xf>
<xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"><alignment vertical="center"/></xf>
<xf numFmtId="49" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"><alignment vertical="center" wrapText="1"/></xf>
</cellXfs>
<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>
</styleSheet>`

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	// XML 1.0 不允许的控制字符会让 Excel 报文件损坏，直接丢掉。
	out := b.String()
	if strings.ContainsAny(out, "\u0000\u0001\u0002\u0003\u0004\u0005\u0006\u0007\u0008\u000b\u000c\u000e\u000f") {
		repl := strings.NewReplacer("\u0000", "", "\u0001", "", "\u0002", "", "\u0003", "", "\u0004", "", "\u0005", "", "\u0006", "", "\u0007", "", "\u0008", "", "\u000b", "", "\u000c", "", "\u000e", "", "\u000f", "")
		out = repl.Replace(out)
	}
	return out
}

func colName(i int) string {
	// 1-based → A, B, ..., Z, AA, AB ...
	name := ""
	for i > 0 {
		i--
		name = string(rune('A'+i%26)) + name
		i /= 26
	}
	return name
}

func sheetXML(sh xlsxSheet) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)

	// ⚠️ worksheet 子元素必须严格按 CT_Worksheet 的 sequence 排列：
	//   dimension → sheetViews → sheetFormatPr → cols → sheetData → autoFilter → pageMargins
	// 顺序写错（例如 cols 写在 dimension 之前）Excel 会直接报"文件格式或扩展名无效"，
	// 而 zip 工具/宽松解析器照样能打开——这就是前面几轮没定位到的根因。
	lastRow := len(sh.Rows) + 1
	lastCol := colName(len(sh.Columns))
	b.WriteString(`<dimension ref="A1:` + lastCol + strconv.Itoa(lastRow) + `"/>`)
	b.WriteString(`<sheetViews><sheetView workbookViewId="0" tabSelected="1"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/><selection pane="bottomLeft" activeCell="A2" sqref="A2"/></sheetView></sheetViews>`)
	b.WriteString(`<sheetFormatPr defaultRowHeight="15"/>`)

	// 列宽：取表定义最小宽与内容实际宽度的较大者，限制上限 60。
	if len(sh.Columns) > 0 {
		b.WriteString(`<cols>`)
		for i, col := range sh.Columns {
			w := col.Width
			for _, row := range sh.Rows {
				if i < len(row) {
					if n := displayWidth(fmt.Sprint(row[i])); n > w {
						w = n
					}
				}
			}
			if w > 60 {
				w = 60
			}
			if w < 8 {
				w = 8
			}
			fmt.Fprintf(&b, `<col min="%d" max="%d" width="%d" customWidth="1"/>`, i+1, i+1, w)
		}
		b.WriteString(`</cols>`)
	}

	b.WriteString(`<sheetData>`)

	// 表头
	b.WriteString(`<row r="1" ht="20" customHeight="1">`)
	for i, col := range sh.Columns {
		fmt.Fprintf(&b, `<c r="%s1" s="1" t="inlineStr"><is><t>%s</t></is></c>`, colName(i+1), xmlEscape(col.Header))
	}
	b.WriteString(`</row>`)

	// 数据行
	for ri, row := range sh.Rows {
		r := ri + 2
		fmt.Fprintf(&b, `<row r="%d">`, r)
		for ci := 0; ci < len(sh.Columns); ci++ {
			var v any
			if ci < len(row) {
				v = row[ci]
			}
			ref := colName(ci+1) + strconv.Itoa(r)
			// 数值单元格显式写 t="n"：省略 t 时 Excel 按 n 处理，但部分解析器
			// （WPS/旧版 Excel/预览服务）要求显式声明，缺省会判定整包损坏。
			if num, ok := v.(int); ok && sh.Columns[ci].Num {
				fmt.Fprintf(&b, `<c r="%s" t="n"><v>%d</v></c>`, ref, num)
				continue
			}
			if num, ok := v.(int64); ok && sh.Columns[ci].Num {
				fmt.Fprintf(&b, `<c r="%s" t="n"><v>%d</v></c>`, ref, num)
				continue
			}
			text := strings.TrimSpace(fmt.Sprint(v))
			if text == "" {
				continue
			}
			fmt.Fprintf(&b, `<c r="%s" s="2" t="inlineStr"><is><t>%s</t></is></c>`, ref, xmlEscape(text))
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData>`)
	// autoFilter 的 ref 必须覆盖整个筛选区域（A1:最后列最后行）：只写表头行属于非法引用。
	b.WriteString(`<autoFilter ref="A1:` + lastCol + strconv.Itoa(lastRow) + `"/>`)
	b.WriteString(`<pageMargins left="0.7" right="0.7" top="0.75" bottom="0.75" header="0.3" footer="0.3"/>`)
	b.WriteString(`</worksheet>`)
	return b.String()
}

// displayWidth 粗算显示宽度：中文/全角按 2，其余按 1。
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r < 0x80 {
			w++
		} else {
			w += 2
		}
	}
	return w
}

func sheetName(s string) string {
	// Excel 限制：≤31 字符，且不能含 : \ / ? * [ ]
	r := strings.NewReplacer(":", "_", "\\", "_", "/", "_", "?", "_", "*", "_", "[", "(", "]", ")")
	out := []rune(r.Replace(s))
	if len(out) > 31 {
		out = out[:31]
	}
	return string(out)
}

// buildXLSX 把若干工作表写成一个 xlsx 字节流。工作簿只含最小可用的必要部件。
func buildXLSX(sheets []xlsxSheet) ([]byte, error) {
	if len(sheets) == 0 {
		return nil, fmt.Errorf("没有可导出的数据")
	}
	type entry struct {
		name string
		data []byte
	}
	var entries []entry

	var sheetXMLs []string
	overrides := strings.Builder{}
	for i, sh := range sheets {
		x := sheetXML(sh)
		sheetXMLs = append(sheetXMLs, x)
		overrides.WriteString(fmt.Sprintf(`<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i+1))
	}

	contentTypes := strings.Builder{}
	contentTypes.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
<Default Extension="xml" ContentType="application/xml"/>
<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	contentTypes.WriteString(overrides.String())
	contentTypes.WriteString(`<Override PartName="/xl/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>`)
	contentTypes.WriteString(`<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>`)
	contentTypes.WriteString(`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>`)
	contentTypes.WriteString(`</Types>`)
	entries = append(entries, entry{"[Content_Types].xml", []byte(contentTypes.String())})

	// OPC 关系部件的根元素必须是 Relationships（大小写敏感）；
	// 写成 rels 虽然仍是合法 XML/ZIP，Microsoft Excel 会拒绝打开工作簿。
	rootRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>
<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>
</Relationships>`
	entries = append(entries, entry{"_rels/.rels", []byte(rootRels)})

	workbook := strings.Builder{}
	workbook.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
<bookViews><workbookView visibility="visible" minimized="0" showHorizontalScroll="1" showVerticalScroll="1" showSheetTabs="1" tabRatio="600" firstSheet="0" activeTab="0" autoFilterDateGrouping="1"/></bookViews>
<sheets>`)
	for i, sh := range sheets {
		fmt.Fprintf(&workbook, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlEscape(sheetName(sh.Name)), i+1, i+1)
	}
	workbook.WriteString(`</sheets></workbook>`)
	entries = append(entries, entry{"xl/workbook.xml", []byte(workbook.String())})

	wbRels := strings.Builder{}
	wbRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for i := range sheets {
		fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1)
	}
	fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, len(sheets)+1)
	fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="theme/theme1.xml"/>`, len(sheets)+2)
	wbRels.WriteString(`</Relationships>`)
	entries = append(entries, entry{"xl/_rels/workbook.xml.rels", []byte(wbRels.String())})

	entries = append(entries, entry{"xl/styles.xml", []byte(xlsxStyles)})
	entries = append(entries, entry{"xl/theme/theme1.xml", []byte(xlsxTheme)})
	entries = append(entries, entry{"docProps/app.xml", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties"><Application>AntiFox</Application></Properties>`)})
	entries = append(entries, entry{"docProps/core.xml", []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:creator>AntiFox</dc:creator><dc:title>资产清单</dc:title></cp:coreProperties>`)})
	for i, x := range sheetXMLs {
		entries = append(entries, entry{fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), []byte(x)})
	}

	// 必须写进真正的字节缓冲：strings.Builder + []byte(String()) 会在
	// zip 含非 ASCII（中文企业名/标题/URL）时把 UTF-8 字节按 Rune 拆散再拼回，
	// 产出损坏的压缩包——Excel 报"文件格式或扩展名无效"，而 zip 软件/单元测试
	// 可能仍能打开，极难排查。
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(e.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
