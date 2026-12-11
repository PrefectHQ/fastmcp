package oauth

import (
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strconv"
	"strings"
)

// authorizeErrorBody is an authorization error the endpoint answers
// directly, when it cannot redirect to the client.
type authorizeErrorBody struct {
	Error       string  `json:"error"`
	Description string  `json:"error_description"`
	State       *string `json:"state,omitempty"`
}

// authorizeRequest is the state of one authorization request, which an
// error answer reads: the client and redirect URI once known, and the
// state the client sent.
type authorizeRequest struct {
	p           *Provider
	r           *http.Request
	params      form
	client      *Client
	redirectURI string
	state       *string
}

// authorize serves the authorization endpoint as the MCP SDK's
// AuthorizationHandler does (RFC 6749 section 4.1.1), with Python
// FastMCP's additions when the options ask for them.
func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	params, err := authorizeParams(r)
	if err != nil {
		bodyFailed(w, err)
		return
	}
	rec := newResponseRecorder()
	p.authorizeSDK(rec, r, params)
	if !p.opts.OmitIssuerFromRedirects {
		addIssuer(rec, p.issuer)
	}
	if p.opts.UnknownClientHelp && rec.status == http.StatusBadRequest {
		if clientID, state, ok := unknownClient(rec, params); ok {
			p.unknownClientHelp(w, r, clientID, state)
			return
		}
	}
	rec.replay(w)
}

func (p *Provider) authorizeSDK(w http.ResponseWriter, r *http.Request, params form) {
	req := &authorizeRequest{p: p, r: r, params: params, state: params.ptr("state")}
	var errs fieldErrors
	clientID, hasClientID := params.get("client_id")
	if !hasClientID {
		errs.add("client_id", msgRequired)
	}
	var requested *string
	if raw, ok := params.get("redirect_uri"); ok {
		if normalized, valid := checkRedirectURI(&errs, "redirect_uri", raw); valid {
			requested = &normalized
		}
	}
	code := "invalid_request"
	switch responseType, ok := params.get("response_type"); {
	case !ok:
		errs.add("response_type", msgRequired)
	case responseType != "code":
		errs.add("response_type", literalMessage("code"))
		code = "unsupported_response_type"
	}
	challenge, hasChallenge := params.get("code_challenge")
	if !hasChallenge {
		errs.add("code_challenge", msgRequired)
	}
	if method, ok := params.get("code_challenge_method"); ok && method != "S256" {
		errs.add("code_challenge_method", literalMessage("S256"))
	}
	if len(errs) > 0 {
		req.fail(w, code, errs.String(), true)
		return
	}

	client, err := p.client(r.Context(), clientID)
	if err != nil {
		internalError(w)
		return
	}
	if client == nil {
		req.fail(w, "invalid_request", "Client ID '"+clientID+"' not found", false)
		return
	}
	req.client = client
	redirectURI, err := client.ValidateRedirectURI(requested)
	var invalid *InvalidRedirectURIError
	switch {
	case errors.As(err, &invalid):
		req.fail(w, "invalid_request", invalid.Message, true)
		return
	case err != nil:
		// Any other error is the policy's own failure, whose text is not
		// for the client.
		internalError(w)
		return
	}
	req.redirectURI = redirectURI
	scopes, err := client.ValidateScope(params.ptr("scope"))
	if err != nil {
		req.failWith(w, err)
		return
	}
	resource, ok := p.targetResource(params["resource"])
	if !ok {
		req.fail(w, "invalid_target", "Resource "+params["resource"]+" is not served by this server", true)
		return
	}
	location, err := p.backend.Authorize(r.Context(), client, AuthorizationParams{
		State:                         params["state"],
		Scopes:                        scopes,
		CodeChallenge:                 challenge,
		RedirectURI:                   redirectURI,
		RedirectURIProvidedExplicitly: requested != nil,
		Resource:                      resource,
	})
	if err != nil {
		req.failWith(w, err)
		return
	}
	redirect(w, location)
}

// authorizeParams reads the request's parameters: the query of a GET, and
// the form body otherwise.
func authorizeParams(r *http.Request) (form, error) {
	if r.Method == http.MethodGet {
		return parseQuery(r.URL.RawQuery), nil
	}
	return readForm(r)
}

// failWith answers an error from scope validation or the backend: an
// [AuthorizeError] with its code, and any other error as server_error,
// without its text.
func (req *authorizeRequest) failWith(w http.ResponseWriter, err error) {
	var authErr *AuthorizeError
	if errors.As(err, &authErr) {
		req.fail(w, authErr.Code, authErr.Description, true)
		return
	}
	req.fail(w, "server_error", "An unexpected error occurred", true)
}

// fail answers an authorization error as RFC 6749 section 4.1.2.1 says: a
// redirect to the client with the error when the request named a known
// client and a redirect URI it registered, and 400 with the error as JSON
// otherwise, so a bad request cannot redirect anywhere the client did not
// register.
func (req *authorizeRequest) fail(w http.ResponseWriter, code, description string, loadClient bool) {
	ctx := req.r.Context()
	if req.client == nil && loadClient {
		if clientID := req.params["client_id"]; clientID != "" {
			client, err := req.p.client(ctx, clientID)
			if err != nil {
				internalError(w)
				return
			}
			req.client = client
		}
	}
	if req.redirectURI == "" && req.client != nil {
		var requested *string
		raw, present := req.params.get("redirect_uri")
		normalized, valid := checkRedirectURI(&fieldErrors{}, "redirect_uri", raw)
		if !present || valid {
			if present {
				requested = &normalized
			}
			req.redirectURI, _ = req.client.ValidateRedirectURI(requested)
		}
	}
	if req.client != nil && req.redirectURI != "" && !req.p.uncheckedRedirects {
		params := []queryParam{{"error", code}, {"error_description", description}}
		if req.state != nil {
			params = append(params, queryParam{"state", *req.state})
		}
		redirect(w, constructRedirectURI(req.redirectURI, params))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusBadRequest, authorizeErrorBody{Error: code, Description: description, State: req.state})
}

