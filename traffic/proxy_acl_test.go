package traffic

import "testing"

func TestProxyClientTrusted(t *testing.T) {
	// loopback + private/Docker ranges are admitted (so sandbox containers + host reach it)
	for _, ra := range []string{"127.0.0.1:5000", "[::1]:5000", "172.17.0.3:40000", "192.168.65.1:40000", "10.1.2.3:5000"} {
		if !proxyClientTrusted(ra) {
			t.Errorf("proxyClientTrusted(%q) = false, want true", ra)
		}
	}
	// public addresses + garbage are denied (so a 0.0.0.0 bind is not an open internet relay)
	for _, ra := range []string{"8.8.8.8:5000", "203.0.113.7:5000", "garbage"} {
		if proxyClientTrusted(ra) {
			t.Errorf("proxyClientTrusted(%q) = true, want false", ra)
		}
	}
}
