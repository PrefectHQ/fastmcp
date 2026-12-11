package oauth

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// normalizeURL returns raw as Python's pydantic AnyUrl writes it: the WHATWG
// URL Standard's parse and serialization, which is also how a browser reads
// a redirect's Location. Python FastMCP compares redirect URIs in that form,
// so that a spelling a browser reads differently, such as a backslash in
// the authority or a dot-segment, cannot pass a check on the raw text.
//
// It reports false where AnyUrl fails. It also fails, where AnyUrl does
// not, on a host with characters outside ASCII, which AnyUrl converts with
// IDNA: a redirect URI with such a host is refused here rather than
// converted.
func normalizeURL(raw string) (string, bool) {
	normalized, problem := parseURL(raw)
	return normalized, problem == ""
}

// The reasons pydantic gives for a string that is no URL, which its
// validation errors end with.
const (
	urlEmpty     = "input is empty"
	urlRelative  = "relative URL without a base"
	urlEmptyHost = "empty host"
	urlBadPort   = "invalid port number"
	urlBadIPv4   = "invalid IPv4 address"
	urlBadIPv6   = "invalid IPv6 address"
	urlBadDomain = "invalid international domain name"
	urlBadOpaque = "invalid domain character"
)

// parseURL is normalizeURL, with the reason raw is no URL in place of
// false.
func parseURL(raw string) (string, string) {
	if raw == "" {
		return "", urlEmpty
	}
	raw = strings.TrimFunc(raw, pyC0OrSpace)
	raw = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(raw)
	colon := strings.IndexByte(raw, ':')
	if colon <= 0 || !isASCIILetter(raw[0]) || !isSchemeText(raw[:colon]) {
		return "", urlRelative
	}
	scheme, rest := strings.ToLower(raw[:colon]), raw[colon+1:]
	if isSpecialScheme(scheme) {
		return normalizeSpecial(scheme, rest)
	}
	return normalizeOther(scheme, rest)
}

func isSpecialScheme(scheme string) bool {
	return slices.Contains([]string{"http", "https", "ws", "wss", "ftp", "file"}, scheme)
}

var defaultPorts = map[string]string{"http": "80", "https": "443", "ws": "80", "wss": "443", "ftp": "21"}

