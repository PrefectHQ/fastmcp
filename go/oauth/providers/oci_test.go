package providers_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/prefectlabs/fastmcp-go/auth/authtest"
	"github.com/prefectlabs/fastmcp-go/oauth"
	"github.com/prefectlabs/fastmcp-go/oauth/providers"
)

// ociDomain is the identity domain of testdata/oci.json.
const ociDomain = "https://idcs-0123456789abcdef0123456789abcdef.identity.oraclecloud.com"

// ociConfigQuery tells domain's discovery URL from another test's, since
// package oauth caches documents by URL for five minutes.
func ociConfigQuery(domain *vendorIDP) string {
	return "?idp=" + url.QueryEscape(domain.Base)
}

// ociRedirector sends a request for a URL of any real host, such as the
// identity domain's, over https or http, to where the vendorIDP moved it,
// and a request for a URL the vendorIDP already moved on.
type ociRedirector struct{ domain *vendorIDP }

func (r ociRedirector) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Hostname() == "127.0.0.1" {
		return http.DefaultTransport.RoundTrip(req)
	}
	original := *req.URL
	original.Scheme = "https"
	moved, err := url.Parse(r.domain.URL(original.String()))
	if err != nil {
		return nil, err
	}
	out := req.Clone(req.Context())
	out.URL, out.Host = moved, ""
	return http.DefaultTransport.RoundTrip(out)
}

// ociProxy is a proxy for domain, configured as Oracle serves it, at its
// own host, with mutate applied to its options.
func ociProxy(t *testing.T, domain *vendorIDP, mutate ...func(*providers.OCIOptions)) *oauth.OIDCProxy {
	t.Helper()
	opts := providers.OCIOptions{
		ConfigURL: ociDomain + "/.well-known/openid-configuration" + ociConfigQuery(domain),
		Discovery: oauth.DiscoveryOptions{HTTPClient: &http.Client{Transport: ociRedirector{domain}}},
		Proxy:     proxyOptions(),
	}
	for _, m := range mutate {
		m(&opts)
	}
	proxy, err := providers.NewOCI(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return proxy
}

func TestOCIDefaults(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "oci")
	proxy := ociProxy(t, domain)
	if got := proxy.RequiredScopes(); !slices.Equal(got, []string{"openid"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
	_, upstream := newRouteServer(t, proxy).upstreamAuthorize(nil)
	want := domain.URL(ociDomain + "/oauth2/v1/authorize")
	if got := upstream.Scheme + "://" + upstream.Host + upstream.Path; got != want {
		t.Errorf("upstream = %s, want %s", got, want)
	}
	if upstream.Query().Has("audience") {
		t.Errorf("upstream sends an audience it was not given: %s", upstream)
	}
}

func TestOCILogin(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "oci")
	domain.SetTokenOptions(authtest.TokenOptions{Audience: "https://oci.example.com", Scope: "openid profile"})
	proxy := ociProxy(t, domain, func(o *providers.OCIOptions) {
		o.Audience = "https://oci.example.com"
		o.RequiredScopes = []string{"openid", "profile"}
	})
	s := newRouteServer(t, proxy)
	_, upstream := s.upstreamAuthorize(nil)
	if got := upstream.Query().Get("audience"); got != "https://oci.example.com" {
		t.Errorf("audience = %q", got)
	}
	tokens := s.login(nil)
	if got := verify(proxy, tokens.AccessToken); got != "alice" {
		t.Errorf("verify = %q (%s)", got, tokens.raw)
	}
}

func TestOCIRefusesAnotherAudience(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "oci")
	domain.SetTokenOptions(authtest.TokenOptions{Audience: "https://other.example.com", Scope: "openid"})
	proxy := ociProxy(t, domain, func(o *providers.OCIOptions) { o.Audience = "https://oci.example.com" })
	tokens := newRouteServer(t, proxy).login(nil)
	if got := verify(proxy, tokens.AccessToken); got != "refused" {
		t.Errorf("verify a token for another audience = %q", got)
	}
}

func TestOCIChecksTheIssuerOffOracleHosts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		configURL string
		skip      bool
		wantErr   string
	}{
		{"Oracle host", ociDomain + "/.well-known/openid-configuration", false, ""},
		{"Oracle host in upper case", "https://" + strings.ToUpper(strings.TrimPrefix(ociDomain, "https://")) + "/.well-known/openid-configuration", false, ""},
		{"http", "http://" + strings.TrimPrefix(ociDomain, "https://") + "/.well-known/openid-configuration", false, "SkipIssuerCheck"},
		{"a host that only starts like Oracle's", ociDomain + ".evil.example/.well-known/openid-configuration", false, "SkipIssuerCheck"},
		{"a custom host, told to skip", "https://login.example.com/.well-known/openid-configuration", true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			domain := newVendorIDP(t, "oci")
			_, err := providers.NewOCI(t.Context(), providers.OCIOptions{
				ConfigURL: c.configURL + ociConfigQuery(domain),
				Discovery: oauth.DiscoveryOptions{SkipIssuerCheck: c.skip, HTTPClient: &http.Client{Transport: ociRedirector{domain}}},
				Proxy:     proxyOptions(),
			})
			if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Errorf("err = %v, want one naming %q", err, c.wantErr)
			}
		})
	}
}

func TestOCIKeepsACustomVerifier(t *testing.T) {
	t.Parallel()
	domain := newVendorIDP(t, "oci")
	custom := providers.NewGitHubTokenVerifier(providers.GitHubVerifierOptions{RequiredScopes: []string{"custom"}})
	proxy := ociProxy(t, domain, func(o *providers.OCIOptions) { o.Proxy.TokenVerifier = custom })
	if got := proxy.RequiredScopes(); !slices.Equal(got, []string{"custom"}) {
		t.Errorf("RequiredScopes = %v", got)
	}
}
