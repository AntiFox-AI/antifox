package server

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"antifox/db"
)

func normalizeSubscriptionAsset(a subscriptionAsset) (subscriptionAsset, error) {
	a.Type = strings.ToLower(strings.TrimSpace(a.Type))
	a.Domain = normalizeSubscriptionDomain(a.Domain)
	a.RootDomain = normalizeSubscriptionDomain(a.RootDomain)
	a.IP = strings.TrimSpace(a.IP)
	a.URL = strings.TrimSpace(a.URL)
	a.AppName = strings.TrimSpace(a.AppName)
	a.BundleID = strings.TrimSpace(a.BundleID)
	a.ServiceName = strings.ToLower(strings.TrimSpace(a.ServiceName))
	a.Method = strings.ToUpper(strings.TrimSpace(a.Method))
	a.RecordType = strings.ToUpper(strings.TrimSpace(a.RecordType))
	a.Name = strings.TrimSpace(a.Name)

	if a.Domain != "" && !validSubscriptionAssetHost(a.Domain) {
		return a, errors.New("domain is invalid")
	}
	if a.RootDomain != "" && !validSubscriptionAssetHost(a.RootDomain) {
		return a, errors.New("root_domain is invalid")
	}
	if a.IP != "" {
		ip := net.ParseIP(a.IP)
		if ip == nil {
			return a, errors.New("ip is invalid")
		}
		a.IP = ip.String()
	}
	if a.Port < 0 || a.Port > 65535 {
		return a, errors.New("port must be between 1 and 65535")
	}
	if a.StatusCode < 0 || a.StatusCode > 599 || a.StatusCode > 0 && a.StatusCode < 100 {
		return a, errors.New("status_code is invalid")
	}
	if a.ContentLength < 0 {
		return a, errors.New("content_length cannot be negative")
	}
	for i := range a.OpenPorts {
		if a.OpenPorts[i].Port < 1 || a.OpenPorts[i].Port > 65535 {
			return a, fmt.Errorf("open_ports[%d].port is invalid", i)
		}
		a.OpenPorts[i].Service = strings.ToLower(strings.TrimSpace(a.OpenPorts[i].Service))
	}
	for i := range a.BoundDomains {
		a.BoundDomains[i] = normalizeSubscriptionDomain(a.BoundDomains[i])
		if !validSubscriptionAssetHost(a.BoundDomains[i]) || net.ParseIP(a.BoundDomains[i]) != nil {
			return a, fmt.Errorf("bound_domains[%d] is invalid", i)
		}
	}
	for i := range a.Technologies {
		a.Technologies[i] = strings.TrimSpace(a.Technologies[i])
	}

	switch a.Type {
	case "host":
		a.Type = "ip"
	case "web", "http", "https", "url":
		a.Type = "service"
	case "domain":
		a.Type = "subdomain"
	case "root", "rootdomain":
		a.Type = "root_domain"
	}
	if a.Type == "" {
		switch {
		case a.URL != "":
			a.Type = "service"
		case a.AppName != "" || a.BundleID != "":
			a.Type = "app"
		case a.Domain != "":
			a.Type = "subdomain"
		case a.IP != "":
			a.Type = "ip"
		default:
			return a, errors.New("asset type and identity fields are required")
		}
	}

	if a.URL != "" {
		normalizedURL, parsed, err := normalizeSubscriptionAssetURL(a.URL)
		if err != nil {
			return a, fmt.Errorf("url is invalid: %w", err)
		}
		a.URL = normalizedURL
		host := parsed.Hostname()
		if ip := net.ParseIP(host); ip != nil {
			if a.IP == "" {
				a.IP = ip.String()
			}
		} else {
			if a.Domain == "" {
				a.Domain = normalizeSubscriptionDomain(host)
			}
			if !validSubscriptionAssetHost(a.Domain) {
				return a, errors.New("url host is invalid")
			}
		}
		if portText := parsed.Port(); portText != "" {
			port, _ := strconv.Atoi(portText)
			if a.Port != 0 && a.Port != port {
				return a, errors.New("port conflicts with url port")
			}
			a.Port = port
		} else if a.Port == 0 {
			a.Port = subscriptionDefaultPort(parsed.Scheme)
		}
	}

	switch a.Type {
	case "root_domain":
		if a.Domain == "" {
			a.Domain = a.RootDomain
		}
		if a.Domain == "" {
			return a, errors.New("root_domain asset requires domain or root_domain")
		}
		if net.ParseIP(a.Domain) != nil {
			return a, errors.New("root_domain must be a domain name")
		}
		if a.RootDomain == "" {
			a.RootDomain = a.Domain
		}
		a.Domain = a.RootDomain
	case "subdomain":
		if a.Domain == "" || net.ParseIP(a.Domain) != nil {
			return a, errors.New("subdomain asset requires a domain name")
		}
		if a.RootDomain == "" {
			a.RootDomain, _ = db.RootDomain(a.Domain)
		}
	case "ip":
		if a.IP == "" {
			return a, errors.New("ip asset requires ip")
		}
	case "app":
		if a.AppName == "" && a.BundleID != "" {
			a.AppName = a.BundleID
		}
		if a.AppName == "" {
			return a, errors.New("app asset requires app_name or bundle_id")
		}
	case "service":
		if a.URL != "" {
			// The normalized URL already enforces HTTP(S) and a valid host.
			break
		}
		if a.Port < 1 || a.Port > 65535 {
			return a, errors.New("non-http service requires a valid port")
		}
		if a.Domain == "" && a.IP == "" {
			return a, errors.New("non-http service requires domain or ip")
		}
		if a.ServiceName == "" {
			return a, errors.New("non-http service requires service_name")
		}
	case "endpoint":
		if a.URL == "" {
			return a, errors.New("endpoint asset requires url")
		}
		if a.Method == "" {
			a.Method = "GET"
		}
	default:
		return a, fmt.Errorf("unsupported asset type %q", a.Type)
	}

	if a.RootDomain == "" && a.Domain != "" {
		a.RootDomain, _ = db.RootDomain(a.Domain)
	}
	if a.Name == "" {
		switch {
		case a.URL != "":
			a.Name = a.URL
		case a.Domain != "":
			a.Name = a.Domain
		case a.IP != "":
			a.Name = a.IP
		case a.AppName != "":
			a.Name = a.AppName
		}
	}
	return a, nil
}

