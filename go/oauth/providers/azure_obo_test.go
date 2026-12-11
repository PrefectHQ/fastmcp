package providers_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/client"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// azureEntra is Entra ID's token endpoint for on-behalf-of requests. It
// answers each with a token naming the assertion, the scope, and how many
// requests came before, and with the body a test sets in place of that.
type azureEntra struct {
	*httptest.Server
	mu       sync.Mutex
	requests int
	status   int
	body     string
}

func newAzureEntra(t *testing.T) *azureEntra {
	t.Helper()
	e := &azureEntra{status: http.StatusOK}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		e.mu.Lock()
		defer e.mu.Unlock()
		e.requests++
		form := r.PostForm
		ok := form.Get("grant_type") == "urn:ietf:params:oauth:grant-type:jwt-bearer" &&
			form.Get("requested_token_use") == "on_behalf_of" &&
			form.Get("client_id") == "upstream-client" && form.Get("client_secret") == "upstream-secret"
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error": "invalid_request"}`))
			return
		}
		body := e.body
		if body == "" {
			body = fmt.Sprintf(`{"access_token": "%s|%s|%d", "expires_in": 3600, "token_type": "Bearer"}`, form.Get("assertion"), form.Get("scope"), e.requests)
		}
		w.WriteHeader(e.status)
		_, _ = w.Write([]byte(body)) //nolint:gosec // G705: a JSON stand-in for Entra ID
	}))
	t.Cleanup(e.Close)
	return e
}

func (e *azureEntra) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.requests
}

func (e *azureEntra) answer(status int, body string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.status, e.body = status, body
}

// azureClock is a time a test moves forward.
type azureClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *azureClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *azureClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// newAzureOBO returns an Azure proxy whose token endpoint is e, on clock.
func newAzureOBO(t *testing.T, e *azureEntra, clock *azureClock, mutate ...func(*providers.AzureOptions)) *providers.Azure {
	t.Helper()
	opts := providers.AzureOptions{TenantID: azureTenant, RequiredScopes: []string{"read"}, Proxy: proxyOptions()}
	opts.Proxy.UpstreamTokenEndpoint = e.URL
	opts.Proxy.Now = clock.Now
	for _, m := range mutate {
		m(&opts)
	}
	azure, err := providers.NewAzure(opts)
	if err != nil {
		t.Fatal(err)
	}
	return azure
}

// azureExchange runs ExchangeOBO and returns the token or the error.
func azureExchange(azure *providers.Azure, assertion string, scopes ...string) string {
	token, err := azure.ExchangeOBO(context.Background(), assertion, scopes...)
	if err != nil {
		return "error: " + err.Error()
	}
	return token
}

const azureGraph = "https://graph.microsoft.com/Mail.Read"

func TestAzureOBOKeepsTokens(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		then  func(*providers.Azure, *azureClock) string
		want  string
		calls int
	}{
		{"same user and scopes", func(a *providers.Azure, _ *azureClock) string { return azureExchange(a, "user-1", azureGraph) }, "user-1|" + azureGraph + "|1", 1},
		{"scopes in another order", func(a *providers.Azure, _ *azureClock) string {
			_ = azureExchange(a, "user-1", "b", "a")
			return azureExchange(a, "user-1", "a", "b")
		}, "user-1|b a|2", 2},
		{"other scopes", func(a *providers.Azure, _ *azureClock) string {
			return azureExchange(a, "user-1", "https://graph.microsoft.com/User.Read")
		}, "user-1|https://graph.microsoft.com/User.Read|2", 2},
		{"another user", func(a *providers.Azure, _ *azureClock) string { return azureExchange(a, "user-2", azureGraph) }, "user-2|" + azureGraph + "|2", 2},
		{"until five minutes before expiry", func(a *providers.Azure, c *azureClock) string {
			c.advance(54 * time.Minute)
			return azureExchange(a, "user-1", azureGraph)
		}, "user-1|" + azureGraph + "|1", 1},
		{"not after", func(a *providers.Azure, c *azureClock) string {
			c.advance(55 * time.Minute)
			return azureExchange(a, "user-1", azureGraph)
		}, "user-1|" + azureGraph + "|2", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newAzureEntra(t)
			clock := &azureClock{now: time.Now()}
			azure := newAzureOBO(t, e, clock)
			_ = azureExchange(azure, "user-1", azureGraph)
			if got := c.then(azure, clock); got != c.want || e.count() != c.calls {
				t.Errorf("token = %q after %d requests, want %q after %d", got, e.count(), c.want, c.calls)
			}
		})
	}
}

