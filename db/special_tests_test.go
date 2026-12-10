package db

import (
	"testing"
)

func TestSpecialTestCRUDAndAssets(t *testing.T) {
	d := openIsolatedTestDB(t)

	created, err := d.CreateSpecialTest(&SpecialTest{
		Name: "NemesIIS 排查", VulnName: "NemesIIS", Severity: "high",
		ScopeSyntax: "example.com\n*.corp.example.com\n!test.example.com",
		Collectors: []SpecialTestCollector{
			{Plugin: "fofa", Config: map[string]any{"api_key": "x"}, QueryTemplate: `domain="{{root_domain}}"`, Enabled: true},
			{Plugin: "hunter", Config: map[string]any{"api_key": "y"}, QueryTemplate: `domain="{{root_domain}}"`, Enabled: true},
			{Plugin: "quake", Config: map[string]any{}, QueryTemplate: `domain: "{{root_domain}}"`, Enabled: false},
		},
		POCKind:   "python",
		POCConfig: map[string]any{"input_mode": "url"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ID <= 0 || created.Status != "draft" || created.Concurrency != 8 {
		t.Fatalf("unexpected created defaults: %+v", created)
	}
	if len(created.Collectors) != 3 {
		t.Fatalf("expected 3 collectors, got %+v", created.Collectors)
	}
	// 单数据源兼容字段应同步到第一个启用项（fofa）。
	if created.CollectorPlugin != "fofa" || created.CollectorQueryTemplate == "" {
		t.Fatalf("legacy fields not synced: %+v", created)
	}

	got, err := d.GetSpecialTest(created.ID)
	if err != nil || got == nil {
		t.Fatalf("get: %v %v", got, err)
	}
	if len(got.Collectors) != 3 || got.Collectors[1].Plugin != "hunter" {
		t.Fatalf("collectors not round-tripped: %+v", got.Collectors)
	}
	if got.CollectorQueryTemplate == "" || got.POCConfig["input_mode"] != "url" {
		t.Fatalf("json/config not round-tripped: %+v", got)
	}

	got.Name = "NemesIIS 专项 v2"
	updated, err := d.UpdateSpecialTest(got)
	if err != nil || updated.Name != "NemesIIS 专项 v2" {
		t.Fatalf("update: %+v %v", updated, err)
	}

	// 资产：host 级去重
	for _, a := range []*SpecialTestAsset{
		{AssetKey: "a.example.com", Host: "a.example.com", RootDomain: "example.com", Source: "upload"},
		{AssetKey: "a.example.com", Host: "a.example.com", RootDomain: "example.com", Source: "upload"},
		{AssetKey: "b.example.com:8080", Host: "b.example.com", Port: 8080, RootDomain: "example.com", Source: "upload"},
	} {
		if _, err := d.InsertSpecialAsset(created.ID, a, true); err != nil {
			t.Fatalf("insert asset: %v", err)
		}
	}
	assets, total, err := d.ListSpecialAssets(created.ID, "", "", 50, 0)
	if err != nil {
		t.Fatalf("list assets: %v", err)
	}
	if total != 2 || len(assets) != 2 {
		t.Fatalf("expected 2 deduped assets, got total=%d len=%d", total, len(assets))
	}
	counts, _ := d.SpecialAssetCounts(created.ID)
	if counts["pending"] != 2 {
		t.Fatalf("expected 2 pending, got %+v", counts)
	}
	if err := d.MarkSpecialAssetRunning(assets[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateSpecialAssetResult(assets[0].ID, "hit", "https://a.example.com",
		map[string]any{"ran": true}, map[string]any{"verdict": "vuln"}, "special-tests/x/evidence/1"); err != nil {
		t.Fatal(err)
	}
	counts, _ = d.SpecialAssetCounts(created.ID)
	if counts["hit"] != 1 || counts["running"] != 0 {
		t.Fatalf("unexpected counts after result: %+v", counts)
	}

	// 候选 → 确认
	if err := d.InsertSpecialCandidates(created.ID, 1, []*SpecialTestCandidate{
		{TestID: created.ID, RunID: 1, AssetKey: "c.example.com", Host: "c.example.com", RootDomain: "example.com", Source: "collect", State: "new"},
		{TestID: created.ID, RunID: 1, AssetKey: "d.example.com", Host: "d.example.com", RootDomain: "example.com", Source: "collect", State: "excluded"},
	}); err != nil {
		t.Fatalf("insert candidates: %v", err)
	}
	cands, ctotal, err := d.ListSpecialCandidates(created.ID, "", 100, 0)
	if err != nil || ctotal != 2 || len(cands) != 2 {
		t.Fatalf("list candidates: total=%d err=%v", ctotal, err)
	}
	inserted, err := d.ConfirmSpecialCandidates(created.ID)
	if err != nil || inserted != 1 {
		t.Fatalf("confirm candidates: inserted=%d err=%v", inserted, err)
	}
	assets, total, _ = d.ListSpecialAssets(created.ID, "", "", 50, 0)
	if total != 3 {
		t.Fatalf("expected 3 assets after confirm, got %d", total)
	}

	// 运行批次
	run, err := d.CreateSpecialRun(created.ID, "scan", "manual", 3)
	if err != nil || run.ID <= 0 {
		t.Fatalf("create run: %+v %v", run, err)
	}
	if err := d.UpdateSpecialRunProgress(run.ID, 2, 1, 1, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishSpecialRun(run.ID, "finished", "done"); err != nil {
		t.Fatal(err)
	}
	runs, rtotal, err := d.ListSpecialRuns(created.ID, 10, 0)
	if err != nil || rtotal != 1 || len(runs) != 1 {
		t.Fatalf("list runs: total=%d err=%v", rtotal, err)
	}
	if runs[0].Status != "finished" || runs[0].Done != 2 {
		t.Fatalf("unexpected run: %+v", runs[0])
	}

	// 列表
	list, ltotal, err := d.ListSpecialTests("NemesIIS", 10, 0)
	if err != nil || ltotal != 1 || len(list) != 1 {
		t.Fatalf("list special tests: total=%d err=%v", ltotal, err)
	}
	if list[0].AssetTotal != 3 || list[0].AssetHit != 1 {
		t.Fatalf("unexpected list aggregates: %+v", list[0])
	}

	if err := d.DeleteSpecialTest(created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
}
