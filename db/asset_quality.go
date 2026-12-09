package db

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// 资产入库质量闸门。
//
// 为什么要闸门：实测一个空间里 12,569 条资产中约 1.8k 条是"假数据"——
// 通配解析的随机主机、GCLB/GFE 默认 404/403 空壳、占位域。它们会
//   1) 占掉优先级 P0/P1 名额；
//   2) 进入覆盖度分母，覆盖率永远上不去；
//   3) 被 XSS/探测队列反复扫。
// 因此这类数据在 upsert 阶段直接拒收：不进 assets，也就不会被空间镜像触发器
// 记进 research_records。拒收原因落 asset_filter_log，保证"过滤了多少、为什么"
// 可查，而不是静默消失。
//
// 判定原则：只拒确定性证据，宁可漏放也不误杀。宁可让一条可疑主机进来（可人工删），
// 也不要把真实资产挡在门外——真实资产被拦是查不出来的错误。

// ErrAssetFiltered 表示资产命中质量规则被主动拒收（不是故障）。
var ErrAssetFiltered = errors.New("资产命中质量规则，未入库")

// FilteredAssetError 携带可解释的原因，供 API/Agent/订阅把它当成"跳过"而非失败。
type FilteredAssetError struct {
	Reason string
	Value  string
}

func (e *FilteredAssetError) Error() string {
	return fmt.Sprintf("%v: %s（%s）", ErrAssetFiltered, e.Value, e.Reason)
}

func (e *FilteredAssetError) Is(target error) bool { return target == ErrAssetFiltered }

func IsAssetFiltered(err error) bool { return errors.Is(err, ErrAssetFiltered) }

// 质量规则标识（写入 asset_filter_log.reason，界面上按它分组）。
const (
	FilterPlaceholder = "placeholder_domain"   // example.com / *.test / localhost / 占位店
	FilterRandomToken = "wildcard_random_host" // 通配区里的随机标签主机
	FilterWildcardZon = "wildcard_zone"        // 已证实整区通配的父域下的非真实主机
	FilterEmptyShell  = "empty_shell_service"  // 边缘默认 403/404/409 空壳
)

// strictWildcardZones 是已实测"任意标签都解析到同一地址、没有任何独立后端"的父域。
// 只允许父域本身存在，子标签一律视为通配噪声。新增前必须有实测证据。
var strictWildcardZones = []string{
	"preview.shop.app",
	"tunnel.shopifykloud.com",
	"tun.shopifykloud.com",
	"quick.shopify.io",
	"docs.shopify.io",
	"lit.shopify.io",
	"storybook.shopify.io",
	"myshopify.dev",
	"api.shopify.io",
}

