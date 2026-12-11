package providers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	fastmcp "github.com/prefectlabs/fastmcp-go"
	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/internal/must"
	"github.com/prefectlabs/fastmcp-go/oauth"
)

// azureDefaultAuthority is Microsoft Entra ID's authority host in the
// public cloud.
const azureDefaultAuthority = "login.microsoftonline.com"

// azureOIDCScopes are the OpenID Connect scopes, which Entra ID takes
// without a resource prefix and never puts in an access token's scp claim.
var azureOIDCScopes = []string{"openid", "profile", "email", "offline_access"}

// azureMultiTenantIDs are the authorities that sign in users of many
// tenants. A token issued through one names the user's tenant in iss,
// never the authority's name, so no single issuer can be pinned.
var azureMultiTenantIDs = []string{"organizations", "consumers", "common"}

// AzureOptions configure [NewAzure].
type AzureOptions struct {
	// TenantID is the Entra ID tenant: a tenant ID, or for apps that sign
	// in users of many tenants, organizations, consumers, or common.
	// Required.
	TenantID string
	// RequiredScopes are the scopes of the app's API, as named under
	// "Expose an API" and without the identifier URI, such as read and
	// write. They are prefixed with IdentifierURI when the proxy asks Entra
	// ID for them, checked on every token, and advertised to clients. At
	// least one must not be an OpenID Connect scope, since Entra ID puts
	// only the API's scopes in an access token. Required.
	RequiredScopes []string
	// IdentifierURI is the app's Application ID URI, by default
	// api://<UpstreamClientID>.
	IdentifierURI string
	// AdditionalAuthorizeScopes are scopes of other APIs, in full, such
	// as User.Read for Microsoft Graph, which the proxy asks for at
	// authorization so the server can call those APIs on the user's
	// behalf. They are not prefixed, not checked, and not advertised.
	// offline_access is always added, so Entra ID issues refresh tokens.
	AdditionalAuthorizeScopes []string
	// BaseAuthority is the authority host, by default
	// login.microsoftonline.com. For Azure Government, use
	// login.microsoftonline.us.
	BaseAuthority string
	// TokenIssuer, when set, is the one iss the verifier accepts, in
	// place of https://<BaseAuthority>/<TenantID>/v2.0.
	TokenIssuer string
	// AllowedTenants, when set, are the tenant IDs whose tokens the
	// verifier accepts, each as the issuer
	// https://<BaseAuthority>/<tenant>/v2.0. A multi-tenant TenantID
	// needs these or TokenIssuer: Python FastMCP then accepts a token
	// from any tenant, which lets in the users of every organization
	// that consents to the app.
	AllowedTenants []string
	// Proxy configures the proxy: UpstreamClientID and
	// UpstreamClientSecret are the app registration's, and BaseURL is
	// required. The upstream endpoints default to the tenant's v2.0
	// endpoints, and TokenVerifier to an [auth.JWTVerifier] for the
	// tenant's keys, the app's audiences, and RequiredScopes. A nil
	// ExtraAuthorizeParams sends prompt=select_account, so a user signed
	// in to several Microsoft accounts picks one; a non-nil one replaces
	// it. ValidScopes defaults to RequiredScopes.
	Proxy oauth.ProxyOptions
}

// An Azure is an [oauth.Proxy] in front of Microsoft Entra ID, made by
// [NewAzure] or [NewAzureB2C]: Python FastMCP's AzureProvider. Its
// OBOToken exchanges the user's token for one to another API, such as
// Microsoft Graph.
type Azure struct {
	*oauth.Proxy
	obo *azureOBO
}

// NewAzure returns a proxy in front of the Entra ID tenant.
//
// MCP clients ask for the API's scopes in short form, such as read;
// the proxy asks Entra ID for api://<client ID>/read along with
// AdditionalAuthorizeScopes, sends only the API's and the OpenID Connect
// scopes on the code exchange and refreshes, since Entra ID allows one
// resource per token request, and gives clients back the short form. It
// does not send the RFC 8707 resource, which Entra ID's v2.0 endpoints
// do not take. The tokens it issues carry the Entra ID token's identity
// claims, such as oid, tid, and preferred_username, under
// upstream_claims.
func NewAzure(opts AzureOptions) (*Azure, error) {
	return newAzure(opts, true)
}

