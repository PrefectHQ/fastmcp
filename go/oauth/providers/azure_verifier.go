package providers

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/internal/must"
)

// AzureVerifierOptions configure [NewAzureJWTVerifier].
type AzureVerifierOptions struct {
	// ClientID is the app registration's application (client) ID.
	// Required.
	ClientID string
	// TenantID is the Entra ID tenant: a tenant ID, or organizations,
	// consumers, or common. Required.
	TenantID string
	// RequiredScopes are the scopes every token must grant, as named under
	// "Expose an API", such as access_as_user: the short form Entra ID
	// puts in the scp claim.
	RequiredScopes []string
	// IdentifierURI is the app's Application ID URI, by default
	// api://<ClientID>, which the advertised scopes are prefixed with.
	IdentifierURI string
	// BaseAuthority is the authority host, by default
	// login.microsoftonline.com.
	BaseAuthority string
	// AllowedTenants, when set, are the tenant IDs whose tokens the
	// verifier accepts. A multi-tenant TenantID needs them: Python FastMCP
	// then accepts a token from any tenant.
	AllowedTenants []string
	// HTTPClient fetches the tenant's keys in place of the verifier's
	// default client.
	HTTPClient *http.Client
	// Logger receives the verifier's warnings. Nil means slog.Default().
	Logger *slog.Logger
}

// An AzureJWTVerifier verifies Microsoft Entra ID access tokens for one
// app, for a server that only verifies them, such as behind a
// [auth.RemoteAuthProvider]: Python FastMCP's AzureJWTVerifier. It checks
// the tenant's keys, issuer, and the app's client ID or Application ID URI
// as audience, and the required scopes in their short form, while it
// advertises them, and asks for them in challenges, in the full form
// clients request from Entra ID, such as api://<client ID>/read.
type AzureJWTVerifier struct {
	*auth.JWTVerifier
	identifierURI string
}

// NewAzureJWTVerifier returns a verifier for opts, or an error when the
// client ID or tenant is missing, or the tenant is multi-tenant and opts
// names no AllowedTenants.
func NewAzureJWTVerifier(opts AzureVerifierOptions) (*AzureJWTVerifier, error) {
	switch {
	case opts.ClientID == "":
		return nil, errors.New("providers: an AzureJWTVerifier needs a ClientID")
	case opts.TenantID == "":
		return nil, errors.New("providers: an AzureJWTVerifier needs a TenantID")
	}
	authority := opts.BaseAuthority
	if authority == "" {
		authority = azureDefaultAuthority
	}
	identifierURI := opts.IdentifierURI
	if identifierURI == "" {
		identifierURI = "api://" + opts.ClientID
	}
	issuers, err := azureIssuers(authority, opts.TenantID, "", opts.AllowedTenants)
	if err != nil {
		return nil, err
	}
	// A JWKS URI and RS256 are options NewJWTVerifier always accepts.
	verifier := must.Value(auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI:        "https://" + authority + "/" + opts.TenantID + "/discovery/v2.0/keys",
		Issuer:         issuers,
		Audience:       []string{opts.ClientID, identifierURI},
		Algorithm:      "RS256",
		RequiredScopes: opts.RequiredScopes,
		HTTPClient:     opts.HTTPClient,
		Logger:         opts.Logger,
	}))
	return &AzureJWTVerifier{JWTVerifier: verifier, identifierURI: identifierURI}, nil
}

// ScopesSupported returns the required scopes in the full form clients
// request from Entra ID.
func (v *AzureJWTVerifier) ScopesSupported() []string {
	return v.ChallengeScopes(nil)
}

// ChallengeScopes returns required, or the verifier's required scopes when
// it is nil, each prefixed with the Application ID URI unless it is an
// OpenID Connect scope or already names a resource.
func (v *AzureJWTVerifier) ChallengeScopes(required []string) []string {
	if required == nil {
		required = v.RequiredScopes()
	}
	return azureScopes{identifierURI: v.identifierURI}.prefix(required)
}
