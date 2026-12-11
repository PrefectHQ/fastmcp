---
title: Authorization server
description: Make a server its own OAuth authorization server, which registers clients and issues the tokens it then accepts.
---

[Authorization](auth.md) covers a server that accepts tokens another
authorization server issues. The `oauth` package makes the server that
authorization server too: it registers clients, runs the authorization code
flow with PKCE, issues and refreshes tokens, and verifies them on each MCP
request. It ports Python FastMCP's `OAuthProvider` and the MCP Python SDK's
authorization handlers, and gives the same answers to the same requests,
down to the error descriptions.

The package is a separate module, so a server that does not use it does
not require its dependencies:

```sh
go get github.com/prefectlabs/fastmcp-go/oauth
```

## A server with its own authorization server

`oauth.NewInMemoryProvider` returns a provider that keeps clients, codes,
and tokens in memory, Python FastMCP's `InMemoryOAuthProvider`. Give it to
the server with `fastmcp.WithAuth`, and `Run` serves its routes next to the
MCP endpoint:

```go
func ExampleNewInMemoryProvider() {
	provider, err := oauth.NewInMemoryProvider(oauth.Options{
		BaseURL:            "http://localhost:8000",
		ClientRegistration: oauth.ClientRegistrationOptions{Enabled: true, ValidScopes: []string{"read", "write"}},
		Revocation:         true,
		RequiredScopes:     []string{"read"},
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(provider))
	_ = server // server.Run serves the MCP endpoint and the provider's routes.
	for _, route := range provider.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-authorization-server
	// /authorize
	// /token
	// /register
	// /revoke
	// /.well-known/oauth-protected-resource/mcp
}
```

