package ssrf

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

// resolveTo returns a resolver hook that answers every host with addrs.
func resolveTo(addrs ...netip.Addr) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) ([]netip.Addr, error) { return addrs, nil }
}

// env returns a getenv hook that reads vars and nothing else, so a variable
// set where the tests run cannot change their outcome.
func env(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestFetchRefusesUnsafeURLs(t *testing.T) {
	t.Parallel()
	ip := netip.MustParseAddr
	tests := []struct {
		name        string
		url         string
		requirePath bool
		resolve     []netip.Addr
		env         map[string]string
		want        string
	}{
		{name: "http scheme", url: "http://example.com/path", want: "URL must use HTTPS, got: http"},
		{name: "no host", url: "https:///path", want: "URL must have a host"},
		{name: "port 0", url: "https://example.com:0/path", want: "Invalid URL: port 0 is not valid"},
		{name: "port 0 before scheme", url: "http://example.com:0/path", want: "Invalid URL: port 0 is not valid"},
		{name: "port out of range", url: "https://example.com:70000/path", want: "Invalid URL: Port out of range 0-65535"},
		{name: "port overflows", url: "https://example.com:99999999999999999999/path", want: "Invalid URL: Port out of range 0-65535"},
		{
			name: "non-numeric port", url: "https://example.com:abc/path",
			want: `Invalid URL: parse "https://example.com:abc/path": invalid port ":abc" after host`,
		},
		{name: "root path", url: "https://example.com/", requirePath: true, want: "URL must have a non-root path"},
		{name: "empty path", url: "https://example.com", requirePath: true, want: "URL must have a non-root path"},
		{name: "private literal", url: "https://10.0.0.1/path", want: blockedMsg("10.0.0.1")},
		{name: "loopback literal", url: "https://127.0.0.1/path", want: blockedMsg("127.0.0.1")},
		{name: "metadata service literal", url: "https://169.254.169.254/latest", want: blockedMsg("169.254.169.254")},
		{name: "shared address space literal", url: "https://100.64.0.1/path", want: blockedMsg("100.64.0.1")},
		{name: "unique local literal", url: "https://[fd00::1]/path", want: blockedMsg("fd00::1")},
		{name: "mapped loopback literal", url: "https://[::ffff:127.0.0.1]/path", want: blockedMsg("::ffff:127.0.0.1")},
		{name: "host resolves private", url: "https://example.com/path", resolve: []netip.Addr{ip("10.1.2.3")}, want: blockedMsg("10.1.2.3")},
		{
			name: "host resolves public and private", url: "https://example.com/path",
			resolve: []netip.Addr{ip("93.184.216.34"), ip("192.168.1.1")},
			want:    blockedMsg("192.168.1.1"),
		},
		{
			name: "resolver answers mapped IPv4", url: "https://example.com/path",
			resolve: []netip.Addr{ip("::ffff:10.0.0.1"), ip("10.0.0.1"), ip("10.0.0.2")},
			want:    "URL resolves to blocked IP address(es): ['10.0.0.1', '10.0.0.2']. Private, loopback, link-local, and reserved IPs are not allowed.",
		},
		{name: "resolver answers nothing", url: "https://example.com/path", resolve: []netip.Addr{}, want: "DNS resolution returned no addresses for example.com"},
		{
			name: "trust proxy without proxy", url: "https://example.com/path",
			env:  map[string]string{"FASTMCP_SSRF_TRUST_PROXY": "true", "HTTP_PROXY": "http://proxy.internal:3128"},
			want: "FASTMCP_SSRF_TRUST_PROXY is enabled but no HTTPS_PROXY/ALL_PROXY is configured, so the request to example.com would go direct with SSRF protection disabled. Set HTTPS_PROXY (or ALL_PROXY) to the trusted proxy, or unset FASTMCP_SSRF_TRUST_PROXY to restore DNS/IP validation.",
		},
		{
			name: "trust proxy keeps scheme check", url: "http://example.com/path",
			env:  map[string]string{"FASTMCP_SSRF_TRUST_PROXY": "true", "HTTPS_PROXY": "http://proxy.internal:3128"},
			want: "URL must use HTTPS, got: http",
		},
		{
			name: "trust proxy keeps path check", url: "https://example.com/", requirePath: true,
			env:  map[string]string{"FASTMCP_SSRF_TRUST_PROXY": "true", "HTTPS_PROXY": "http://proxy.internal:3128"},
			want: "URL must have a non-root path",
		},
		{
			name: "trust proxy value not a bool", url: "https://example.com/path",
			env:  map[string]string{"FASTMCP_SSRF_TRUST_PROXY": " true"},
			want: `Invalid FASTMCP_SSRF_TRUST_PROXY value " true": use true or false`,
		},
		{
			name: "proxy URL does not parse", url: "https://example.com/path",
			env:  map[string]string{"FASTMCP_SSRF_TRUST_PROXY": "1", "HTTPS_PROXY": "http://user:secret@[::1"},
			want: "Invalid proxy URL in HTTPS_PROXY: it must be an http, https, socks5, or socks5h URL",
		},
		{
			name: "proxy URL has no scheme", url: "https://example.com/path",
			env:  map[string]string{"FASTMCP_SSRF_TRUST_PROXY": "1", "ALL_PROXY": "proxy.internal:3128"},
			want: "Invalid proxy URL in ALL_PROXY: it must be an http, https, socks5, or socks5h URL",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &Fetcher{RequirePath: tt.requirePath, resolve: resolveTo(tt.resolve...), getenv: env(tt.env)}
			body, err := f.Fetch(t.Context(), tt.url)
			if !errors.Is(err, ErrUnsafeURL) || errors.Is(err, ErrFetch) {
				t.Fatalf("Fetch error = %v, want ErrUnsafeURL alone", err)
			}
			if err.Error() != tt.want {
				t.Errorf("Fetch error = %q\nwant %q", err, tt.want)
			}
			if body != nil {
				t.Errorf("Fetch body = %q, want nil", body)
			}
		})
	}
}

