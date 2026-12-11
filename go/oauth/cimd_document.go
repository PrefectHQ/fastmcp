package oauth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// A CIMDDocument is a client ID metadata document
// (draft-parecki-oauth-client-id-metadata-document): the OAuth client
// metadata a client publishes at an https URL, which is then its client
// ID. It is Python FastMCP's CIMDDocument. An empty string or a nil slice
// is a member the document left out or set to null.
type CIMDDocument struct {
	// ClientID must be the URL the document was fetched from. It is
	// normalized as a browser reads it.
	ClientID   string
	ClientName string
	// ClientURI, LogoURI, TOSURI, PolicyURI, and JWKSURI are http or
	// https URLs, normalized as a browser reads them.
	ClientURI string
	LogoURI   string
	// RedirectURIs are the redirect URIs the client may use, kept as
	// written, since they may be patterns such as
	// http://localhost:*/callback. There is at least one.
	RedirectURIs []string
	// TokenEndpointAuthMethod is "none" or "private_key_jwt": a document
	// is public, so it cannot carry a shared secret.
	TokenEndpointAuthMethod string
	// GrantTypes default to ["authorization_code"].
	GrantTypes []string
	// ResponseTypes default to ["code"].
	ResponseTypes []string
	Scope         string
	Contacts      []string
	TOSURI        string
	PolicyURI     string
	JWKSURI       string
	// JWKS is the client's JSON Web Key Set, a JSON object.
	JWKS            json.RawMessage
	SoftwareID      string
	SoftwareVersion string
}

// ErrInvalidCIMD is wrapped by every error that refuses a client ID
// metadata document for its content: one that is not JSON, fails
// validation, names another client ID, or names a JWKS URI that cannot be
// fetched safely.
var ErrInvalidCIMD = errors.New("oauth: invalid client ID metadata document")

// ParseCIMDDocument reads a client ID metadata document with the rules of
// Python FastMCP's CIMDDocument model. Every error wraps [ErrInvalidCIMD].
func ParseCIMDDocument(data []byte) (*CIMDDocument, error) {
	members, msg := jsonMembers(data)
	if msg != "" {
		return nil, fmt.Errorf("%w: %s", ErrInvalidCIMD, msg)
	}
	p := cimdParser{members: members}
	doc := &CIMDDocument{
		TokenEndpointAuthMethod: "none",
		GrantTypes:              []string{GrantAuthorizationCode},
		ResponseTypes:           []string{"code"},
	}
	p.httpURL("client_id", &doc.ClientID, true)
	p.str("client_name", &doc.ClientName)
	p.httpURL("client_uri", &doc.ClientURI, false)
	p.httpURL("logo_uri", &doc.LogoURI, false)
	p.redirectURIs(&doc.RedirectURIs)
	p.authMethod(&doc.TokenEndpointAuthMethod)
	p.list("grant_types", &doc.GrantTypes, false)
	p.list("response_types", &doc.ResponseTypes, false)
	p.str("scope", &doc.Scope)
	p.list("contacts", &doc.Contacts, true)
	p.httpURL("tos_uri", &doc.TOSURI, false)
	p.httpURL("policy_uri", &doc.PolicyURI, false)
	p.httpURL("jwks_uri", &doc.JWKSURI, false)
	p.object("jwks", &doc.JWKS)
	p.str("software_id", &doc.SoftwareID)
	p.str("software_version", &doc.SoftwareVersion)
	if len(p.errs) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrInvalidCIMD, p.errs)
	}
	return doc, nil
}

// cimdParser reads the members of a document one field at a time,
// collecting an error for each field that fails.
type cimdParser struct {
	members map[string]json.RawMessage
	errs    fieldErrors
}

// member returns a member that is present and not null.
func (p *cimdParser) member(name string) (json.RawMessage, bool) {
	raw, ok := p.members[name]
	return raw, ok && !isNull(raw)
}

func (p *cimdParser) str(name string, dst *string) {
	if raw, ok := p.member(name); ok {
		*dst, _ = jsonString(&p.errs, name, raw)
	}
}

// httpURL reads an AnyHttpUrl field, which a required field must have.
func (p *cimdParser) httpURL(name string, dst *string, required bool) {
	raw, ok := p.member(name)
	if !ok {
		if required {
			p.errs.add(name, msgRequired)
		}
		return
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		p.errs.add(name, msgURLType)
		return
	}
	normalized, ok := checkURL(&p.errs, name, s, false)
	if !ok {
		return
	}
	if scheme, _, _ := strings.Cut(normalized, ":"); scheme != "http" && scheme != "https" {
		p.errs.add(name, msgURLScheme)
		return
	}
	*dst = normalized
}

// list reads a list of strings; null is allowed only where nullable.
func (p *cimdParser) list(name string, dst *[]string, nullable bool) {
	raw, present := p.members[name]
	if !present || nullable && isNull(raw) {
		return
	}
	if items, ok := jsonStrings(&p.errs, name, raw); ok {
		*dst = items
	}
}

