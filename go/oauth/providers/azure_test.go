package providers_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// azureTenant is the tenant of testdata/azure-tenant.json.
const azureTenant = "72f988bf-86f1-41af-91ab-2d7cd011db47"

// azureB2CIssuer is the iss of the test B2C tenant's tokens.
var azureB2CIssuer = "https://mytenant.b2clogin.com/tenant-guid/v2.0/"

// azureIssuer is the iss of a tenant's v2.0 tokens.
func azureIssuer(tenant string) string {
	return "https://login.microsoftonline.com/" + tenant + "/v2.0"
}

// azureTransport sends requests for Entra ID's real URLs to a vendorIDP,
// as the proxy and the verifier make them, and records the token
// requests. A jwt-bearer request gets an on-behalf-of answer here, since
// the IDP has no such grant.
type azureTransport struct {
	v     *vendorIDP
	mu    sync.Mutex
	forms []url.Values
}

func (tr *azureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	moved, err := url.Parse(tr.v.URL(req.URL.String()))
	if err != nil {
		return nil, err
	}
	out.URL, out.Host = moved, ""
	if req.Body != nil {
		body, _ := io.ReadAll(req.Body)
		form, _ := url.ParseQuery(string(body))
		tr.mu.Lock()
		tr.forms = append(tr.forms, form)
		tr.mu.Unlock()
		if form.Get("grant_type") == "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"access_token": "graph-token-for-` + form.Get("scope") + `", "expires_in": 3599}`)),
				Request:    req,
			}, nil
		}
		out.Body = io.NopCloser(bytes.NewReader(body))
	}
	return http.DefaultTransport.RoundTrip(out)
}

// scopesSent returns the scope of each token request with grant_type.
func (tr *azureTransport) scopesSent(grantType string) []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var scopes []string
	for _, form := range tr.forms {
		if form.Get("grant_type") == grantType {
			scopes = append(scopes, form.Get("scope"))
		}
	}
	return scopes
}

// azureFixture is an Azure proxy for tenant, in front of a vendorIDP that
// serves doc, and the transport that reaches it.
type azureFixture struct {
	azure *providers.Azure
	idp   *vendorIDP
	tr    *azureTransport
	s     *routeServer
}

// newAzureFixture builds the proxy with mutate applied to its options.
// Its upstream tokens are for the tenant and the app, with scp read and
// write.
func newAzureFixture(t *testing.T, doc string, mutate ...func(*providers.AzureOptions)) *azureFixture {
	t.Helper()
	v := newVendorIDP(t, doc)
	tr := &azureTransport{v: v}
	v.SetTokenOptions(authtest.TokenOptions{
		Audience: "api://upstream-client",
		Claims:   map[string]any{"iss": azureIssuer(azureTenant), "scope": "read write", "oid": "oid-1", "tid": azureTenant},
	})
	opts := providers.AzureOptions{TenantID: azureTenant, RequiredScopes: []string{"read"}, Proxy: proxyOptions()}
	opts.Proxy.HTTPClient = &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, m := range mutate {
		m(&opts)
	}
	// The test follows the upstream redirect itself, so it goes to the
	// IDP; every other request goes through the transport.
	opts.Proxy.UpstreamAuthorizationEndpoint = v.URL("https://login.microsoftonline.com/" + opts.TenantID + "/oauth2/v2.0/authorize")
	azure, err := providers.NewAzure(opts)
	if err != nil {
		t.Fatal(err)
	}
	return &azureFixture{azure: azure, idp: v, tr: tr, s: newRouteServer(t, azure)}
}