// addIssuer sets iss on a redirect that carries a code or an error to the
// client, as Python FastMCP's AuthorizationHandler does (RFC 9207), so a
// client can tell which server answered. A redirect elsewhere, such as to
// a login page, is left as it is.
func addIssuer(rec *responseRecorder, issuer string) {
	location := rec.header.Get("Location")
	if rec.status < 300 || rec.status >= 400 || location == "" {
		return
	}
	u, _ := parsePyURL(location)
	query := parseQS(u.query)
	if _, ok := query["error"]; !ok {
		if _, ok := query["code"]; !ok {
			return
		}
	}
	rec.header.Set("Location", BuildClientRedirect(location, nil, issuer))
}

// parseQS reads a query as Python's parse_qs does, which leaves out a
// name without a value.
func parseQS(query string) form {
	f := form{}
	for name, value := range parseQuery(query) {
		if value != "" {
			f[name] = value
		}
	}
	return f
}

// unknownClient reports whether a recorded 400 refused a client ID the
// server does not know, with the client ID and the state it echoed.
func unknownClient(rec *responseRecorder, params form) (clientID string, state *string, ok bool) {
	clientID = params["client_id"]
	var body struct {
		Error       string  `json:"error"`
		Description string  `json:"error_description"`
		State       *string `json:"state"`
	}
	if clientID == "" || json.Unmarshal(rec.body.Bytes(), &body) != nil {
		return "", nil, false
	}
	if body.Error != "invalid_request" || !strings.Contains(strings.ToLower(body.Description), "not found") {
		return "", nil, false
	}
	return clientID, body.State, true
}

// unknownClientHelp answers an authorization request from a client ID the
// server does not know, with the registration endpoint a client should
// register at again. It is still a 400, as OAuth requires, and it never
// redirects, since the redirect URI cannot be trusted.
func (p *Provider) unknownClientHelp(w http.ResponseWriter, r *http.Request, clientID string, state *string) {
	registration := p.base + "/register"
	discovery := p.base + "/.well-known/oauth-authorization-server"
	w.Header().Set("Link", "<"+registration+`>; rel="http://oauth.net/core/2.1/#registration"`)
	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		var page strings.Builder
		_ = unknownClientPage.Execute(&page, map[string]string{
			"ClientID":     clientID,
			"Registration": registration,
			"Discovery":    discovery,
		})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(page.Len()))
		// The page must not be framed, so another site cannot dress it up
		// to mislead the person reading it.
		w.Header().Set("X-Frame-Options", "DENY")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(page.String()))
		return
	}
	body := struct {
		Error                       string  `json:"error"`
		Description                 string  `json:"error_description"`
		State                       *string `json:"state,omitempty"`
		RegistrationEndpoint        string  `json:"registration_endpoint"`
		AuthorizationServerMetadata string  `json:"authorization_server_metadata"`
	}{
		Error: "invalid_request",
		Description: "Client ID '" + clientID + "' is not registered with this server. " +
			"MCP clients should automatically re-register by sending a POST request to the registration_endpoint and retry authorization. " +
			"If this persists, clear cached authentication tokens and reconnect.",
		State:                       state,
		RegistrationEndpoint:        registration,
		AuthorizationServerMetadata: discovery,
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusBadRequest, body)
}

// unknownClientPage is the page a browser gets for an unknown client ID.
// html/template escapes the client ID, which the request controls.
var unknownClientPage = template.Must(template.New("unknown-client").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>Client Not Registered</title>
<style>
body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; background: #f9fafb; color: #0a0a0a; display: flex; justify-content: center; padding: 3rem 1rem; }
.container { background: #fff; border: 1px solid #e5e7eb; border-radius: 1rem; padding: 2.5rem; max-width: 36rem; }
.info-box { border: 1px solid; border-radius: 0.5rem; padding: 1rem; margin: 1rem 0; }
.error { background: #fef2f2; border-color: #f87171; }
.warning { background: #fffbeb; border-color: #fbbf24; }
code { background: rgba(0, 0, 0, 0.05); padding: 2px 6px; border-radius: 3px; }
dt { font-weight: 600; margin-top: 0.5rem; }
</style>
</head>
<body>
<div class="container">
<h1>Client Not Registered</h1>
<div class="info-box error">
<p>The client ID <code>{{.ClientID}}</code> was not found in the server's client registry.</p>
</div>
<div class="info-box warning">
<p>Your MCP client opened this page to complete OAuth authorization, but the server did not recognize its client ID. To fix this:</p>
<ul>
<li>Close this browser window</li>
<li>Clear authentication tokens in your MCP client (or restart it)</li>
<li>Try connecting again - your client should automatically re-register</li>
</ul>
</div>
<details>
<summary>Server endpoints</summary>
<dl>
<dt>Registration endpoint</dt><dd>{{.Registration}}</dd>
<dt>Authorization server metadata</dt><dd>{{.Discovery}}</dd>
</dl>
</details>
</div>
</body>
</html>
`))
