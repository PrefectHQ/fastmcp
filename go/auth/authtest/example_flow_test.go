package authtest_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/prefectlabs/fastmcp-go/auth"
	"github.com/prefectlabs/fastmcp-go/auth/authtest"
)

// The client, callback, and PKCE verifier that the flow examples sign in
// with.
const (
	clientID     = "cli"
	callbackURL  = "https://app.example/callback"
	pkceVerifier = "a-pkce-verifier-of-at-least-forty-three-characters"
)

// challengeFor returns the S256 PKCE challenge for verifier.
func challengeFor(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// authorizeQuery returns an authorization request for notes:read with
// the PKCE challenge for pkceVerifier.
func authorizeQuery() url.Values {
	return url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {callbackURL},
		"state":                 {"xyz"},
		"scope":                 {"notes:read"},
		"code_challenge":        {challengeFor(pkceVerifier)},
		"code_challenge_method": {"S256"},
	}
}

// browser is an HTTP client that returns redirects instead of following
// them, so a caller sees where the authorization endpoint sends the user.
var browser = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// authorize sends query to idp's authorization endpoint and returns the
// status and the URL it redirects to, which is empty when it does not.
func authorize(idp *authtest.IDP, query url.Values) (int, *url.URL) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, idp.AuthorizeURL()+"?"+query.Encode(), nil)
	if err != nil {
		panic(err)
	}
	resp, err := browser.Do(req)
	if err != nil {
		panic(err)
	}
	_ = resp.Body.Close()
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		panic(err)
	}
	return resp.StatusCode, location
}

// codeFor returns the code idp's authorization endpoint redirects with
// for query.
func codeFor(idp *authtest.IDP, query url.Values) string {
	_, location := authorize(idp, query)
	return location.Query().Get("code")
}

// exchangeForm returns a token request that redeems code for the
// callback and verifier the examples sign in with.
func exchangeForm(code string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {callbackURL},
		"code_verifier": {pkceVerifier},
		"client_id":     {clientID},
	}
}

// signIn runs the authorization code flow against idp and returns the
// token response.
func signIn(idp *authtest.IDP) map[string]any {
	_, tokens := post(idp.TokenURL(), exchangeForm(codeFor(idp, authorizeQuery())))
	return tokens
}

// get sends a GET request to target and returns the status and the JSON
// body.
func get(target string) (int, map[string]any) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, target, nil)
	if err != nil {
		panic(err)
	}
	return do(req)
}

// post sends form to target and returns the status and the JSON body.
func post(target string, form url.Values) (int, map[string]any) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		panic(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return do(req)
}

// do sends req and returns the status and the JSON body. A body that is
// empty, as the revocation endpoint's is, decodes as nil.
func do(req *http.Request) (int, map[string]any) {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

func ExampleIDP_AuthorizeURL() {
	idp := authtest.New()
	defer idp.Close()

	status, location := authorize(idp, authorizeQuery())
	fmt.Println(status, location.Host+location.Path, location.Query().Get("state"))

	status, tokens := post(idp.TokenURL(), exchangeForm(location.Query().Get("code")))
	fmt.Println(status, tokens["token_type"], tokens["scope"])
	// Output:
	// 302 app.example/callback xyz
	// 200 Bearer notes:read
}

func ExampleIDP_TokenURL() {
	idp := authtest.New()
	defer idp.Close()
	tokens := signIn(idp)
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {fmt.Sprint(tokens["refresh_token"])}}

	first, _ := post(idp.TokenURL(), refresh)
	second, body := post(idp.TokenURL(), refresh)
	fmt.Println(first, second, body["error"])
	// Output: 200 400 invalid_grant
}

func ExampleIDP_RevocationURL() {
	idp := authtest.New()
	defer idp.Close()
	refreshToken := fmt.Sprint(signIn(idp)["refresh_token"])

	revoked, _ := post(idp.RevocationURL(), url.Values{"token": {refreshToken}})
	status, body := post(idp.TokenURL(), url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}})
	fmt.Println(revoked, status, body["error"])
	// Output: 200 400 invalid_grant
}

func ExampleIDP_Revoked() {
	idp := authtest.New()
	defer idp.Close()

	_, _ = post(idp.RevocationURL(), url.Values{"token": {"token-1"}, "token_type_hint": {"refresh_token"}})
	_, _ = post(idp.RevocationURL(), url.Values{"token": {"token-2"}})
	fmt.Println(idp.Revoked())
	// Output: [token-1 token-2]
}

func ExampleIDP_ConfigurationURL() {
	idp := authtest.New()
	defer idp.Close()

	_, doc := get(idp.ConfigurationURL())
	fmt.Println(doc["issuer"] == idp.URL, doc["token_endpoint"] == idp.TokenURL(), doc["code_challenge_methods_supported"])
	// Output: true true [S256]
}

func ExampleIDP_SetTokenOptions() {
	idp := authtest.New()
	defer idp.Close()
	idp.SetTokenOptions(authtest.TokenOptions{Subject: "bob", NoRefresh: true})

	tokens := signIn(idp)
	fmt.Println(verify(jwksVerifier(idp), fmt.Sprint(tokens["access_token"])), tokens["refresh_token"])
	// Output: bob <nil>
}

func ExampleTokenOptions() {
	idp := authtest.New()
	defer idp.Close()
	idp.SetTokenOptions(authtest.TokenOptions{
		Audience:  "https://mcp.example/mcp",
		Scope:     "notes:read notes:write",
		ExpiresIn: 60,
		Claims:    map[string]any{"tenant": "acme"},
		Extra:     map[string]any{"refresh_token_expires_in": 86400},
	})
	v, err := auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI:  idp.JWKSURI(),
		Issuer:   []string{idp.URL},
		Audience: []string{"https://mcp.example/mcp"},
	})
	if err != nil {
		panic(err)
	}

	tokens := signIn(idp)
	got, err := v.VerifyToken(context.Background(), fmt.Sprint(tokens["access_token"]))
	if err != nil {
		panic(err)
	}
	fmt.Println(got.Scopes, got.Claims["tenant"], tokens["expires_in"], tokens["refresh_token_expires_in"])
	// Output: [notes:read notes:write] acme 60 86400
}

func ExampleErrorBody() {
	idp := authtest.New()
	defer idp.Close()
	idp.SetFault(authtest.ErrorBody)

	status, body := post(idp.TokenURL(), url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"r-1"}})
	fmt.Println(status, body["error"])
	// Output: 200 server_error
}