func TestAzureDefaults(t *testing.T) {
	t.Parallel()
	azure, err := providers.NewAzure(providers.AzureOptions{TenantID: azureTenant, RequiredScopes: []string{"openid", "read"}, Proxy: proxyOptions()})
	if err != nil {
		t.Fatal(err)
	}
	s := newRouteServer(t, azure)
	_, upstream := s.upstreamAuthorize(url.Values{"resource": {"http://localhost:8000/mcp"}})
	query := upstream.Query()
	upstream.RawQuery = ""
	if got := upstream.String(); got != "https://login.microsoftonline.com/"+azureTenant+"/oauth2/v2.0/authorize" {
		t.Errorf("upstream = %s", got)
	}
	if query.Get("scope") != "api://upstream-client/read offline_access" || query.Get("prompt") != "select_account" || query.Has("resource") {
		t.Errorf("upstream query = %v", query)
	}
	if got := azure.RequiredScopes(); !slices.Equal(got, []string{"read"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
	if got := anyStrings(s.getJSON("/.well-known/oauth-authorization-server")["scopes_supported"]); !slices.Equal(got, []string{"openid", "read"}) {
		t.Errorf("scopes_supported = %v", got)
	}
}

func TestAzureAuthorizationRequest(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		opts      providers.AzureOptions
		requested string
		scope     string
		params    url.Values
	}{
		{"required scopes", providers.AzureOptions{RequiredScopes: []string{"read", "write"}}, "", "api://upstream-client/read api://upstream-client/write offline_access", url.Values{"prompt": {"select_account"}}},
		{"requested scopes", providers.AzureOptions{RequiredScopes: []string{"read", "write"}}, "write", "api://upstream-client/write offline_access", nil},
		{"additional scopes", providers.AzureOptions{RequiredScopes: []string{"read"}, AdditionalAuthorizeScopes: []string{"User.Read", "offline_access"}}, "", "api://upstream-client/read User.Read offline_access", nil},
		{"identifier URI", providers.AzureOptions{RequiredScopes: []string{"read"}, IdentifierURI: "api://notes"}, "", "api://notes/read offline_access", nil},
		{"government cloud", providers.AzureOptions{RequiredScopes: []string{"read"}, BaseAuthority: "login.microsoftonline.us"}, "", "api://upstream-client/read offline_access", nil},
		{"extra parameters replace the prompt", providers.AzureOptions{RequiredScopes: []string{"read"}, Proxy: oauth.ProxyOptions{ExtraAuthorizeParams: map[string]string{"domain_hint": "contoso.com"}}}, "", "api://upstream-client/read offline_access", url.Values{"domain_hint": {"contoso.com"}, "prompt": nil}},
		{"empty extra parameters send no prompt", providers.AzureOptions{RequiredScopes: []string{"read"}, Proxy: oauth.ProxyOptions{ExtraAuthorizeParams: map[string]string{}}}, "", "api://upstream-client/read offline_access", url.Values{"prompt": nil}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := c.opts
			extra := opts.Proxy.ExtraAuthorizeParams
			opts.Proxy = proxyOptions()
			opts.Proxy.ExtraAuthorizeParams = extra
			opts.TenantID = azureTenant
			azure, err := providers.NewAzure(opts)
			if err != nil {
				t.Fatal(err)
			}
			request := url.Values{}
			if c.requested != "" {
				request.Set("scope", c.requested)
			}
			_, upstream := newRouteServer(t, azure).upstreamAuthorize(request)
			query := upstream.Query()
			if got := query.Get("scope"); got != c.scope {
				t.Errorf("scope = %q, want %q", got, c.scope)
			}
			for name, want := range c.params {
				if got := query[name]; !slices.Equal(got, want) {
					t.Errorf("%s = %v, want %v", name, got, want)
				}
			}
			if host := opts.BaseAuthority; host != "" && upstream.Host != host {
				t.Errorf("host = %s", upstream.Host)
			}
		})
	}
}

func TestAzureConsentPageKeepsThePromptForEntraID(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	opts.Consent = oauth.ConsentRequired
	azure, err := providers.NewAzure(providers.AzureOptions{TenantID: azureTenant, RequiredScopes: []string{"read"}, Proxy: opts})
	if err != nil {
		t.Fatal(err)
	}
	_, consent := newRouteServer(t, azure).upstreamAuthorize(nil)
	if consent.Host != "localhost:8000" || consent.Query().Has("prompt") {
		t.Errorf("consent URL = %s", consent)
	}
}

