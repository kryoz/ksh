// Package web implements the web tools of the harness: a search backend
// (SearXNG) and a plain HTTP reader for pages, with the guards a network
// fetch on the model's behalf needs.
package web

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// httpSchemes are the only protocols the web tools speak.
var httpSchemes = map[string]bool{"http": true, "https": true}

// CheckURL parses a model-supplied URL and refuses everything the fetch tool
// must not touch: a malformed URL, a non-http scheme, and a host literal in a
// private, loopback or link-local range. The guard is host-literal only: it
// does not resolve DNS and does not re-check redirects, exactly as in
// rpiv-web-tools, whose behaviour this mirrors.
//
// It guards fetch targets, not provider endpoints: a SEARXNG_URL pointing at
// localhost is the user's own configuration and stays reachable.
func CheckURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid URL: %w", err)
	}
	if !httpSchemes[parsed.Scheme] {
		return nil, fmt.Errorf("unsupported URL protocol %q: only http and https are supported", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("invalid URL: %s has no host", raw)
	}
	if host := parsed.Hostname(); isPrivateHost(host) {
		return nil, fmt.Errorf("refusing to fetch private/loopback address: %s", host)
	}

	return parsed, nil
}

// isPrivateHost reports loopback, unspecified, RFC1918, link-local and
// cloud-metadata addresses, including the IPv6 textual forms.
func isPrivateHost(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if h == "::" || h == "::1" || strings.HasPrefix(h, "fe80:") || strings.HasPrefix(h, "fc") || strings.HasPrefix(h, "fd") {
		return true
	}

	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}

	return ip.IsLoopback() || ip.IsUnspecified() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()
}
