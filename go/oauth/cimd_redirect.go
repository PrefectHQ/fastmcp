package oauth

import (
	"slices"
	"strings"
)

// cimdRedirects is the redirect rule of a client resolved from a document,
// Python FastMCP's ProxyDCRClient.validate_redirect_uri for a client with
// a CIMD document: a redirect URI must match one of the document's
// redirect_uris and, when the server configures patterns, one of those.
// A client without a document may use none.
type cimdRedirects struct{ patterns []string }

func (r cimdRedirects) ValidateRedirectURI(c *Client, requested *string) (string, error) {
	if c.CIMD == nil {
		return "", &InvalidRedirectURIError{"Client has no CIMD document"}
	}
	if requested == nil {
		return r.onlyRedirectURI(c)
	}
	uri := *requested
	if !ValidateRedirectURI(uri, nil) {
		return "", &InvalidRedirectURIError{"Redirect URI '" + uri + "' uses an unsafe scheme."}
	}
	if err := checkApplicationType(c, uri); err != nil {
		return "", err
	}
	if !slices.ContainsFunc(c.CIMD.RedirectURIs, func(p string) bool { return MatchesAllowedPattern(uri, p) }) {
		return "", &InvalidRedirectURIError{"Redirect URI '" + uri + "' does not match CIMD redirect_uris."}
	}
	if r.patterns != nil && !ValidateRedirectURI(uri, r.patterns) {
		return "", &InvalidRedirectURIError{"Redirect URI '" + uri + "' does not match allowed patterns."}
	}
	return uri, nil
}

// onlyRedirectURI returns the redirect URI of a request that names none:
// the document's only one, when it is not a pattern.
func (r cimdRedirects) onlyRedirectURI(c *Client) (string, error) {
	if len(c.CIMD.RedirectURIs) != 1 {
		return "", &InvalidRedirectURIError{"redirect_uri must be specified when CIMD lists multiple redirect_uris."}
	}
	candidate := c.CIMD.RedirectURIs[0]
	if strings.Contains(candidate, "*") {
		return "", &InvalidRedirectURIError{"redirect_uri must be specified when CIMD redirect_uris uses wildcards."}
	}
	resolved, ok := normalizeURL(candidate)
	if !ok {
		return "", &InvalidRedirectURIError{"Invalid CIMD redirect_uri: " + urlMessage(candidate)}
	}
	if !ValidateRedirectURI(resolved, r.patterns) {
		return "", &InvalidRedirectURIError{"Redirect URI '" + resolved + "' does not match allowed patterns."}
	}
	if err := checkApplicationType(c, resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func checkApplicationType(c *Client, uri string) error {
	if RedirectAllowedForApplicationType(uri, c.ApplicationType) {
		return nil
	}
	return &InvalidRedirectURIError{"Redirect URI '" + uri + "' is not allowed for application_type '" + cmpOr(c.ApplicationType, "None") + "'."}
}
