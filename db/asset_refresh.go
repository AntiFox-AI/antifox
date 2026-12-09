package db

// 资产派生字段刷新（维护用）。
//
// 背景：assets 里的 domain / port / service_name / root_domain / url 都是**从 url 派生**的。
// 历史上有过几轮规范化逻辑调整（大小写、默认端口、去尾斜杠、公共后缀表更新），
// 老数据因此可能停在旧口径上：表现为"同一个站点在两个地方显示成两个 host"、
// 或 XSS 队列按 host 聚合时把 :443 和裸域算成两条。
//
// 这里的口径与 UpsertHTTPService 完全一致（直接复用 normalizeURL/parseURL/RootDomain），
// 所以刷新结果与"重新导入一遍"等价——这一点很重要，刷新不能引入第二套标准。

import (
	"fmt"
	"strings"
)

// AssetFieldDiff 是一条资产在刷新前后的差异（dry-run 用来看清会改什么）。
type AssetFieldDiff struct {
	ID         int64  `json:"id"`
	URL        string `json:"url"`
	OldURL     string `json:"old_url"`
	NewURL     string `json:"new_url"`
	OldDomain  string `json:"old_domain"`
	NewDomain  string `json:"new_domain"`
	OldPort    int    `json:"old_port"`
	NewPort    int    `json:"new_port"`
	OldSvcName string `json:"old_service_name"`
	NewSvcName string `json:"new_service_name"`
	OldRoot    string `json:"old_root_domain"`
	NewRoot    string `json:"new_root_domain"`
}

// Changes 返回这条差异实际变了哪些字段（便于汇总"改了几条、改了什么"）。
func (d AssetFieldDiff) Changes() []string {
	var out []string
	if d.OldURL != d.NewURL {
		out = append(out, "url")
	}
	if d.OldDomain != d.NewDomain {
		out = append(out, "domain")
	}
	if d.OldPort != d.NewPort {
		out = append(out, "port")
	}
	if d.OldSvcName != d.NewSvcName {
		out = append(out, "service_name")
	}
	if d.OldRoot != d.NewRoot {
		out = append(out, "root_domain")
	}
	return out
}

// AssetRefreshReport 是一次刷新的统计结果。
type AssetRefreshReport struct {
	SpaceID   int64            `json:"space_id"`
	Scanned   int              `json:"scanned"`  // 检查了多少条（只算有 url 的）
	Changed   int              `json:"changed"`  // 需要改的条数
	Skipped   int              `json:"skipped"`  // url 解析不了而跳过
	ByField   map[string]int   `json:"by_field"` // 每个字段各改多少条
	Samples   []AssetFieldDiff `json:"samples"`  // 前若干条样例，方便人工复核
	Applied   bool             `json:"applied"`  // false = dry-run
	WriteErrs []string         `json:"write_errs,omitempty"`
}

// RefreshAssetDerivedFields 重算该空间资产的派生字段。
//
// dryRun=true 只统计不写库：改生产数据前必须先看清"会改多少、改成什么"，
// 否则一次刷新出问题就没有回退依据了。
func (s *AssetStore) RefreshAssetDerivedFields(dryRun bool) (AssetRefreshReport, error) {
	rep := AssetRefreshReport{SpaceID: s.spaceID, ByField: map[string]int{}, Applied: !dryRun}

	rows, err := s.db.Query(`SELECT id, url, COALESCE(domain,''), COALESCE(port,0),
		COALESCE(service_name,''), COALESCE(root_domain,''), COALESCE(type,'')
		FROM assets
		WHERE space_id = $1 AND url IS NOT NULL AND url <> ''`, s.spaceID)
	if err != nil {
		return rep, err
	}
	type rowData struct {
		id                              int64
		url, domain, svcName, root, typ string
		port                            int
	}
	var all []rowData
	for rows.Next() {
		var r rowData
		if err := rows.Scan(&r.id, &r.url, &r.domain, &r.port, &r.svcName, &r.root, &r.typ); err != nil {
			rows.Close()
			return rep, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return rep, err
	}

	for _, r := range all {
		rep.Scanned++
		// 已经规范化的 url 再规范化一次应当幂等；解析不出来说明这条 url 本身异常，
		// 跳过而不是猜——刷新不该顺手改坏本来能用的数据。
		norm := normalizeURL(r.url)
		dom, port, svc := parseURL(norm)
		if dom == "" {
			rep.Skipped++
			continue
		}
		root, _ := RootDomain(dom)
		if root == "" {
			root = dom
		}
		// service_name 只在 type='service' 时补：endpoint 是"URL 级别的端点"，
		// 给它填 HTTPS 会把端点混进"服务"的语义里（服务资产列表按 type 过滤，
		// 但别处按 service_name 判空的地方会因此把端点算成服务）。
		newSvc := r.svcName
		if r.typ == "service" {
			newSvc = svc
		}
		d := AssetFieldDiff{
			ID: r.id, URL: r.url,
			OldURL: r.url, NewURL: norm,
			OldDomain: r.domain, NewDomain: dom,
			OldPort: r.port, NewPort: port,
			OldSvcName: r.svcName, NewSvcName: newSvc,
			OldRoot: r.root, NewRoot: root,
		}
		ch := d.Changes()
		if len(ch) == 0 {
			continue
		}
		rep.Changed++
		for _, c := range ch {
			rep.ByField[c]++
		}
		if len(rep.Samples) < 20 {
			rep.Samples = append(rep.Samples, d)
		}
		if dryRun {
			continue
		}
		// 只写真正变了的列：避免把 updated_at 之外的无关列重写一遍（并发下少踩一点）。
		sets := make([]string, 0, 5)
		args := make([]any, 0, 6)
		if d.OldURL != d.NewURL {
			args = append(args, d.NewURL)
			sets = append(sets, fmt.Sprintf("url=$%d", len(args)))
		}
		if d.OldDomain != d.NewDomain {
			args = append(args, d.NewDomain)
			sets = append(sets, fmt.Sprintf("domain=$%d", len(args)))
		}
		if d.OldPort != d.NewPort {
			args = append(args, d.NewPort)
			sets = append(sets, fmt.Sprintf("port=$%d", len(args)))
		}
		if d.OldSvcName != d.NewSvcName {
			args = append(args, d.NewSvcName)
			sets = append(sets, fmt.Sprintf("service_name=$%d", len(args)))
		}
		if d.OldRoot != d.NewRoot {
			args = append(args, d.NewRoot)
			sets = append(sets, fmt.Sprintf("root_domain=$%d", len(args)))
		}
		if len(sets) == 0 {
			continue
		}
		args = append(args, d.ID, s.spaceID)
		q := fmt.Sprintf("UPDATE assets SET %s WHERE id=$%d AND space_id=$%d",
			strings.Join(sets, ", "), len(args)-1, len(args))
		if _, err := s.db.Exec(q, args...); err != nil {
			rep.WriteErrs = append(rep.WriteErrs, fmt.Sprintf("资产 #%d: %v", d.ID, err))
		}
	}
	return rep, nil
}
