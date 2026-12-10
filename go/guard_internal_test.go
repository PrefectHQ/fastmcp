package fastmcp

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGuardFollowsPython(t *testing.T) {
	t.Parallel()
	const (
		pass   = 0
		hostNo = http.StatusMisdirectedRequest
		origNo = http.StatusForbidden
	)
	list := func(s ...string) []string { return append([]string{}, s...) }
	cases := map[string]struct {
		guard  guard
		host   string
		origin string // empty means no Origin header
		want   int
	}{
		"loopback name":         {guard{bind: "127.0.0.1"}, "localhost:8000", "", pass},
		"loopback other host":   {guard{bind: "127.0.0.1"}, "evil.example", "", hostNo},
		"loopback bind name":    {guard{bind: "127.0.0.2"}, "127.0.0.2:80", "", pass},
		"empty hosts":           {guard{hosts: list(), bind: "127.0.0.1"}, "evil.example", "", hostNo},
		"empty hosts any bind":  {guard{hosts: list(), bind: "0.0.0.0"}, "evil.example", "", hostNo},
		"empty origins":         {guard{mode: modeStrict, origins: list(), bind: "127.0.0.1"}, "localhost", "https://evil.example", origNo},
		"listed host":           {guard{hosts: list("mcp.example.com"), bind: "0.0.0.0"}, "mcp.example.com:443", "", pass},
		"listed and loopback":   {guard{hosts: list("mcp.example.com"), bind: "0.0.0.0"}, "localhost", "", pass},
		"wildcard host":         {guard{hosts: list("*"), bind: "0.0.0.0"}, "anything.example", "", pass},
		"wildcard subdomain":    {guard{hosts: list("*.example.com"), bind: "0.0.0.0"}, "a.example.com", "", pass},
		"wildcard miss":         {guard{hosts: list("*.example.com"), bind: "0.0.0.0"}, "example.org", "", hostNo},
		"origins only any host": {guard{origins: list("https://app.example.com"), bind: "0.0.0.0"}, "mcp.example.com", "", pass},
		"origins only listed":   {guard{origins: list("https://app.example.com"), bind: "0.0.0.0"}, "mcp.example.com", "https://app.example.com:443", pass},
		"origins only same":     {guard{origins: list("https://app.example.com"), bind: "0.0.0.0"}, "mcp.example.com", "http://mcp.example.com", origNo},
		"hosts only same":       {guard{hosts: list("mcp.example.com"), bind: "0.0.0.0"}, "mcp.example.com", "http://mcp.example.com:80", pass},
		"hosts only other":      {guard{hosts: list("mcp.example.com"), bind: "0.0.0.0"}, "mcp.example.com", "https://evil.example", origNo},
		"wildcard origin":       {guard{origins: list("*"), bind: "0.0.0.0"}, "mcp.example.com", "https://evil.example", pass},
		"origin port pattern":   {guard{origins: list("http://localhost:*"), bind: "127.0.0.1"}, "localhost", "http://localhost:3000", pass},
		"loopback origin":       {guard{bind: "127.0.0.1"}, "localhost:8000", "http://127.0.0.1:3000", pass},
		"loopback other origin": {guard{bind: "127.0.0.1"}, "localhost", "https://evil.example", origNo},
		"strict any bind":       {guard{mode: modeStrict, bind: "0.0.0.0"}, "evil.example", "", hostNo},
		"strict named bind":     {guard{mode: modeStrict, bind: "mcp.example.com"}, "mcp.example.com", "", pass},
		"auto any bind":         {guard{bind: "0.0.0.0"}, "mcp.example.com", "https://evil.example", origNo},
		"any bind same host":    {guard{bind: "0.0.0.0"}, "mcp.example.com", "https://mcp.example.com", pass},
		"any bind same port":    {guard{bind: "0.0.0.0"}, "Mcp.example.com:8443", "https://mcp.EXAMPLE.com:8443", pass},
		"any bind other port":   {guard{bind: "0.0.0.0"}, "mcp.example.com:8443", "https://mcp.example.com:9", origNo},
		"any bind null origin":  {guard{bind: "0.0.0.0"}, "mcp.example.com", "null", origNo},
		"any bind userinfo":     {guard{bind: "0.0.0.0"}, "mcp.example.com", "https://mcp.example.com@evil.example", origNo},
		"any bind no origin":    {guard{bind: "0.0.0.0"}, "mcp.example.com", "", pass},
		"missing host":          {guard{mode: modeStrict, bind: "127.0.0.1"}, "", "", hostNo},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, _ := c.guard.check(c.host, c.origin, c.origin != "", "http")

			if got != c.want {
				t.Fatalf("status %d, want %d", got, c.want)
			}
		})
	}
}

