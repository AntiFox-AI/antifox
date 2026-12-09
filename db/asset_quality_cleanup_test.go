package db

import (
	"errors"
	"testing"
)

// 存量清理必须与入库闸门同尺子：只清确定性垃圾，真实资产与人工记录一条不动。
func TestQualityCleanupPreviewAndExecute(t *testing.T) {
	d, as, _ := testSetup(t)
	ctx := ctxBG()

	realRoot, err := as.UpsertRootDomain(UpsertRootDomainReq{Domain: "shopify.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertSubdomain(UpsertSubdomainReq{Domain: "hardware.shopify.com", RecordType: "A", RecordValue: []string{"203.0.113.9"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpsertHTTPService(UpsertHTTPServiceReq{
		URL: "https://hardware.shopify.com/", StatusCode: intPtr(200), ContentLength: int64Ptr(48213), PageTitle: "Hardware",
	}); err != nil {
		t.Fatal(err)
	}

	// 存量垃圾用直接 SQL 造出来（绕过闸门，模拟闸门上线前的数据）。
	mustExec := func(q string, args ...any) int64 {
		var id int64
		if err := d.QueryRow(q+" RETURNING id", args...).Scan(&id); err != nil {
			t.Fatalf("%v (%s)", err, q)
		}
		return id
	}
	junkWild := mustExec(`INSERT INTO assets(space_id,type,domain,root_domain,record_type) VALUES($1,'subdomain','a.preview.shop.app','shop.app','A')`, as.SpaceID())
	junkPlace := mustExec(`INSERT INTO assets(space_id,type,domain,root_domain) VALUES($1,'subdomain','your-store.myshopify.com','myshopify.com')`, as.SpaceID())
	junkShell := mustExec(`INSERT INTO assets(space_id,type,url,domain,status_code,content_length) VALUES($1,'service','https://dead.shopifycloud.com/','dead.shopifycloud.com',404,146)`, as.SpaceID())
	// 人工编辑过的镜像：清理时必须保留并解除关联。
	manual := mustExec(`INSERT INTO research_records(space_id,kind,title,source_asset_id,manually_edited) VALUES($1,'asset','人工笔记',$2,true)`, as.SpaceID(), junkWild)
	// 孤儿镜像：指向已经不存在的资产。
	mustExec(`INSERT INTO research_records(space_id,kind,title,source_asset_id) VALUES($1,'asset','孤儿镜像',999999)`, as.SpaceID())

	preview, err := as.PreviewQualityCleanup(ctx, QualityCleanupRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Counts[FilterWildcardZon] != 1 || preview.Counts[FilterPlaceholder] != 1 || preview.Counts[FilterEmptyShell] != 1 {
		t.Fatalf("分项计数不对: %+v", preview.Counts)
	}
	if preview.Total != 3 || preview.OrphanMirrors != 1 || len(preview.PreviewToken) != 64 {
		t.Fatalf("预览结果不对: %+v", preview)
	}
	if len(preview.Samples[FilterWildcardZon]) == 0 {
		t.Fatalf("缺少样本: %+v", preview.Samples)
	}
	// 预览绝不删数据。
	var before int
	if err := d.QueryRow(`SELECT count(*) FROM assets WHERE space_id=$1`, as.SpaceID()).Scan(&before); err != nil {
		t.Fatal(err)
	}
	// 真实资产 4 条（根域/子域/服务 + 子域解析出的 IP）+ 垃圾 3 条。
	if before != 7 {
		t.Fatalf("预览不应改动数据，资产数=%d", before)
	}

	// 无令牌 / 错误令牌必须拒绝。
	if _, err := as.CleanupQuality(ctx, QualityCleanupRequest{}, "tester"); err == nil {
		t.Fatal("无令牌不应执行")
	}
	bad := QualityCleanupRequest{PreviewToken: "0000000000000000000000000000000000000000000000000000000000000000"}
	if _, err := as.CleanupQuality(ctx, bad, "tester"); !errors.Is(err, ErrRemovalPreviewChanged) {
		t.Fatalf("错误令牌应 409，实际 %v", err)
	}

	result, err := as.CleanupQuality(ctx, QualityCleanupRequest{PreviewToken: preview.PreviewToken}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 3 {
		t.Fatalf("执行结果不对: %+v", result)
	}

	// 三条垃圾资产消失，真实资产仍在。
	var junkLeft, realLeft int
	_ = d.QueryRow(`SELECT count(*) FROM assets WHERE space_id=$1 AND id = ANY($2::bigint[])`,
		as.SpaceID(), marshalInt64Array([]int64{junkWild, junkPlace, junkShell})).Scan(&junkLeft)
	_ = d.QueryRow(`SELECT count(*) FROM assets WHERE space_id=$1 AND id=$2`, as.SpaceID(), realRoot).Scan(&realLeft)
	if junkLeft != 0 || realLeft != 1 {
		t.Fatalf("清理范围错误：垃圾剩 %d，真实剩 %d", junkLeft, realLeft)
	}

	// 人工记录保留且解除关联；孤儿镜像被清掉。
	var manualCount, orphanCount int
	_ = d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=$1 AND id=$2 AND source_asset_id IS NULL`, as.SpaceID(), manual).Scan(&manualCount)
	_ = d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=$1 AND title='孤儿镜像'`, as.SpaceID()).Scan(&orphanCount)
	if manualCount != 1 || orphanCount != 0 {
		t.Fatalf("镜像清理错误：人工=%d 孤儿=%d", manualCount, orphanCount)
	}

	// 清理后再预览应为空，令牌可复算。
	again, err := as.PreviewQualityCleanup(ctx, QualityCleanupRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Total != 0 || again.OrphanMirrors != 0 {
		t.Fatalf("应已清空: %+v", again)
	}
}
