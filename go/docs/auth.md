---
title: Authorization
description: Require bearer tokens on HTTP, verify JWTs and opaque tokens, and tell clients where to get a token.
---

An MCP server on HTTP can require a bearer token, as the
authorization section of the MCP spec describes. The server is the OAuth 2.1 resource server: it verifies the
tokens that an authorization server, such as your identity provider,
issues. It does not issue tokens itself; for a server that does, see
[Authorization server](oauth.md).

FastMCP for Go splits this in two. A provider, a `fastmcp.AuthProvider`,
verifies tokens and serves the routes that tell a client where to get one.
`fastmcp.WithAuth` gives a server a provider. The `auth`
package holds the providers, which follow Python FastMCP's rules, so a token
that a Python FastMCP server accepts, a Go server with the same settings
accepts too, and one that Python refuses, Go refuses.

Authorization covers HTTP only. Over stdio there is no bearer token, as the
spec says, and a handler sees none. To decide which components a caller
with a valid token may see and use, see [Auth checks](auth-checks.md).

## Requiring a token

Give the server a provider with `fastmcp.WithAuth`, as Python FastMCP's
`FastMCP(auth=...)` does. Both `Handler` and `Run` check tokens on POST and
DELETE at the MCP endpoint. Other methods get 405 before the token check.
A POST or DELETE without a valid token gets 401. Even with a valid token,
DELETE gets 405 because the server has no session to end.

In a handler, `fastmcp.AccessToken` returns what the provider learned from
the token.

```go
// bearer is an HTTP transport that sends a bearer token with each request.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}
```

```go
func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}
```

```go
func ExampleWithAuth() {
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"dev-token": {ClientID: "alice"},
	}}
	s := fastmcp.New("notes", fastmcp.WithAuth(verifier))
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ struct{}) (string, error) {
		token, _ := fastmcp.AccessToken(ctx)
		return token.ClientID, nil
	})
	web := httptest.NewServer(s.Handler())
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: bearer("dev-token")}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	got, err := client.CallToolAs[string](ctx, c, "whoami", nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(got)
	// Output: alice
}
```

The handler option `fastmcp.Auth` sets or replaces the provider for one
handler:

```go
func ExampleAuth() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "whoami", func(ctx context.Context, _ struct{}) (string, error) {
		token, _ := fastmcp.AccessToken(ctx)
		return token.ClientID, nil
	})
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"dev-token": {ClientID: "alice"},
	}}
	web := httptest.NewServer(s.Handler(fastmcp.Auth(verifier)))
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: bearer("dev-token")}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	got, err := client.CallToolAs[string](ctx, c, "whoami", nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(got)
	// Output: alice
}
```

`auth.StaticTokenVerifier` accepts a fixed table of tokens, which suits
development and tests. Use one of the verifiers below in production.

A handler checks what a token allows from its scopes, its subject, and its
claims:

```go
func ExampleAccessToken() {
	s := fastmcp.New("notes")
	fastmcp.AddTool(s, "delete_note", func(ctx context.Context, _ struct{}) (string, error) {
		token, ok := fastmcp.AccessToken(ctx)
		if !ok || !slices.Contains(token.Scopes, "notes:write") {
			return "", errors.New("deleting a note needs the notes:write scope")
		}
		return "deleted by " + token.Subject, nil
	})
	verifier := &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{
		"dev-token": {ClientID: "cli", Subject: "alice", Scopes: []string{"notes:read", "notes:write"}},
	}}
	web := httptest.NewServer(s.Handler(fastmcp.Auth(verifier)))
	defer web.Close()

	ctx := context.Background()
	httpClient := &http.Client{Transport: bearer("dev-token")}
	c, err := client.Connect(ctx, client.HTTP(web.URL, client.WithHTTPClient(httpClient)))
	if err != nil {
		panic(err)
	}
	defer func() { _ = c.Close() }()

	got, err := client.CallToolAs[string](ctx, c, "delete_note", nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(got)
	// Output: deleted by alice
}
```

