package db

import (
	"context"
	"errors"
	"testing"
)

// 质量闸门必须是"确定性拒收"：通配假主机、边缘空壳、占位域三类都不得入库，
// 且真实资产一条都不能被误杀。
func TestAssetQualityGateRejectsJunk(t *testing.T) {
	d, as, _ := testSetup(t)

	rootID, err := as.UpsertRootDomain(UpsertRootDomainReq{Domain: "shopify.com"})
	if err != nil || rootID <= 0 {
		t.Fatalf("real root must be accepted: %d %v", rootID, err)
	}
	subID, err := as.UpsertSubdomain(UpsertSubdomainReq{Domain: "hardware.shopify.com", RecordType: "A", RecordValue: []string{"203.0.113.9"}})
	if err != nil || subID <= 0 {
		t.Fatalf("real subdomain must be accepted: %d %v", subID, err)
	}
	svcID, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: "https://hardware.shopify.com/", StatusCode: intPtr(200), ContentLength: int64Ptr(48213),
		PageTitle: "Hardware Store", Technologies: []string{"Ruby on Rails"},
	})
	if err != nil || svcID <= 0 {
		t.Fatalf("real service must be accepted: %d %v", svcID, err)
	}
	// 真实 403 门禁（有标题/指纹）不是空壳，必须保留。
	if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: "https://internal.shopify.com/", StatusCode: intPtr(403), ContentLength: int64Ptr(120),
		PageTitle: "Sign in with Okta", Technologies: []string{"Okta"},
	}); err != nil {
		t.Fatalf("guarded app must be accepted: %v", err)
	}

	before := as.CountTotal()

	junk := []struct {
		name string
		run  func() (int64, error)
		want string
	}{
		{"占位域 foo.invalid", func() (int64, error) {
			return as.UpsertRootDomain(UpsertRootDomainReq{Domain: "foo.invalid"})
		}, FilterPlaceholder},
		{"占位店 your-store", func() (int64, error) {
			return as.UpsertSubdomain(UpsertSubdomainReq{Domain: "your-store.myshopify.com", RecordType: "CNAME"})
		}, FilterPlaceholder},
		{"*.invalid", func() (int64, error) {
			return as.UpsertSubdomain(UpsertSubdomainReq{Domain: "demo.invalid", RecordType: "A"})
		}, FilterPlaceholder},
		{"通配区 a.preview.shop.app", func() (int64, error) {
			return as.UpsertSubdomain(UpsertSubdomainReq{Domain: "a.preview.shop.app", RecordType: "A", RecordValue: []string{"23.227.39.20"}})
		}, FilterWildcardZon},
		{"通配区随机隧道主机", func() (int64, error) {
			return as.UpsertSubdomain(UpsertSubdomainReq{Domain: "03d.tun.shopifykloud.com", RecordType: "CNAME"})
		}, FilterWildcardZon},
		{"随机标签 ulid-hash", func() (int64, error) {
			return as.UpsertSubdomain(UpsertSubdomainReq{Domain: "01jkj802m37t5hjne33q0z7mmr-c0927954061e1f219697.shopifycloud.com", RecordType: "A"})
		}, FilterRandomToken},
		{"边缘 404 空壳", func() (int64, error) {
			return as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://dead.shopifycloud.com/", StatusCode: intPtr(404), ContentLength: int64Ptr(146)})
		}, FilterEmptyShell},
		{"CF 1001 空壳", func() (int64, error) {
			return as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://no-host.shopifyapps.com/", StatusCode: intPtr(409), ContentLength: int64Ptr(120)})
		}, FilterEmptyShell},
		{"占位域的接口", func() (int64, error) {
			return as.UpsertEndpoint(UpsertEndpointReq{URL: "https://your-store.myshopify.com/admin", Method: "GET"})
		}, FilterPlaceholder},
	}
	for _, tc := range junk {
		id, err := tc.run()
		if !IsAssetFiltered(err) {
			t.Fatalf("%s 应被质量闸门拒收，实际 id=%d err=%v", tc.name, id, err)
		}
		var fe *FilteredAssetError
		if !asFilteredReason(err, tc.want, &fe) {
			t.Fatalf("%s 的拒收原因应为 %s，实际 %v", tc.name, tc.want, err)
		}
	}

	if after := as.CountTotal(); after != before {
		t.Fatalf("垃圾数据不应入库：before=%d after=%d", before, after)
	}

	// 不进 assets，就意味着空间镜像触发器也不会记录它们。
	var mirrored int
	if err := d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=$1 AND (title LIKE '%foo.invalid%' OR title LIKE '%your-store%' OR title LIKE '%.preview.shop.app%' OR title LIKE '%tun.shopifykloud.com%')`, as.SpaceID()).Scan(&mirrored); err != nil {
		t.Fatal(err)
	}
	if mirrored != 0 {
		t.Fatalf("垃圾资产仍被镜像进空间：%d 条", mirrored)
	}

	// 真正的资产必须有空间记录（对照组）。
	var realMirrors int
	if err := d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=$1 AND kind='asset' AND title='hardware.shopify.com'`, as.SpaceID()).Scan(&realMirrors); err != nil {
		t.Fatal(err)
	}
	if realMirrors == 0 {
		t.Fatal("真实资产应被记录进空间")
	}

	// 台账：挡掉的每一条都要能解释。
	stats, err := as.FilteredCounts(ctxBG())
	if err != nil {
		t.Fatal(err)
	}
	if stats[FilterPlaceholder] < 3 || stats[FilterWildcardZon] < 2 || stats[FilterRandomToken] < 1 || stats[FilterEmptyShell] < 2 {
		t.Fatalf("过滤台账不完整: %v", stats)
	}
	list, err := as.ListFiltered(ctxBG(), FilterEmptyShell, 10)
	if err != nil || len(list) == 0 {
		t.Fatalf("空壳过滤明细缺失: %v %v", list, err)
	}
	for _, it := range list {
		if it.Hits <= 0 || it.Value == "" {
			t.Fatalf("台账行不完整: %+v", it)
		}
	}
}

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }
func ctxBG() context.Context  { return context.Background() }
func asFilteredReason(err error, want string, out **FilteredAssetError) bool {
	var fe *FilteredAssetError
	if !errors.As(err, &fe) || fe.Reason != want {
		return false
	}
	*out = fe
	return true
}
