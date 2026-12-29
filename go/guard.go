package fastmcp

import (
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

// hostOriginMode says how strictly the guard checks requests.
type hostOriginMode int

const (
	// modeAuto checks Host on a loopback bind or when hosts are listed, and
	// Origin on a loopback bind or request, or when a list is given.
	modeAuto hostOriginMode = iota
	// modeStrict checks Host and Origin on every request.
	modeStrict
	// modeOriginOnly checks only that an Origin names the request's Host,
	// on every connection. It is the default for a non-loopback bind with
	// no settings, where Python FastMCP installs no guard at all, so a
	// same-host proxy or sidecar that connects over 127.0.0.1 with the
	// public Host keeps working.
	modeOriginOnly
)

// defaultHosts are the Host values every check accepts, besides the
// allowlist.
var defaultHosts = []string{"127.0.0.1", "localhost", "::1"}

// guard holds the Host and Origin checks that protect a server from DNS
// rebinding. They follow the rules of Python FastMCP's
// HostOriginGuardMiddleware, so the three ports refuse the same requests.
// A nil hosts or origins means no list was given, which differs from an
// empty list: giving a list, even an empty one, turns checks on.
type guard struct {
	mode    hostOriginMode
	hosts   []string
	origins []string
	// bind is the host the server listens on.
	bind string
	// pythonOnly applies Python FastMCP's checks alone, without the spec's
	// check that an Origin names the Host where Python skips the Origin
	// check. The auth routes use it, so that a browser client on another
	// origin can read the protected resource metadata wherever Python lets
	// it, while the MCP endpoint keeps the spec's check.
	pythonOnly bool
}

// refusal writes the response that refuses r and returns true, or returns
// false when r may pass: 421 for a Host that is not allowed, and 403 for an
// Origin that is not, with Python FastMCP's bodies.
func (g guard) refusal(w http.ResponseWriter, r *http.Request) bool {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	status, body := g.check(r.Host, r.Header.Get("Origin"), len(r.Header.Values("Origin")) > 0, scheme)
	if status == 0 {
		return false
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body)) //nolint:gosec // G705: body is one of two constant strings
	return true
}

// check returns the status and body that refuse a request with this Host
// and Origin, or a zero status when the request may pass.
func (g guard) check(host, origin string, hasOrigin bool, scheme string) (int, string) {
	if g.checksHost() && !g.hostAllowed(host) {
		return http.StatusMisdirectedRequest, "Misdirected Request"
	}
	if !hasOrigin {
		return 0, ""
	}
	if g.checksOrigin(host) {
		if !g.originAllowed(origin, host, scheme) {
			return http.StatusForbidden, "Forbidden Origin"
		}
		return 0, ""
	}
	if g.pythonOnly {
		return 0, ""
	}
	// No list of origins is configured, because a list turns the full
	// check on. The spec says a server MUST validate Origin on every
	// connection, which Python FastMCP skips here. An Origin that names
	// another host than the request's Host is a cross-origin request.
	if !namesHost(origin, host) {
		return http.StatusForbidden, "Forbidden Origin"
	}
	return 0, ""
}

// namesHost reports whether origin names host: the same host, in any case,
// and the same port, where a port missing from either side is the origin
// scheme's default. The scheme itself is not compared, because a proxy that
// ends TLS shows this server http for a page served over https.
func namesHost(origin, host string) bool {
	scheme, authority, found := strings.Cut(origin, "://")
	if !found {
		scheme, authority = "", origin
	}
	fallback := defaultPort(strings.ToLower(scheme))
	originName, originPort, originHasPort := splitPort(strings.TrimRight(strings.TrimSpace(authority), "/"))
	hostName, hostPort, hostHasPort := splitPort(strings.TrimSpace(host))
	port := func(port string, has bool) string {
		if !has {
			return fallback
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return ""
		}
		return strconv.FormatUint(n, 10)
	}
	return normalizeHost(originName) == normalizeHost(hostName) &&
		port(originPort, originHasPort) == port(hostPort, hostHasPort)
}

func (g guard) strictOrListed() bool { return g.mode == modeStrict || g.hosts != nil }

func (g guard) checksHost() bool {
	return g.mode != modeOriginOnly && (g.strictOrListed() || isLoopback(g.bind))
}

func (g guard) checksOrigin(host string) bool {
	return g.mode != modeOriginOnly &&
		(g.strictOrListed() || g.origins != nil || isLoopback(host) || isLoopback(g.bind))
}

