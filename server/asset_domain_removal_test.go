package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"antifox/db"
)

func domainRemovalFixture(t *testing.T) *spacesHTTPFixture {
	t.Helper()
	f := newSpacesHTTPFixture(t)
	f.h = f.s.Handler()
	return f
}

func TestAssetDomainRemovalHTTP(t *testing.T) {
	f := domainRemovalFixture(t)
	space := f.space("remove root branch")
	other := f.space("keep same root in other space")
	assets := f.s.m.pg.AssetsForSpace(space.ID)
	foreign := f.s.m.pg.AssetsForSpace(other.ID)

	subID, err := assets.UpsertSubdomain(db.UpsertSubdomainReq{Domain: "api.sixjoy.com", RecordType: "A", RecordValue: []string{"192.0.2.20"}})
	if err != nil {
		t.Fatal(err)
	}
	serviceID, err := assets.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://api.sixjoy.com", IP: "192.0.2.20"})
	if err != nil {
		t.Fatal(err)
	}
	endpointID, err := assets.UpsertEndpoint(db.UpsertEndpointReq{URL: "https://api.sixjoy.com/query", Method: "GET", IP: "192.0.2.20"})
	if err != nil {
		t.Fatal(err)
	}
	keepID, err := assets.UpsertHTTPService(db.UpsertHTTPServiceReq{URL: "https://api.keep-example.com", IP: "192.0.2.20"})
	if err != nil {
		t.Fatal(err)
	}
	for _, domain := range []string{"not-sixjoy.com", "sixjoy.com.cn"} {
		if _, err := assets.UpsertRootDomain(db.UpsertRootDomainReq{Domain: domain}); err != nil {
			t.Fatal(err)
		}
	}
	foreignID, err := foreign.UpsertSubdomain(db.UpsertSubdomainReq{Domain: "api.sixjoy.com", RecordType: "A", RecordValue: []string{"192.0.2.20"}})
	if err != nil {
		t.Fatal(err)
	}

	req := db.DomainRemovalRequest{Domains: []string{"SIXJOY.COM.", "sixjoy.com"}, Reason: "收集方向偏移"}
	var preview db.DomainRemovalResult
	f.do("POST", "/api/assets/root-domains/preview", space.ID, req, 200, &preview)
	if preview.RootCount != 1 || preview.Total != 5 || preview.Counts["root_domain"] != 1 || preview.Counts["subdomain"] != 1 || preview.Counts["service"] != 1 || preview.Counts["endpoint"] != 1 || preview.Counts["ip"] != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	if preview.SharedIPCount != 1 || preview.RelatedIPCount != 1 || !preview.ExcludeFuture || preview.IPPolicy != "remove" || len(preview.PreviewToken) != 64 {
		t.Fatalf("missing default policy or preview token: %+v", preview)
	}
	before := assets.CountTotal()
	if rules, err := assets.ListAssetExclusions(context.Background()); err != nil || len(rules) != 0 {
		t.Fatalf("preview changed exclusion rules: %v %v", rules, err)
	}

	// A valid preview from one space must not authorize removal in another.
	req.PreviewToken = preview.PreviewToken
	f.do("POST", "/api/assets/root-domains/remove", other.ID, req, 409, nil)
	var removed db.DomainRemovalResult
	f.do("POST", "/api/assets/root-domains/remove", space.ID, req, 200, &removed)
	if removed.Total != preview.Total || removed.ExclusionsAdded != 1 || assets.CountTotal() != before-preview.Total {
		t.Fatalf("unexpected removal: %+v, before=%d after=%d", removed, before, assets.CountTotal())
	}
	got, err := assets.GetByIDs([]int64{subID, serviceID, endpointID})
	if err != nil || len(got) != 0 {
		t.Fatalf("removed asset branch remains: %+v %v", got, err)
	}
	for _, tc := range []struct {
		store *db.AssetStore
		id    int64
	}{{assets, keepID}, {foreign, foreignID}} {
		got, err := tc.store.GetByIDs([]int64{tc.id})
		if err != nil || len(got) != 1 {
			t.Fatalf("unrelated asset removed: id=%d got=%v err=%v", tc.id, got, err)
		}
	}
	if err := assets.CheckAssetAllowed(context.Background(), "https://api.sixjoy.com/path"); !db.IsAssetExcluded(err) {
		t.Fatalf("removed root not excluded: %v", err)
	}
	for _, domain := range []string{"not-sixjoy.com", "sixjoy.com.cn", "sixjoy.com.evil.test"} {
		if err := assets.CheckAssetAllowed(context.Background(), domain); err != nil {
			t.Fatalf("domain boundary incorrectly blocked %s: %v", domain, err)
		}
	}

	var rules struct {
		Items []db.AssetExclusion `json:"items"`
	}
	f.do("GET", "/api/assets/root-domain-exclusions", space.ID, nil, 200, &rules)
	if len(rules.Items) != 1 || rules.Items[0].Value != "sixjoy.com" || rules.Items[0].Reason != req.Reason || rules.Items[0].CreatedBy == "" {
		t.Fatalf("missing exclusion provenance: %+v", rules)
	}
	var foreignRules struct {
		Items []db.AssetExclusion `json:"items"`
	}
	f.do("GET", "/api/assets/root-domain-exclusions", other.ID, nil, 200, &foreignRules)
	if foreignRules.Items == nil || len(foreignRules.Items) != 0 {
		t.Fatalf("rules leaked across spaces: %+v", foreignRules)
	}
	var deleted struct {
		Deleted int `json:"deleted"`
	}
	removeRule := map[string]any{"kind": "domain", "values": []string{"sixjoy.com"}}
	f.do("DELETE", "/api/assets/root-domain-exclusions", other.ID, removeRule, 200, &deleted)
	if deleted.Deleted != 0 {
		t.Fatal("deleting another space's rule succeeded")
	}
	f.do("DELETE", "/api/assets/root-domain-exclusions", space.ID, removeRule, 200, &deleted)
	if deleted.Deleted != 1 {
		t.Fatalf("deleted rules=%d", deleted.Deleted)
	}
	if err := assets.CheckAssetAllowed(context.Background(), "sixjoy.com"); err != nil {
		t.Fatalf("removed exclusion still active: %v", err)
	}
	if got := assets.CountTotal(); got != before-preview.Total {
		t.Fatalf("deleting a rule unexpectedly restored assets: %d", got)
	}
	var auditCount int
	if err := f.s.m.pg.QueryRow(`SELECT count(*) FROM audit_logs WHERE category='asset' AND action IN ('remove_root_domains','delete_exclusions') AND (detail->>'space_id')::bigint=$1`, space.ID).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("missing mutation audits: count=%d err=%v", auditCount, err)
	}
}