func TestLoopbackHostsAreRecognized(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"localhost": true, "LOCALHOST": true, "localhost:8000": true,
		"127.0.0.1": true, "127.0.0.2": true, "::1": true, "[::1]": true, "[::1]:8000": true,
		"0.0.0.0": false, "example.com": false,
	}
	for host, want := range cases {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			if got := isLoopback(host); got != want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestUnspecifiedHostsAreRecognized(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{"": true, "0.0.0.0": true, "[::]:80": true, "127.0.0.1": false, "example.com": false}
	for host, want := range cases {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			if got := isUnspecified(host); got != want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestHostsAreNormalized(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ host, want string }{
		"unclosed bracket": {"[::1", "[::1"},
		"bare ipv6":        {"::1", "::1"},
		"spaces and case":  {" Example.COM:80 ", "example.com"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := normalizeHost(c.host); got != c.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestOriginsAreNormalized(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"https://App.example.com/": "https://app.example.com:443",
		"http://a.example":         "http://a.example:80",
		"ws://a.example":           "ws://a.example",
		"http://[::1]:3000":        "http://[::1]:3000",
		"http://[::1]":             "http://[::1]:80",
		"http://localhost:*":       "http://localhost:*",
		"https://a.example/x":      "https://a.example/x",
		"https://a.example:0443":   "https://a.example:443",
		"a.example":                "a.example",
		"http://":                  "http:",
		"http://?":                 "http://?",
	}
	for origin, want := range cases {
		t.Run(origin, func(t *testing.T) {
			t.Parallel()
			if got := normalizeOrigin(origin); got != want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestOriginHostsAreRead(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"https://a.example:8443/x": "a.example",
		"https://u@a.example":      "a.example",
		"http://[::1]:3000":        "::1",
		"a.example":                "",
	}
	for origin, want := range cases {
		t.Run(origin, func(t *testing.T) {
			t.Parallel()
			if got := originHost(origin); got != want {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestPatternsMatchLikeFnmatchcase(t *testing.T) {
	t.Parallel()
	cases := []struct {
		pattern, value string
		want           bool
	}{
		{"a.example", "a.example", true},
		{"*", "", true},
		{"a*c", "abbbc", true},
		{"*b*c", "abxbyc", true},
		{"a?c", "abc", true},
		{"a?c", "ac", false},
		{"a", "ab", false},
		{"ab", "a", false},
		{"ab*", "a", false},
	}
	for _, c := range cases {
		t.Run(c.pattern+" "+c.value, func(t *testing.T) {
			t.Parallel()
			if got := matchPattern(c.pattern, c.value); got != c.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

// pipeAddr is a network address that is not host:port, such as a Unix
// socket path.
type pipeAddr string

func (pipeAddr) Network() string  { return "unix" }
func (a pipeAddr) String() string { return string(a) }

func TestConnectionHostIsTheWholeAddressWhenItHasNoPort(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, net.Addr(pipeAddr("/run/mcp.sock"))))

	if got := connectionHost(req); got != "/run/mcp.sock" {
		t.Fatalf("got %q", got)
	}
}

type pipeListener struct{ net.Listener }

func (pipeListener) Addr() net.Addr { return pipeAddr("/run/mcp.sock") }

func TestListenerHostIsTheWholeAddressWhenItHasNoPort(t *testing.T) {
	t.Parallel()

	if got := listenerHost(pipeListener{}); got != "/run/mcp.sock" {
		t.Fatalf("got %q", got)
	}
}