## Errors and challenges

The handler answers as Python FastMCP's does:

| Request | Status | `WWW-Authenticate` |
| --- | --- | --- |
| No `Authorization: Bearer` header | 401 | `Bearer` with the scopes to request and the metadata URL |
| A token the provider refuses or that has expired | 401 | `Bearer error="invalid_token"` |
| A token without a required scope | 403 | `Bearer error="insufficient_scope"` |
| A provider that cannot tell, such as one whose database does not answer | 500 | none |

A provider refuses a token by returning an error that wraps
`fastmcp.ErrInvalidToken`. Any other error means it could not tell, and the
client gets 500 rather than a prompt to sign in again. The verifiers in the
`auth` package refuse a token when their JWKS or introspection endpoint
fails, as Python FastMCP's do, so the client gets 401.

A challenge writes each value as a quoted string, with a quote or a
backslash escaped, so a scope cannot add parameters to it.

The challenge names `resource_metadata` only when the server serves that
metadata, which `auth.RemoteAuthProvider` does:

```go
// challenge sends url a POST with no token and returns the status and the
// WWW-Authenticate challenge of the response.
func challenge(url string) (status, header string) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	_ = resp.Body.Close()
	return resp.Status, resp.Header.Get("WWW-Authenticate")
}
```

```go
func ExampleAuth_challenge() {
	verifier := &auth.StaticTokenVerifier{
		BaseAuthProvider: fastmcp.BaseAuthProvider{Scopes: []string{"notes:read"}},
		Tokens:           map[string]auth.StaticToken{"dev-token": {ClientID: "alice", Scopes: []string{"notes:read"}}},
	}
	provider, err := auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:        verifier,
		AuthorizationServers: []string{"https://login.example.com"},
		BaseURL:              "https://api.example.com",
	})
	if err != nil {
		panic(err)
	}
	web := httptest.NewServer(fastmcp.New("notes").Handler(fastmcp.Auth(provider)))
	defer web.Close()

	status, header := challenge(web.URL)
	fmt.Println(status)
	fmt.Println(header)
	// Output:
	// 401 Unauthorized
	// Bearer scope="notes:read", resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp"
}
```

## Verifying JWTs

`auth.NewJWTVerifier` verifies JWTs that your identity provider signs,
with a key from its JSON Web Key Set or with a PEM public key you give it:

```go
func ExampleNewJWTVerifier() {
	jwks := serveIssuerJWKS("key-1")
	defer jwks.Close()
	verifier, err := auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI:   jwks.URL,
		Algorithm: "EdDSA",
		Issuer:    []string{"https://login.example.com"},
		Audience:  []string{"https://api.example.com/mcp"},
	})
	if err != nil {
		panic(err)
	}
	token := issue(jwt.MapClaims{
		"iss":   "https://login.example.com",
		"aud":   "https://api.example.com/mcp",
		"sub":   "alice",
		"scope": "notes:read notes:write",
		"exp":   time.Now().Add(time.Hour).Unix(),
	})

	verified, err := verifier.VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.Subject, verified.Scopes)
	// Output: alice [notes:read notes:write]
}
```

### Set the audience

Set `Audience` to the server's resource URL, such as
`https://api.example.com/mcp`. Without it the verifier checks no `aud`, as
Python FastMCP's does, so it accepts a token that your identity provider
issued for another service, and anyone who holds such a token can use this
server. The MCP authorization specification forbids that, in its security
considerations under Access Token Privilege Restriction:

> MCP servers **MUST** only accept tokens specifically intended for
> themselves and **MUST** reject tokens that do not include them in the
> audience claim or otherwise verify that they are the intended recipient
> of the token.

`NewJWTVerifier` logs a warning to `JWTOptions.Logger`, or to
`slog.Default()`, when `Audience` is empty. A `RemoteAuthProvider` checks
the audience only through its verifier, so give the verifier an
`Audience`.

