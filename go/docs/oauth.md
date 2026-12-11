---
title: Authorization server
description: Make a server its own OAuth authorization server, which registers clients and issues the tokens it then accepts.
---

[Authorization](auth.md) covers a server that accepts tokens another
authorization server issues. The `oauth` package makes the server that
authorization server too: it registers clients, runs the authorization code
flow with PKCE, issues and refreshes tokens, and verifies them on each MCP
request. It ports Python FastMCP's `OAuthProvider`, `OAuthProxy`, and
`OIDCProxy` and the MCP Python SDK's authorization handlers, and gives
the same answers to the same requests, down to the error descriptions.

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
`localhost.evil.com`. A redirect URI or pattern longer than 2048 bytes
matches nothing, and the authorization and token endpoints refuse a
`redirect_uri` that long with `invalid_request`.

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
not have the JWT bearer grant. The scopes a document names are narrowed
to `ClientRegistration.ValidScopes`; when neither that nor
`CIMDOptions.ValidScopes` is set, they are narrowed to `RequiredScopes`,
so with none of the three set a document client gets no scope, as in
Python. A client ID URL with a username, a password, a fragment, or a `.`
or `..` path segment is not a document URL.

At most 256 new documents and `jwks_uri` key sets are fetched at once,
plus 64 refreshes of cached documents; at most 4 from one registrable
domain, such as `example.com` or `example.co.uk`; and at most 64
connections are open to one address. A request past a limit gets an
unknown client. A URL whose fetch failed is not fetched again for 10
seconds. A cached document that has expired is still used, for up to an
hour, while it cannot be refreshed because of a limit or because its host
is down.

Each assertion's `jti` is remembered until the assertion expires, so it is
accepted once. Servers behind a load balancer share the record when
`CIMDOptions.ReplayStore` names a store they share; without it, each
server keeps its own.

## A proxy in front of another identity provider

Providers such as GitHub, Google, and Azure do not let MCP clients
register themselves. `oauth.NewProxy` returns a `Proxy`, Python FastMCP's
`OAuthProxy`: an authorization server that MCP clients register with,
which sends their users to the upstream provider through one OAuth app
of its own.

```go
func ExampleNewProxy() {
	proxy, err := oauth.NewProxy(oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: accounts + "/authorize",
		UpstreamTokenEndpoint:         accounts + "/oauth/token",
		UpstreamClientID:              "my-app",
		UpstreamClientSecret:          "upstream-secret",
		JWTSigningKey:                 "a long random secret",
		TokenVerifier:                 exampleVerifier(),
		BaseURL:                       "https://mcp.example.com",
		// Without a consent page, these patterns are what keep a user's
		// code from going to a redirect URI an attacker registered.
		AllowedClientRedirectURIs: []string{"http://localhost:*", "http://127.0.0.1:*", "https://claude.ai/api/mcp/auth_callback"},
		Store:                     store.NewMemory(),
		Consent:                   oauth.ConsentExternal,
	})
	if err != nil {
		panic(err)
	}
	server := fastmcp.New("notes", fastmcp.WithAuth(proxy))
	_ = server // server.Run serves the MCP endpoint and the proxy's routes.
	fmt.Println(proxy.Issuer())
	// Output: https://mcp.example.com/
}```

A login runs like this:

1. The client registers with the proxy, which records it as a public
   client, and sends the user to `/authorize`. The proxy keeps a
   transaction for 15 minutes and sends the user to the upstream
   authorization endpoint with its own client ID, its own callback,
   `/auth/callback` under `BaseURL` (`RedirectPath` changes it), and a
   PKCE challenge of its own.
2. The upstream provider sends the user back to the callback. The proxy
   redeems the provider's code, keeps the provider's tokens, and sends the
   user to the client's redirect URI with a code of the proxy's, which
   lasts five minutes, bound to the client's PKCE challenge.
3. The client redeems that code at `/token` and gets the proxy's own
   tokens: HS256 JWTs whose `iss` is the proxy, whose `aud` is the MCP
   endpoint's URL, and whose `jti` names the grant.
4. On each MCP request, `VerifyToken` checks the proxy's token, looks up
   the grant's upstream access token, and has `TokenVerifier` verify that.
   When the upstream token has expired, or expires within
   `TokenExpiryThreshold`, the proxy refreshes it first.

Upstream tokens never reach a client. The proxy's tokens are signed with a
key derived from `JWTSigningKey`, or from `UpstreamClientSecret` when
there is no signing key; changing the key ends every session.