func newAzure(opts AzureOptions, oboSupported bool) (*Azure, error) {
	proxy := opts.Proxy
	switch {
	case opts.TenantID == "":
		return nil, errors.New("providers: Azure needs a TenantID")
	case proxy.UpstreamClientID == "":
		return nil, errors.New("providers: Azure needs an UpstreamClientID")
	}
	authority := opts.BaseAuthority
	if authority == "" {
		authority = azureDefaultAuthority
	}
	identifierURI := opts.IdentifierURI
	if identifierURI == "" {
		identifierURI = "api://" + proxy.UpstreamClientID
	}
	validation := slices.DeleteFunc(slices.Clone(opts.RequiredScopes), func(s string) bool { return slices.Contains(azureOIDCScopes, s) })
	if len(validation) == 0 {
		return nil, errors.New("providers: Azure needs at least one RequiredScopes entry that is not an OpenID Connect scope, such as read; " +
			"openid, profile, email, and offline_access never appear in an Entra ID access token, so they cannot be checked")
	}
	issuers, err := azureIssuers(authority, opts.TenantID, opts.TokenIssuer, opts.AllowedTenants)
	if err != nil {
		return nil, err
	}
	additional := slices.Clone(opts.AdditionalAuthorizeScopes)
	if !slices.Contains(additional, "offline_access") {
		additional = append(additional, "offline_access")
	}
	tenantBase := "https://" + authority + "/" + opts.TenantID
	if proxy.UpstreamAuthorizationEndpoint == "" {
		proxy.UpstreamAuthorizationEndpoint = tenantBase + "/oauth2/v2.0/authorize"
	}
	if proxy.UpstreamTokenEndpoint == "" {
		proxy.UpstreamTokenEndpoint = tenantBase + "/oauth2/v2.0/token"
	}
	if proxy.TokenVerifier == nil {
		// A JWKS URI and RS256 are options NewJWTVerifier always accepts.
		proxy.TokenVerifier = must.Value(auth.NewJWTVerifier(auth.JWTOptions{
			JWKSURI:        tenantBase + "/discovery/v2.0/keys",
			Issuer:         issuers,
			Audience:       []string{proxy.UpstreamClientID, identifierURI},
			Algorithm:      "RS256",
			RequiredScopes: validation,
			HTTPClient:     proxy.HTTPClient,
			Logger:         proxy.Logger,
		}))
	}
	if proxy.ExtraAuthorizeParams == nil {
		proxy.ExtraAuthorizeParams = map[string]string{"prompt": "select_account"}
	}
	if proxy.ValidScopes == nil {
		proxy.ValidScopes = opts.RequiredScopes
	}
	scopes := azureScopes{identifierURI: identifierURI, required: validation, additional: additional}
	scopes.install(&proxy.Hooks)
	p, err := oauth.NewProxy(proxy)
	if err != nil {
		return nil, err
	}
	a := &Azure{Proxy: p}
	if oboSupported {
		a.obo = newAzureOBO(proxy)
	}
	return a, nil
}

// azureIssuers returns the issuers the default verifier accepts.
func azureIssuers(authority, tenant, tokenIssuer string, allowed []string) ([]string, error) {
	switch {
	case tokenIssuer != "":
		return []string{tokenIssuer}, nil
	case len(allowed) > 0:
		issuers := make([]string, len(allowed))
		for i, t := range allowed {
			issuers[i] = "https://" + authority + "/" + t + "/v2.0"
		}
		return issuers, nil
	case slices.Contains(azureMultiTenantIDs, tenant):
		return nil, fmt.Errorf("providers: the Azure tenant %q signs in users of any tenant, and their tokens name their own tenant as the issuer; "+
			"set AllowedTenants to the tenant IDs to accept, or TokenIssuer", tenant)
	}
	return []string{"https://" + authority + "/" + tenant + "/v2.0"}, nil
}

// azureScopes turns scopes between the short form MCP clients use and the
// full form Entra ID takes: Python's AzureProvider scope hooks.
type azureScopes struct {
	identifierURI string
	// required are the API's scopes a transaction without scopes asks
	// for.
	required []string
	// additional are AdditionalAuthorizeScopes, offline_access included.
	additional []string
}