### What the verifier refuses

The verifier refuses a token when:

- its `alg` header is not the configured `Algorithm`, which is RS256 by
  default, so a token with `alg` `none` or an HMAC token signed with a
  public key fails;
- its signature does not verify, or its `kid` names no key in the JWKS;
- `exp` has passed, or `nbf` is more than 30 seconds ahead;
- `Issuer` is set and `iss` is not one of them, or `Audience` is set and
  `aud` names none of them;
- it lacks one of `RequiredScopes`, read from the `scope` claim or else
  `scp`.

A JWKS is cached for an hour. A token with an unknown `kid` fetches it
again, at most once every `JWKSRefreshInterval`, 30 seconds by default, so
key rotation works without a flood of fetches. One fetch runs at a time,
and a token whose key is cached never waits for it. A request waits for the
fetch only until its context ends, so a client that disconnects gets its
answer at once. The fetch runs on for up to 30 seconds without it and fills
the cache, so a client cannot use up the refresh interval with a fetch that
never completes.
When the JWKS URI comes from untrusted input, set `SSRFSafe`, which fetches
it through the `auth/ssrf` package: https only, and never a private or
loopback address.

## Opaque tokens and introspection

When your authorization server issues opaque tokens, verify them with its
RFC 7662 introspection endpoint:

```go
// serveIntrospection serves an RFC 7662 endpoint that knows one active
// token.
func serveIntrospection() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, secret, _ := r.BasicAuth(); id != "mcp-server" || secret != "s3cret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.PostFormValue("token") != "opaque-1" {
			_, _ = fmt.Fprint(w, `{"active": false}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"active": true, "client_id": "cli", "sub": "alice", "scope": "notes:read"}`)
	}))
}
```

```go
func ExampleNewIntrospectionTokenVerifier() {
	endpoint := serveIntrospection()
	defer endpoint.Close()
	verifier, err := auth.NewIntrospectionTokenVerifier(auth.IntrospectionOptions{
		IntrospectionURL: endpoint.URL,
		ClientID:         "mcp-server",
		ClientSecret:     "s3cret",
	})
	if err != nil {
		panic(err)
	}

	verified, err := verifier.VerifyToken(context.Background(), "opaque-1")
	if err != nil {
		panic(err)
	}
	fmt.Println(verified.ClientID, verified.Subject, verified.Scopes)
	// Output: cli alice [notes:read]
}
```

A token is active only when the response's `active` is the JSON boolean
`true`. Every request asks the endpoint, so a revoked token stops working
at once.
Set `CacheTTL` to reuse a successful answer for a while; a cached answer
never outlives the token's `exp`.

## Telling clients where to get a token

A client that gets 401 reads the protected resource metadata of RFC 9728 to
learn which authorization server issues tokens for this server.
`auth.NewRemoteAuthProvider` wraps a verifier and serves that metadata.
[Identity providers](providers.md) configures one for Keycloak, Supabase,
WorkOS AuthKit, Auth0, and other providers that register clients
themselves.
`Run` serves the provider's routes beside the MCP endpoint. With `Handler`
inside your own mux, serve them with `fastmcp.AuthRoutes`:

```go
// get fetches url and returns its body.
func get(url string) string {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		panic(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		panic(err)
	}
	return string(body)
}
```

```go
// remoteProvider returns a provider whose tokens login.example.com issues,
// for a server at api.example.com.
func remoteProvider() fastmcp.AuthProvider {
	provider, err := auth.NewRemoteAuthProvider(auth.RemoteAuthOptions{
		TokenVerifier:        &auth.StaticTokenVerifier{},
		AuthorizationServers: []string{"https://login.example.com"},
		BaseURL:              "https://api.example.com",
	})
	if err != nil {
		panic(err)
	}
	return provider
}
```