func normalizeSubscriptionDomain(value string) string {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "*.")
	value = strings.TrimSuffix(value, ".")
	return strings.ToLower(value)
}

func validSubscriptionAssetHost(host string) bool {
	if host == "" {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	return validSubscriptionHostname(host)
}

func normalizeSubscriptionAssetURL(raw string) (string, *url.URL, error) {
	input := strings.TrimSpace(raw)
	if input == "" {
		return "", nil, errors.New("empty URL")
	}
	if !strings.Contains(input, "://") {
		// A bare IPv6 address is ambiguous to net/url unless bracketed.
		beforePath := input
		if i := strings.IndexAny(beforePath, "/?#"); i >= 0 {
			beforePath = beforePath[:i]
		}
		if net.ParseIP(beforePath) != nil && strings.Contains(beforePath, ":") {
			rest := input[len(beforePath):]
			input = "http://[" + beforePath + "]" + rest
		} else {
			input = "http://" + input
		}
	}
	u, err := validateSubscriptionHTTPURL(input)
	if err != nil {
		return "", nil, err
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil && strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		host += ":" + port
	}
	u.Host = host
	return u.String(), u, nil
}

func subscriptionAssetKey(a subscriptionAsset) string {
	switch a.Type {
	case "root_domain":
		key := a.RootDomain
		if key == "" {
			key = a.Domain
		}
		return "root_domain:" + normalizeSubscriptionDomain(key)
	case "subdomain":
		return "subdomain:" + normalizeSubscriptionDomain(a.Domain)
	case "ip":
		if ip := net.ParseIP(a.IP); ip != nil {
			return "ip:" + ip.String()
		}
		return "ip:" + strings.TrimSpace(a.IP)
	case "app":
		identity := a.BundleID
		if identity == "" {
			identity = a.AppName
		}
		return "app:" + strings.ToLower(strings.TrimSpace(identity))
	case "service":
		if a.URL != "" {
			return "service:" + canonicalSubscriptionServiceURL(a.URL)
		}
		host := normalizeSubscriptionDomain(a.Domain)
		if a.IP != "" {
			host = a.IP
			if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
		}
		return fmt.Sprintf("service:%s:%d/%s", host, a.Port, strings.ToLower(strings.TrimSpace(a.ServiceName)))
	case "endpoint":
		return "endpoint:" + strings.ToUpper(a.Method) + ":" + canonicalSubscriptionServiceURL(a.URL)
	default:
		return strings.ToLower(strings.TrimSpace(a.Type)) + ":" + strings.TrimSpace(a.Name)
	}
}

func canonicalSubscriptionServiceURL(raw string) string {
	_, parsed, err := normalizeSubscriptionAssetURL(raw)
	if err != nil {
		return strings.ToLower(strings.TrimRight(strings.TrimSpace(raw), "/"))
	}
	port := parsed.Port()
	if (parsed.Scheme == "http" && port == "80") || (parsed.Scheme == "https" && port == "443") {
		// Hostname() must be read before Host is rewritten: mutating Host first
		// makes a second Hostname() call re-parse the bare IPv6 literal as
		// "host:port" and silently truncate it.
		hostname := strings.ToLower(parsed.Hostname())
		if strings.Contains(hostname, ":") {
			parsed.Host = "[" + hostname + "]"
		} else {
			parsed.Host = hostname
		}
	}
	path := strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = strings.TrimRight(parsed.RawPath, "/")
	parsed.Path = path
	return parsed.String()
}

func subscriptionServiceEquivalentKeys(a subscriptionAsset) []string {
	if a.Type != "service" || a.URL == "" {
		return nil
	}
	_, parsed, err := normalizeSubscriptionAssetURL(a.URL)
	if err != nil {
		return nil
	}
	port := parsed.Port()
	if port != "" && !((parsed.Scheme == "http" && port == "80") || (parsed.Scheme == "https" && port == "443")) {
		return []string{"service:" + canonicalSubscriptionServiceURL(a.URL)}
	}
	host := strings.ToLower(parsed.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	if path == "/" {
		path = ""
	}
	suffix := path
	if parsed.RawQuery != "" || parsed.ForceQuery {
		suffix += "?" + parsed.RawQuery
	}
	if parsed.Fragment != "" {
		suffix += "#" + parsed.Fragment
	}
	keys := make([]string, 0, 4)
	seen := make(map[string]bool, 4)
	for _, endpoint := range []struct{ scheme, port string }{{"http", ""}, {"http", "80"}, {"https", ""}, {"https", "443"}} {
		hostport := host
		if endpoint.port != "" {
			hostport += ":" + endpoint.port
		}
		key := "service:" + endpoint.scheme + "://" + hostport + suffix
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	return keys
}

func subscriptionDefaultPort(scheme string) int {
	if strings.EqualFold(scheme, "https") {
		return 443
	}
	if strings.EqualFold(scheme, "http") {
		return 80
	}
	return 0
}
