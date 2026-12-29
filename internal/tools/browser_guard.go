package tools

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// isBlockedBrowserIP reports whether ip is loopback, private, link-local,
// CGNAT, unspecified, multicast, broadcast, or otherwise not a public address.
func isBlockedBrowserIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0:
			return true
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127: // 100.64.0.0/10 CGNAT
			return true
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // 192.0.0.0/24
			return true
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // 198.18.0.0/15
			return true
		case v4[0] >= 240: // 240.0.0.0/4 reserved/broadcast
			return true
		}
	}
	return false
}

// browserHostWhitelisted checks browserAllowedHosts entries against the URL
// host and host:port. Entries may be bare hosts, host:port, or full URLs.
func browserHostWhitelisted(host, hostPort string, allowed []string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	hp := strings.ToLower(strings.TrimSpace(hostPort))
	for _, entry := range allowed {
		e := strings.ToLower(strings.TrimSpace(entry))
		if e == "" {
			continue
		}
		if i := strings.Index(e, "://"); i >= 0 {
			e = e[i+3:]
		}
		e = strings.TrimSuffix(e, "/")
		if e == h || e == hp {
			return true
		}
	}
	return false
}

// validateBrowserURL blocks non-http(s) schemes and, unless disabled or
// whitelisted, URLs whose host resolves to a private/loopback/link-local IP.
// It is called before Page.navigate / new_tab and again on the final URL to
// catch redirects into private addresses.
func (b *Bundle) validateBrowserURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("url is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid url %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "about" {
		if strings.EqualFold(u.String(), "about:blank") {
			return nil
		}
		return fmt.Errorf("blocked url scheme %q (only http/https/about:blank allowed)", scheme)
	}
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("blocked url scheme %q (only http/https/about:blank allowed)", scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("url %q has no host", raw)
	}
	cfg := b.cfgMgr.Get()
	if browserHostWhitelisted(host, u.Host, cfg.BrowserAllowedHosts) {
		return nil
	}
	if !cfg.BrowserBlockPrivate {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedBrowserIP(ip) {
			return fmt.Errorf("blocked private/loopback address %q (add it to browserAllowedHosts to allow)", host)
		}
		return nil
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return fmt.Errorf("cannot resolve host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("host %q resolved to no addresses", host)
	}
	for _, ip := range ips {
		if isBlockedBrowserIP(ip) {
			return fmt.Errorf("blocked host %q: resolves to private/loopback address %s (add it to browserAllowedHosts to allow)", host, ip.String())
		}
	}
	return nil
}