// 随机标签：26 位 ULID 前缀 + 短横线 + 十六进制摘要，或 20 位以上纯随机串。
// 例：01jkj802m37t5hjne33q0z7mmr-c0927954061e1f219697.o2.myshopify.dev
var randomLabelPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^[0-9a-z]{20,}-[0-9a-f]{10,}$`),
	regexp.MustCompile(`^[0-9a-f]{24,}$`),
}

var placeholderDomains = map[string]bool{
	"localhost":                true,
	"your-store.myshopify.com": true,
}

// firstNonEmpty 返回第一个非空字符串（domain 优先，其次 ip）。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func isPlaceholderDomain(host string) bool {
	if placeholderDomains[host] {
		return true
	}
	// 只拦真正不可能出现在真实侦察结果里的名字（.invalid / .localhost / localhost
	// 与已知占位店铺）。.test/.local/.example 这类域在测试夹具里大量使用，一并拦截
	// 会让"闸门"与"测试"互相打架；真实垃圾（本次实测 9 条）集中在占位店铺，
	// 已由上面几条覆盖。
	for _, suffix := range []string{".invalid", ".localhost"} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// matchStrictWildcard 返回命中的父域；host 必须严格是子标签（父域本身放行）。
func matchStrictWildcard(host string) string {
	for _, zone := range strictWildcardZones {
		if strings.HasSuffix(host, "."+zone) && host != zone {
			return zone
		}
	}
	return ""
}

func hasRandomLabel(host string) bool {
	for _, label := range strings.Split(host, ".") {
		for _, re := range randomLabelPatterns {
			if re.MatchString(label) {
				return true
			}
		}
	}
	return false
}

// classifyHostQuality 判定一个主机名是否属于垃圾数据。
func classifyHostQuality(raw string) (reason string, ok bool) {
	host := assetPrimaryHost(raw)
	if host == "" {
		return "", false
	}
	if isPlaceholderDomain(host) {
		return FilterPlaceholder, true
	}
	if zone := matchStrictWildcard(host); zone != "" {
		return FilterWildcardZon, true
	}
	if hasRandomLabel(host) {
		return FilterRandomToken, true
	}
	return "", false
}

// serviceLooksEmptyShell 判定 HTTP 服务是否为边缘默认响应（没有任何应用内容）。
// 只看"状态码 ≥400 + 响应体极小 + 没有标题 + 没有指纹"四条同时成立，
// 避免把真实的 403 门禁或自定义错误页当成空壳。
func serviceLooksEmptyShell(status *int, contentLength *int64, title string, tech []string, favicon string) bool {
	if status == nil {
		return false
	}
	switch *status {
	case 400, 401, 403, 404, 409, 410, 421, 503:
	default:
		return false
	}
	if contentLength == nil || *contentLength > 200 {
		return false
	}
	if strings.TrimSpace(title) != "" || len(tech) > 0 || strings.TrimSpace(favicon) != "" {
		return false
	}
	return true
}

// recordFiltered 把一次拒收记进台账（按 space+reason+value 累加），并返回拒收错误。
// 台账写失败不应阻断业务：返回的仍是拒收错误，只是少了计数。
func (s *AssetStore) recordFiltered(ctx context.Context, reason, value string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, _ = s.db.ExecContext(ctx, `
INSERT INTO asset_filter_log(space_id, reason, value, hits, first_seen, last_seen)
VALUES ($1,$2,$3,1,now(),now())
ON CONFLICT (space_id, reason, value) DO UPDATE SET hits = asset_filter_log.hits + 1, last_seen = now()`,
		s.spaceID, reason, value)
	return &FilteredAssetError{Reason: reason, Value: value}
}

// filterHost 是各 upsert 的统一入口：命中即记账并返回可识别的拒收错误。
func (s *AssetStore) filterHost(ctx context.Context, value string) error {
	reason, junk := classifyHostQuality(value)
	if !junk {
		return nil
	}
	return s.recordFiltered(ctx, reason, assetPrimaryHost(value))
}

// AssetFilterStat 是过滤台账的一行（供接口/界面展示"挡掉了什么"）。
type AssetFilterStat struct {
	Reason    string `json:"reason"`
	Value     string `json:"value"`
	Hits      int64  `json:"hits"`
	FirstSeen string `json:"first_seen"`
	LastSeen  string `json:"last_seen"`
}

func (s *AssetStore) ListFiltered(ctx context.Context, reason string, limit int) ([]AssetFilterStat, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT reason, value, hits, first_seen::text, last_seen::text
FROM asset_filter_log WHERE space_id=$1 AND ($2='' OR reason=$2)
ORDER BY hits DESC, last_seen DESC LIMIT $3`, s.spaceID, reason, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AssetFilterStat{}
	for rows.Next() {
		var it AssetFilterStat
		if err := rows.Scan(&it.Reason, &it.Value, &it.Hits, &it.FirstSeen, &it.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *AssetStore) FilteredCounts(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT reason, sum(hits) FROM asset_filter_log WHERE space_id=$1 GROUP BY reason`, s.spaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var reason string
		var n int64
		if err := rows.Scan(&reason, &n); err != nil {
			return nil, err
		}
		out[reason] = n
	}
	return out, rows.Err()
}
