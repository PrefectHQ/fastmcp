package oauth

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// registrationErrorBody is the RFC 7591 section 3.2.2 error response.
type registrationErrorBody struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
}

func registrationError(w http.ResponseWriter, description string) {
	writeJSON(w, http.StatusBadRequest, registrationErrorBody{Error: "invalid_client_metadata", Description: description})
}

// maxRegistrationSize caps a registration request's body.
const maxRegistrationSize = 64 << 10

// authMethods are the token_endpoint_auth_method values a registration
// may ask for.
var authMethods = []string{"none", "client_secret_post", "client_secret_basic", "private_key_jwt"}

// register serves RFC 7591 dynamic client registration as the MCP SDK's
// RegistrationHandler does: it checks the metadata, issues a client ID and,
// unless the client asks for none, a secret, and stores the client.
//
// Unlike the SDK, it reads at most 64 KiB, which is far more than any
// client's metadata, since anyone may register and each client is kept;
// and it drops jwks and jwks_uri, which it never reads, so a client cannot
// make it keep a large key set.
//
// Also unlike the SDK, each redirect URI must suit the client's
// application_type, by [RedirectAllowedForApplicationType], as the MCP
// specification requires redirect URIs on localhost or https. That
// refuses javascript:, data:, file:, and vbscript: URIs, which no
// legitimate client uses, and http on a host other than loopback.
func (p *Provider) register(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(r, maxRegistrationSize)
	if err != nil {
		bodyFailed(w, err)
		return
	}
	client, description := parseClientMetadata(body)
	if description != "" {
		registrationError(w, description)
		return
	}
	client.JWKS, client.JWKSURI = nil, ""
	opts := p.opts.ClientRegistration
	if client.TokenEndpointAuthMethod == "" {
		client.TokenEndpointAuthMethod = "client_secret_post"
	}
	// This server checks only the secrets it issues; it holds no key to
	// verify a private_key_jwt assertion, so such a client could never
	// get a token.
	if client.TokenEndpointAuthMethod == "private_key_jwt" {
		registrationError(w, "token_endpoint_auth_method 'private_key_jwt' is not supported")
		return
	}
	if client.TokenEndpointAuthMethod != "none" {
		client.ClientSecret = randomHex()
	}
	if client.Scope == "" && !client.scopeGiven && opts.DefaultScopes != nil {
		client.Scope = strings.Join(opts.DefaultScopes, " ")
	} else if client.scopeGiven && opts.ValidScopes != nil {
		if invalid := scopesOutside(strings.Fields(client.Scope), opts.ValidScopes); len(invalid) > 0 {
			registrationError(w, "Requested scopes are not valid: "+strings.Join(invalid, ", "))
			return
		}
	}
	if problem := grantProblem(client.GrantTypes, client.ResponseTypes); problem != "" {
		registrationError(w, problem)
		return
	}
	for _, uri := range client.RedirectURIs {
		if !RedirectAllowedForApplicationType(uri, client.ApplicationType) {
			writeJSON(w, http.StatusBadRequest, registrationErrorBody{
				Error:       "invalid_redirect_uri",
				Description: "Redirect URI '" + uri + "' is not allowed for application_type '" + client.ApplicationType + "'.",
			})
			return
		}
	}
	client.ClientID = newUUID()
	issuedAt := time.Now().Unix()
	client.ClientIDIssuedAt = &issuedAt
	// RFC 7591 section 3.2.1: a secret comes with its expiry, 0 for never.
	if client.ClientSecret != "" {
		expiresAt := int64(0)
		if opts.ClientSecretExpiry > 0 {
			expiresAt = issuedAt + int64(opts.ClientSecretExpiry/time.Second)
		}
		client.ClientSecretExpiresAt = &expiresAt
	}
	if err := p.backend.RegisterClient(r.Context(), &client.Client); err != nil {
		var regErr *RegistrationError
		if errors.As(err, &regErr) {
			writeJSON(w, http.StatusBadRequest, registrationErrorBody{Error: regErr.Code, Description: regErr.Description})
			return
		}
		internalError(w)
		return
	}
	writeJSON(w, http.StatusCreated, client.Client)
}

// grantProblem says why a client that registers itself may not have these
// grant and response types, or returns "" when it may. A client ID
// metadata document is held to the same rules.
func grantProblem(grantTypes, responseTypes []string) string {
	switch {
	case !slices.Contains(grantTypes, GrantAuthorizationCode):
		return "grant_types must include 'authorization_code'"
	case slices.Contains(grantTypes, GrantJWTBearer):
		// The identity assertion grant is for clients registered out of
		// band, so a client that registers itself cannot reach it.
		return "grant_types must not include '" + GrantJWTBearer + "'; the identity-assertion grant requires a pre-registered client"
	case !slices.Contains(responseTypes, "code"):
		return "response_types must include 'code' for authorization_code grant"
	}
	return ""
}

