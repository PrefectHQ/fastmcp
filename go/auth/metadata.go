package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
)

// ProtectedResourceMetadata is the RFC 9728 document that tells a client
// which authorization servers issue tokens for a protected resource.
// [NewProtectedResourceRoute] serves it as Python FastMCP does.
type ProtectedResourceMetadata struct {
	// Resource is the URL of the protected MCP endpoint.
	Resource string
	// AuthorizationServers are the issuers whose tokens the resource
	// accepts. It needs at least one.
	AuthorizationServers []string
	// ScopesSupported, when it is not nil, lists the scopes the resource
	// understands. An empty list is written as [].
	ScopesSupported []string
	// ResourceName is a name for people to read.
	ResourceName string
	// ResourceDocumentation is the URL of the resource's documentation.
	ResourceDocumentation string
}

// metadataJSON is the document in the order and with the names that Python
// writes, so the two serve the same bytes.
type metadataJSON struct {
	Resource               string    `json:"resource"`
	AuthorizationServers   []string  `json:"authorization_servers"`
	ScopesSupported        *[]string `json:"scopes_supported,omitempty"`
	BearerMethodsSupported []string  `json:"bearer_methods_supported"`
	ResourceName           string    `json:"resource_name,omitempty"`
	ResourceDocumentation  string    `json:"resource_documentation,omitempty"`
}

// MarshalJSON writes the document as Python FastMCP serves it: the URLs
// normalized, and header as the only bearer method, since MCP accepts a
// token only in the Authorization header.
func (m ProtectedResourceMetadata) MarshalJSON() ([]byte, error) {
	out := metadataJSON{BearerMethodsSupported: []string{"header"}}
	var err error
	if out.Resource, err = normalizeURL(m.Resource); err != nil {
		return nil, fmt.Errorf("auth: the resource %q: %w", m.Resource, err)
	}
	if len(m.AuthorizationServers) == 0 {
		return nil, errors.New("auth: protected resource metadata needs at least one authorization server")
	}
	for _, server := range m.AuthorizationServers {
		normalized, serverErr := normalizeURL(server)
		if serverErr != nil {
			return nil, fmt.Errorf("auth: the authorization server %q: %w", server, serverErr)
		}
		out.AuthorizationServers = append(out.AuthorizationServers, normalized)
	}
	if m.ScopesSupported != nil {
		out.ScopesSupported = &m.ScopesSupported
	}
	out.ResourceName = m.ResourceName
	if m.ResourceDocumentation != "" {
		if out.ResourceDocumentation, err = normalizeURL(m.ResourceDocumentation); err != nil {
			return nil, fmt.Errorf("auth: the resource documentation %q: %w", m.ResourceDocumentation, err)
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// Python escapes neither <, >, nor &.
	enc.SetEscapeHTML(false)
	// Encoding strings and lists of strings into memory cannot fail.
	_ = enc.Encode(out)
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// NewProtectedResourceRoute returns the route that serves m at its RFC 9728
// path, /.well-known/oauth-protected-resource followed by the resource's
// path, to any origin, as Python FastMCP serves it. It returns an error
// when m does not serialize.
func NewProtectedResourceRoute(m ProtectedResourceMetadata) (fastmcp.AuthRoute, error) {
	// MarshalJSON directly, as json.Marshal would escape & for HTML.
	body, err := m.MarshalJSON()
	if err != nil {
		return fastmcp.AuthRoute{}, err
	}
	// The resource serialized, so its metadata URL parses.
	metadataURL, _ := url.Parse(fastmcp.ProtectedResourceMetadataURL(m.Resource))
	return fastmcp.AuthRoute{Path: metadataURL.Path, Handler: metadataHandler(body)}, nil
}

// The CORS policy of the metadata route, which is Starlette's
// CORSMiddleware with any origin, GET and OPTIONS, and the
// MCP-Protocol-Version header.
const (
	preflightVary = "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network"
	allowHeaders  = "Accept, Accept-Language, Content-Language, Content-Type, mcp-protocol-version"
)

// metadataHandler serves a metadata document to browsers on any origin, so
// that a client running in a web page can discover the authorization
// server.
func metadataHandler(body []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			h.Set("Allow", "GET, HEAD, OPTIONS")
			plainText(w, http.StatusMethodNotAllowed, "Method Not Allowed")
			return
		}
		_, hasOrigin := r.Header["Origin"]
		if _, preflight := r.Header["Access-Control-Request-Method"]; hasOrigin && preflight && r.Method == http.MethodOptions {
			h.Set("Vary", preflightVary)
			h.Set("Access-Control-Allow-Origin", "*")
			h.Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			h.Set("Access-Control-Max-Age", "600")
			h.Set("Access-Control-Allow-Headers", allowHeaders)
			if failures := preflightFailures(r.Header); len(failures) > 0 {
				plainText(w, http.StatusBadRequest, "Disallowed CORS "+strings.Join(failures, ", "))
				return
			}
			plainText(w, http.StatusOK, "OK")
			return
		}
		if hasOrigin {
			h.Set("Access-Control-Allow-Origin", "*")
		}
		h.Set("Cache-Control", "public, max-age=3600")
		h.Set("Content-Type", "application/json")
		h.Set("Content-Length", strconv.Itoa(len(body)))
		h.Set("Vary", "Origin")
		_, _ = w.Write(body)
	})
}

// preflightFailures returns what a preflight asks for that the policy does
// not allow, in Starlette's order and words.
func preflightFailures(header http.Header) []string {
	var failures []string
	if method := header.Get("Access-Control-Request-Method"); method != http.MethodGet && method != http.MethodOptions {
		failures = append(failures, "method")
	}
	if requested, ok := header["Access-Control-Request-Headers"]; ok {
		allowed := strings.Split(strings.ToLower(allowHeaders), ", ")
		for name := range strings.SplitSeq(requested[0], ",") {
			if !slices.Contains(allowed, strings.TrimSpace(strings.ToLower(name))) {
				failures = append(failures, "headers")
				break
			}
		}
	}
	if _, ok := header["Access-Control-Request-Private-Network"]; ok {
		failures = append(failures, "private-network")
	}
	return failures
}

func plainText(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(text)))
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text))
}

// normalizeURL returns raw as protected resource metadata writes it with
// pydantic's AnyHttpUrl: an http or https URL with its scheme and host in
// lower case and a default port left out, and an empty path kept empty.
func normalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", errors.New("not an http or https URL")
	}
	host, port := strings.ToLower(u.Hostname()), u.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if defaultPort := u.Scheme == "http" && port == "80" || u.Scheme == "https" && port == "443"; port != "" && !defaultPort {
		host += ":" + port
	}
	u.Host = host
	return u.String(), nil
}