func blockedMsg(ip string) string {
	return "URL resolves to blocked IP address(es): ['" + ip + "']. Private, loopback, link-local, and reserved IPs are not allowed."
}

func TestFetchRefusesWhenDNSFails(t *testing.T) {
	t.Parallel()
	lookupErr := errors.New("no such host")
	f := &Fetcher{
		resolve: func(context.Context, string) ([]netip.Addr, error) { return nil, lookupErr },
		getenv:  env(nil),
	}
	_, err := f.Fetch(t.Context(), "https://example.com/path")
	if !errors.Is(err, ErrUnsafeURL) || !errors.Is(err, lookupErr) {
		t.Fatalf("Fetch error = %v, want ErrUnsafeURL wrapping the lookup error", err)
	}
	if want := "DNS resolution failed for example.com: no such host"; err.Error() != want {
		t.Errorf("Fetch error = %q, want %q", err, want)
	}
}

// TestFetchRefusesLocalhostWithTheSystemResolver runs the default resolver:
// localhost resolves to loopback addresses, or the lookup fails, and either
// way the fetch is refused.
func TestFetchRefusesLocalhostWithTheSystemResolver(t *testing.T) {
	t.Parallel()
	f := &Fetcher{getenv: env(nil)}
	_, err := f.Fetch(t.Context(), "https://localhost/path")
	if !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("Fetch error = %v, want ErrUnsafeURL", err)
	}
}

func TestFetchReadsTrustProxyBoolLikePydantic(t *testing.T) {
	t.Parallel()
	tests := []struct {
		value string
		want  bool
	}{
		{"", false},
		{"0", false},
		{"off", false},
		{"f", false},
		{"false", false},
		{"n", false},
		{"no", false},
		{"FALSE", false},
		{"Off", false},
		{"1", true},
		{"on", true},
		{"t", true},
		{"true", true},
		{"y", true},
		{"yes", true},
		{"TRUE", true},
		{"Yes", true},
		{"ON", true},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Parallel()
			f := &Fetcher{getenv: env(map[string]string{"FASTMCP_SSRF_TRUST_PROXY": tt.value})}
			got, err := f.trustProxy()
			if err != nil || got != tt.want {
				t.Errorf("trustProxy() = %v, %v; want %v, nil", got, err, tt.want)
			}
		})
	}
}

func TestFetchReadsTheProcessEnvironmentByDefault(t *testing.T) {
	t.Setenv("FASTMCP_SSRF_TRUST_PROXY", "yes")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("all_proxy", "")
	var f Fetcher
	_, err := f.Fetch(t.Context(), "https://example.com/path")
	if !errors.Is(err, ErrUnsafeURL) {
		t.Fatalf("Fetch error = %v, want ErrUnsafeURL", err)
	}
	if !strings.HasPrefix(err.Error(), "FASTMCP_SSRF_TRUST_PROXY is enabled") {
		t.Errorf("Fetch error = %q, want the no-proxy refusal", err)
	}
}