// redirectURIs reads redirect_uris and applies Python's validator: at least
// one, each with a scheme, and an http or https one with a host.
func (p *cimdParser) redirectURIs(dst *[]string) {
	raw, present := p.members["redirect_uris"]
	if !present {
		p.errs.add("redirect_uris", msgRequired)
		return
	}
	items, ok := jsonStrings(&p.errs, "redirect_uris", raw)
	if !ok {
		return
	}
	if len(items) == 0 {
		p.errs.add("redirect_uris", "Value error, CIMD documents must include at least one redirect_uri")
		return
	}
	for _, uri := range items {
		if problem := redirectURIProblem(uri); problem != "" {
			p.errs.add("redirect_uris", "Value error, "+problem)
			return
		}
	}
	*dst = items
}

func redirectURIProblem(uri string) string {
	if strings.TrimFunc(uri, isPythonSpace) == "" {
		return "CIMD redirect_uris must be non-empty strings"
	}
	u, err := parsePyURL(uri)
	switch {
	case err != nil:
		return err.Error()
	case u.scheme == "":
		return "CIMD redirect_uri must have a scheme (e.g. http:// or https://): " + strconv.Quote(uri)
	case (u.scheme == "http" || u.scheme == "https") && u.netloc == "":
		return "CIMD redirect_uri must have a host: " + strconv.Quote(uri)
	}
	return ""
}

// isPythonSpace reports what Python's str.strip removes.
func isPythonSpace(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }

func (p *cimdParser) authMethod(dst *string) {
	raw, present := p.members["token_endpoint_auth_method"]
	if !present {
		return
	}
	var s string
	if json.Unmarshal(raw, &s) != nil || isNull(raw) || s != "none" && s != "private_key_jwt" {
		p.errs.add("token_endpoint_auth_method", literalMessage("none", "private_key_jwt"))
		return
	}
	*dst = s
}

func (p *cimdParser) object(name string, dst *json.RawMessage) {
	raw, ok := p.member(name)
	if !ok {
		return
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		p.errs.add(name, "Input should be a valid dictionary")
		return
	}
	var compact bytes.Buffer
	_ = json.Compact(&compact, raw) // Unmarshal has already parsed raw.
	*dst = compact.Bytes()
}

// MarshalJSON writes the document as Python's model_dump_json does: every
// member in the model's order, null for one left out.
func (d CIMDDocument) MarshalJSON() ([]byte, error) {
	return marshalPython(struct {
		ClientID                string          `json:"client_id"`
		ClientName              *string         `json:"client_name"`
		ClientURI               *string         `json:"client_uri"`
		LogoURI                 *string         `json:"logo_uri"`
		RedirectURIs            []string        `json:"redirect_uris"`
		TokenEndpointAuthMethod string          `json:"token_endpoint_auth_method"`
		GrantTypes              []string        `json:"grant_types"`
		ResponseTypes           []string        `json:"response_types"`
		Scope                   *string         `json:"scope"`
		Contacts                []string        `json:"contacts"`
		TOSURI                  *string         `json:"tos_uri"`
		PolicyURI               *string         `json:"policy_uri"`
		JWKSURI                 *string         `json:"jwks_uri"`
		JWKS                    json.RawMessage `json:"jwks"`
		SoftwareID              *string         `json:"software_id"`
		SoftwareVersion         *string         `json:"software_version"`
	}{
		d.ClientID, nullable(d.ClientName), nullable(d.ClientURI), nullable(d.LogoURI),
		d.RedirectURIs, d.TokenEndpointAuthMethod, d.GrantTypes, d.ResponseTypes,
		nullable(d.Scope), d.Contacts, nullable(d.TOSURI), nullable(d.PolicyURI),
		nullable(d.JWKSURI), d.JWKS, nullable(d.SoftwareID), nullable(d.SoftwareVersion),
	})
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// clone returns a copy that shares no memory with d, so a caller that
// changes a document it was given cannot change the cached one.
func (d *CIMDDocument) clone() *CIMDDocument {
	c := *d
	c.RedirectURIs = slices.Clone(d.RedirectURIs)
	c.GrantTypes = slices.Clone(d.GrantTypes)
	c.ResponseTypes = slices.Clone(d.ResponseTypes)
	c.Contacts = slices.Clone(d.Contacts)
	c.JWKS = bytes.Clone(d.JWKS)
	return &c
}

// IsCIMDClientID reports whether a client ID is a client ID metadata
// document URL: https, with a host and a path other than "/", as Python
// FastMCP's CIMDFetcher.is_cimd_client_id requires. Unlike Python, it also
// applies the rest of the CIMD draft's rules: no username or password, no
// fragment, and no . or .. path segments, even percent-encoded. A
// username lets https://trusted.example.com@evil.example.com/ name one
// host and fetch from another. It also refuses a backslash, which a
// browser reads as a slash, and whitespace and control characters, which
// no URL contains.
func IsCIMDClientID(clientID string) bool {
	u, err := parsePyURL(clientID)
	if err != nil || u.scheme != "https" || u.netloc == "" || u.path == "" || u.path == "/" {
		return false
	}
	return !strings.Contains(u.netloc, "@") && !strings.ContainsAny(clientID, "#\\") &&
		!strings.ContainsFunc(clientID, func(r rune) bool { return r <= ' ' || r == 0x7f }) &&
		!hasDotSegments(u.path)
}
