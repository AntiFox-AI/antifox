package db

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func removalFixture(t *testing.T) (*DB, *AssetStore) {
	t.Helper()
	d := openIsolatedTestDB(t)
	if err := d.InitAssetExclusionsSchema(); err != nil {
		t.Fatal(err)
	}
	if err := d.InitAssetExclusionsSchema(); err != nil {
		t.Fatalf("idempotent exclusions migration: %v", err)
	}
	return d, d.AssetsForSpace(1)
}
func removalMustID(t *testing.T, id int64, err error) int64 {
	t.Helper()
	if err != nil || id <= 0 {
		t.Fatalf("seed asset: id=%d err=%v", id, err)
	}
	return id
}
func removalSeed(t *testing.T, as *AssetStore) {
	t.Helper()
	id, err := as.UpsertSubdomain(UpsertSubdomainReq{Domain: "www.sixjoy.com", RecordType: "A", RecordValue: []string{"192.0.2.10", "192.0.2.11"}})
	removalMustID(t, id, err)
	id, err = as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://www.sixjoy.com", IP: "192.0.2.10"})
	removalMustID(t, id, err)
	id, err = as.UpsertEndpoint(UpsertEndpointReq{URL: "https://www.sixjoy.com/api", Method: "POST", IP: "192.0.2.10", Params: []map[string]any{{"name": "id", "location": "body"}}})
	removalMustID(t, id, err)
	id, err = as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://keep.example.com", IP: "192.0.2.10"})
	removalMustID(t, id, err)
	id, err = as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "http://192.0.2.10:8080"})
	removalMustID(t, id, err)
	id, err = as.UpsertOtherService(UpsertOtherServiceReq{IP: "192.0.2.10", Port: 22, ServiceName: "ssh"})
	removalMustID(t, id, err)
	id, err = as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://sixjoy.com.evil.test/?next=sixjoy.com"})
	removalMustID(t, id, err)
}

