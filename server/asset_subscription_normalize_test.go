package server

import (
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeSubscriptionAssetAliasesAndInference(t *testing.T) {
	cases := []struct {
		name       string
		in         subscriptionAsset
		wantType   string
		wantDomain string
		wantURL    string
	}{
		{name: "wildcard domain alias", in: subscriptionAsset{Type: " DOMAIN ", Domain: " *.Example.COM. "}, wantType: "subdomain", wantDomain: "example.com"},
		{name: "root alias", in: subscriptionAsset{Type: "rootdomain", Domain: "Example.org"}, wantType: "root_domain", wantDomain: "example.org"},
		{name: "host alias", in: subscriptionAsset{Type: "HOST", IP: "192.0.2.1"}, wantType: "ip"},
		{name: "url inferred", in: subscriptionAsset{URL: "Example.COM/a%2Fb/?x=1"}, wantType: "service", wantDomain: "example.com", wantURL: "http://example.com/a%2Fb/?x=1"},
		{name: "ipv6 inferred", in: subscriptionAsset{URL: "https://[2001:db8::1]:8443/path?q=x"}, wantType: "service", wantURL: "https://[2001:db8::1]:8443/path?q=x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeSubscriptionAsset(tc.in)
			if err != nil {
				t.Fatalf("normalize: %v", err)
			}
			if got.Type != tc.wantType || got.Domain != tc.wantDomain || tc.wantURL != "" && got.URL != tc.wantURL {
				t.Fatalf("got type=%q domain=%q url=%q; want type=%q domain=%q url=%q", got.Type, got.Domain, got.URL, tc.wantType, tc.wantDomain, tc.wantURL)
			}
			if got.Name == "" {
				t.Fatal("missing inferred name")
			}
		})
	}
}

func TestNormalizeSubscriptionAssetRejectsInvalidIdentityAndURL(t *testing.T) {
	cases := []subscriptionAsset{
		{Type: "ip", IP: "192.0.2.999"},
		{Type: "ip", IP: ""},
		{Type: "subdomain", Domain: ""},
		{Type: "root_domain", Domain: "127.0.0.1"},
		{Type: "service", URL: "ftp://example.com/"},
		{Type: "service", URL: "http://user:pass@example.com/"},
		{Type: "service", URL: "http://example.com:70000/"},
		{Type: "service", URL: "http://bad host/"},
		{Type: "service", Domain: "example.com", Port: 65536, ServiceName: "ssh"},
		{Type: "service", Domain: "example.com", Port: 22},
		{Type: "service", URL: "http://example.com/", Port: -1},
		{Type: "endpoint", URL: ""},
	}
	for _, input := range cases {
		if _, err := normalizeSubscriptionAsset(input); err == nil {
			t.Errorf("expected invalid asset to fail: %#v", input)
		}
	}
}

func TestSubscriptionAssetKeysAndServiceEquivalence(t *testing.T) {
	base, err := normalizeSubscriptionAsset(subscriptionAsset{Type: "service", URL: "http://[2001:db8::1]:80/a%2Fb/?q=one"})
	if err != nil {
		t.Fatal(err)
	}
	if key := subscriptionAssetKey(base); !strings.Contains(key, "[2001:db8::1]") || !strings.Contains(key, "/a%2Fb?q=one") {
		t.Fatalf("IPv6 canonical key lost URL components: %q", key)
	}
	plain, _ := normalizeSubscriptionAsset(subscriptionAsset{Type: "service", URL: "http://example.test/path/?a=1"})
	secure, _ := normalizeSubscriptionAsset(subscriptionAsset{Type: "service", URL: "https://example.test:443/path?a=1"})
	plainKeys := subscriptionServiceEquivalentKeys(plain)
	secureKeys := subscriptionServiceEquivalentKeys(secure)
	if !reflect.DeepEqual(plainKeys, secureKeys) {
		t.Fatalf("equivalence key sets differ:\n%v\n%v", plainKeys, secureKeys)
	}
	custom, _ := normalizeSubscriptionAsset(subscriptionAsset{Type: "service", URL: "https://example.test:8443/path?a=1"})
	customKeys := subscriptionServiceEquivalentKeys(custom)
	if len(customKeys) != 1 || customKeys[0] != "service:https://example.test:8443/path?a=1" {
		t.Fatalf("nonstandard port should not merge: %v", customKeys)
	}
	if subscriptionAssetKey(subscriptionAsset{Type: "ip", IP: "2001:0db8::1"}) != "ip:2001:db8::1" {
		t.Fatal("IPv6 IP key is not canonical")
	}
}
