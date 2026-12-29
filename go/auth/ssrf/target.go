package ssrf

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// trustProxyEnv names the setting that hands DNS and egress to an outbound
// proxy, as FastMCP's Python settings do.
const trustProxyEnv = "FASTMCP_SSRF_TRUST_PROXY"

// proxyEnvs lists the variables a proxy-trust fetch reads its proxy from, in
// the order Python's _configured_proxy_url reads them.
var proxyEnvs = []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"}

// A target is a URL that passed validation, with either the addresses the
// fetch may dial or, in proxy-trust mode, the proxy to send it through.
type target struct {
	url   *url.URL
	port  uint16
	addrs []netip.Addr
	proxy *url.URL
}

// target validates rawURL in the order Python's validate_url does, so a URL
// with two faults reports the same one in both ports.
func (f *Fetcher) target(ctx context.Context, rawURL string) (*target, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, unsafeURL("Invalid URL: " + err.Error())
	}
	port := uint16(443)
	if p := u.Port(); p != "" {
		n, perr := strconv.ParseUint(p, 10, 64)
		if perr != nil || n > 65535 {
			return nil, unsafeURL("Invalid URL: Port out of range 0-65535")
		}
		if n == 0 {
			return nil, unsafeURL("Invalid URL: port 0 is not valid")
		}
		port = uint16(n)
	}
	if u.Scheme != "https" {
		return nil, unsafeURL("URL must use HTTPS, got: " + u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return nil, unsafeURL("URL must have a host")
	}
	if f.RequirePath && (u.Path == "" || u.Path == "/") {
		return nil, unsafeURL("URL must have a non-root path")
	}
	// Python requests an address-literal URL built from the host, port, path,
	// and query, so user info in the URL never becomes an Authorization
	// header; dropping it here keeps that.
	u.User = nil

	trust, err := f.trustProxy()
	if err != nil {
		return nil, err
	}
	if trust {
		proxy, perr := f.proxyURL(host)
		if perr != nil {
			return nil, perr
		}
		return &target{url: u, port: port, proxy: proxy}, nil
	}

	addrs, err := f.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	var blocked []string
	for _, a := range addrs {
		if !f.allowed(a) {
			blocked = append(blocked, "'"+a.String()+"'")
		}
	}
	if blocked != nil {
		return nil, unsafeURL(fmt.Sprintf(
			"URL resolves to blocked IP address(es): [%s]. "+
				"Private, loopback, link-local, and reserved IPs are not allowed.",
			strings.Join(blocked, ", ")))
	}
	return &target{url: u, port: port, addrs: addrs}, nil
}

// lookup resolves host, which may be an IP literal, and returns its
// addresses in resolver order without duplicates.
func (f *Fetcher) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip}, nil
	}
	resolve := f.resolve
	if resolve == nil {
		resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	found, err := resolve(ctx, host)
	if err != nil {
		return nil, &ssrfError{
			kind:  ErrUnsafeURL,
			msg:   fmt.Sprintf("DNS resolution failed for %s: %v", host, err),
			cause: err,
		}
	}
	var addrs []netip.Addr
	seen := make(map[netip.Addr]bool)
	for _, a := range found {
		// The Go resolver may return an IPv4 answer in its IPv4-mapped form;
		// unmapping it keeps error messages the same as Python's.
		a = a.Unmap()
		if !seen[a] {
			seen[a] = true
			addrs = append(addrs, a)
		}
	}
	if addrs == nil {
		return nil, unsafeURL("DNS resolution returned no addresses for " + host)
	}
	return addrs, nil
}

// trustProxy reads FASTMCP_SSRF_TRUST_PROXY with the spellings pydantic
// accepts for a bool. Python refuses to start on any other value; a fetch
// refuses instead, since guessing either way could send a request the
// operator did not intend.
func (f *Fetcher) trustProxy() (bool, error) {
	v := f.env(trustProxyEnv)
	switch strings.ToLower(v) {
	case "", "0", "off", "f", "false", "n", "no":
		return false, nil
	case "1", "on", "t", "true", "y", "yes":
		return true, nil
	}
	return false, unsafeURL(fmt.Sprintf("Invalid %s value %q: use true or false", trustProxyEnv, v))
}

// proxyURL returns the proxy a proxy-trust fetch goes through. It never
// consults NO_PROXY: a host left out of the proxy would be fetched direct
// with the address check already skipped.
func (f *Fetcher) proxyURL(host string) (*url.URL, error) {
	for _, name := range proxyEnvs {
		v := f.env(name)
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") {
			// The value can hold proxy credentials, so the message names
			// the variable and leaves the value out.
			return nil, unsafeURL(fmt.Sprintf("Invalid proxy URL in %s: it must be an http, https, socks5, or socks5h URL", name))
		}
		return u, nil
	}
	return nil, unsafeURL(fmt.Sprintf(
		"%s is enabled but no HTTPS_PROXY/ALL_PROXY is configured, so the request to %s "+
			"would go direct with SSRF protection disabled. Set HTTPS_PROXY (or ALL_PROXY) "+
			"to the trusted proxy, or unset %s to restore DNS/IP validation.",
		trustProxyEnv, host, trustProxyEnv))
}

func (f *Fetcher) env(name string) string {
	if f.getenv != nil {
		return f.getenv(name)
	}
	return os.Getenv(name)
}
