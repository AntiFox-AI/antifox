package db

import (
	"testing"
)

// 自定义请求头要能存、能读回，并且区分「没提供」和「显式清空」。
//
// 这个 PATCH 语义不是洁癖：旧客户端/脚本更新 profile 时不带 custom_headers 字段，
// 如果按 nil 直接写空，用户刚配好的头会被下一次保存悄悄抹掉。
func TestLLMProfileCustomHeadersRoundtrip(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	pid, err := d.SaveProfile(&LLMProfile{
		Name:   "t-headers",
		Format: "openai",
		Model:  "gpt-x",
		APIKey: "k",
		CustomHeaders: map[string]string{
			"X-Tenant-Id":   "acme",
			"HTTP-Referer":  "https://example.com",
			"X-Empty-Value": "",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, pid)

	got, err := d.ProfileByID(pid)
	if err != nil || got == nil {
		t.Fatalf("ProfileByID: %+v err=%v", got, err)
	}
	if len(got.CustomHeaders) != 3 {
		t.Fatalf("CustomHeaders = %#v, want 3 entries", got.CustomHeaders)
	}
	if got.CustomHeaders["X-Tenant-Id"] != "acme" {
		t.Fatalf("X-Tenant-Id = %q, want acme", got.CustomHeaders["X-Tenant-Id"])
	}
	// 空值必须存活：有些网关要求「头存在但值为空」。
	if v, ok := got.CustomHeaders["X-Empty-Value"]; !ok || v != "" {
		t.Fatalf("empty-valued header lost: %#v", got.CustomHeaders)
	}

	// nil = 没提供 → 保留已存值（模拟不带该字段的旧客户端）。
	got.Name = "t-headers-renamed"
	got.CustomHeaders = nil
	if _, err := d.SaveProfile(got); err != nil {
		t.Fatal(err)
	}
	after, err := d.ProfileByID(pid)
	if err != nil || after == nil {
		t.Fatalf("ProfileByID after nil update: %+v err=%v", after, err)
	}
	if after.Name != "t-headers-renamed" {
		t.Fatalf("name not updated: %q", after.Name)
	}
	if len(after.CustomHeaders) != 3 {
		t.Fatalf("nil on update wiped stored headers: %#v (want the 3 entries kept)", after.CustomHeaders)
	}

	// 空 map = 显式清空。
	after.CustomHeaders = map[string]string{}
	if _, err := d.SaveProfile(after); err != nil {
		t.Fatal(err)
	}
	cleared, err := d.ProfileByID(pid)
	if err != nil || cleared == nil {
		t.Fatalf("ProfileByID after clear: %+v err=%v", cleared, err)
	}
	if len(cleared.CustomHeaders) != 0 {
		t.Fatalf("empty map on update should clear, got %#v", cleared.CustomHeaders)
	}
}

// 列表接口不该把自定义头弄丢（用户要能回显自己配了什么）。
func TestLLMProfilesListIncludesCustomHeaders(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()

	pid, err := d.SaveProfile(&LLMProfile{
		Name: "t-headers-list", Format: "openai", Model: "gpt-x", APIKey: "k",
		CustomHeaders: map[string]string{"X-Tenant-Id": "acme"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, pid)

	list, err := d.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		if p.ID != pid {
			continue
		}
		if p.CustomHeaders["X-Tenant-Id"] != "acme" {
			t.Fatalf("ListProfiles lost custom headers: %#v", p.CustomHeaders)
		}
		return
	}
	t.Fatalf("profile %d not found in ListProfiles", pid)
}
