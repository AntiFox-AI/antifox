package db

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAssetSpaceStoreBinding(t *testing.T) {
	d := &DB{}
	one := d.Assets()
	two := one.ForSpace(2)
	if one.SpaceID() != 1 || one.Companies().SpaceID() != 1 || d.Companies().SpaceID() != 1 {
		t.Fatal("historical stores must bind space 1")
	}
	if two.SpaceID() != 2 || two.Companies().SpaceID() != 2 || one.SpaceID() != 1 || two.DB().SpaceID() != 2 || two.DB().DB != d.DB {
		t.Fatal("ForSpace must return an independent immutable store with scoped companies")
	}
}

// Each integration test owns its schema; it never migrates or deletes the
// operator's data, and works independently of application startup wiring.
func assetSpaceTestDB(t *testing.T) *DB {
	t.Helper()
	conn, err := sql.Open("pgx", testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	if err := conn.Ping(); err != nil {
		conn.Close()
		t.Skipf("postgres unavailable: %v", err)
	}
	d := &DB{DB: conn}
	name := fmt.Sprintf("asset_space_test_%d", time.Now().UnixNano())
	if _, err := d.Exec(`CREATE SCHEMA "` + name + `"`); err != nil {
		d.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// name is generated above from a fixed prefix and a timestamp only.
		if _, err := d.Exec(`DROP SCHEMA "` + name + `" CASCADE`); err != nil {
			t.Error(err)
		}
		d.Close()
	})
	if _, err := d.Exec(`SET search_path TO "` + name + `"`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`
ALTER TABLE companies ADD COLUMN space_id BIGINT NOT NULL DEFAULT 1;
ALTER TABLE assets ADD COLUMN space_id BIGINT NOT NULL DEFAULT 1;
ALTER TABLE company_scope ADD COLUMN space_id BIGINT NOT NULL DEFAULT 1;
ALTER TABLE tasks ADD COLUMN space_id BIGINT NOT NULL DEFAULT 1;`); err != nil {
		t.Fatal(err)
	}
	if err := d.InitAssetSpacesSchema(); err != nil {
		t.Fatal(err)
	}
	if err := d.InitAssetSpacesSchema(); err != nil {
		t.Fatalf("idempotent migration: %v", err)
	}
	// Reapplying the old schema must not restore any global unique keys.
	if _, err := d.Exec(schemaSQL); err != nil {
		t.Fatal(err)
	}
	if err := d.InitAssetSpacesSchema(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`
ALTER TABLE assets ADD COLUMN IF NOT EXISTS priority TEXT;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS priority_score INTEGER;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS reviewed_at TIMESTAMPTZ;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS review_result TEXT;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS xss_scanned_at TIMESTAMPTZ;
ALTER TABLE assets ADD COLUMN IF NOT EXISTS xss_scan_result TEXT;`); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAssetSpacesIsolation(t *testing.T) {
	d := assetSpaceTestDB(t)
	a, b := d.AssetsForSpace(1), d.AssetsForSpace(2)
	ca, _, err := a.Companies().UpsertCompany("Same Company", "a.png")
	if err != nil {
		t.Fatal(err)
	}
	cb, _, err := b.Companies().UpsertCompany("Same Company", "b.png")
	if err != nil || ca == cb {
		t.Fatalf("company uniqueness across spaces: %d %d %v", ca, cb, err)
	}
	for _, pair := range []struct {
		s  *AssetStore
		id int64
	}{{a, ca}, {b, cb}} {
		if n, _, invalid, errs := pair.s.Companies().AddScope(pair.id, []string{"example.com", "192.0.2.0/24"}, "fixture"); n != 2 || invalid != 0 || len(errs) != 0 {
			t.Fatalf("scope: %d %d %v", n, invalid, errs)
		}
	}
	upserts := []struct {
		name string
		run  func(*AssetStore) (int64, error)
	}{
		{"root_domain", func(s *AssetStore) (int64, error) {
			return s.UpsertRootDomain(UpsertRootDomainReq{Domain: "example.com"})
		}},
		{"ip", func(s *AssetStore) (int64, error) { return s.UpsertIP(UpsertIPReq{IP: "192.0.2.1"}) }},
		{"subdomain", func(s *AssetStore) (int64, error) {
			return s.UpsertSubdomain(UpsertSubdomainReq{Domain: "www.example.com", RecordType: "A", RecordValue: []string{"192.0.2.1"}})
		}},
		{"app_bundle", func(s *AssetStore) (int64, error) {
			return s.UpsertApp(UpsertAppReq{Name: "Same App", BundleID: "com.example.app"})
		}},
		{"app_name", func(s *AssetStore) (int64, error) { return s.UpsertApp(UpsertAppReq{Name: "Same App"}) }},
		{"http", func(s *AssetStore) (int64, error) {
			return s.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://www.example.com", IP: "192.0.2.1"})
		}},
		{"other", func(s *AssetStore) (int64, error) {
			return s.UpsertOtherService(UpsertOtherServiceReq{Domain: "www.example.com", IP: "192.0.2.1", Port: 22, ServiceName: "ssh"})
		}},
		{"endpoint", func(s *AssetStore) (int64, error) {
			return s.UpsertEndpoint(UpsertEndpointReq{URL: "https://www.example.com/api", Method: "GET"})
		}},
	}
	var aIDs, bIDs []int64
	for _, tc := range upserts {
		t.Run(tc.name, func(t *testing.T) {
			x, err := tc.run(a)
			if err != nil {
				t.Fatal(err)
			}
			y, err := tc.run(b)
			if err != nil {
				t.Fatal(err)
			}
			if x == y {
				t.Fatal("cross-space upsert merged asset IDs")
			}
			x2, err := tc.run(a)
			if err != nil || x2 != x {
				t.Fatalf("same-space dedup: %d %d %v", x, x2, err)
			}
			aIDs = append(aIDs, x)
			bIDs = append(bIDs, y)
		})
	}
	if t.Failed() {
		t.FailNow()
	}
	if rows, err := a.GetByIDs(bIDs); err != nil || len(rows) != 0 {
		t.Fatalf("foreign GetByIDs: %d %v", len(rows), err)
	}
	if _, err := a.DeleteByIDs(append(append([]int64{}, aIDs...), bIDs...)); err == nil {
		t.Fatal("mixed-space delete must fail")
	}
	if rows, err := a.GetByIDs(aIDs); err != nil || len(rows) != 8 {
		t.Fatalf("failed delete must be atomic: %d %v", len(rows), err)
	}
	if c, err := a.Companies().GetCompany(cb); err != nil || c != nil {
		t.Fatalf("foreign company read: %v %v", c, err)
	}
	if _, err := a.UpsertApp(UpsertAppReq{Name: "foreign", CompanyID: &cb}); err == nil {
		t.Fatal("foreign company app insert accepted")
	}
	if n, _, _, errs := a.Companies().AddScope(cb, []string{"other.com"}, ""); n != 0 || len(errs) == 0 {
		t.Fatal("foreign scope insert accepted")
	}
	if err := a.Companies().DeleteCompany(cb); err == nil {
		t.Fatal("foreign company delete accepted")
	}
	if _, err := a.DeleteByCompanyID(cb); err == nil {
		t.Fatal("foreign company asset delete accepted")
	}
	if _, _, errs := a.Companies().UpdateScope(cb, nil, ""); len(errs) == 0 {
		t.Fatal("foreign scope replacement accepted")
	}
	for _, s := range []*AssetStore{a, b} {
		want := ca
		if s == b {
			want = cb
		}
		for _, input := range [][2]string{{"example.com", ""}, {"", "192.0.2.1"}} {
			id, err := s.Companies().ResolveCompany(input[0], input[1])
			if err != nil || id == nil || *id != want {
				t.Fatalf("resolve: %v %v", id, err)
			}
		}
		companies, err := s.Companies().ListCompanies()
		if err != nil || len(companies) != 1 || companies[0].ID != want || companies[0].AssetCount != 6 {
			t.Fatalf("company list/count: %+v %v", companies, err)
		}
	}
	if err := a.AppendIPPort("192.0.2.1", 8080, "private"); err != nil {
		t.Fatal(err)
	}
	if err := a.AppendIPBoundDomain("192.0.2.1", "private.example.com"); err != nil {
		t.Fatal(err)
	}
	ips, err := b.QueryByType("ip", 50, 0)
	if err != nil || len(ips) != 1 {
		t.Fatalf("ip: %v", err)
	}
	for _, p := range ips[0].OpenPorts {
		if p["service"] == "private" {
			t.Fatal("IP port side effect crossed spaces")
		}
	}
	for _, domain := range ips[0].BoundDomains {
		if domain == "private.example.com" {
			t.Fatal("IP domain side effect crossed spaces")
		}
	}
	if _, _, errs := a.Companies().UpdateScope(ca, []string{"other.com"}, ""); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := a.Companies().RecomputeAttribution(); err != nil {
		t.Fatal(err)
	}
	rows, err := b.QueryByCompany(cb, "", 100)
	if err != nil || len(rows) != 6 {
		t.Fatalf("recompute crossed spaces: %d %v", len(rows), err)
	}
	for _, dsl := range []string{"", "domain=example.com OR app_name==\"Same App\"", "domain=missing OR ip==192.0.2.1"} {
		rows, err := a.QueryDSL(dsl, "", 100, 0)
		if err != nil {
			t.Fatal(err)
		}
		n, err := a.CountDSL(dsl, "")
		if err != nil || n != len(rows) {
			t.Fatalf("DSL count mismatch: %d %d %v", n, len(rows), err)
		}
		for _, row := range rows {
			for _, foreign := range bIDs {
				if row.ID == foreign {
					t.Fatal("DSL OR escaped space predicate")
				}
			}
		}
	}
	counts, err := a.CountsByType()
	if err != nil || counts["app"] != 2 || counts["service"] != 2 {
		t.Fatalf("counts: %v %v", counts, err)
	}
	if _, err := d.Exec(`INSERT INTO assets(type,app_name,company_id,space_id) VALUES ('app','raw foreign company',$1,1)`, cb); err == nil {
		t.Fatal("database accepted a cross-space asset company reference")
	}
	if _, err := d.Exec(`INSERT INTO company_scope(company_id,kind,domain,raw,space_id) VALUES ($1,'domain','foreign.example','foreign.example',1)`, cb); err == nil {
		t.Fatal("database accepted a cross-space scope company reference")
	}
	if err := b.Companies().DeleteCompany(cb); err != nil {
		t.Fatal(err)
	}
	rows, err = b.GetByIDs(bIDs)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.CompanyID != nil {
			t.Fatal("company delete failed to clear attribution")
		}
	}
}