`Store` is required: the proxy keeps clients, transactions, codes, and
grants there, in Python FastMCP's collections and record formats, so a Go
proxy and a Python proxy with the same options can share a Redis store, or
the files Python keeps by default:

```go
func ExampleProxyOptions() {
	// Python FastMCP's default storage: files under its data directory,
	// encrypted with a key derived from the JWT signing key. A Go proxy
	// with the same options reads what a Python proxy wrote. The proxy
	// takes the derived key as it is, so the slow derivation runs once.
	signingKey, err := oauth.DeriveSigningKey(oauth.SigningKeyOptions{JWTSigningKey: "a long random secret"})
	if err != nil {
		panic(err)
	}
	storageKey, err := oauth.DeriveStorageKey(signingKey)
	if err != nil {
		panic(err)
	}
	dir, err := os.MkdirTemp("", "fastmcp")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	files, err := file.New(filepath.Join(dir, "oauth-proxy", oauth.StorageDirName(storageKey)))
	if err != nil {
		panic(err)
	}
	encryptedFiles, err := encrypted.New(files, storageKey)
	if err != nil {
		panic(err)
	}
	_, err = oauth.NewProxy(oauth.ProxyOptions{
		UpstreamAuthorizationEndpoint: accounts + "/authorize",
		UpstreamTokenEndpoint:         accounts + "/oauth/token",
		UpstreamClientID:              "my-app",
		UpstreamClientSecret:          "upstream-secret",
		JWTSigningKeyBytes:            signingKey,
		TokenVerifier:                 exampleVerifier(),
		BaseURL:                       "https://mcp.example.com",
		AllowedClientRedirectURIs:     []string{"http://localhost:*", "https://claude.ai/api/mcp/auth_callback"},
		Store:                         encryptedFiles,
		Consent:                       oauth.ConsentExternal,
	})
	fmt.Println(err)
	// Output: <nil>
}```

### Refresh tokens and revocation

A refresh redeems the upstream refresh token and rotates the client's: the
client gets a new access token and refresh token, and the old refresh
token stops working. It is used up only once the upstream refresh has
succeeded, so a failed refresh can be retried. Presenting a rotated
refresh token again within 60 seconds is refused as a duplicate. Later, it
ends the grant: the proxy asks the upstream provider to revoke its refresh
token, and every token of the grant stops working, since the newer tokens
may be in someone else's hands.

Revoking a refresh token at `/revoke` ends its grant the same way.
Revoking an access token stops that token and asks the upstream provider
to revoke the upstream access token. `/revoke` is served when
`UpstreamRevocationEndpoint` is set.

Registrations last forever unless `ClientRegistrationTTL` is set; each
code or refresh exchange starts a registration's lifetime again.

### Consent

Python FastMCP shows a consent page before it sends the user upstream, so
that a malicious client cannot get tokens for a user who once authorized
the upstream app. The upstream provider's own consent screen does not do
this: it names the proxy's app, not the MCP client or where its code goes,
and a provider such as GitHub or Google skips it for an app the user
approved before.

This version has no consent page: `Consent` must be `ConsentExternal`,
when something in front of the proxy shows the user the client and its
redirect URI and asks, or `ConsentDisabled`, for local development.
Without a consent page, `AllowedClientRedirectURIs` is what keeps an
attacker from registering a client that redirects to them and sending a
user a link that hands them the user's code, so `NewProxy` refuses to run
without it. The patterns apply to clients resolved from a client ID
metadata document too, whatever the `CIMD` manager allows.
`InsecureAllowAnyClientRedirectURI` lets a proxy run without patterns,
for local development and tests only.

### Redirect URIs

`AllowedClientRedirectURIs` lists patterns, such as `http://localhost:*`
or `https://claude.ai/api/mcp/auth_callback`, that a client's redirect
URIs must match at registration and at authorization. A client may then
use any redirect URI that matches a pattern, registered or not. Without
patterns, a client may use a redirect URI it registered, on any port when
it is loopback. An empty list refuses every client.

This follows Python FastMCP, which departs from the exact matching that
OAuth 2.1 and the MCP specification ask for in three ways: a pattern
matches redirect URIs the client never registered; a loopback redirect URI
matches on any port, as RFC 8252 allows for native apps; and the upstream
provider's own client ID is accepted as a client that never registered,
with any redirect URI that matches the patterns, or any safe one when
there are none and `InsecureAllowAnyClientRedirectURI` is set.

The callback checks the redirect URI against the client's rule again
before it sends the browser there, with a code or with the upstream
provider's error, and an error ends the transaction.

### Hooks

