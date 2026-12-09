package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moejs"
)

func TestCollectSubscriptionAssetsResultShapesAndHostHTTP(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/assets" {
			t.Errorf("request path=%q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("authorization header missing")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"assets": []any{map[string]any{"type": "service", "url": "https://example.test/a?x=1"}}})
	}))
	defer server.Close()
	for _, tc := range []struct {
		name   string
		source string
	}{
		{name: "array", source: `export function collect() { const c = host.config(); const r = host.http({url:c.base_url + "/assets", headers:{Authorization:"Bearer " + c.token}}); return JSON.parse(r.body).assets; }`},
		{name: "wrapper", source: `export function collect() { const c = host.config(); const r = host.http({url:c.base_url + "/assets", headers:{Authorization:"Bearer " + c.token}}); return {assets: JSON.parse(r.body).assets}; }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := map[string]any{"source": tc.source, "base_url": server.URL, "token": "secret-token"}
			assets, logs, err := collectSubscriptionAssets(context.Background(), "custom", cfg)
			if err != nil {
				t.Fatalf("collectSubscriptionAssets: %v; logs=%v", err, logs)
			}
			if len(assets) != 1 || assets[0].URL != "https://example.test/a?x=1" {
				t.Fatalf("assets = %#v", assets)
			}
		})
	}
}

func TestCollectSubscriptionAssetsBoundsLogsAndSource(t *testing.T) {
	assets, logs, err := collectSubscriptionAssets(context.Background(), "custom", map[string]any{
		"token":  "top-secret-token",
		"source": `export function collect() { host.log("credential", host.config().token); for (let i=0;i<250;i++) host.log("line", i); return Array.from({length:5005}, (_,i)=>({type:"ip",ip:"192.0.2." + (i%250+1)})); }`,
	})
	if err != nil {
		t.Fatalf("collect: %v", err)
	}
	if len(assets) != subscriptionMaxAssets {
		t.Fatalf("got %d assets; want cap %d", len(assets), subscriptionMaxAssets)
	}
	if len(logs) != subscriptionMaxLogLines {
		t.Fatalf("got %d logs; want cap %d", len(logs), subscriptionMaxLogLines)
	}
	for _, line := range logs {
		if strings.Contains(line, "top-secret-token") {
			t.Fatalf("secret leaked in log %q", line)
		}
		if len([]rune(line)) > subscriptionMaxLogLineRunes+1 {
			t.Fatalf("log line over cap: %d runes", len([]rune(line)))
		}
	}
	if _, _, err := collectSubscriptionAssets(context.Background(), "custom", map[string]any{"source": "x" + strings.Repeat(" ", subscriptionMaxSource)}); err == nil {
		t.Fatal("expected source size error")
	}
}

func TestCollectSubscriptionAssetsInterruptsAndRejectsDynamicCode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, _, err := collectSubscriptionAssets(ctx, "custom", map[string]any{"source": `export function collect() { while (true) {} }`})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "deadline") {
		t.Fatalf("expected deadline interrupt, got %v", err)
	}
	_, _, err = collectSubscriptionAssets(context.Background(), "custom", map[string]any{"source": `export function collect() { return eval("1+1"); }`})
	if err == nil {
		t.Fatal("expected eval to be disabled")
	}
}

func TestSubscriptionPluginCatalogAndCustomExportContract(t *testing.T) {
	plugins := assetSubscriptionPlugins()
	if len(plugins) != 10 {
		t.Fatalf("got %d plugins; want 10", len(plugins))
	}
	for _, plugin := range plugins {
		if !plugin.Builtin || plugin.Key == "" || plugin.DefaultConfig == nil {
			t.Errorf("incomplete plugin definition: %#v", plugin)
		}
		if plugin.Key != "custom" {
			source, err := subscriptionPluginSource(plugin.Key, nil)
			if err != nil {
				t.Errorf("source for %s: %v", plugin.Key, err)
			} else if _, err := moejs.Compile(plugin.Key+".js", source); err != nil {
				t.Errorf("compile source for %s: %v", plugin.Key, err)
			}
		}
	}
	if _, err := subscriptionPluginSource("missing", nil); err == nil {
		t.Fatal("unknown plugin accepted")
	}
	_, _, err := collectSubscriptionAssets(context.Background(), "custom", map[string]any{"source": `function collect() { return []; }`})
	if err == nil {
		t.Fatal("custom source without export must fail")
	}
}

func TestSubscriptionHostHTTPRejectsUnsupportedURLsAndCapsBody(t *testing.T) {
	for _, raw := range []string{"file:///etc/passwd", "ftp://example.test/", "http://user:pass@example.test/", "http://example.test:99999/", "http://bad host/"} {
		if _, err := validateSubscriptionHTTPURL(raw); err == nil {
			t.Errorf("accepted invalid URL %q", raw)
		}
	}
	if _, err := validateSubscriptionHTTPURL("https://[2001:db8::1]:443/a?q=1"); err != nil {
		t.Fatalf("valid IPv6 URL rejected: %v", err)
	}
	large := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, subscriptionMaxHTTPBody+1))
	}))
	defer large.Close()
	host := &subscriptionRuntimeHost{ctx: context.Background(), config: map[string]any{}}
	if _, err := host.doHTTP(map[string]any{"url": large.URL}); err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("expected response body cap error, got %v", err)
	}
}