func TestAzureLoginScopes(t *testing.T) {
	t.Parallel()
	f := newAzureFixture(t, "azure-tenant", func(o *providers.AzureOptions) {
		o.RequiredScopes = []string{"openid", "read", "write"}
		o.AdditionalAuthorizeScopes = []string{"User.Read", "profile"}
	})
	tokens := f.s.login(url.Values{"scope": {"openid read"}})
	if tokens.AccessToken == "" {
		t.Fatalf("login = %s", tokens.raw)
	}
	// Entra ID echoes the scopes it was asked for, prefixed, which the
	// client gets back in the short form.
	if got := strings.Fields(tokens.Scope); !slices.Equal(got, []string{"openid", "read", "User.Read", "profile", "offline_access"}) {
		t.Errorf("client scope = %v", got)
	}
	if got := f.tr.scopesSent("authorization_code"); !slices.Equal(got, []string{"openid api://upstream-client/read profile offline_access"}) {
		t.Errorf("exchange scopes = %v", got)
	}
	refreshed := f.s.do(http.MethodPost, "/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {f.clientOf(tokens)}, "refresh_token": {tokens.RefreshToken}})
	if refreshed.Code != http.StatusOK {
		t.Fatalf("refresh = %d %s", refreshed.Code, refreshed.Body.String())
	}
	if got := f.tr.scopesSent("refresh_token"); !slices.Equal(got, []string{"openid api://upstream-client/read profile offline_access"}) {
		t.Errorf("refresh scopes = %v", got)
	}
}

// clientOf returns the client ID the proxy's token was issued to, from
// its claims.
func (f *azureFixture) clientOf(tokens tokenResponse) string {
	parts := strings.Split(tokens.AccessToken, ".")
	payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(payload, &claims)
	return claims.ClientID
}

func TestAzureVerifiesTheUpstreamToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*providers.AzureOptions)
		claims map[string]any
		aud    string
		want   string
	}{
		{"client ID audience", nil, nil, "upstream-client", "alice"},
		{"identifier URI audience", nil, nil, "api://upstream-client", "alice"},
		{"custom identifier URI audience", func(o *providers.AzureOptions) { o.IdentifierURI = "api://notes" }, nil, "api://notes", "alice"},
		{"wrong audience", nil, nil, "api://other", "refused"},
		{"another tenant", nil, map[string]any{"iss": azureIssuer("attacker-tenant")}, "upstream-client", "refused"},
		{"missing scope", nil, map[string]any{"scope": "write"}, "upstream-client", "refused"},
		{"explicit issuer", func(o *providers.AzureOptions) { o.TokenIssuer = "https://sts.example.com/v2.0" }, map[string]any{"iss": "https://sts.example.com/v2.0"}, "upstream-client", "alice"},
		{"explicit issuer enforced", func(o *providers.AzureOptions) { o.TokenIssuer = "https://sts.example.com/v2.0" }, nil, "upstream-client", "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			mutate := []func(*providers.AzureOptions){}
			if c.mutate != nil {
				mutate = append(mutate, c.mutate)
			}
			f := newAzureFixture(t, "azure-tenant", mutate...)
			claims := map[string]any{"iss": azureIssuer(azureTenant), "scope": "read write"}
			for k, v := range c.claims {
				claims[k] = v
			}
			f.idp.SetTokenOptions(authtest.TokenOptions{Audience: c.aud, Claims: claims})
			tokens := f.s.login(nil)
			if got := verify(f.azure, tokens.AccessToken); got != c.want {
				t.Errorf("verify = %q, want %q (%s)", got, c.want, tokens.raw)
			}
		})
	}
}

