package oauth_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// httpVectors is testdata/http.json: requests to Python FastMCP's
// OAuthProvider routes, and its answers.
type httpVectors struct {
	Scenarios []struct {
		Name     string `json:"name"`
		Provider struct {
			BaseURL                 string `json:"base_url"`
			IssuerURL               string `json:"issuer_url"`
			ServiceDocumentationURL string `json:"service_documentation_url"`
			Registration            *struct {
				ValidScopes   []string `json:"valid_scopes"`
				DefaultScopes []string `json:"default_scopes"`
			} `json:"registration"`
			Revocation        bool     `json:"revocation"`
			RequiredScopes    []string `json:"required_scopes"`
			MCPPath           string   `json:"mcp_path"`
			EnhancedAuthorize bool     `json:"enhanced_authorize"`
		} `json:"provider"`
		Steps []httpStep `json:"steps"`
	} `json:"scenarios"`
}

type httpStep struct {
	Name     string            `json:"name"`
	Method   string            `json:"method"`
	Target   string            `json:"target"`
	Headers  map[string]string `json:"headers"`
	Body     string            `json:"body"`
	Save     map[string]string `json:"save"`
	Response httpResponse      `json:"response"`
}

type httpResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// keptHeaders are the headers the vectors record.
var keptHeaders = []string{
	"content-type", "cache-control", "pragma", "location", "link",
	"access-control-allow-origin", "access-control-allow-methods", "access-control-allow-headers",
	"access-control-allow-credentials", "access-control-max-age", "allow", "www-authenticate",
}

// serveRoutes serves routes at their exact paths, the first route for a
// path winning, and 404 otherwise, as a Starlette app over them does.
func serveRoutes(routes []fastmcp.AuthRoute) http.Handler {
	table := map[string]http.Handler{}
	for _, r := range routes {
		if _, taken := table[r.Path]; !taken {
			table[r.Path] = r.Handler
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, ok := table[r.URL.Path]; ok {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("Not Found"))
	})
}

// fill puts saved values in place of their {{name}} placeholders, and
// encodes a Basic-template header as the generator does.
func fill(text string, saved map[string]string) string {
	for name, value := range saved {
		text = strings.ReplaceAll(text, "{{"+name+"}}", value)
	}
	if credentials, ok := strings.CutPrefix(text, "Basic-template "); ok {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(credentials))
	}
	return text
}

// unfill puts placeholders in place of saved values, longest first, so a
// value that contains another is replaced whole.
func unfill(text string, saved map[string]string) string {
	names := make([]string, 0, len(saved))
	for name := range saved {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool { return len(saved[names[i]]) > len(saved[names[j]]) })
	for _, name := range names {
		text = strings.ReplaceAll(text, saved[name], "{{"+name+"}}")
	}
	return text
}

// extract reads a saved value from a response: json:<member> from the
// body, or location:<param> from the Location query.
func extract(t *testing.T, selector string, resp httpResponse) string {
	t.Helper()
	kind, key, _ := strings.Cut(selector, ":")
	if kind == "json" {
		var body map[string]any
		if err := json.Unmarshal([]byte(resp.Body), &body); err != nil {
			t.Fatalf("no %s in %q", selector, resp.Body)
		}
		value, _ := json.Marshal(body[key])
		return strings.Trim(string(value), `"`)
	}
	location, _ := url.Parse(resp.Headers["location"])
	return location.Query().Get(key)
}

// send makes a request to h and records the answer as the vectors do.
func send(t *testing.T, h http.Handler, step httpStep, saved map[string]string) httpResponse {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), step.Method, "http://localhost:8000"+fill(step.Target, saved), strings.NewReader(fill(step.Body, saved)))
	for name, value := range step.Headers {
		req.Header.Set(name, fill(value, saved))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	resp := httpResponse{Status: rec.Code, Headers: map[string]string{}, Body: rec.Body.String()}
	for _, name := range keptHeaders {
		if values := rec.Header().Values(name); len(values) > 0 {
			value := strings.Join(values, ", ")
			if name == "allow" || name == "access-control-allow-methods" {
				parts := strings.Split(value, ", ")
				slices.Sort(parts)
				value = strings.Join(parts, ", ")
			}
			resp.Headers[name] = value
		}
	}
	return resp
}