func (s azureScopes) install(hooks *oauth.ProxyHooks) {
	if hooks.Authorize == nil {
		hooks.Authorize = azureAuthorize
	}
	if hooks.BuildUpstreamAuthorizeURL == nil {
		hooks.BuildUpstreamAuthorizeURL = s.buildAuthorizeURL
	}
	if hooks.PrepareScopesForTokenExchange == nil {
		hooks.PrepareScopesForTokenExchange = s.forTokenExchange
	}
	if hooks.PrepareScopesForUpstreamRefresh == nil {
		hooks.PrepareScopesForUpstreamRefresh = s.forRefresh
	}
	if hooks.TranslateScopesFromIDP == nil {
		hooks.TranslateScopesFromIDP = s.fromIDP
	}
	if hooks.ExtractUpstreamClaims == nil {
		hooks.ExtractUpstreamClaims = azureClaims
	}
}

// azureAuthorize drops the RFC 8707 resource, which Entra ID's v2.0
// endpoints refuse: the scopes name the resource there.
func azureAuthorize(ctx context.Context, client *oauth.Client, params oauth.AuthorizationParams, next func(context.Context, *oauth.Client, oauth.AuthorizationParams) (string, error)) (string, error) {
	params.Resource = ""
	return next(ctx, client, params)
}

// prefix returns scopes with the identifier URI in front of each of the
// API's, leaving OpenID Connect scopes and scopes that already name a
// resource, such as https://graph.microsoft.com/User.Read, as they are.
func (s azureScopes) prefix(scopes []string) []string {
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		if slices.Contains(azureOIDCScopes, scope) || strings.Contains(scope, "/") {
			out = append(out, scope)
			continue
		}
		out = append(out, s.identifierURI+"/"+scope)
	}
	return out
}

// orRequired returns scopes, or the API's required scopes for a client
// that asked for none.
func (s azureScopes) orRequired(scopes []string) []string {
	if len(scopes) == 0 {
		return s.required
	}
	return scopes
}

// buildAuthorizeURL asks Entra ID for the transaction's scopes in full,
// and the additional scopes, while the transaction keeps the short form.
func (s azureScopes) buildAuthorizeURL(txn oauth.ProxyTransaction, build func(oauth.ProxyTransaction) string) string {
	txn.Scopes = append(s.prefix(s.orRequired(txn.Scopes)), s.additional...)
	return build(txn)
}

// forTokenExchange sends the API's scopes in full, and of the additional
// scopes only the OpenID Connect ones, since Entra ID refuses a scope
// missing from the exchange (AADSTS28003) and more than one resource in
// one request (AADSTS28000).
func (s azureScopes) forTokenExchange(scopes []string) []string {
	return s.withOIDC(s.prefix(s.orRequired(scopes)))
}

// forRefresh sends what forTokenExchange sends, less any additional scope
// a grant stored with its own.
func (s azureScopes) forRefresh(scopes []string) []string {
	base := slices.DeleteFunc(slices.Clone(s.orRequired(scopes)), func(scope string) bool { return slices.Contains(s.additional, scope) })
	return s.withOIDC(s.prefix(base))
}