func TestAzureCarriesTheIdentityClaims(t *testing.T) {
	t.Parallel()
	f := newAzureFixture(t, "azure-tenant")
	tokens := f.s.login(nil)
	verified, err := f.azure.VerifyToken(t.Context(), tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	upstream, _ := verified.Claims["upstream_claims"].(map[string]any)
	if upstream["oid"] != "oid-1" || upstream["tid"] != azureTenant || upstream["sub"] != "alice" || upstream["scope"] != nil {
		t.Errorf("upstream_claims = %v", upstream)
	}
}

func TestAzureMultiTenant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		tenant string
		want   string
	}{
		{"allowed tenant", azureTenant, "alice"},
		{"another allowed tenant", "11111111-2222-3333-4444-555555555555", "alice"},
		{"other tenant", "99999999-0000-0000-0000-000000000000", "refused"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newAzureFixture(t, "azure", func(o *providers.AzureOptions) {
				o.TenantID = "common"
				o.AllowedTenants = []string{azureTenant, "11111111-2222-3333-4444-555555555555"}
			})
			f.idp.SetTokenOptions(authtest.TokenOptions{Audience: "upstream-client", Claims: map[string]any{"iss": azureIssuer(c.tenant), "scope": "read"}})
			if got := verify(f.azure, f.s.login(nil).AccessToken); got != c.want {
				t.Errorf("verify = %q, want %q", got, c.want)
			}
		})
	}
}

