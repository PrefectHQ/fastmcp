package fastmcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// cardSuffix is what follows the MCP endpoint's path in its card's.
const cardSuffix = "/server-card"

// cardPath returns the path of the card of an endpoint at mcpPath.
func cardPath(mcpPath string) string {
	return strings.TrimRight(mcpPath, "/") + cardSuffix
}

// cardRoute returns the route that serves the card cfg describes for an
// endpoint at mcpPath, or an error when cfg cannot make a valid card or
// the endpoint's path is the card's suffix.
func (s *Server) cardRoute(cfg ServerCardConfig, mcpPath string) (AuthRoute, error) {
	if strings.HasSuffix(strings.TrimRight(mcpPath, "/"), cardSuffix) {
		return AuthRoute{}, fmt.Errorf("fastmcp: the MCP endpoint's path %q ends in %s, which its Server Card needs", mcpPath, cardSuffix)
	}
	// The card names the endpoint by URL, so a path with characters a URL
	// cannot carry, such as a space, is named escaped, as a client sends
	// it. The check uses the real path, so a card it passes stays valid
	// for every Host the handler accepts.
	escaped := (&url.URL{Path: mcpPath}).EscapedPath()
	versions := []string{protocolVersion}
	if err := cfg.card(s.cfg.version, versions, "http://localhost"+escaped).Validate(); err != nil {
		return AuthRoute{}, err
	}
	return AuthRoute{Path: cardPath(mcpPath), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cardCORS(w.Header())
		switch r.Method {
		case http.MethodOptions:
			w.WriteHeader(http.StatusNoContent)
			return
		case http.MethodGet, http.MethodHead:
		default:
			w.Header().Set("Allow", "GET, HEAD, OPTIONS")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		endpoint := ""
		if cfg.URL == "" {
			host, ok := plainAuthority(r.Host)
			if !ok {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			endpoint = scheme + "://" + host + escaped
			w.Header().Set("Vary", "Host")
		}
		if !acceptsCard(r.Header.Values("Accept")) {
			w.WriteHeader(http.StatusNotAcceptable)
			return
		}
		serveCard(w, r, cfg.card(s.cfg.version, versions, endpoint))
	})}, nil
}

// cardCORS sets the headers that let a browser page on any origin read the
// card, which the Server Card extension requires on every response.
func cardCORS(h http.Header) {
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET")
	h.Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match")
	h.Set("Access-Control-Expose-Headers", "ETag")
}

// serveCard writes card with its cache headers, or 304 Not Modified when
// the request's If-None-Match names its entity tag.
func serveCard(w http.ResponseWriter, r *http.Request, card ServerCard) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// The other ports write < > & as they are, and the card's entity tag
	// is a hash of its bytes.
	enc.SetEscapeHTML(false)
	must.OK(enc.Encode(card))
	body := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	h := w.Header()
	h.Set("Cache-Control", "public, max-age=3600")
	h.Set("ETag", etag)
	if tagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", ServerCardMediaType)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// tagMatches reports whether an If-None-Match value names etag, by weak
// comparison, or is *.
func tagMatches(value, etag string) bool {
	for tag := range strings.SplitSeq(value, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" || strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}

// acceptsCard reports whether the Accept header, when there is one,
// allows the card's media type or JSON. Media types compare without regard
// to case, and a range with q=0 is one the client refuses.
func acceptsCard(values []string) bool {
	if len(values) == 0 {
		return true
	}
	for value := range strings.SplitSeq(strings.ToLower(strings.Join(values, ",")), ",") {
		media, params, _ := strings.Cut(value, ";")
		refused := false
		for param := range strings.SplitSeq(params, ";") {
			name, q, _ := strings.Cut(strings.TrimSpace(param), "=")
			quality, err := strconv.ParseFloat(strings.TrimSpace(q), 64)
			refused = refused || name == "q" && err == nil && quality <= 0
		}
		switch strings.TrimSpace(media) {
		case "*/*", "application/*", "application/json", ServerCardMediaType:
			if !refused {
				return true
			}
		}
	}
	return false
}

// plainAuthority returns authority when it is a host name or IP address
// with an optional port and nothing else, the only Host a card may name:
// the header is the client's to choose, and a card is a public, cacheable
// document. The host must not be empty, an IPv6 address must be in
// brackets, and a port must be decimal digits from 1 to 65535.
func plainAuthority(authority string) (string, bool) {
	host := authority
	if i := strings.LastIndexByte(authority, ':'); i > strings.LastIndexByte(authority, ']') {
		var port string
		host, port = authority[:i], authority[i+1:]
		if !validPort(port) {
			return "", false
		}
	}
	if inner, bracketed := strings.CutPrefix(host, "["); bracketed {
		ip, ok := strings.CutSuffix(inner, "]")
		addr := net.ParseIP(ip)
		return authority, ok && addr != nil && addr.To4() == nil
	}
	return authority, host != "" && strings.IndexFunc(host, func(r rune) bool {
		return !isASCIIAlnum(r) && !strings.ContainsRune(".-_~", r)
	}) < 0
}

// validPort reports whether port is a TCP port in decimal, 1 to 65535.
func validPort(port string) bool {
	if port == "" || strings.IndexFunc(port, func(r rune) bool { return !isASCIIDigit(r) }) >= 0 {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}