// sameOriginAllowed reports whether an origin that is not listed may pass
// because it is the server's own origin. A list of origins alone, on a
// server that is not loopback, turns this off.
func (g guard) sameOriginAllowed(host string) bool {
	return g.origins == nil || g.strictOrListed() || isLoopback(host) || isLoopback(g.bind)
}

func (g guard) hostAllowed(host string) bool {
	allowed := append(append([]string{}, defaultHosts...), g.hosts...)
	if !isUnspecified(g.bind) {
		allowed = append(allowed, g.bind)
	}
	host = normalizeHost(host)
	for _, pattern := range allowed {
		if matchPattern(normalizeHost(pattern), host) {
			return true
		}
	}
	return false
}

func (g guard) originAllowed(origin, host, scheme string) bool {
	normalized := normalizeOrigin(origin)
	for _, pattern := range g.origins {
		if matchPattern(normalizeOrigin(pattern), normalized) {
			return true
		}
	}
	if !g.sameOriginAllowed(host) {
		return false
	}
	return (isLoopback(originHost(origin)) && isLoopback(host)) ||
		normalized == normalizeOrigin(scheme+"://"+host)
}

// normalizeHost returns a Host value without its port or brackets, in
// lower case.
func normalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if bracketed, ok := strings.CutPrefix(host, "["); ok {
		if inside, _, found := strings.Cut(bracketed, "]"); found {
			return inside
		}
		return host
	}
	if name, port, found := strings.Cut(host, ":"); found && !strings.Contains(port, ":") {
		return name
	}
	return host
}

// isLoopback reports whether host names the loopback interface: localhost
// or a loopback IP address, with or without a port or brackets.
func isLoopback(host string) bool {
	host = normalizeHost(host)
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// isUnspecified reports whether host is empty or an address such as 0.0.0.0
// that binds every interface.
func isUnspecified(host string) bool {
	host = normalizeHost(host)
	if host == "" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsUnspecified()
}

// originHost returns the host of an origin such as
// https://app.example.com:8443, without brackets or port, in lower case.
func originHost(origin string) string {
	_, authority, _ := strings.Cut(origin, "://")
	if i := strings.IndexAny(authority, "/?#"); i >= 0 {
		authority = authority[:i]
	}
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	return normalizeHost(authority)
}

// normalizeOrigin returns an origin in the form scheme://host:port, with
// the scheme's default port filled in. A value that is not a bare origin,
// such as a pattern with * for its port, is only put in lower case.
func normalizeOrigin(origin string) string {
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")
	lower := strings.ToLower(origin)
	scheme, authority, found := strings.Cut(lower, "://")
	if !found {
		return lower
	}
	if authority == "" || strings.ContainsAny(authority, "/?#@") {
		return lower
	}
	host, port, hasPort := splitPort(authority)
	number := defaultPort(scheme)
	if hasPort {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return lower
		}
		number = strconv.FormatUint(n, 10)
	}
	host = normalizeHost(host)
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if number == "" {
		return scheme + "://" + host
	}
	return scheme + "://" + host + ":" + number
}

// splitPort splits an authority into its host and, when it has one, its
// port.
func splitPort(authority string) (host, port string, hasPort bool) {
	from := 0
	if end := strings.LastIndex(authority, "]"); end >= 0 {
		from = end
	}
	colon := strings.LastIndex(authority[from:], ":")
	if colon < 0 {
		return authority, "", false
	}
	colon += from
	return authority[:colon], authority[colon+1:], true
}

func defaultPort(scheme string) string {
	switch scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// matchPattern reports whether value matches pattern, where * matches any
// run of characters and ? any one character, as Python's fnmatchcase does
// for those two.
func matchPattern(pattern, value string) bool {
	p, v := []rune(pattern), []rune(value)
	pi, vi := 0, 0
	// The position of the last *, and how far into value it has matched; a
	// mismatch after it retries with the * taking one more character.
	starP, starV := -1, 0
	for vi < len(v) {
		switch {
		case pi < len(p) && p[pi] == '*':
			starP, starV = pi, vi
			pi++
		case pi < len(p) && (p[pi] == '?' || p[pi] == v[vi]):
			pi++
			vi++
		case starP >= 0:
			starV++
			pi, vi = starP+1, starV
		default:
			return false
		}
	}
	for _, c := range p[pi:] {
		if c != '*' {
			return false
		}
	}
	return true
}