`ProxyHooks` are Python's override points: scopes sent to the upstream
token endpoint and on refresh, the translation of the scopes it grants,
claims carried in the proxy's tokens (`ExtractUpstreamClaims`), the
upstream authorization URL, which upstream token the verifier checks
(`VerificationToken` and `AlternateVerification`), the authorization step,
and the routes.

### OpenID Connect providers

`oauth.NewOIDCProxy` reads the provider's discovery document and returns a
proxy for its endpoints, Python FastMCP's `OIDCProxy`. The document must
have the members OpenID Connect Discovery requires, unless
`DiscoveryOptions.SkipStrictChecks` is set, and name an `issuer` it could
be discovered from at the URL it was fetched from, unless
`SkipIssuerCheck` or `SkipStrictChecks` is set. That is the issuer
followed by `/.well-known/openid-configuration` or
`/.well-known/oauth-authorization-server`, or with either inserted after
its host as RFC 8414 does. A segment in braces in the issuer's path, as
in Azure's multi-tenant `https://login.microsoftonline.com/{tenantid}/v2.0`,
stands for any one segment of the URL. The document is kept for five
minutes.
Its default verifier checks the provider's JWTs against its JWKS and
`Audience`, which is also sent to the authorization and token endpoints.
`VerifyIDToken` verifies the ID token in place of an opaque access token.

```go
func ExampleNewOIDCProxy() {
	idp := authtest.New()
	defer idp.Close()

	proxy, err := oauth.NewOIDCProxy(context.Background(), oauth.OIDCProxyOptions{
		ConfigURL: idp.ConfigurationURL(),
		Audience:  "http://localhost:8000/mcp",
		Proxy: oauth.ProxyOptions{
			UpstreamClientID:          "notes-server",
			UpstreamClientSecret:      "notes-server-secret",
			BaseURL:                   "http://localhost:8000",
			AllowedClientRedirectURIs: []string{"http://localhost:*"},
			Store:                     store.NewMemory(),
			Consent:                   oauth.ConsentDisabled,
		},
	})
	if err != nil {
		panic(err)
	}
	for _, route := range proxy.Routes("/mcp") {
		fmt.Println(route.Path)
	}
	// Output:
	// /.well-known/oauth-authorization-server
	// /authorize
	// /token
	// /register
	// /revoke
	// /.well-known/oauth-protected-resource/mcp
	// /auth/callback
}```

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
  - A `redirect_uri` or redirect URI pattern longer than 2048 bytes is
    refused.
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
- The proxy:
  - `Store` is required. Python defaults to encrypted files under its
    data directory.
  - There is no consent page, so `Consent` must be `ConsentExternal` or
    `ConsentDisabled`, and `AllowedClientRedirectURIs` is required unless
    `InsecureAllowAnyClientRedirectURI` is set. Python allows any redirect
    URI without a consent page.
  - The callback sends the browser only to a redirect URI the
    transaction's client may still use, and the upstream provider's error
    ends the transaction. Python checks only the patterns, and keeps the
    transaction after an error.
  - A client's refresh takes the same per-grant lock as a refresh while
    verifying a token, so concurrent refreshes of one grant in a process
    present the upstream refresh token once. Python locks only the
    refresh while verifying.
  - A code is bound to the proxy that issued it, so another proxy that
    shares the store refuses it. A code a Python proxy wrote is not bound.
  - A lifetime in an upstream token response, such as `expires_in`, is
    capped at ten years.
  - The callback's error page says the token exchange failed without the
    upstream provider's error text.
  - A token of the proxy's without `exp` is refused.
  - A rotated refresh token's record is deleted once its reuse has ended
    the grant.
  - A store failure while verifying a token answers 500, where Python
    treats the token as not valid. During a refresh while verifying, a
    store failure, or a grant that has ended, refuses the token with 401
    as Python does, even when the upstream token still verifies.
  - The upstream authorization request carries the MCP endpoint's
    `resource` even when the client sent none, since the authorization
    server binds every request to it; a `resource` with a query string is
    refused.
  - `ExtraAuthorizeParams` are added in sorted order.
  - `OIDCProxy` ignores a discovery document's own `strict` member, and a
    zero `Timeout` means 10 seconds.
  - Discovery refuses a document whose `issuer` it could not have been
    discovered from at its URL, as OpenID Connect Discovery section 4.3
    and RFC 8414 require. `SkipIssuerCheck` accepts it.
  - A claims hook that panics fails the request without losing a
    rotated upstream refresh token.
  - A Go proxy and a Python proxy for different MCP servers redeem each
    other's codes, so they must not share a store.