func TestDomainRemovalBatchAndExclusions(t *testing.T) {
	d, as := removalFixture(t)
	ctx := context.Background()
	removalSeed(t, as)
	other, err := d.CreateSpace("other", "", "")
	if err != nil {
		t.Fatal(err)
	}
	foreign := d.AssetsForSpace(other.ID)
	id, err := foreign.UpsertRootDomain(UpsertRootDomainReq{Domain: "sixjoy.com"})
	foreignID := removalMustID(t, id, err)
	_, err = d.Exec(`INSERT INTO research_records(space_id,kind,title,source_asset_id,manually_edited) SELECT space_id,'note','manual note',id,true FROM assets WHERE type='endpoint' AND space_id=1`)
	if err != nil {
		t.Fatal(err)
	}
	req := DomainRemovalRequest{Domains: []string{"SIXJOY.COM.", "sixjoy.com"}, IPPolicy: "exclude"}
	preview, err := as.PreviewDomainRemoval(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if preview.RootCount != 1 || preview.SharedIPCount != 1 || preview.RelatedIPCount != 2 || preview.Counts["subdomain"] != 1 || preview.Counts["ip"] != 2 || preview.Counts["service"] != 3 || preview.Counts["endpoint"] != 1 {
		t.Fatalf("preview: %+v", preview)
	}
	before := as.CountTotal()
	if before < 8 {
		t.Fatalf("unexpected fixture count %d", before)
	}
	req.PreviewToken = preview.PreviewToken
	result, err := as.RemoveRootDomains(ctx, req, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != preview.Total || result.ExclusionsAdded != 1 || result.IPExclusionsAdded != 2 || as.CountTotal() != before-preview.Total {
		t.Fatalf("result: %+v", result)
	}
	kept, err := as.QueryDSL(`domain==keep.example.com`, "service", 10, 0)
	if err != nil || len(kept) != 1 {
		t.Fatalf("shared named service lost: %v %v", kept, err)
	}
	lookalike, err := as.QueryDSL(`domain==sixjoy.com.evil.test`, "service", 10, 0)
	if err != nil || len(lookalike) != 1 {
		t.Fatalf("suffix boundary violated: %v %v", lookalike, err)
	}
	foreignAssets, err := foreign.GetByIDs([]int64{foreignID})
	if err != nil || len(foreignAssets) != 1 {
		t.Fatal("cross-space deletion")
	}
	if _, err := as.UpsertSubdomain(UpsertSubdomainReq{Domain: "again.sixjoy.com", RecordType: "A", RecordValue: []string{"192.0.2.99"}}); !IsAssetExcluded(err) {
		t.Fatalf("recollection allowed: %v", err)
	}
	if _, err := as.UpsertIP(UpsertIPReq{IP: "192.0.2.10"}); !IsAssetExcluded(err) {
		t.Fatalf("excluded IP returned: %v", err)
	}
	// A named service on a deliberately excluded shared IP is not itself excluded.
	id, err = as.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://keep.example.com", IP: "192.0.2.10"})
	removalMustID(t, id, err)
	var mirrors, notes int
	if err = d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=1 AND title='manual note' AND source_asset_id IS NULL`).Scan(&notes); err != nil || notes != 1 {
		t.Fatalf("manual note lost: %d %v", notes, err)
	}
	if err = d.QueryRow(`SELECT count(*) FROM research_records WHERE space_id=1 AND NOT manually_edited AND kind IN ('asset','endpoint','parameter') AND title LIKE '%sixjoy.com%' AND title NOT LIKE '%evil.test%'`).Scan(&mirrors); err != nil || mirrors != 0 {
		t.Fatalf("removed mirrors left: %d %v", mirrors, err)
	}
	_, err = d.Exec(`INSERT INTO assets(space_id,type,domain,root_domain) VALUES(1,'subdomain','bypass.sixjoy.com','sixjoy.com')`)
	if !IsAssetExcluded(err) {
		t.Fatalf("direct SQL bypass: %v", err)
	}
	items, err := as.ListAssetExclusions(ctx)
	if err != nil || len(items) != 3 {
		t.Fatalf("rules: %v %v", items, err)
	}
	if n, err := as.DeleteAssetExclusions(ctx, "domain", []string{"sixjoy.com"}); err != nil || n != 1 {
		t.Fatalf("unexclude: %d %v", n, err)
	}
	id, err = as.UpsertRootDomain(UpsertRootDomainReq{Domain: "sixjoy.com"})
	removalMustID(t, id, err)
}

func TestDomainRemovalStalePreviewAndPolicies(t *testing.T) {
	for _, policy := range []string{"remove", "keep"} {
		t.Run(policy, func(t *testing.T) {
			_, as := removalFixture(t)
			ctx := context.Background()
			removalSeed(t, as)
			req := DomainRemovalRequest{Domains: []string{"sixjoy.com"}, IPPolicy: policy}
			preview, err := as.PreviewDomainRemoval(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			id, err := as.UpsertSubdomain(UpsertSubdomainReq{Domain: "late.sixjoy.com"})
			removalMustID(t, id, err)
			req.PreviewToken = preview.PreviewToken
			if _, err = as.RemoveRootDomains(ctx, req, "tester"); !errors.Is(err, ErrRemovalPreviewChanged) {
				t.Fatalf("stale preview accepted: %v", err)
			}
			preview, err = as.PreviewDomainRemoval(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			req.PreviewToken = preview.PreviewToken
			result, err := as.RemoveRootDomains(ctx, req, "tester")
			if err != nil {
				t.Fatal(err)
			}
			if policy == "keep" {
				if result.Counts["ip"] != 0 || result.IPUpdatedCount != 2 {
					t.Fatalf("keep policy: %+v", result)
				}
				ips, err := as.QueryByType("ip", 10, 0)
				if err != nil || len(ips) != 2 {
					t.Fatal("IPs were not kept", err)
				}
				for _, ip := range ips {
					for _, h := range ip.BoundDomains {
						if matchesRemovalRoot(h, map[string]bool{"sixjoy.com": true}) {
							t.Fatal("removed IP binding remained")
						}
					}
				}
			} else {
				// Without IP exclusion a retained root may recreate a shared IP.
				id, err := as.UpsertIP(UpsertIPReq{IP: "192.0.2.10", BoundDomains: []string{"keep.example.com"}})
				removalMustID(t, id, err)
			}
		})
	}
}

func TestDomainRemovalFilteredAndKeepModes(t *testing.T) {
	_, as := removalFixture(t)
	ctx := context.Background()
	for _, root := range []string{"sixjoy.com", "example.com", "example.net"} {
		id, err := as.UpsertRootDomain(UpsertRootDomainReq{Domain: root})
		removalMustID(t, id, err)
	}
	filtered, err := as.PreviewDomainRemoval(ctx, DomainRemovalRequest{Mode: "filtered", DSL: `domain==sixjoy.com OR domain==example.net`})
	if err != nil || filtered.RootCount != 2 {
		t.Fatalf("filtered: %+v %v", filtered, err)
	}
	keep, err := as.PreviewDomainRemoval(ctx, DomainRemovalRequest{Mode: "keep", Domains: []string{"example.com"}})
	if err != nil || !reflect.DeepEqual(filtered.Domains, keep.Domains) {
		t.Fatalf("keep complement: %+v %v", keep, err)
	}
	for _, req := range []DomainRemovalRequest{{}, {Mode: "unknown", Domains: []string{"example.com"}}, {Mode: "keep"}, {Mode: "remove", Domains: []string{"www.sixjoy.com"}}, {Mode: "filtered", DSL: `(domain==x`}, {Mode: "filtered", Domains: []string{"example.com"}}, {Domains: []string{"com"}}} {
		if _, err := as.PreviewDomainRemoval(ctx, req); err == nil {
			t.Fatalf("invalid request accepted: %+v", req)
		}
	}
}

func TestRemovalDomainNormalization(t *testing.T) {
	got, err := NormalizeRemovalDomains([]string{"SIXJOY.COM.", "sixjoy.com", "例子.com"})
	if err != nil || len(got) != 2 {
		t.Fatalf("normalized: %v %v", got, err)
	}
	for _, invalid := range []string{"com", "https://sixjoy.com", "www.sixjoy.com", "192.0.2.1", "*.sixjoy.com", "x.com%", "x.com_", "bad..com", "co.uk"} {
		if _, err := NormalizeRemovalDomains([]string{invalid}); err == nil {
			t.Error("accepted", invalid)
		}
	}
	for _, h := range []string{"sixjoy.com.evil.test", "notsixjoy.com", "https://other.test/?next=sixjoy.com"} {
		if matchesRemovalRoot(h, map[string]bool{"sixjoy.com": true}) {
			t.Error("overmatch", h)
		}
	}
	_ = fmt.Sprint(got)
}