// scopesOutside returns the requested scopes that are not valid, sorted.
func scopesOutside(requested, valid []string) []string {
	var invalid []string
	for _, s := range requested {
		if !slices.Contains(valid, s) && !slices.Contains(invalid, s) {
			invalid = append(invalid, s)
		}
	}
	sort.Strings(invalid)
	return invalid
}

// randomHex returns 32 random bytes in hex, as Python's
// secrets.token_hex(32).
func randomHex() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// newUUID returns a random RFC 9562 version 4 UUID, as Python's uuid4.
func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// registrationRequest is a parsed registration, and whether it gave a
// scope, which an empty Scope cannot tell.
type registrationRequest struct {
	Client
	scopeGiven bool
}

// parseClientMetadata reads a registration request as the MCP SDK's
// OAuthClientMetadata model does, or returns pydantic's description of
// what is wrong with it. Members it does not know are ignored.
func parseClientMetadata(body []byte) (*registrationRequest, string) {
	members, problem := jsonMembers(body)
	if problem != "" {
		return nil, problem
	}
	req := &registrationRequest{Client: Client{ResponseTypes: []string{"code"}, GrantTypes: slices.Clone(defaultGrantTypes), ApplicationType: "native"}}
	c := &req.Client
	var errs fieldErrors
	optional := func(name string) (json.RawMessage, bool) {
		raw, ok := members[name]
		return raw, ok && !isNull(raw)
	}
	stringList := func(name string, into *[]string, nullable bool) {
		raw, ok := members[name]
		if !ok || nullable && isNull(raw) {
			return
		}
		if list, valid := jsonStrings(&errs, name, raw); valid {
			*into = list
		}
	}
	stringField := func(name string, into *string) bool {
		raw, ok := optional(name)
		if !ok {
			return false
		}
		s, valid := jsonString(&errs, name, raw)
		*into = s
		return valid
	}
	urlField := func(name string, into *string) {
		raw, ok := optional(name)
		if !ok {
			return
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			errs.add(name, msgURLType)
			return
		}
		if s == "" {
			return
		}
		if normalized, valid := checkURL(&errs, name, s, true); valid {
			if !isHTTPURL(normalized) {
				errs.add(name, msgURLScheme)
				return
			}
			*into = normalized
		}
	}
	stringList("response_types", &c.ResponseTypes, false)
	req.scopeGiven = stringField("scope", &c.Scope)
	stringField("client_name", &c.ClientName)
	urlField("client_uri", &c.ClientURI)
	urlField("logo_uri", &c.LogoURI)
	stringList("contacts", &c.Contacts, true)
	urlField("tos_uri", &c.TOSURI)
	urlField("policy_uri", &c.PolicyURI)
	urlField("jwks_uri", &c.JWKSURI)
	if raw, ok := optional("jwks"); ok {
		c.JWKS = raw
	}
	stringField("software_id", &c.SoftwareID)
	stringField("software_version", &c.SoftwareVersion)
	parseRedirectURIs(&errs, members, c)
	if raw, ok := optional("token_endpoint_auth_method"); ok {
		var s string
		if json.Unmarshal(raw, &s) != nil || !slices.Contains(authMethods, s) {
			errs.add("token_endpoint_auth_method", literalMessage(authMethods...))
		}
		c.TokenEndpointAuthMethod = s
	}
	stringList("grant_types", &c.GrantTypes, false)
	if raw, ok := members["application_type"]; ok {
		var s string
		if json.Unmarshal(raw, &s) != nil || s != "web" && s != "native" {
			errs.add("application_type", literalMessage("web", "native"))
		}
		c.ApplicationType = s
	}
	if len(errs) > 0 {
		return nil, errs.String()
	}
	return req, ""
}

// parseRedirectURIs reads redirect_uris, which a registration must give,
// as null or a list of at least one URL.
func parseRedirectURIs(errs *fieldErrors, members map[string]json.RawMessage, c *Client) {
	raw, ok := members["redirect_uris"]
	switch {
	case !ok:
		errs.add("redirect_uris", msgRequired)
		return
	case isNull(raw):
		return
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		errs.add("redirect_uris", msgArray)
		return
	}
	uris := make([]string, 0, len(items))
	valid := true
	for i, item := range items {
		loc := "redirect_uris." + strconv.Itoa(i)
		var s string
		if json.Unmarshal(item, &s) != nil || isNull(item) {
			errs.add(loc, msgURLType)
			valid = false
			continue
		}
		normalized, ok := checkURL(errs, loc, s, true)
		valid = valid && ok
		uris = append(uris, normalized)
	}
	if valid && len(uris) == 0 {
		errs.add("redirect_uris", "List should have at least 1 item after validation, not 0")
		return
	}
	if valid {
		c.RedirectURIs = uris
	}
}
