package oauth

import (
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// DefaultLocalhostPatterns are the redirect URI patterns that allow only a
// browser callback on this machine, at any port. Python FastMCP's
// DEFAULT_LOCALHOST_PATTERNS.
var DefaultLocalhostPatterns = []string{"http://localhost:*", "http://127.0.0.1:*"}

// unsafeSchemes are the schemes a browser runs or reads from disk instead of
// sending a request, which a redirect must never use.
var unsafeSchemes = []string{"javascript", "data", "file", "vbscript"}

// isUnsafeRedirectURI reports whether uri has one of unsafeSchemes, or
// cannot be split at all.
func isUnsafeRedirectURI(uri string) bool {
	u, err := parsePyURL(uri)
	return err != nil || slices.Contains(unsafeSchemes, u.scheme)
}

// normalizeRedirectURI returns uri in the form a browser reads it, or uri
// itself when it is no URL AnyUrl can express. Python FastMCP's
// _normalize_redirect_uri.
func normalizeRedirectURI(uri string) string {
	if normalized, ok := normalizeURL(uri); ok {
		return normalized
	}
	return uri
}

// IsLoopbackHost reports whether host names this machine: an address in
// 127.0.0.0/8 or ::1, in brackets or not, or localhost or a name below it
// (RFC 6761 section 6.3), with or without a trailing dot. localhost.evil.com
// is not one. Python FastMCP's is_loopback_host.
func IsLoopbackHost(host string) bool {
	host = strings.ToLower(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		// Python's ipaddress reads an IPv4-mapped IPv6 address as the IPv4
		// address it maps.
		return addr.Unmap().IsLoopback()
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// parseHostPort splits a netloc into its host and port after any userinfo,
// as Python FastMCP's _parse_host_port does, so a pattern's "*" port reads
// as a port.
func parseHostPort(netloc string) (host, port string, hasPort bool) {
	if i := strings.LastIndexByte(netloc, '@'); i >= 0 {
		netloc = netloc[i+1:]
	}
	if strings.HasPrefix(netloc, "[") {
		host, rest, _ := strings.Cut(netloc[1:], "]")
		port, hasPort := strings.CutPrefix(rest, ":")
		return host, port, hasPort
	}
	if i := strings.LastIndexByte(netloc, ':'); i >= 0 {
		return netloc[:i], netloc[i+1:], true
	}
	return netloc, "", false
}

// matchHost compares hosts in any case; a pattern host *.example.com
// matches every name below example.com, but not example.com itself.
func matchHost(uriHost, patternHost string) bool {
	if uriHost == "" || patternHost == "" {
		return uriHost == patternHost
	}
	uriHost, patternHost = strings.ToLower(uriHost), strings.ToLower(patternHost)
	if suffix, ok := strings.CutPrefix(patternHost, "*"); ok && strings.HasPrefix(suffix, ".") {
		return strings.HasSuffix(uriHost, suffix) && uriHost != suffix[1:]
	}
	return uriHost == patternHost
}

// matchPort compares ports, a missing one read as the scheme's default; a
// pattern port "*" matches any.
func matchPort(uriPort, patternPort string, uriHasPort, patternHasPort bool, scheme string) bool {
	if patternHasPort && patternPort == "*" {
		return true
	}
	fallback := "80"
	if scheme == "https" {
		fallback = "443"
	}
	if !uriHasPort || uriPort == "" {
		uriPort = fallback
	}
	if !patternHasPort || patternPort == "" {
		patternPort = fallback
	}
	return uriPort == patternPort
}

// hasDotSegments reports a . or .. segment in path, raw or percent-decoded.
// A browser resolves them in a redirect, which would move a URI that
// matched a pattern's path prefix outside it.
func hasDotSegments(path string) bool {
	for _, candidate := range []string{path, pyUnquote(path)} {
		for segment := range strings.SplitSeq(candidate, "/") {
			if segment == "." || segment == ".." {
				return true
			}
		}
	}
	return false
}

// matchPath matches a path against a pattern with Python's fnmatch
// wildcards. A pattern path of "" or "/" matches any path when the pattern
// has a wildcard anywhere, and only the root otherwise.
func matchPath(uriPath, patternPath string, wildcard bool) bool {
	if uriPath == "" {
		uriPath = "/"
	}
	if patternPath == "" {
		patternPath = "/"
	}
	if patternPath == "/" {
		return wildcard || uriPath == "/"
	}
	return fnmatch(uriPath, patternPath)
}

// fnmatch is Python's fnmatch.fnmatchcase: * matches any run of characters,
// slashes included, ? any one, and [seq] or [!seq] one in or out of seq.
func fnmatch(name, pattern string) bool {
	var re strings.Builder
	re.WriteString(`(?s)\A`)
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			re.WriteString(".*")
		case '?':
			re.WriteString(".")
		case '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if end < 0 {
				re.WriteString(`\[`)
				continue
			}
			class := pattern[i+1 : i+1+end]
			if end == 0 || class == "!" {
				// "[]" or "[!]" starts a class whose first member is "]".
				next := strings.IndexByte(pattern[i+2+end:], ']')
				if next < 0 {
					re.WriteString(`\[`)
					continue
				}
				class = pattern[i+1 : i+2+end+next]
				end += next + 1
			}
			re.WriteString(fnmatchClass(class))
			i += end + 1
		default:
			re.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	re.WriteString(`\z`)
	matched, err := regexp.MatchString(re.String(), name)
	return err == nil && matched
}

// fnmatchClass writes a [seq] or [!seq] body as a regular expression class.
func fnmatchClass(class string) string {
	negate := strings.HasPrefix(class, "!")
	class = strings.TrimPrefix(class, "!")
	var out strings.Builder
	out.WriteByte('[')
	if negate {
		out.WriteByte('^')
	}
	for i := range len(class) {
		c := class[i]
		if c == '-' && i > 0 && i < len(class)-1 {
			out.WriteByte('-')
			continue
		}
		out.WriteString(regexp.QuoteMeta(string(c)))
	}
	out.WriteByte(']')
	return out.String()
}

// MatchesAllowedPattern reports whether a redirect URI matches an allowed
// pattern. Python FastMCP's matches_allowed_pattern.
//
// A pattern is a URL in which * stands for any port (http://localhost:*),
// any name below a domain (https://*.example.com), or any run of path
// characters (https://app.example.com/auth/*). Each part is compared on its
// own, after uri is normalized as a browser reads it, so userinfo cannot
// smuggle another host past a host pattern. The URI is refused when it has
// an unsafe scheme, userinfo, a backslash in its authority, a dot-segment
// in its path, or a fragment. A pattern with a loopback host and no port
// matches any port (RFC 8252 section 7.3). The query must equal the
// pattern's, unless the pattern has a wildcard and no query.
func MatchesAllowedPattern(uri, pattern string) bool {
	raw, err := parsePyURL(uri)
	if err != nil {
		return false
	}
	normalized := normalizeRedirectURI(uri)
	// A normalized URL always splits, as does uri when it is returned
	// as it was.
	u, _ := parsePyURL(normalized)
	p, err := parsePyURL(pattern)
	if err != nil {
		return false
	}
	switch {
	case slices.Contains(unsafeSchemes, u.scheme),
		u.hasUserinfo(),
		strings.Contains(raw.netloc, `\`),
		hasDotSegments(u.path) || hasDotSegments(raw.path),
		u.scheme != p.scheme:
		return false
	}
	uriHost, uriPort, uriHasPort := parseHostPort(u.netloc)
	patternHost, patternPort, patternHasPort := parseHostPort(p.netloc)
	if !matchHost(uriHost, patternHost) {
		return false
	}
	openLoopback := IsLoopbackHost(patternHost) && !patternHasPort
	if !openLoopback && !matchPort(uriPort, patternPort, uriHasPort, patternHasPort, u.scheme) {
		return false
	}
	wildcard := strings.Contains(pattern, "*")
	if (p.query != "" || !wildcard) && u.query != p.query {
		return false
	}
	if strings.Contains(normalized, "#") {
		return false
	}
	return matchPath(u.path, p.path, wildcard || openLoopback)
}

// RedirectAllowedForApplicationType reports whether a client of the given
// application_type may use a redirect URI (RFC 7591, OpenID Connect Dynamic
// Client Registration, SEP-837). A "web" client must use https on a host
// that is not loopback. Any other client, "native" or an unset "", may use
// any scheme but an unsafe one, and http only on a loopback host. Python
// FastMCP's is_redirect_uri_allowed_for_application_type.
func RedirectAllowedForApplicationType(uri, applicationType string) bool {
	raw, err := parsePyURL(uri)
	if err != nil || strings.Contains(raw.netloc, `\`) {
		return false
	}
	normalized := normalizeRedirectURI(uri)
	if isUnsafeRedirectURI(normalized) {
		return false
	}
	u, _ := parsePyURL(normalized)
	if applicationType == "web" {
		return u.scheme == "https" && !IsLoopbackHost(u.hostname())
	}
	if u.scheme == "http" {
		return IsLoopbackHost(u.hostname())
	}
	return true
}

// ValidateRedirectURI reports whether a redirect URI is allowed by
// patterns. A nil patterns allows any URI with a safe scheme, so dynamic
// client registration keeps working; an empty, non-nil patterns allows
// none. Python FastMCP's validate_redirect_uri with a URI given.
func ValidateRedirectURI(uri string, patterns []string) bool {
	if isUnsafeRedirectURI(uri) {
		return false
	}
	if patterns == nil {
		return true
	}
	for _, pattern := range patterns {
		if MatchesAllowedPattern(uri, pattern) {
			return true
		}
	}
	return false
}

// MatchesRegisteredRedirectURI reports whether a requested redirect URI is
// one of the registered ones: the same URI once both are normalized, or,
// for a registered loopback URI, the same URI on another port (RFC 8252
// section 7.3), since a native client listens on whatever port is free.
// It is the check Python FastMCP's OAuth proxy runs for a client that
// registered its redirect URIs when no patterns are configured.
func MatchesRegisteredRedirectURI(requested string, registered []string) bool {
	req := normalizeRedirectURI(requested)
	for _, r := range registered {
		reg := normalizeRedirectURI(r)
		if req == reg || matchesLoopbackOnAnotherPort(req, reg) {
			return true
		}
	}
	return false
}

func matchesLoopbackOnAnotherPort(requested, registered string) bool {
	req, err1 := parsePyURL(requested)
	reg, err2 := parsePyURL(registered)
	switch {
	case err1 != nil || err2 != nil,
		req.hasUserinfo() && userinfoSet(req),
		reg.hasUserinfo() && userinfoSet(reg),
		!IsLoopbackHost(reg.hostname()),
		req.hostname() != reg.hostname():
		return false
	}
	return req.scheme == reg.scheme &&
		cmpOr(req.path, "/") == cmpOr(reg.path, "/") &&
		req.params == reg.params && req.query == reg.query && req.fragment == reg.fragment
}

// userinfoSet reports whether urlparse gives a username or password that
// Python reads as true: a non-empty one.
func userinfoSet(u pyURL) bool {
	user, password := u.userinfo()
	return user != "" || password != ""
}

func cmpOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// pyUnquote decodes %XX sequences as Python's urllib.parse.unquote does,
// replacing bytes that are not UTF-8 with U+FFFD.
func pyUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var out []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			out = append(out, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		out = append(out, s[i])
	}
	if utf8.Valid(out) {
		return string(out)
	}
	return strings.ToValidUTF8(string(out), "�")
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

// A queryParam is one name and value of a query string, in order.
type queryParam struct{ name, value string }

// urlencode writes params as Python's urlencode does: each name and value
// quoted with quote_plus, joined with &.
func urlencode(params []queryParam) string {
	parts := make([]string, len(params))
	for i, p := range params {
		parts[i] = url.QueryEscape(p.name) + "=" + url.QueryEscape(p.value)
	}
	return strings.Join(parts, "&")
}

// setQuery replaces the query of rawURL, keeping an empty // authority
// that Python's urlunparse would drop from a scheme it does not know, so
// myapp:// stays myapp://.
func setQuery(rawURL, query string) string {
	u, _ := parsePyURL(rawURL)
	u.query = query
	result := u.String()
	prefix := u.scheme + "://"
	if u.netloc == "" && len(rawURL) >= len(prefix) && strings.EqualFold(rawURL[:len(prefix)], prefix) && !strings.HasPrefix(result, prefix) {
		result = prefix + result[len(u.scheme)+1:]
	}
	return result
}

// replaceQueryParam replaces the first name=value in rawURL's query, or
// appends one, leaving every other byte of the query as it was.
func replaceQueryParam(rawURL, name, value string) string {
	u, _ := parsePyURL(rawURL)
	var segments []string
	if u.query != "" {
		segments = strings.Split(u.query, "&")
	}
	encoded := urlencode([]queryParam{{name, value}})
	replaced := false
	for i, segment := range segments {
		key, _, _ := strings.Cut(segment, "=")
		if !replaced && pyUnquote(key) == name {
			segments[i] = encoded
			replaced = true
		}
	}
	if !replaced {
		segments = append(segments, encoded)
	}
	return setQuery(rawURL, strings.Join(segments, "&"))
}

// dropRepeatedQueryParam keeps only the first occurrence of name in the
// query, since RFC 6749 section 3.1 allows a response parameter once.
func dropRepeatedQueryParam(rawURL, name string) string {
	u, _ := parsePyURL(rawURL)
	var kept []string
	seen := false
	if u.query != "" {
		for segment := range strings.SplitSeq(u.query, "&") {
			key, _, _ := strings.Cut(segment, "=")
			if pyUnquote(key) == name {
				if seen {
					continue
				}
				seen = true
			}
			kept = append(kept, segment)
		}
	}
	return setQuery(rawURL, strings.Join(kept, "&"))
}

// BuildClientRedirect returns the redirect to send a client from the
// authorization endpoint: rawURL, normally its redirect URI, with each of
// params and then iss set exactly once, replacing a value the URI already
// carries. iss is the issuer of RFC 9207, byte for byte the issuer the
// authorization server metadata advertises. Other bytes of the query are
// kept as they were. Python FastMCP's build_client_redirect.
func BuildClientRedirect(rawURL string, params [][2]string, iss string) string {
	for _, p := range append(slices.Clone(params), [2]string{"iss", iss}) {
		rawURL = dropRepeatedQueryParam(replaceQueryParam(rawURL, p[0], p[1]), p[0])
	}
	return rawURL
}

// constructRedirectURI appends params to base's query as the MCP SDK's
// construct_redirect_uri does: it reads the query with parse_qs, which
// drops valueless names and groups repeated names, and writes it back with
// urlencode. A caller leaves out a parameter Python passes as None.
func constructRedirectURI(base string, params []queryParam) string {
	u, _ := parsePyURL(base)
	var order []string
	values := map[string][]string{}
	for pair := range strings.SplitSeq(u.query, "&") {
		name, value, found := strings.Cut(pair, "=")
		if !found || value == "" {
			continue
		}
		name = pyUnquote(strings.ReplaceAll(name, "+", " "))
		if _, seen := values[name]; !seen {
			order = append(order, name)
		}
		values[name] = append(values[name], pyUnquote(strings.ReplaceAll(value, "+", " ")))
	}
	var query []queryParam
	for _, name := range order {
		for _, value := range values[name] {
			query = append(query, queryParam{name, value})
		}
	}
	query = append(query, params...)
	u.query = urlencode(query)
	return u.String()
}