// htmlBody reports whether a page has the parts Python's page has that a
// reader acts on, as the Go page is not Python's byte for byte.
var htmlParts = regexp.MustCompile(`Client Not Registered|<code>[^<]*</code>`)

// departures are the steps where the provider answers differently from
// Python on purpose, with its own answer; docs/design/oauth.md says why for
// each. A nil answer skips a step that depends on an earlier departure.
var departures = map[string]*httpResponse{
	// Registration refuses a redirect URI the MCP specification forbids.
	"register javascript redirect":                 {Status: 400, Body: `{"error":"invalid_redirect_uri","error_description":"Redirect URI 'javascript:alert(1)' is not allowed for application_type 'native'."}`},
	"authorize javascript client":                  nil,
	"register web client with a loopback redirect": {Status: 400, Body: `{"error":"invalid_redirect_uri","error_description":"Redirect URI 'http://localhost:3000/callback' is not allowed for application_type 'web'."}`},
	"register http redirect on another host":       {Status: 400, Body: `{"error":"invalid_redirect_uri","error_description":"Redirect URI 'http://app.example.com/cb' is not allowed for application_type 'native'."}`},
	// A redeemed code redeemed again, or a rotated refresh token
	// presented again, revokes the tokens that replaced it.
	"refresh after code replay": {Status: 401, Body: `{"error":"invalid_grant","error_description":"refresh token does not exist"}`},
	"refresh after reuse":       {Status: 401, Body: `{"error":"invalid_grant","error_description":"refresh token does not exist"}`},
	// Revocation does not require a client_secret field from a public
	// client.
	"revoke without token":                       {Status: 400, Body: `{"error":"invalid_request","error_description":"token: Field required"}`},
	"revoke public client without client_secret": {Status: 200, Body: ""},
}

func TestProviderMatchesPythonOverHTTP(t *testing.T) {
	t.Parallel()
	var vectors httpVectors
	readVectors(t, "http.json", &vectors)
	for _, scenario := range vectors.Scenarios {
		t.Run(scenario.Name, func(t *testing.T) {
			t.Parallel()
			cfg := scenario.Provider
			opts := oauth.Options{
				BaseURL:                 cfg.BaseURL,
				IssuerURL:               cfg.IssuerURL,
				ServiceDocumentationURL: cfg.ServiceDocumentationURL,
				Revocation:              cfg.Revocation,
				RequiredScopes:          cfg.RequiredScopes,
				OmitIssuerFromRedirects: !cfg.EnhancedAuthorize,
				UnknownClientHelp:       cfg.EnhancedAuthorize,
			}
			if reg := cfg.Registration; reg != nil {
				opts.ClientRegistration = oauth.ClientRegistrationOptions{Enabled: true, ValidScopes: reg.ValidScopes, DefaultScopes: reg.DefaultScopes}
			}
			provider, err := oauth.NewInMemoryProvider(opts)
			if err != nil {
				t.Fatal(err)
			}
			routes := provider.Routes(cfg.MCPPath)
			if !cfg.EnhancedAuthorize {
				routes = append(routes, provider.WellKnownRoutes(cfg.MCPPath)...)
			}
			h := serveRoutes(routes)
			saved := map[string]string{}
			for _, step := range scenario.Steps {
				departure, departs := departures[step.Name]
				if departs && departure == nil {
					continue
				}
				got := send(t, h, step, saved)
				if departs {
					if got.Status != departure.Status || got.Body != departure.Body {
						t.Errorf("%s:\n got %d %q\nwant %d %q", step.Name, got.Status, got.Body, departure.Status, departure.Body)
					}
					continue
				}
				for name, selector := range step.Save {
					saved[name] = extract(t, selector, got)
				}
				got.Body = unfill(got.Body, saved)
				for name, value := range got.Headers {
					got.Headers[name] = unfill(value, saved)
				}
				want := step.Response
				if strings.HasPrefix(want.Headers["content-type"], "text/html") {
					want.Body = strings.Join(htmlParts.FindAllString(want.Body, -1), "\n")
					got.Body = strings.Join(htmlParts.FindAllString(got.Body, -1), "\n")
				}
				if got.Status != want.Status || got.Body != want.Body || !mapsEqual(got.Headers, want.Headers) {
					t.Errorf("%s:\n got %d %v %q\nwant %d %v %q", step.Name, got.Status, got.Headers, got.Body, want.Status, want.Headers, want.Body)
				}
			}
		})
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