func TestAssetSpacesMigrationPreservesLegacy(t *testing.T) {
	d := assetSpaceTestDB(t)
	var companyID, assetID int64
	if err := d.QueryRow(`INSERT INTO companies(name,nkey) VALUES ('Legacy','legacy') RETURNING id`).Scan(&companyID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO assets(type,domain,root_domain,company_id) VALUES ('root_domain','legacy.example','legacy.example',$1) RETURNING id`, companyID).Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	// Recreate exactly the historical global keys with populated space-1 rows.
	if _, err := d.Exec(`ALTER TABLE companies ADD CONSTRAINT companies_nkey_key UNIQUE(nkey);
DROP INDEX uq_av2_root_domain;
CREATE UNIQUE INDEX uq_av2_root_domain ON assets(domain) WHERE type='root_domain';`); err != nil {
		t.Fatal(err)
	}
	if err := d.InitAssetSpacesSchema(); err != nil {
		t.Fatal(err)
	}
	if company, err := d.Companies().GetCompany(companyID); err != nil || company == nil {
		t.Fatalf("legacy company: %v %v", company, err)
	}
	if rows, err := d.Assets().GetByIDs([]int64{assetID}); err != nil || len(rows) != 1 {
		t.Fatalf("legacy asset: %d %v", len(rows), err)
	}
	otherCompany, _, err := d.CompaniesForSpace(2).UpsertCompany("Legacy", "")
	if err != nil || otherCompany == companyID {
		t.Fatalf("new company: %d %v", otherCompany, err)
	}
	otherAsset, err := d.AssetsForSpace(2).UpsertRootDomain(UpsertRootDomainReq{Domain: "legacy.example"})
	if err != nil || otherAsset == assetID {
		t.Fatalf("new asset: %d %v", otherAsset, err)
	}
}

func TestAssetSpacesTaskReferences(t *testing.T) {
	d := assetSpaceTestDB(t)
	var explorationID, taskID int64
	if err := d.QueryRow(`INSERT INTO explorations(goal) VALUES ('fixture') RETURNING id`).Scan(&explorationID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO tasks(description,goal,exploration_id,space_id) VALUES ('fixture','fixture',$1,2) RETURNING id`, explorationID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	a, b := d.AssetsForSpace(1), d.AssetsForSpace(2)
	if _, err := a.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://private.example.com", IP: "192.0.2.9", TaskID: taskID}); err == nil {
		t.Fatal("foreign task reference accepted")
	}
	if n, err := a.CountDSL("", ""); err != nil || n != 0 {
		t.Fatalf("foreign task caused side effects: %d %v", n, err)
	}
	id, err := b.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://private.example.com", IP: "192.0.2.9", TaskID: taskID})
	if err != nil || id == 0 {
		t.Fatalf("local task: %d %v", id, err)
	}
	rows, err := a.QueryByTask(taskID, "", 50)
	if err != nil || len(rows) != 0 {
		t.Fatalf("foreign task query leaked: %d %v", len(rows), err)
	}
	hosts, err := a.HostsForTask(taskID)
	if err != nil || len(hosts) != 0 {
		t.Fatalf("foreign hosts leaked: %v %v", hosts, err)
	}
	counts, err := a.CountsByTypeForTask(taskID)
	if err != nil || len(counts) != 0 {
		t.Fatalf("foreign task counts leaked: %v %v", counts, err)
	}
	companies, err := a.CompanyIDsForTask(taskID)
	if err != nil || len(companies) != 0 {
		t.Fatalf("foreign company IDs leaked: %v %v", companies, err)
	}
	if _, err := b.UpsertRootDomain(UpsertRootDomainReq{Domain: "legacy.example", TaskID: 999999}); err != nil {
		t.Fatalf("unbound historical task ID: %v", err)
	}
}