```go
func ExampleAuthRoutes() {
	provider := remoteProvider()
	mux := http.NewServeMux()
	mux.Handle("/mcp", fastmcp.New("notes").Handler(fastmcp.Auth(provider)))
	mux.Handle("/.well-known/", fastmcp.AuthRoutes(provider, "/mcp"))
	web := httptest.NewServer(mux)
	defer web.Close()

	fmt.Println(get(web.URL + "/.well-known/oauth-protected-resource/mcp"))
	// Output: {"resource":"https://api.example.com/mcp","authorization_servers":["https://login.example.com"],"scopes_supported":[],"bearer_methods_supported":["header"]}
}
```

The metadata lives at `/.well-known/oauth-protected-resource` followed by
the MCP endpoint's path. When the endpoint is not at `/mcp`, tell the
handler with `fastmcp.MCPPath`, so that the challenge names the right URL:

```go
func ExampleMCPPath() {
	provider := remoteProvider()
	mux := http.NewServeMux()
	mux.Handle("/api/mcp", fastmcp.New("notes").Handler(fastmcp.Auth(provider), fastmcp.MCPPath("/api/mcp")))
	mux.Handle("/.well-known/", fastmcp.AuthRoutes(provider, "/api/mcp"))
	web := httptest.NewServer(mux)
	defer web.Close()

	_, header := challenge(web.URL + "/api/mcp")
	fmt.Println(header)
	// Output: Bearer resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/api/mcp"
}
```

The metadata routes answer cross-origin requests from browsers, as Python
FastMCP's do. `Run` applies Python FastMCP's `Host` and `Origin` checks to
a GET, HEAD, or OPTIONS request for the metadata at a `/.well-known/oauth-`
path, so a browser client on another origin can read the metadata of a
server on a public address. The MCP endpoint, and any other route or method
of a provider, also refuses an `Origin` that does not name its `Host`, which
the spec requires and Python skips; see [Running](running.md). `AuthRoutes`
checks neither header, and the metadata it serves is public.

Some clients look for the authorization server's own RFC 8414 metadata on
the MCP server. Set `AuthorizationServerMetadataURLs` and
`RemoteAuthProvider` also serves `/.well-known/oauth-authorization-server`,
with the document of the first URL that answers, cached for five minutes,
as Python FastMCP's Auth0 and Descope providers do. When no URL answers,
the client gets 500 with a body that says only that the fetch failed, and
the reason, which can name internal addresses, goes to
`RemoteAuthOptions.Logger`. One fetch runs at a time, and a request waits
for it only until its context ends. The fetch runs on without the request,
up to 5 seconds for each URL, so a client that disconnects does not fail it
for the others.

## Tokens from several sources

`auth.NewMultiAuth` accepts tokens from several sources, such as staff who
sign in through one provider and machine clients with JWTs from another.
It tries each source in order, and the first that verifies a token wins:

```go
func ExampleNewMultiAuth() {
	partner := jwtVerifier("https://partner.example.com")
	multi, err := auth.NewMultiAuth(auth.MultiAuthOptions{
		Verifiers: []auth.Source{
			{ID: "staff", Verifier: &auth.StaticTokenVerifier{Tokens: map[string]auth.StaticToken{"dev-alice": {ClientID: "cli", Subject: "alice"}}}},
			{ID: "partner", Verifier: partner},
		},
	})
	if err != nil {
		panic(err)
	}
	token := issue(jwt.MapClaims{"iss": "https://partner.example.com", "client_id": "etl", "sub": "svc-7"})

	staff, err := multi.VerifyToken(context.Background(), "dev-alice")
	if err != nil {
		panic(err)
	}
	machine, err := multi.VerifyToken(context.Background(), token)
	if err != nil {
		panic(err)
	}
	fmt.Println(staff.ClientID)
	fmt.Println(machine.ClientID, machine.OriginalClientID)
	// Output:
	// ["staff","cli",null,"alice"]
	// ["partner","etl","https://partner.example.com","svc-7"] etl
}
```