// normalizeSpecial normalizes the part after the colon of a URL whose
// scheme the standard calls special, where a backslash is a slash.
func normalizeSpecial(scheme, rest string) (string, string) {
	rest = strings.ReplaceAll(rest, `\`, "/")
	if scheme == "file" {
		// A file URL is never a redirect URI Python lets through, so only
		// its plain form is read.
		if !strings.HasPrefix(rest, "///") {
			return "", urlEmptyHost
		}
		path, query, fragment := splitTail(rest[2:])
		return "file://" + normalizePath(path) + encodeQuery(query, true) + encodeFragment(fragment), ""
	}
	rest = strings.TrimLeft(rest, "/")
	end := len(rest)
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		end = i
	}
	authority, tail := rest[:end], rest[end:]
	host, problem := normalizeAuthority(scheme, authority, true)
	if problem != "" {
		return "", problem
	}
	if host == "" {
		return "", urlEmptyHost
	}
	path, query, fragment := splitTail(tail)
	return scheme + "://" + host + normalizePath(path) + encodeQuery(query, true) + encodeFragment(fragment), ""
}

// normalizeOther normalizes the part after the colon of a URL with any other
// scheme, such as a native app's myapp://callback.
func normalizeOther(scheme, rest string) (string, string) {
	if !strings.HasPrefix(rest, "//") {
		path, query, fragment := splitTail(rest)
		if strings.HasPrefix(path, "/") {
			normalized := normalizePath(path)
			if strings.HasPrefix(normalized, "//") {
				// The standard writes /. before such a path, so that it
				// does not read back as an authority.
				normalized = "/." + normalized
			}
			return scheme + ":" + normalized + encodeQuery(query, false) + encodeFragment(fragment), ""
		}
		return scheme + ":" + percentEncode(path, isC0Control) + encodeQuery(query, false) + encodeFragment(fragment), ""
	}
	rest = rest[2:]
	end := len(rest)
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		end = i
	}
	host, problem := normalizeAuthority(scheme, rest[:end], false)
	if problem != "" {
		return "", problem
	}
	path, query, fragment := splitTail(rest[end:])
	normalized := ""
	if path != "" {
		normalized = normalizePath(path)
	}
	return scheme + "://" + host + normalized + encodeQuery(query, false) + encodeFragment(fragment), ""
}

// splitTail splits what follows the authority into the path, the query,
// and the fragment, each with its leading ? or # when present.
func splitTail(s string) (path, query, fragment string) {
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s, fragment = s[:i], s[i:]
	}
	if i := strings.IndexByte(s, '?'); i >= 0 {
		s, query = s[:i], s[i:]
	}
	return s, query, fragment
}

// normalizeAuthority normalizes userinfo@host:port, dropping a port that is
// the scheme's default.
func normalizeAuthority(scheme, authority string, special bool) (string, string) {
	userinfo, hostport := "", authority
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		userinfo, hostport = authority[:i], authority[i+1:]
		user, password, hasPassword := strings.Cut(userinfo, ":")
		userinfo = percentEncode(user, isUserinfoByte)
		if hasPassword && password != "" {
			userinfo += ":" + percentEncode(password, isUserinfoByte)
		}
		if userinfo != "" {
			userinfo += "@"
		}
	}
	host, port := hostport, ""
	if strings.HasPrefix(hostport, "[") {
		end := strings.IndexByte(hostport, ']')
		if end < 0 {
			return "", urlBadIPv6
		}
		host, port = hostport[:end+1], hostport[end+1:]
		if port != "" && port[0] != ':' {
			return "", urlBadIPv6
		}
		port = strings.TrimPrefix(port, ":")
	} else if i := strings.IndexByte(hostport, ':'); i >= 0 {
		host, port = hostport[:i], hostport[i+1:]
	}
	host, problem := normalizeHost(host, special)
	if problem != "" {
		return "", problem
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 32)
		if err != nil || n > 65535 || strings.TrimLeft(port, "0123456789") != "" {
			return "", urlBadPort
		}
		if port = strconv.FormatUint(n, 10); port != defaultPorts[scheme] {
			host += ":" + port
		}
	}
	if host == "" && (userinfo != "" || port != "") {
		return "", urlEmptyHost
	}
	return userinfo + host, ""
}

// normalizeHost normalizes a host: an IPv6 literal in brackets, an IPv4
// address in any form the standard accepts, or a name in lower case. The
// host of a URL whose scheme is not special is opaque and keeps its case.
func normalizeHost(host string, special bool) (string, string) {
	if strings.HasPrefix(host, "[") {
		addr, err := netip.ParseAddr(strings.TrimSuffix(host[1:], "]"))
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", urlBadIPv6
		}
		return "[" + ipv6String(addr) + "]", ""
	}
	if !special {
		if strings.ContainsFunc(host, isForbiddenHostRune) {
			return "", urlBadOpaque
		}
		return percentEncode(host, isC0Control), ""
	}
	decoded := percentDecode(host)
	for i := range len(decoded) {
		if decoded[i] >= 0x80 || isForbiddenHostRune(rune(decoded[i])) || decoded[i] == '%' {
			return "", urlBadDomain
		}
	}
	decoded = strings.ToLower(decoded)
	if !endsInNumber(decoded) {
		return decoded, ""
	}
	if ipv4, ok := parseIPv4(decoded); ok {
		return ipv4, ""
	}
	return "", urlBadIPv4
}

// isForbiddenHostRune reports the standard's forbidden host code points.
func isForbiddenHostRune(r rune) bool {
	return r <= 0x20 || r == 0x7f || strings.ContainsRune("#/:<>?@[\\]^|", r)
}

// endsInNumber reports whether the host's last label makes it an IPv4
// address to the standard.
func endsInNumber(host string) bool {
	labels := strings.Split(host, ".")
	if labels[len(labels)-1] == "" && len(labels) > 1 {
		labels = labels[:len(labels)-1]
	}
	last := labels[len(labels)-1]
	if last != "" && strings.Trim(last, "0123456789") == "" {
		return true
	}
	return (strings.HasPrefix(last, "0x") || strings.HasPrefix(last, "0X")) && strings.Trim(last[2:], "0123456789abcdefABCDEF") == ""
}

// parseIPv4 parses the standard's IPv4 forms, such as 127.1 and 0x7f.1, and
// writes the address in dotted decimal.
func parseIPv4(host string) (string, bool) {
	parts := strings.Split(host, ".")
	if parts[len(parts)-1] == "" && len(parts) > 1 {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 4 {
		return "", false
	}
	numbers := make([]uint64, len(parts))
	for i, part := range parts {
		n, ok := parseIPv4Number(part)
		if !ok {
			return "", false
		}
		numbers[i] = n
	}
	for _, n := range numbers[:len(numbers)-1] {
		if n > 255 {
			return "", false
		}
	}
	last := numbers[len(numbers)-1]
	if last >= 1<<(8*(5-len(numbers))) {
		return "", false
	}
	addr := last
	for i, n := range numbers[:len(numbers)-1] {
		addr += n << (8 * (3 - i))
	}
	return fmt.Sprintf("%d.%d.%d.%d", addr>>24, addr>>16&0xff, addr>>8&0xff, addr&0xff), true
}

func parseIPv4Number(s string) (uint64, bool) {
	base := 10
	switch {
	case strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X"):
		s, base = s[2:], 16
	case len(s) > 1 && s[0] == '0':
		s, base = s[1:], 8
	}
	if s == "" {
		return 0, base != 10
	}
	n, err := strconv.ParseUint(s, base, 64)
	return n, err == nil && n < 1<<40
}

// ipv6String writes an IPv6 address as the standard serializes it: lower
// case, the first longest run of two or more zero pieces compressed, and no
// dotted IPv4 tail.
func ipv6String(addr netip.Addr) string {
	b := addr.As16()
	var pieces [8]uint16
	for i := range pieces {
		pieces[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
	}
	start, length := -1, 1
	for i := 0; i < 8; {
		j := i
		for j < 8 && pieces[j] == 0 {
			j++
		}
		if j-i > length {
			start, length = i, j-i
		}
		i = j + 1
	}
	var out strings.Builder
	for i := 0; i < 8; i++ {
		if i == start {
			out.WriteString("::")
			i += length - 1
			continue
		}
		if out.Len() > 0 && !strings.HasSuffix(out.String(), ":") {
			out.WriteByte(':')
		}
		out.WriteString(strconv.FormatUint(uint64(pieces[i]), 16))
	}
	return out.String()
}

// normalizePath resolves the dot-segments of a path that starts with a
// slash, and percent-encodes what the standard's path set names.
func normalizePath(path string) string {
	if path == "" {
		return "/"
	}
	segments := strings.Split(path[1:], "/")
	var out []string
	for i, segment := range segments {
		last := i == len(segments)-1
		switch lower := strings.ToLower(segment); lower {
		case ".", "%2e":
			if last {
				out = append(out, "")
			}
		case "..", ".%2e", "%2e.", "%2e%2e":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, percentEncode(segment, isPathByte))
		}
	}
	return "/" + strings.Join(out, "/")
}

func encodeQuery(query string, special bool) string {
	if query == "" {
		return ""
	}
	if special {
		return "?" + percentEncode(query[1:], isSpecialQueryByte)
	}
	return "?" + percentEncode(query[1:], isQueryByte)
}

func encodeFragment(fragment string) string {
	if fragment == "" {
		return ""
	}
	return "#" + percentEncode(fragment[1:], isFragmentByte)
}

func isC0Control(c byte) bool { return c < 0x20 || c > 0x7e }

func isFragmentByte(c byte) bool { return isC0Control(c) || strings.IndexByte(" \"<>`", c) >= 0 }

func isQueryByte(c byte) bool { return isC0Control(c) || strings.IndexByte(" \"#<>", c) >= 0 }

func isSpecialQueryByte(c byte) bool { return isQueryByte(c) || c == '\'' }

func isPathByte(c byte) bool { return isQueryByte(c) || strings.IndexByte("?^`{}", c) >= 0 }

func isUserinfoByte(c byte) bool { return isPathByte(c) || strings.IndexByte("/:;=@[\\]|", c) >= 0 }

// percentEncode encodes every byte of s that encode reports, leaving
// existing percent-encoding alone.
func percentEncode(s string, encode func(byte) bool) string {
	var out strings.Builder
	for i := range len(s) {
		c := s[i]
		if encode(c) {
			fmt.Fprintf(&out, "%%%02X", c)
			continue
		}
		out.WriteByte(c)
	}
	return out.String()
}

// percentDecode decodes %XX sequences, leaving a % that starts none alone,
// as the standard's host parser does.
func percentDecode(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			n, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			out.WriteByte(byte(n))
			i += 2
			continue
		}
		out.WriteByte(s[i])
	}
	return out.String()
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}
