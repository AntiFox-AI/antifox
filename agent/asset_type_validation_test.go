package agent

import "testing"

// TestAssetTypeFieldMismatch 锁定「资产类型与字段内容必须自洽」这条护栏。
// 背景：腾讯那轮 1548 个 root_domain 里混进 206 条 IP / 非域名串，都是模型把扫描
// 到的 IP 当根域提交造成的。这里逐条钉住拒绝与放行的边界。
func TestAssetTypeFieldMismatch(t *testing.T) {
	cases := []struct {
		name    string
		typ     string
		item    assetInputItem
		wantErr bool
	}{
		// ── root_domain ──
		{"根域正常", "root_domain", assetInputItem{Domain: "example.com"}, false},
		{"根域带com.cn", "root_domain", assetInputItem{Domain: "example.com.cn"}, false},
		{"根域是IP", "root_domain", assetInputItem{Domain: "115.159.198.71"}, true},
		{"根域带协议", "root_domain", assetInputItem{Domain: "https://example.com"}, false}, // 归一化后合法
		{"根域带端口", "root_domain", assetInputItem{Domain: "example.com:8443"}, true},
		{"根域是子域", "root_domain", assetInputItem{Domain: "a.b.example.com"}, true},
		{"根域为空", "root_domain", assetInputItem{Domain: ""}, true},
		{"根域含路径", "root_domain", assetInputItem{Domain: "example.com/admin"}, true},

		// ── subdomain ──
		{"子域正常", "subdomain", assetInputItem{Domain: "api.example.com"}, false},
		{"子域是IP", "subdomain", assetInputItem{Domain: "119.29.82.26"}, true},
		{"子域为空", "subdomain", assetInputItem{Domain: ""}, true},

		// ── ip ──
		{"IP 正常", "ip", assetInputItem{IP: "42.193.189.3"}, false},
		{"IP 填了域名", "ip", assetInputItem{IP: "example.com"}, true},
		{"IP 为空", "ip", assetInputItem{IP: ""}, true},

		// ── service ──
		{"service 有 url", "service", assetInputItem{URL: "https://a.example.com/"}, false},
		{"service 有 service_name", "service", assetInputItem{ServiceName: "mysql"}, false},
		{"service 两者皆空", "service", assetInputItem{}, true},

		// ── 未校验的类型不拦 ──
		{"endpoint 不拦", "endpoint", assetInputItem{URL: "https://a.example.com/api/x"}, false},
	}

	for _, tc := range cases {
		got := assetTypeFieldMismatch(tc.typ, tc.item)
		if tc.wantErr && got == "" {
			t.Errorf("%s: 期望被拒绝，实际放行（type=%s item=%+v）", tc.name, tc.typ, tc.item)
		}
		if !tc.wantErr && got != "" {
			t.Errorf("%s: 期望放行，实际被拒：%s（type=%s item=%+v）", tc.name, got, tc.typ, tc.item)
		}
	}
}