func TestAssetDomainRemovalHTTPRejectsStaleAndInvalidRequests(t *testing.T) {
	f := domainRemovalFixture(t)
	space := f.space("preview validation")
	assets := f.s.m.pg.AssetsForSpace(space.ID)
	if _, err := assets.UpsertRootDomain(db.UpsertRootDomainReq{Domain: "stale-example.com"}); err != nil {
		t.Fatal(err)
	}
	req := db.DomainRemovalRequest{Domains: []string{"stale-example.com"}}
	var preview db.DomainRemovalResult
	f.do("POST", "/api/assets/root-domains/preview", space.ID, req, 200, &preview)
	if _, err := assets.UpsertSubdomain(db.UpsertSubdomainReq{Domain: "new.stale-example.com"}); err != nil {
		t.Fatal(err)
	}
	req.PreviewToken = preview.PreviewToken
	f.do("POST", "/api/assets/root-domains/remove", space.ID, req, 409, nil)
	if got := assets.CountTotal(); got != 2 {
		t.Fatalf("stale confirmation changed assets: %d", got)
	}
	for _, body := range []any{
		map[string]any{"domains": req.Domains, "mode": "everything"},
		map[string]any{"domains": req.Domains, "ip_policy": "recursive"},
		map[string]any{"domains": []string{"https://stale-example.com"}},
		map[string]any{"domains": req.Domains, "space_id": space.ID},
	} {
		f.do("POST", "/api/assets/root-domains/preview", space.ID, body, 400, nil)
	}
	f.do("POST", "/api/assets/root-domains/remove", space.ID, db.DomainRemovalRequest{Domains: req.Domains}, 400, nil)
	f.do("POST", "/api/assets/root-domains/preview", 0, req, 400, nil)
	f.do("DELETE", "/api/assets/root-domain-exclusions", space.ID, map[string]any{"kind": "unknown", "values": req.Domains}, 400, nil)
	f.do("DELETE", "/api/assets/root-domain-exclusions", space.ID, map[string]any{"kind": "domain", "values": []string{}}, 400, nil)
}