The client ID of a token is qualified with the source that verified it, as
a JSON list of the source, the client ID, the issuer, and the subject, so
that two sources cannot present the same principal. `OriginalClientID`
keeps the ID the source reported. A source without an `ID` gets one from
its configuration, the same ID Python FastMCP gives it.

## Development and tests

`auth.StaticTokenVerifier` accepts the tokens in its table, and
`auth.DebugTokenVerifier` accepts any token its `Validate` function
accepts. Neither belongs in production.

To test a server against a real token flow, the `auth/authtest` package
runs a fake identity provider. It signs tokens with any claims, serves its
JWKS, its metadata and OpenID Connect discovery document, an introspection
endpoint, and an authorization code flow with PKCE, refresh, and
revocation, rotates its keys, and fails on demand:

```go
// jwksVerifier returns a verifier of idp's tokens that fetches its JWKS on
// every unknown key ID.
func jwksVerifier(idp *authtest.IDP) *auth.JWTVerifier {
	v, err := auth.NewJWTVerifier(auth.JWTOptions{
		JWKSURI:             idp.JWKSURI(),
		Issuer:              []string{idp.URL},
		JWKSRefreshInterval: -1,
	})
	if err != nil {
		panic(err)
	}
	return v
}
```

```go
// verify reports what v makes of token: the subject, or why it refused.
func verify(v fastmcp.AuthProvider, token string) string {
	got, err := v.VerifyToken(context.Background(), token)
	if errors.Is(err, fastmcp.ErrInvalidToken) {
		return "refused"
	}
	if err != nil {
		return err.Error()
	}
	return got.Subject
}
```

```go
func ExampleIDP_Rotate() {
	idp := authtest.New()
	defer idp.Close()
	v := jwksVerifier(idp)
	before := idp.Token(map[string]any{"iss": idp.URL, "sub": "alice"})
	fmt.Println(verify(v, before))

	idp.Rotate()
	after := idp.Token(map[string]any{"iss": idp.URL, "sub": "bob"})
	fmt.Println(verify(v, after), verify(v, before))
	// Output:
	// alice
	// bob alice
}
```

## Writing a provider

A provider embeds `fastmcp.BaseAuthProvider`, which gives it Python
FastMCP's defaults for every method but `VerifyToken`:

```go
// apiKeys is a provider that accepts a fixed set of API keys as bearer
// tokens.
type apiKeys struct {
	fastmcp.BaseAuthProvider
	owners map[string]string
}
```

```go
func (p apiKeys) VerifyToken(_ context.Context, token string) (*fastmcp.VerifiedToken, error) {
	owner, ok := p.owners[token]
	if !ok {
		return nil, fmt.Errorf("unknown API key: %w", fastmcp.ErrInvalidToken)
	}
	return &fastmcp.VerifiedToken{Token: token, ClientID: owner}, nil
}
```

## Where Go and Python differ

- A token whose `client_id` or `scope` claim is a list or an object is
  refused. Python writes such a value as its Python representation and
  accepts the token.
- Ed448 keys and RSA keys shorter than 1024 bits are not supported, and
  `NewJWTVerifier` refuses them.
- `JWKSRefreshInterval` of zero means 30 seconds, and a negative value
  fetches on every unknown `kid`. Python reads zero as no limit.
- When no metadata URL answers, the 500 body leaves out why, which Python
  includes, and the server logs it. A forwarded document keeps the escapes
  of the original where Python writes the characters.
- An introspection response is active only when `active` is `true`. Python
  accepts any value it reads as true, such as the string `"false"`.
- A scope with a quote or a backslash is escaped in a challenge. Python
  writes it as it is.
- The `auth/ssrf` package refuses the deprecated IPv6 site-local range,
  `fec0::/10`, which Python allows.
- OAuth proxies, Python FastMCP's `OAuthProxy` and `OIDCProxy`, and an
  authorization server of your own, Python FastMCP's `OAuthProvider`, are
  in the separate `oauth` module; see [Authorization server](oauth.md).