func TestAssetSpacesDomainDependencies(t *testing.T) {
	d := assetSpaceTestDB(t)
	a, b := d.AssetsForSpace(1), d.AssetsForSpace(2)
	var cb int64
	for _, store := range []*AssetStore{a, b} {
		company, _, err := store.Companies().UpsertCompany("Domain Dependencies", "")
		if err != nil {
			t.Fatal(err)
		}
		if store == b {
			cb = company
		}
		if _, _, _, errs := store.Companies().AddScope(company, []string{"example.com", "example.org", "example.net", "198.51.100.0/24"}, ""); len(errs) != 0 {
			t.Fatal(errs)
		}
	}
	if _, err := b.UpsertSubdomain(UpsertSubdomainReq{Domain: "only-b.example.com", RecordType: "A", RecordValue: []string{"198.51.100.8"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://only-b.example.org", IP: "198.51.100.9"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.UpsertOtherService(UpsertOtherServiceReq{Domain: "only-b.example.net", IP: "198.51.100.10", Port: 22, ServiceName: "ssh"}); err != nil {
		t.Fatal(err)
	}
	if n, err := a.CountDSL("", ""); err != nil || n != 0 {
		t.Fatalf("domain dependency escaped into legacy space: %d %v", n, err)
	}
	rows, err := b.QueryDSL("", "", 50, 0)
	if err != nil || len(rows) != 9 {
		t.Fatalf("missing domain dependencies: %d %v", len(rows), err)
	}
	for _, row := range rows {
		if row.CompanyID == nil || *row.CompanyID != cb {
			t.Fatalf("dependency has wrong company: %+v", row)
		}
	}
	counts, err := b.CountsByType()
	if err != nil || counts["root_domain"] != 3 || counts["ip"] != 3 || counts["subdomain"] != 1 || counts["service"] != 2 {
		t.Fatalf("dependency types: %v %v", counts, err)
	}
}

func TestAssetSpacesDependencySQLErrors(t *testing.T) {
	d := assetSpaceTestDB(t)
	b := d.AssetsForSpace(2)
	for _, kind := range []string{"root_domain", "ip"} {
		// kind comes only from the two fixed literals above.
		_, err := d.Exec(`CREATE OR REPLACE FUNCTION reject_asset_dependency() RETURNS trigger AS $$
BEGIN IF NEW.type = '` + kind + `' THEN RAISE EXCEPTION 'asset dependency fixture'; END IF; RETURN NEW; END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS reject_asset_dependency ON assets;
CREATE TRIGGER reject_asset_dependency BEFORE INSERT ON assets FOR EACH ROW EXECUTE FUNCTION reject_asset_dependency();`)
		if err != nil {
			t.Fatal(err)
		}
		calls := []func() (int64, error){
			func() (int64, error) {
				return b.UpsertSubdomain(UpsertSubdomainReq{Domain: kind + ".example.com", RecordType: "A", RecordValue: []string{"198.51.100.8"}})
			},
			func() (int64, error) {
				return b.UpsertHTTPService(UpsertHTTPServiceReq{URL: "https://" + kind + ".example.org", IP: "198.51.100.9"})
			},
			func() (int64, error) {
				return b.UpsertOtherService(UpsertOtherServiceReq{Domain: kind + ".example.net", IP: "198.51.100.10", Port: 22, ServiceName: "ssh"})
			},
		}
		for i, call := range calls {
			if _, err := call(); err == nil || !strings.Contains(err.Error(), "asset dependency fixture") {
				t.Fatalf("%s dependency SQL error swallowed by call %d: %v", kind, i, err)
			}
		}
	}
}