func TestAssetDomainRemovalHTTPPermissions(t *testing.T) {
	f := domainRemovalFixture(t)
	space := f.space("removal permissions")
	if _, err := f.s.m.pg.AssetsForSpace(space.ID).UpsertRootDomain(db.UpsertRootDomainReq{Domain: "permission-example.com"}); err != nil {
		t.Fatal(err)
	}
	req := db.DomainRemovalRequest{Domains: []string{"permission-example.com"}}
	viewer := f.userToken("removal-viewer", []string{db.RBACRoleViewer})
	f.request(viewer, "POST", "/api/assets/root-domains/preview", space.ID, req, 200, nil)
	f.request(viewer, "GET", "/api/assets/root-domain-exclusions", space.ID, nil, 200, nil)
	f.request(viewer, "POST", "/api/assets/root-domains/remove", space.ID, req, 403, nil)
	f.request(viewer, "DELETE", "/api/assets/root-domain-exclusions", space.ID, map[string]any{"kind": "domain", "values": req.Domains}, 403, nil)
	role := "asset-write-without-delete"
	if _, err := f.s.m.pg.UpsertRBACRole(role, role, "", db.RBACScopeAll, []string{"asset:read", "asset:write"}); err != nil {
		t.Fatal(err)
	}
	writer := f.userToken("removal-writer", []string{role})
	f.request(writer, "POST", "/api/assets/root-domains/remove", space.ID, req, 403, nil)
	f.request(writer, "DELETE", "/api/assets/root-domain-exclusions", space.ID, map[string]any{"kind": "domain", "values": req.Domains}, 403, nil)
	f.request("", "POST", "/api/assets/root-domains/preview", space.ID, req, 401, nil)
}

func TestDomainRemovalJSONRejectsAmbiguousBody(t *testing.T) {
	for _, body := range []string{
		`null`, `[]`, ``, `{`, `{"domains":["sixjoy.com"]} {}`, `{"domains":["sixjoy.com"]} true`,
		`{"domains":["sixjoy.com"],"mode":"remove","mode":"keep"}`,
		`{"domains":["sixjoy.com"],"mode":"remove","Mode":"keep"}`,
		`{"domains":["sixjoy.com"],"unrecognized":true}`,
		`{"domains":"sixjoy.com"}`, `{"exclude_future":"false"}`,
		`{"reason":"` + strings.Repeat("a", maxDomainRemovalBody) + `"}`,
	} {
		t.Run(fmt.Sprintf("body-%d", len(body)), func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			var req db.DomainRemovalRequest
			if domainRemovalJSON(w, r, &req) || w.Code != http.StatusBadRequest {
				t.Fatalf("ambiguous JSON accepted: size=%d code=%d", len(body), w.Code)
			}
		})
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"domains":["sixjoy.com"],"exclude_future":false}`))
	var req db.DomainRemovalRequest
	if !domainRemovalJSON(w, r, &req) || req.ExcludeFuture == nil || *req.ExcludeFuture {
		t.Fatal("valid request or explicit false flag was lost")
	}
}

func TestDomainRemovalPermissionMapping(t *testing.T) {
	for _, tc := range []struct{ method, path, permission string }{
		{"POST", "/api/assets/root-domains/preview", "asset:read"},
		{"POST", "/api/assets/root-domains/remove", "asset:delete"},
		{"GET", "/api/assets/root-domain-exclusions", "asset:read"},
		{"DELETE", "/api/assets/root-domain-exclusions", "asset:delete"},
	} {
		if got := permissionForRequest(tc.method, tc.path); got != tc.permission {
			t.Errorf("%s %s permission=%s want=%s", tc.method, tc.path, got, tc.permission)
		}
	}
}

func TestDomainRemovalErrorStatuses(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{fmt.Errorf("wrapped: %w", db.ErrRemovalPreviewChanged), 409},
		{fmt.Errorf("wrapped: %w", &db.RemovalValidationError{Message: "invalid mode"}), 400},
		{fmt.Errorf("internal failure"), 500},
	} {
		w := httptest.NewRecorder()
		domainRemovalError(w, tc.err)
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != tc.code {
			t.Fatalf("status=%d want=%d body=%v err=%v", w.Code, tc.code, body, err)
		}
	}
}
