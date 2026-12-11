package oauth

import (
	"errors"
	"slices"
	"strings"
)

// pyURL is a URL split the way Python's urllib.parse.urlparse splits it.
// Python FastMCP's redirect checks read URLs through urlparse, and urlparse
// splits differently from net/url (it keeps a percent-encoded path, splits
// ;params off the last path segment, and never decodes the host), so the
// checks here read them the same way to reach the same verdicts.
type pyURL struct {
	scheme, netloc, path, params, query, fragment string
}

// pyC0OrSpace is what urlsplit strips from the front of a URL.
func pyC0OrSpace(r rune) bool { return r <= ' ' }

// pyUsesParams are the schemes whose last path segment urlparse splits at a
// semicolon.
var pyUsesParams = []string{
	"", "ftp", "hdl", "prospero", "http", "imap", "https", "shttp", "rtsp",
	"rtsps", "rtspu", "sip", "sips", "mms", "sftp", "tel",
}

// pyUsesNetloc are the schemes urlunparse writes a // authority for even
// when it is empty.
var pyUsesNetloc = []string{
	"", "ftp", "http", "gopher", "nntp", "telnet", "imap", "wais", "file",
	"mms", "https", "shttp", "snews", "prospero", "rtsp", "rtsps", "rtspu",
	"rsync", "svn", "svn+ssh", "sftp", "nfs", "git", "git+ssh", "ws", "wss",
	"itms-services",
}

var errInvalidIPv6 = errors.New("invalid IPv6 URL")

// parsePyURL splits raw as urlparse does, and fails where urlparse raises
// ValueError.
func parsePyURL(raw string) (pyURL, error) {
	raw = strings.TrimLeftFunc(raw, pyC0OrSpace)
	raw = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(raw)
	var u pyURL
	if i := strings.IndexByte(raw, ':'); i > 0 && isASCIILetter(raw[0]) && isSchemeText(raw[:i]) {
		u.scheme, raw = strings.ToLower(raw[:i]), raw[i+1:]
	}
	if strings.HasPrefix(raw, "//") {
		end := len(raw)
		if i := strings.IndexAny(raw[2:], "/?#"); i >= 0 {
			end = i + 2
		}
		u.netloc, raw = raw[2:end], raw[end:]
		open, closed := strings.Contains(u.netloc, "["), strings.Contains(u.netloc, "]")
		if open != closed {
			return pyURL{}, errInvalidIPv6
		}
	}
	raw, u.fragment, _ = strings.Cut(raw, "#")
	raw, u.query, _ = strings.Cut(raw, "?")
	u.path = raw
	if slices.Contains(pyUsesParams, u.scheme) && strings.Contains(raw, ";") {
		i := strings.IndexByte(raw, ';')
		if slash := strings.LastIndexByte(raw, '/'); slash >= 0 {
			i = strings.IndexByte(raw[slash:], ';')
			if i >= 0 {
				i += slash
			}
		}
		if i >= 0 {
			u.path, u.params = raw[:i], raw[i+1:]
		}
	}
	return u, nil
}

func isASCIILetter(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// isSchemeChar reports whether c may appear in a URL scheme.
func isSchemeChar(c byte) bool {
	return isASCIILetter(c) || '0' <= c && c <= '9' || c == '+' || c == '-' || c == '.'
}

func isSchemeText(s string) bool {
	for i := range len(s) {
		c := s[i]
		if isSchemeChar(c) {
			continue
		}
		return false
	}
	return true
}

// hostinfo returns the host and port parts of the netloc as urlparse's
// _hostinfo reads them: after the last @, with IPv6 brackets removed.
func (u pyURL) hostinfo() (host, port string) {
	_, info := lastCut(u.netloc, "@")
	if _, bracketed, found := strings.Cut(info, "["); found {
		inside, rest, _ := strings.Cut(bracketed, "]")
		_, port, _ = strings.Cut(rest, ":")
		return inside, port
	}
	host, port, _ = strings.Cut(info, ":")
	return host, port
}

// hostname is urlparse's hostname: the host in lower case, or "" for none.
func (u pyURL) hostname() string {
	host, _ := u.hostinfo()
	name, zone, found := strings.Cut(host, "%")
	if found {
		return strings.ToLower(name) + "%" + zone
	}
	return strings.ToLower(name)
}

// hasUserinfo reports whether urlparse would give a username or password.
func (u pyURL) hasUserinfo() bool {
	return strings.Contains(u.netloc, "@")
}

// userinfo returns urlparse's username and password, each "" when absent.
func (u pyURL) userinfo() (user, password string) {
	info, _ := lastCut(u.netloc, "@")
	user, password, _ = strings.Cut(info, ":")
	return user, password
}

// lastCut splits s around the last sep, as Python's rpartition: before is
// "" and after is s when sep is absent.
func lastCut(s, sep string) (before, after string) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", s
	}
	return s[:i], s[i+len(sep):]
}

// String joins the parts as urlunparse does.
func (u pyURL) String() string {
	path := u.path
	if u.params != "" {
		path += ";" + u.params
	}
	writeNetloc := u.netloc != "" ||
		u.scheme != "" && slices.Contains(pyUsesNetloc, u.scheme) && (u.path == "" || u.path[0] == '/')
	switch {
	case writeNetloc:
		if path != "" && path[0] != '/' {
			path = "/" + path
		}
		path = "//" + u.netloc + path
	case strings.HasPrefix(path, "//"):
		path = "//" + path
	}
	out := path
	if u.scheme != "" {
		out = u.scheme + ":" + out
	}
	if u.query != "" {
		out += "?" + u.query
	}
	if u.fragment != "" {
		out += "#" + u.fragment
	}
	return out
}