It grants every authorization request at once, without a login or a
consent page, so any client that registers gets tokens: use it for tests
and development, and a [backend](#deciding-what-a-request-gets) that asks
the user in production.

`BaseURL` is the public URL the routes are served under. It must be https,
or http on `localhost`, `127.0.0.1`, or `[::1]`. The metadata advertises
the issuer with a trailing slash, as Python does, so a client that checks
the issuer against the URL it started from must be given that URL with the
slash.

The other `Options` turn on the parts of the server a deployment needs:

- `ClientRegistration` serves RFC 7591 dynamic client registration.
  `ValidScopes` limits the scopes a client may register, and the scopes
  a client ID metadata document may name. `DefaultScopes` are the scopes
  of a client that names none.
- `Revocation` serves the RFC 7009 revocation endpoint.
- `RequiredScopes` are the scopes every MCP request's token must have.
- `OmitIssuerFromRedirects` leaves the issuer, `iss`, off each redirect to
  a client. The provider adds it by default, as RFC 9207 describes, so a
  client can tell which server answered.
- `UnknownClientHelp` answers an authorization request from a client ID the
  server does not know with the registration endpoint: an HTML page for a
  browser, and a JSON error with a `Link` header otherwise.
- `IdentityAssertion` accepts the JWT bearer grant of SEP-990 identity
  assertion, which the backend's `ExchangeIdentityAssertion` serves, from
  a confidential client. `IdentityAssertionPublicClients` also accepts it
  from a public client.
- `CIMD` accepts client ID metadata documents; see
  [below](#client-id-metadata-documents).

A server whose routes are under a path, but whose clients discover it at
the root, sets `IssuerURL`:

```go
func ExampleOptions() {
	// A server whose routes are under /api, discovered at the root.
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{
		BaseURL:   "https://example.com/api",
		IssuerURL: "https://example.com",
	})
	fmt.Println(provider.Issuer())
	fmt.Println(provider.EndpointURL("/token"))
	// Output:
	// https://example.com/
	// https://example.com/api/token
}
```

and serves `Provider.WellKnownRoutes` at the root, where a client looks
for the metadata:

```go
func ExampleProvider_WellKnownRoutes() {
	provider, _ := oauth.NewInMemoryProvider(oauth.Options{BaseURL: "https://example.com/api", IssuerURL: "https://example.com/api"})
	for _, route := range provider.WellKnownRoutes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-authorization-server/api
	// /.well-known/openid-configuration/api
	// /.well-known/openid-configuration
	// /.well-known/oauth-protected-resource/api/mcp
}
```

## Deciding what a request gets

A `Backend` decides what an authorization request leads to and keeps the
clients, codes, and tokens. The provider's handlers check each request
first: the client, the redirect URI, PKCE, the scopes, and the client's
credentials. The backend sees only requests that passed. It is the Go form
of the MCP SDK's `OAuthAuthorizationServerProvider`.

`Authorize` returns the redirect that carries the code. A backend that
asks the user first returns the URL of its own login or consent page and
redirects to the client once the user agrees. A backend that refuses
returns an `*oauth.AuthorizeError`, which the client receives on its
redirect. Embed `oauth.BaseBackend` for the defaults of the methods a
backend leaves out, so a method added in a later version does not break
it:

```go
// noAdminBackend is a backend that never grants the admin scope. It
// stores clients, codes, and tokens in a StoreBackend and takes the
// defaults for the methods it leaves out from BaseBackend.
type noAdminBackend struct {
	oauth.BaseBackend
	*oauth.StoreBackend
}

func (b noAdminBackend) Authorize(ctx context.Context, client *oauth.Client, params oauth.AuthorizationParams) (string, error) {
	if slices.Contains(params.Scopes, "admin") {
		return "", &oauth.AuthorizeError{Code: "access_denied", Description: "admin is not granted here"}
	}
	return b.StoreBackend.Authorize(ctx, client, params)
}

func ExampleBaseBackend() {
	backend := noAdminBackend{StoreBackend: oauth.NewStoreBackend(store.NewMemory(), oauth.StoreBackendOptions{})}
	_ = backend.RegisterClient(context.Background(), &oauth.Client{
		ClientID:                "client-1",
		RedirectURIs:            []string{"http://localhost:3000/callback"},
		TokenEndpointAuthMethod: "none",
		Scope:                   "read admin",
	})
	provider, _ := oauth.NewProvider(backend, oauth.Options{BaseURL: "http://localhost:8000"})
	routes := http.NewServeMux()
	for _, route := range provider.Routes("/mcp") {
		routes.Handle(route.Path, route.Handler)
	}
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/authorize?"+url.Values{
		"response_type":  {"code"},
		"client_id":      {"client-1"},
		"redirect_uri":   {"http://localhost:3000/callback"},
		"code_challenge": {challengeOf(strings.Repeat("v", 43))},
		"scope":          {"read admin"},
		"state":          {"xyz"},
	}.Encode(), nil))
	fmt.Println(rec.Code, rec.Header().Get("Location"))
	// Output:
	// 302 http://localhost:3000/callback?error=access_denied&error_description=admin+is+not+granted+here&state=xyz&iss=http%3A%2F%2Flocalhost%3A8000%2F
}
```

## Keeping state in a store

`oauth.NewStoreBackend` keeps everything in a `store.Store`, so a server
keeps its clients and tokens across restarts with `store/file`, or shares
them between replicas with `store/redis`; see [Storage](storage.md). It
keeps each code and token under its SHA-256 hash and leaves the value out
of the record, and keeps only the hash of each client secret, so the store
holds no usable credential. A code and a refresh token are consumed with
the store's `Delete`, so each is redeemed once even when two replicas get
it at the same time. A code redeemed a second time, or a rotated refresh
token presented again, revokes the tokens that replaced it, since someone
else holds a copy:

```go
func ExampleStoreBackend() {
	// Two replicas share a store, so a code redeemed through one is gone
	// for the other.
	shared := store.NewMemory()
	first := oauth.NewStoreBackend(shared, oauth.StoreBackendOptions{})
	second := oauth.NewStoreBackend(shared, oauth.StoreBackendOptions{})
	client := &oauth.Client{ClientID: "client-1", TokenEndpointAuthMethod: "none"}
	ctx := context.Background()
	_ = first.RegisterClient(ctx, client)
	location, _ := first.Authorize(ctx, client, oauth.AuthorizationParams{RedirectURI: "http://localhost:3000/callback"})
	u, _ := url.Parse(location)
	code, _ := second.LoadAuthorizationCode(ctx, client, u.Query().Get("code"))
	_, err := second.ExchangeAuthorizationCode(ctx, client, code)
	fmt.Println(err)
	_, err = first.ExchangeAuthorizationCode(ctx, client, code)
	fmt.Println(err)
	// Output:
	// <nil>
	// oauth: invalid_grant: Authorization code not found or already used.
}
```

Codes last five minutes and access tokens an hour, unless
`StoreBackendOptions` sets other lifetimes.

## Redirect URIs

Registration refuses a redirect URI that does not suit the client's
`application_type`: http only on a loopback host, only https on a host
other than loopback for a `web` client, and never `javascript:`, `data:`,
`file:`, or `vbscript:`. A native client may also use its own scheme,
such as `com.example.app:/cb`.

A client's redirect URI must be one it registered, exactly, as in Python.
A `RedirectPolicy` on the client changes that rule. One that accepts a
registered loopback URI on any port, as RFC 8252 asks for a native app's
local listener, uses `MatchesRegisteredRedirectURI`:

```go
// loopbackPolicy lets a client use its registered loopback redirect URI on
// any port, as a native app's local listener needs.
type loopbackPolicy struct{}

func (loopbackPolicy) ValidateRedirectURI(client *oauth.Client, requested *string) (string, error) {
	if requested != nil && oauth.MatchesRegisteredRedirectURI(*requested, client.RedirectURIs) {
		return *requested, nil
	}
	return oauth.ExactRedirects{}.ValidateRedirectURI(client, requested)
}

func ExampleRedirectPolicy() {
	client := &oauth.Client{RedirectURIs: []string{"http://127.0.0.1:8080/callback"}, RedirectPolicy: loopbackPolicy{}}
	requested := "http://127.0.0.1:53817/callback"
	fmt.Println(client.ValidateRedirectURI(&requested))
	// Output:
	// http://127.0.0.1:53817/callback <nil>
}
```

`ValidateRedirectURI`, `MatchesAllowedPattern`, and
`RedirectAllowedForApplicationType` are Python FastMCP's checks for
redirect URI patterns, such as `DefaultLocalhostPatterns`. They refuse the
`javascript:`, `data:`, `file:`, and `vbscript:` schemes, userinfo,
encoded or dot-segment tricks in the path, and hosts such as
`localhost.evil.com`.

## Client ID metadata documents

With `Options.CIMD`, a client can use the https URL of a client ID metadata
document as its client ID instead of registering. The provider fetches the
document through the `auth/ssrf` package, which refuses private and
loopback addresses and redirects, caches it as its HTTP headers say, and
uses the client's name, redirect URIs, scopes, and keys from it. A client
whose document names `private_key_jwt` authenticates with an RFC 7523
assertion signed by one of its keys:

```go
func ExampleNewCIMDManager() {
	m := oauth.NewCIMDManager(oauth.CIMDOptions{
		DefaultScope:            "read",
		ValidScopes:             []string{"read", "write"},
		AllowedRedirectPatterns: oauth.DefaultLocalhostPatterns,
	})
	fmt.Println(m.RestrictScope("read write admin"))
	// Output: read write
}
```

A document's redirect URIs must also match `AllowedRedirectPatterns` when
it is set. A document URL is always resolved from the document, never from
the backend. A document gets no more than registration allows: it must
have the `authorization_code` grant and the `code` response type, and may
not have the JWT bearer grant. A client ID URL with a username, a
password, a fragment, or a `.` or `..` path segment is not a document URL.

At most 256 new documents are fetched at once, plus 64 refreshes of
cached ones; at most 4 from one registrable domain, such as `example.com`
or `example.co.uk`; and at most 4 connections are open to one address. A
request past a limit gets an unknown client. A URL whose fetch failed is
not fetched again for 10 seconds. A cached document that has expired is
still used, for up to an hour, while it cannot be refreshed because of a
limit or because its host is down.

Each assertion's `jti` is remembered until the assertion expires, so it is
accepted once. Servers behind a load balancer share the record when
`CIMDOptions.ReplayStore` names a store they share; without it, each
server keeps its own.

## Running it

`Run` serves the provider's routes and checks their `Host` and `Origin`
headers. The metadata documents accept a request from any origin, but the
authorization, token, registration, and revocation endpoints refuse an
`Origin` that does not name the server's host, so a browser-based client
on another origin must be listed with `fastmcp.AllowedOrigins`. With your
own mux, serve `Provider.Routes` and the MCP handler; see
[Running](running.md).

Every endpoint refuses a body over 4 MiB with 413, and every response that
carries a code, token, or secret has `Cache-Control: no-store`.

Each token is bound to the server's resource URL, the RFC 8707 `resource`
its protected resource metadata names. An authorization request that names
another resource gets `invalid_target`, and one that names none is bound
to the server's. `VerifyToken` accepts only a token for this server, so two
servers that share a store do not accept each other's tokens. Resources are
compared with the scheme and host lowercase and without a trailing slash.

## Where Go and Python differ

- Bodies over 4 MiB are refused on every endpoint. Python's token endpoint
  has no limit.
- A redirect URI or client URL with a host that is not ASCII is refused.
  Python converts it with IDNA.
- A JSON body that does not parse gets pydantic's error text only when the
  body ends too early; other parse errors are described in Go's words.
- An empty `state` is the same as none.
- `StoreBackend` keeps codes and tokens only under their hashes, where
  Python's in-memory provider keeps the values, and refuses a refresh
  token that another request rotated first.
- A client ID metadata document's assertion IDs are remembered per client
  and until 30 seconds after the assertion expires. Python keeps them for
  all clients together and until it expires. Each client may have 1,000
  remembered; when 100,000 are, the one that expires first is forgotten,
  where Python refuses every client.
- These depart from Python to close security gaps; [the design
  note](design/oauth.md) says why for each:
  - Registration refuses unsafe redirect URIs, reads at most 64 KiB, and
    does not keep `jwks` or `jwks_uri`.
  - Revocation does not require a `client_secret` field from a public
    client.
  - Tokens are bound to the server's `resource`: `/authorize` refuses
    another server's, and `VerifyToken` refuses a token for another
    server or for none.
  - The JWT bearer grant needs a confidential client unless
    `IdentityAssertionPublicClients` is set.
  - Redirects carry `iss` unless `OmitIssuerFromRedirects` is set.
  - `StoreBackend` keeps hashed client secrets, revokes the tokens of a
    reused code or refresh token, and keeps a refresh token when its
    expired access token is presented.
  - Client ID metadata documents follow the registration rules and
    `ValidScopes`, client ID URLs follow the CIMD draft's rules, and
    fetches are capped.
  - An error from a `RedirectPolicy` that is not an
    `*InvalidRedirectURIError` answers 500 without its text.
- OAuth proxies in front of an upstream identity provider, Python
  FastMCP's `OAuthProxy` and `OIDCProxy`, are not ported.
