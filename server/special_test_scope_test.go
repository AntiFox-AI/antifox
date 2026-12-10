package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"antifox/db"
)

func TestParseSpecialScope(t *testing.T) {
	rules := parseSpecialScope("example.com, *.corp.example.com\n!test.example.com\n# comment\nexample.com")
	roots := specialScopeBases(rules, false)
	excl := specialScopeBases(rules, true)
	if len(roots) != 2 || roots[0] != "example.com" || roots[1] != "corp.example.com" {
		t.Fatalf("roots=%v", roots)
	}
	if len(excl) != 1 || excl[0] != "test.example.com" {
		t.Fatalf("excl=%v", excl)
	}
	if !hostInAnyBase("a.example.com", roots) || !hostInAnyBase("corp.example.com", roots) {
		t.Fatal("scope match failed")
	}
	if hostInAnyBase("evil-example.com", roots) {
		t.Fatal("suffix boundary broken")
	}
	if !hostInAnyBase("x.test.example.com", excl) {
		t.Fatal("exclusion match failed")
	}
}

func TestNormalizeSpecialHost(t *testing.T) {
	cases := []struct {
		in   string
		host string
		port int
	}{
		{"https://A.Example.com:8443/x?q=1", "a.example.com", 8443},
		{"a.example.com:8080", "a.example.com", 8080},
		{"b.example.com", "b.example.com", 0},
		{"1.2.3.4", "1.2.3.4", 0},
	}
	for _, c := range cases {
		h, p, _ := normalizeSpecialHost(c.in)
		if h != c.host || p != c.port {
			t.Fatalf("%q → host=%q port=%d, want %q %d", c.in, h, p, c.host, c.port)
		}
	}
	if specialAssetKey("a.example.com", 443) != "a.example.com" {
		t.Fatal("default port should be collapsed")
	}
	if specialAssetKey("a.example.com", 8080) != "a.example.com:8080" {
		t.Fatal("non-default port should be kept")
	}
}

func TestExtractJSONObjectAndHit(t *testing.T) {
	obj := extractJSONObject("[*] scanning...\n{\"hit\": true, \"evidence\": \"found\", \"title\": \"NemesIIS\"}\n")
	if obj == nil || obj["evidence"] != "found" {
		t.Fatalf("extract failed: %v", obj)
	}
	if !jsonHit(obj, map[string]any{}) {
		t.Fatal("expected hit")
	}
	obj2 := extractJSONObject(`{"verdict":"not_vuln"}`)
	if jsonHit(obj2, map[string]any{}) {
		t.Fatal("verdict not_vuln should not be a hit")
	}
	obj3 := extractJSONObject(`{"vuln":true}`)
	if !jsonHit(obj3, map[string]any{}) {
		t.Fatal("vuln:true should be a hit")
	}
}

func TestRunPythonPOCJSONMode(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "poc.py")
	if err := os.WriteFile(script, []byte("import json\nprint(json.dumps({'hit': True, 'evidence': 'banner matched', 'title': 'NemesIIS'}))\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	test := &db.SpecialTest{POCKind: "python", POCScriptPath: script, TimeoutMS: 5000, POCConfig: map[string]any{"input_mode": "url"}}
	asset := &db.SpecialTestAsset{Host: "example.com", RootDomain: "example.com"}
	out := (&Server{}).runPythonPOC(context.Background(), test, asset, "https://example.com")
	if out.Err != "" {
		t.Fatalf("unexpected err: %s", out.Err)
	}
	if !out.Hit || out.Title != "NemesIIS" || out.Evidence != "banner matched" {
		t.Fatalf("unexpected outcome: %+v", out)
	}
}

func TestRunPythonPOCExitCodeMode(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "poc.py")
	// 退出码 0 = 命中
	if err := os.WriteFile(script, []byte("import sys\nsys.exit(0)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	test := &db.SpecialTest{POCKind: "python", POCScriptPath: script, TimeoutMS: 5000,
		POCConfig: map[string]any{"output_mode": "exit_code", "exit_code_hit": 0}}
	asset := &db.SpecialTestAsset{Host: "example.com"}
	out := (&Server{}).runPythonPOC(context.Background(), test, asset, "https://example.com")
	if out.Err != "" || !out.Hit {
		t.Fatalf("exit_code mode expected hit, got %+v", out)
	}
}

func TestRunHTTPTemplatePOC(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "NemesIIS/1.0")
		_, _ = w.Write([]byte("<html>NemesIIS console</html>"))
	}))
	defer srv.Close()
	test := &db.SpecialTest{POCKind: "http_template", TimeoutMS: 5000, POCConfig: map[string]any{
		"method": "GET", "path": "/",
		"matchers": []any{
			map[string]any{"type": "status", "value": "200"},
			map[string]any{"type": "contains", "value": "NemesIIS"},
		},
		"match": "all",
	}}
	asset := &db.SpecialTestAsset{Host: "127.0.0.1"}
	out := (&Server{}).runHTTPTemplatePOC(context.Background(), test, asset, srv.URL)
	if out.Err != "" {
		t.Fatalf("unexpected err: %s", out.Err)
	}
	if !out.Hit {
		t.Fatalf("expected hit, got %+v", out)
	}
}

func TestEffectiveSpecialCollectors(t *testing.T) {
	// 多数据源：只取启用项，并允许把模板写在 config.query 里。
	multi := &db.SpecialTest{Collectors: []db.SpecialTestCollector{
		{Plugin: "FOFA ", Config: map[string]any{}, QueryTemplate: `domain="{{root_domain}}"`, Enabled: true},
		{Plugin: "hunter", Config: map[string]any{"query": `domain="{{root_domain}}"`}, Enabled: true},
		{Plugin: "quake", Config: map[string]any{}, QueryTemplate: "x", Enabled: false},
	}}
	got := effectiveSpecialCollectors(multi)
	if len(got) != 2 || got[0].Plugin != "fofa" || got[0].QueryTemplate == "" {
		t.Fatalf("unexpected collectors: %+v", got)
	}
	// 老数据：只有单数据源字段时回退成一条。
	legacy := &db.SpecialTest{CollectorPlugin: "fofa", CollectorConfig: map[string]any{"api_key": "x"}, CollectorQueryTemplate: `domain="{{root_domain}}"`}
	got = effectiveSpecialCollectors(legacy)
	if len(got) != 1 || got[0].Plugin != "fofa" || !got[0].Enabled {
		t.Fatalf("legacy fallback failed: %+v", got)
	}
	// 全部停用 → 0 条（调用方应报错）。
	none := &db.SpecialTest{Collectors: []db.SpecialTestCollector{{Plugin: "fofa", Enabled: false}}}
	if got := effectiveSpecialCollectors(none); len(got) != 0 {
		t.Fatalf("expected no enabled collectors, got %+v", got)
	}
}
