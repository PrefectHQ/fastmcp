package oauth

import (
	"fmt"
	"net/http"
	"strconv"
)

// idJAGGrantProfile is the SEP-990 grant profile the metadata advertises
// when the token endpoint accepts an ID-JAG.
const idJAGGrantProfile = "urn:ietf:params:oauth:grant-profile:id-jag"

// serverMetadata is the RFC 8414 document in the MCP SDK's member order,
// so both serve the same bytes.
type serverMetadata struct {
	Issuer                                 string    `json:"issuer"`
	AuthorizationEndpoint                  string    `json:"authorization_endpoint"`
	TokenEndpoint                          string    `json:"token_endpoint"`
	RegistrationEndpoint                   string    `json:"registration_endpoint,omitempty"`
	ScopesSupported                        *[]string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported                 []string  `json:"response_types_supported"`
	GrantTypesSupported                    []string  `json:"grant_types_supported"`
	TokenEndpointAuthMethodsSupported      []string  `json:"token_endpoint_auth_methods_supported"`
	ServiceDocumentation                   string    `json:"service_documentation,omitempty"`
	RevocationEndpoint                     string    `json:"revocation_endpoint,omitempty"`
	RevocationEndpointAuthMethodsSupported []string  `json:"revocation_endpoint_auth_methods_supported,omitempty"`
	CodeChallengeMethodsSupported          []string  `json:"code_challenge_methods_supported"`
	ClientIDMetadataDocumentSupported      bool      `json:"client_id_metadata_document_supported,omitempty"`
	AuthorizationResponseIssSupported      bool      `json:"authorization_response_iss_parameter_supported,omitempty"`
	AuthorizationGrantProfilesSupported    []string  `json:"authorization_grant_profiles_supported,omitempty"`
}

// buildMetadata writes the authorization server metadata as the MCP SDK's
// build_metadata does, with the endpoints under BaseURL and the issuer
// from IssuerURL, and the OAuth proxy's additions that the options ask
// for.
func (p *Provider) buildMetadata() ([]byte, error) {
	m := serverMetadata{
		Issuer:                            p.issuer,
		AuthorizationEndpoint:             p.EndpointURL("/authorize"),
		TokenEndpoint:                     p.EndpointURL("/token"),
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{GrantAuthorizationCode, GrantRefreshToken},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_post", "client_secret_basic"},
		CodeChallengeMethodsSupported:     []string{"S256"},
	}
	if scopes := p.opts.ClientRegistration.ValidScopes; scopes != nil {
		m.ScopesSupported = &scopes
	}
	if p.opts.IdentityAssertion {
		m.GrantTypesSupported = append(m.GrantTypesSupported, GrantJWTBearer)
		m.AuthorizationGrantProfilesSupported = []string{idJAGGrantProfile}
	}
	if p.opts.ServiceDocumentationURL != "" {
		docs, ok := normalizeURL(p.opts.ServiceDocumentationURL)
		if !ok || !isHTTPURL(docs) {
			return nil, fmt.Errorf("oauth: ServiceDocumentationURL %q is not an http or https URL", p.opts.ServiceDocumentationURL)
		}
		m.ServiceDocumentation = docs
	}
	if p.opts.ClientRegistration.Enabled {
		m.RegistrationEndpoint = p.EndpointURL("/register")
	}
	if p.opts.Revocation {
		m.RevocationEndpoint = p.EndpointURL("/revoke")
		m.RevocationEndpointAuthMethodsSupported = []string{"client_secret_post", "client_secret_basic"}
	}
	m.AuthorizationResponseIssSupported = !p.opts.OmitIssuerFromRedirects
	if p.opts.CIMD != nil {
		m.ClientIDMetadataDocumentSupported = true
	}
	if p.opts.TokenEndpointAuthMethods != nil {
		m.TokenEndpointAuthMethodsSupported = p.opts.TokenEndpointAuthMethods
	}
	return marshalPython(m)
}

// metadataHandler serves the metadata to any origin, with a cache
// lifetime of an hour.
func (p *Provider) metadataHandler() http.Handler {
	serve := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(p.metadata)))
		_, _ = w.Write(p.metadata)
	})
	return route(cors(serve, http.MethodGet, http.MethodOptions), http.MethodGet, http.MethodOptions)
}