func TestAzureOBODoesNotKeepShortLivedTokens(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
	}{
		{"five minutes", `{"access_token": "graph", "expires_in": 300}`},
		{"no lifetime", `{"access_token": "graph"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newAzureEntra(t)
			e.answer(http.StatusOK, c.body)
			azure := newAzureOBO(t, e, &azureClock{now: time.Now()})
			_ = azureExchange(azure, "user-1", azureGraph)
			if got := azureExchange(azure, "user-1", azureGraph); got != "graph" || e.count() != 2 {
				t.Errorf("token = %q after %d requests", got, e.count())
			}
		})
	}
}

func TestAzureOBODropsTheLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
	e := newAzureEntra(t)
	azure := newAzureOBO(t, e, &azureClock{now: time.Now()})
	_ = azureExchange(azure, "user-0", azureGraph)
	for i := 1; i <= 128; i++ {
		_ = azureExchange(azure, fmt.Sprintf("user-%d", i), azureGraph)
		// user-0 stays the most recently used, so user-1 is dropped.
		_ = azureExchange(azure, "user-0", azureGraph)
	}
	before := e.count()
	kept := azureExchange(azure, "user-0", azureGraph)
	dropped := azureExchange(azure, "user-1", azureGraph)
	if kept != "user-0|"+azureGraph+"|1" || dropped != fmt.Sprintf("user-1|%s|%d", azureGraph, before+1) {
		t.Errorf("kept = %q, dropped = %q", kept, dropped)
	}
}

func TestAzureOBOFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		status    int
		body      string
		mutate    func(*providers.AzureOptions)
		assertion string
		scopes    []string
		want      string
	}{
		{"Entra ID refuses", http.StatusBadRequest, `{"error": "invalid_grant", "error_description": "AADSTS65001: consent required"}`, nil, "user-1", []string{azureGraph}, "error: providers: Entra ID refused the on-behalf-of exchange: invalid_grant"},
		{"not JSON", http.StatusBadGateway, `<html>`, nil, "user-1", []string{azureGraph}, "error: providers: Entra ID refused the on-behalf-of exchange: HTTP 502"},
		{"no token", http.StatusOK, `{"token_type": "Bearer"}`, nil, "user-1", []string{azureGraph}, "error: providers: Entra ID refused the on-behalf-of exchange: HTTP 200"},
		{"no secret", http.StatusOK, "", func(o *providers.AzureOptions) {
			o.Proxy.UpstreamClientSecret = ""
			o.Proxy.JWTSigningKeyBytes = []byte(proxyKey)
		}, "user-1", []string{azureGraph}, "error: providers: the on-behalf-of flow needs the app's UpstreamClientSecret"},
		{"no assertion", http.StatusOK, "", nil, "", []string{azureGraph}, "error: providers: the on-behalf-of flow needs the user's token"},
		{"no scopes", http.StatusOK, "", nil, "user-1", nil, "error: providers: the on-behalf-of flow needs at least one scope"},
		{"bad endpoint", http.StatusOK, "", func(o *providers.AzureOptions) { o.Proxy.UpstreamTokenEndpoint = "http://[::1" }, "user-1", []string{azureGraph}, "error: providers: the on-behalf-of request: "},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newAzureEntra(t)
			e.answer(c.status, c.body)
			mutate := []func(*providers.AzureOptions){}
			if c.mutate != nil {
				mutate = append(mutate, c.mutate)
			}
			azure := newAzureOBO(t, e, &azureClock{now: time.Now()}, mutate...)
			if got := azureExchange(azure, c.assertion, c.scopes...); !strings.HasPrefix(got, c.want) {
				t.Errorf("exchange = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAzureOBOTransportFailure(t *testing.T) {
	t.Parallel()
	e := newAzureEntra(t)
	azure := newAzureOBO(t, e, &azureClock{now: time.Now()}, func(o *providers.AzureOptions) { o.Proxy.HTTPClient = refusingClient })
	if got := azureExchange(azure, "user-1", azureGraph); !strings.HasPrefix(got, "error: providers: the on-behalf-of request: ") {
		t.Errorf("exchange = %q", got)
	}
}

func TestAzureOBOTokenNeedsARequestToken(t *testing.T) {
	t.Parallel()
	azure := newAzureOBO(t, newAzureEntra(t), &azureClock{now: time.Now()})
	if _, err := azure.OBOToken(t.Context(), azureGraph); err == nil || !strings.Contains(err.Error(), "no access token") {
		t.Errorf("err = %v", err)
	}
}

// TestAzureOBOTokenInATool runs the whole flow: a client signs in through
// the proxy, calls a tool, and the tool exchanges the user's Entra ID
// token for a Graph token.
func TestAzureOBOTokenInATool(t *testing.T) {
	t.Parallel()
	f := newAzureFixture(t, "azure-tenant", func(o *providers.AzureOptions) {
		o.AdditionalAuthorizeScopes = []string{azureGraph}
	})
	tokens := f.s.login(nil)
	s := fastmcp.New("mail")
	fastmcp.AddTool(s, "graph_token", func(ctx context.Context, _ struct{}) (string, error) {
		return f.azure.OBOToken(ctx, azureGraph)
	})
	web := httptest.NewServer(s.Handler(fastmcp.Auth(f.azure)))
	t.Cleanup(web.Close)
	c, err := client.Connect(t.Context(), client.HTTP(web.URL, client.WithBearerToken(tokens.AccessToken)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	got, err := client.CallToolAs[string](t.Context(), c, "graph_token", nil)
	if err != nil || got != "graph-token-for-"+azureGraph {
		t.Errorf("graph_token = %q, %v", got, err)
	}
	// The assertion is the user's Entra ID token, never the proxy's.
	for _, form := range f.tr.forms {
		if form.Get("requested_token_use") == "on_behalf_of" && (form.Get("assertion") == tokens.AccessToken || form.Get("assertion") == "") {
			t.Errorf("assertion = %q", form.Get("assertion"))
		}
	}
}