// withOIDC adds the OpenID Connect scopes among the additional ones, and
// drops repeats.
func (s azureScopes) withOIDC(scopes []string) []string {
	for _, scope := range s.additional {
		if slices.Contains(azureOIDCScopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	out := []string{}
	for _, scope := range scopes {
		if !slices.Contains(out, scope) {
			out = append(out, scope)
		}
	}
	return out
}

// fromIDP strips the identifier URI Entra ID echoes in its scope, so a
// client sees the scopes in the form it asked for them.
func (s azureScopes) fromIDP(scopes []string) []string {
	out := make([]string, len(scopes))
	for i, scope := range scopes {
		out[i] = strings.TrimPrefix(scope, s.identifierURI+"/")
	}
	return out
}

// azureClaimNames are the identity claims of an Entra ID access token the
// proxy carries into its own tokens.
var azureClaimNames = []string{
	"sub", "oid", "tid", "azp", "name", "given_name", "family_name",
	"preferred_username", "upn", "email", "roles", "groups",
}

// azureClaims returns the identity claims of the Entra ID access token in
// an upstream token response, read without checking its signature, since
// the verifier checks the token on every request. A response whose access
// token is not a JWT with any of them gives none.
func azureClaims(_ context.Context, tokens map[string]any) (map[string]any, error) {
	token, _ := tokens["access_token"].(string)
	all := azurePayload(token)
	claims := map[string]any{}
	for _, name := range azureClaimNames {
		if value, ok := all[name]; ok {
			claims[name] = value
		}
	}
	if len(claims) == 0 {
		return nil, nil
	}
	return claims, nil
}

// azurePayload returns the claims of a JWT without checking it, or nil
// when token is not one.
func azurePayload(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil
	}
	var all map[string]any
	_ = json.Unmarshal(payload, &all)
	return all
}

// AzureB2COptions configure [NewAzureB2C].
type AzureB2COptions struct {
	// TenantName is the B2C tenant's short name, such as mytenant, without
	// .onmicrosoft.com. Required.
	TenantName string
	// PolicyName is the user flow or custom policy, such as B2C_1_susi.
	// Required.
	PolicyName string
	// CustomDomain, when set, is the authority host in place of
	// <TenantName>.b2clogin.com, such as auth.example.com.
	CustomDomain string
	// Azure configures the proxy as for [NewAzure]. Its TenantID and
	// BaseAuthority come from the fields above, its IdentifierURI defaults
	// to https://<TenantName>.onmicrosoft.com/<UpstreamClientID>, and a
	// nil Proxy.ExtraAuthorizeParams sends none, since B2C user flows
	// refuse prompt=select_account. B2C tokens name the tenant's ID in
	// iss, so Azure.TokenIssuer, such as
	// https://mytenant.b2clogin.com/<tenant ID>/v2.0/, is required.
	Azure AzureOptions
}

// NewAzureB2C returns a proxy in front of an Azure AD B2C user flow:
// Python FastMCP's AzureProvider.from_b2c. B2C does not support the
// on-behalf-of flow, so its OBOToken returns an error.
func NewAzureB2C(opts AzureB2COptions) (*Azure, error) {
	switch {
	case opts.TenantName == "" || opts.PolicyName == "":
		return nil, errors.New("providers: Azure B2C needs a TenantName and a PolicyName")
	case strings.Contains(opts.TenantName, ".onmicrosoft.com"):
		return nil, fmt.Errorf("providers: the B2C TenantName is the short name without .onmicrosoft.com, such as mytenant, not %q", opts.TenantName)
	case opts.Azure.TokenIssuer == "":
		return nil, errors.New("providers: Azure B2C needs Azure.TokenIssuer, the iss of the tenant's tokens, such as https://mytenant.b2clogin.com/<tenant ID>/v2.0/; " +
			"Python FastMCP then checks no issuer")
	}
	azure := opts.Azure
	azure.BaseAuthority = opts.TenantName + ".b2clogin.com"
	if opts.CustomDomain != "" {
		domain := strings.TrimPrefix(strings.TrimPrefix(opts.CustomDomain, "https://"), "http://")
		azure.BaseAuthority = strings.TrimRight(domain, "/")
	}
	azure.TenantID = opts.TenantName + ".onmicrosoft.com/" + opts.PolicyName
	if azure.IdentifierURI == "" {
		azure.IdentifierURI = "https://" + opts.TenantName + ".onmicrosoft.com/" + azure.Proxy.UpstreamClientID
	}
	if azure.Proxy.ExtraAuthorizeParams == nil {
		azure.Proxy.ExtraAuthorizeParams = map[string]string{}
	}
	return newAzure(azure, false)
}

// OBOToken exchanges the token of the request being handled, which
// [fastmcp.AccessToken] returns, for a token to another API with scopes,
// such as https://graph.microsoft.com/Mail.Read: Microsoft Entra ID's
// on-behalf-of flow, Python FastMCP's EntraOBOToken. Call it from a tool.
// The scopes must be among the app's AdditionalAuthorizeScopes, with
// admin consent in the app registration.
//
// It sends one jwt-bearer request to the tenant's token endpoint, and
// keeps the token it gets for the user and scopes until five minutes
// before it expires, so later calls reuse it.
func (a *Azure) OBOToken(ctx context.Context, scopes ...string) (string, error) {
	token, ok := fastmcp.AccessToken(ctx)
	if !ok {
		return "", errors.New("providers: no access token in the context to exchange on behalf of the user")
	}
	return a.ExchangeOBO(ctx, token.Token, scopes...)
}

// ExchangeOBO exchanges assertion, a user's Entra ID access token for
// this app, for a token to another API with scopes, as OBOToken does.
func (a *Azure) ExchangeOBO(ctx context.Context, assertion string, scopes ...string) (string, error) {
	if a.obo == nil {
		return "", errors.New("providers: Azure AD B2C does not support the on-behalf-of flow")
	}
	return a.obo.exchange(ctx, assertion, scopes)
}