func TestNewAzureRefuses(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*providers.AzureOptions)
		want   string
	}{
		{"no tenant", func(o *providers.AzureOptions) { o.TenantID = "" }, "TenantID"},
		{"no client ID", func(o *providers.AzureOptions) { o.Proxy.UpstreamClientID = "" }, "UpstreamClientID"},
		{"no scopes", func(o *providers.AzureOptions) { o.RequiredScopes = nil }, "not an OpenID Connect scope"},
		{"only OIDC scopes", func(o *providers.AzureOptions) {
			o.RequiredScopes = []string{"openid", "profile", "email", "offline_access"}
		}, "not an OpenID Connect scope"},
		{"organizations without tenants", func(o *providers.AzureOptions) { o.TenantID = "organizations" }, "AllowedTenants"},
		{"consumers without tenants", func(o *providers.AzureOptions) { o.TenantID = "consumers" }, "AllowedTenants"},
		{"common without tenants", func(o *providers.AzureOptions) { o.TenantID = "common" }, "AllowedTenants"},
		{"no store", func(o *providers.AzureOptions) { o.Proxy.Store = nil }, "Store"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			opts := providers.AzureOptions{TenantID: azureTenant, RequiredScopes: []string{"read"}, Proxy: proxyOptions()}
			c.mutate(&opts)
			if _, err := providers.NewAzure(opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}

func TestNewAzureMultiTenantWithAnIssuer(t *testing.T) {
	t.Parallel()
	_, err := providers.NewAzure(providers.AzureOptions{TenantID: "organizations", RequiredScopes: []string{"read"}, TokenIssuer: azureIssuer(azureTenant), Proxy: proxyOptions()})
	if err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestAzureB2C(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		opts     providers.AzureB2COptions
		endpoint string
		scope    string
		prompt   string
	}{
		{"derived", providers.AzureB2COptions{TenantName: "mytenant", PolicyName: "B2C_1_susi"}, "https://mytenant.b2clogin.com/mytenant.onmicrosoft.com/B2C_1_susi/oauth2/v2.0/authorize", "https://mytenant.onmicrosoft.com/upstream-client/mcp-access offline_access", ""},
		{"custom policy", providers.AzureB2COptions{TenantName: "mytenant", PolicyName: "B2C_1A_signin"}, "https://mytenant.b2clogin.com/mytenant.onmicrosoft.com/B2C_1A_signin/oauth2/v2.0/authorize", "https://mytenant.onmicrosoft.com/upstream-client/mcp-access offline_access", ""},
		{"custom domain", providers.AzureB2COptions{TenantName: "mytenant", PolicyName: "B2C_1_susi", CustomDomain: "auth.example.com"}, "https://auth.example.com/mytenant.onmicrosoft.com/B2C_1_susi/oauth2/v2.0/authorize", "https://mytenant.onmicrosoft.com/upstream-client/mcp-access offline_access", ""},
		{"custom domain with a scheme", providers.AzureB2COptions{TenantName: "mytenant", PolicyName: "B2C_1_susi", CustomDomain: "https://auth.example.com/"}, "https://auth.example.com/mytenant.onmicrosoft.com/B2C_1_susi/oauth2/v2.0/authorize", "https://mytenant.onmicrosoft.com/upstream-client/mcp-access offline_access", ""},
		{"custom identifier URI", providers.AzureB2COptions{TenantName: "mytenant", PolicyName: "B2C_1_susi", Azure: providers.AzureOptions{IdentifierURI: "https://mytenant.onmicrosoft.com/notes"}}, "https://mytenant.b2clogin.com/mytenant.onmicrosoft.com/B2C_1_susi/oauth2/v2.0/authorize", "https://mytenant.onmicrosoft.com/notes/mcp-access offline_access", ""},
		{"explicit prompt", providers.AzureB2COptions{TenantName: "mytenant", PolicyName: "B2C_1_susi", Azure: providers.AzureOptions{Proxy: oauth.ProxyOptions{ExtraAuthorizeParams: map[string]string{"prompt": "login"}}}}, "https://mytenant.b2clogin.com/mytenant.onmicrosoft.com/B2C_1_susi/oauth2/v2.0/authorize", "https://mytenant.onmicrosoft.com/upstream-client/mcp-access offline_access", "login"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			upstream := azureB2CWith(t, c.opts, c.opts.Azure.Proxy.ExtraAuthorizeParams)
			query := upstream.Query()
			upstream.RawQuery = ""
			if upstream.String() != c.endpoint || query.Get("scope") != c.scope || query.Get("prompt") != c.prompt {
				t.Errorf("upstream = %s %v", upstream, query)
			}
		})
	}
}

// azureB2CWith is azureB2C with extra as the proxy's authorization
// parameters.
func azureB2CWith(t *testing.T, opts providers.AzureB2COptions, extra map[string]string) *url.URL {
	t.Helper()
	opts.Azure.Proxy = proxyOptions()
	opts.Azure.Proxy.ExtraAuthorizeParams = extra
	if opts.Azure.RequiredScopes == nil {
		opts.Azure.RequiredScopes = []string{"mcp-access"}
	}
	opts.Azure.TokenIssuer = azureB2CIssuer
	azure, err := providers.NewAzureB2C(opts)
	if err != nil {
		t.Fatal(err)
	}
	_, upstream := newRouteServer(t, azure).upstreamAuthorize(nil)
	return upstream
}

func TestNewAzureB2CRefuses(t *testing.T) {
	t.Parallel()
	b2cIssuer := "https://mytenant.b2clogin.com/tenant-guid/v2.0/"
	issuer := providers.AzureOptions{TokenIssuer: b2cIssuer, RequiredScopes: []string{"mcp-access"}}
	cases := []struct {
		name string
		opts providers.AzureB2COptions
		want string
	}{
		{"onmicrosoft suffix", providers.AzureB2COptions{TenantName: "mytenant.onmicrosoft.com", PolicyName: "B2C_1_susi", Azure: issuer}, "short name"},
		{"no tenant", providers.AzureB2COptions{PolicyName: "B2C_1_susi", Azure: issuer}, "TenantName"},
		{"no policy", providers.AzureB2COptions{TenantName: "mytenant", Azure: issuer}, "PolicyName"},
		{"no issuer", providers.AzureB2COptions{TenantName: "mytenant", PolicyName: "B2C_1_susi"}, "TokenIssuer"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.opts.Azure.Proxy = proxyOptions()
			if _, err := providers.NewAzureB2C(c.opts); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want one naming %s", err, c.want)
			}
		})
	}
}

func TestAzureB2CHasNoOnBehalfOfFlow(t *testing.T) {
	t.Parallel()
	opts := proxyOptions()
	azure, err := providers.NewAzureB2C(providers.AzureB2COptions{
		TenantName: "mytenant", PolicyName: "B2C_1_susi",
		Azure: providers.AzureOptions{RequiredScopes: []string{"mcp-access"}, TokenIssuer: azureB2CIssuer, Proxy: opts},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := azure.ExchangeOBO(t.Context(), "user-token", "https://graph.microsoft.com/.default"); err == nil || !strings.Contains(err.Error(), "B2C") {
		t.Errorf("err = %v", err)
	}
}
