# OAuth authorization server: security decisions

This note lists every decision in the `oauth` module that bears on
security, for a reviewer. The user guide is
[Authorization server](../oauth.md). The module ports Python FastMCP
4.2.8's `OAuthProvider` and `InMemoryOAuthProvider`, its CIMD and key
derivation code, and the MCP Python SDK 2.3.0's `mcp.server.auth`
handlers. Where the port keeps a Python behavior that looks unsafe, this
note says so; where it departs from Python, it says which way. Each
departure marked **Departs from Python** was chosen as the secure default
over parity.

The behavior is pinned by vectors that Python generates:
`oauth/testdata/vectors.py` writes `http.json` (whole request and response
exchanges with the Python server), `redirect.json`, `urls.json`,
`cimd.json`, and `keys.json`, and the tests replay them. `make interop`
regenerates them from Python and fails on any difference. The `http.json`
replay lists the steps where the Go server answers differently on purpose,
with its own answer, in `departures` in `oauth/http_vectors_test.go`.

## Who gets a code

- `NewInMemoryProvider` and `StoreBackend.Authorize` grant every
  authorization request at once, with no login and no consent page, as
  Python's `InMemoryOAuthProvider` does. With registration enabled, anyone
  can register a client and get tokens. They are for tests and
  development; a production server needs a `Backend` whose `Authorize`
  asks the user. The docs say so.
- Registration, when `ClientRegistration.Enabled` is set, needs no
  credentials (open RFC 7591 registration, as in Python). `ValidScopes`
  limits the scopes a client may register.
- **Departs from Python:** registration reads at most 64 KiB, and drops
  `jwks` and `jwks_uri`, which the server never reads because registration
  refuses `private_key_jwt`. Python stores what it is given, so an open
  endpoint would keep megabytes per request with no expiry. Clients are
  still stored with no expiry, as in Python.
- The authorize handler grants only requested scopes that the client
  registered (`Client.ValidateScope`). A client that registered no scope
  is refused every scope it asks for, as in Python.

## Redirect URIs

- A client's redirect URI must equal one it registered, byte for byte
  (`Client.ValidateRedirectURI`, `ExactRedirects`). A request that names
  none is allowed only when the client registered exactly one.
- The handlers check the client and the redirect URI before anything else.
  A request with an unknown client or a redirect URI that does not match
  gets a 400 JSON error and is never redirected, so the endpoint is not an
  open redirector. Errors found after that go to the client's redirect URI.
- **Departs from Python:** registration refuses a redirect URI that
  `RedirectAllowedForApplicationType` refuses for the client's
  `application_type`, with `invalid_redirect_uri`. That refuses the
  `javascript:`, `data:`, `file:`, and `vbscript:` schemes; http on a host
  other than loopback, as the MCP specification requires localhost or
  https; and, for a `web` client, anything but https on a host that is not
  loopback. Custom schemes such as `com.example.app:/cb` are allowed for
  native clients. The MCP SDK accepts any URL pydantic's `AnyUrl` parses,
  including `javascript:alert(1)`, and redirects to it with the code.
  Browsers do not run such a URL from a `Location` header, but no
  legitimate client uses one.
- The pattern helpers `ValidateRedirectURI`, `MatchesAllowedPattern`, and
  `RedirectAllowedForApplicationType` refuse the `javascript:`, `data:`,
  `file:`, and `vbscript:` schemes, userinfo, a backslash in the
  authority, dot segments and their percent-encoded forms in the path, and
  hosts such as `localhost.evil.com`. They port
  `redirect_validation.py`, checked against `redirect.json`. URLs are
  parsed with a port of Python's `urlparse` and of the WHATWG parser that
  pydantic uses, checked against `urls.json`.
- **Departs from Python:** a `redirect_uri` longer than 2048 bytes gets
  `invalid_request` at the authorization and token endpoints before it is
  parsed, and `MatchesAllowedPattern` matches nothing to a URI or pattern
  that long. A client's document writes the patterns its redirect URIs are
  matched against, and anyone can send a redirect URI up to the 4 MiB body
  limit, so without the caps one request could cost seconds of CPU
  (`TestEndpointsRefuseAnOverlongRedirectURI`). Python's `fnmatch` becomes
  a regular expression; the port places each run of characters between
  stars once, at its leftmost match, so a match costs at most the URI's
  length times the pattern's, and no more for many stars. Its answers are
  Python's, checked against `urls.json`.
- A redirect URI or client URL whose host is not ASCII is refused. Python
  converts it with IDNA; refusing it closes homograph tricks.
- **Departs from Python:** the provider adds `iss` (RFC 9207) to every
  code and error redirect to a client, after removing any `iss` the
  redirect URI already had, and advertises it, so a client can detect a
  mix-up attack. MCP clients talk to many authorization servers, which is
  the setting mix-up attacks target. Python's base handler does not;
  `OmitIssuerFromRedirects` turns it off.
- A `RedirectPolicy` refuses a URI with `*InvalidRedirectURIError`, whose
  message the client sees. Any other error from a policy answers a fixed
  500, so a policy's internal error text does not reach the client.

## Clients resolved from metadata documents

- With `Options.CIMD`, a client ID that is an https URL with a path is
  resolved from its document by the CIMD manager and never from the
  backend (`Provider.client`). A client stored under the same URL cannot
  stand in for the document; `TestProviderRefusesARedirectTheDocumentDoesNotList`
  covers that.
- **Departs from Python:** `IsCIMDClientID` also applies the CIMD draft's
  rules that Python does not: no username or password, no fragment, and
  no `.` or `..` path segments, even percent-encoded. It also refuses a
  backslash, whitespace, and control characters. Without that,
  `https://trusted.example.com@evil.example.com/cimd.json` names one host
  and fetches from another, which helps a phishing consent page.
- **Departs from Python:** a document gets no more than registration
  would allow. Its grant types must include `authorization_code` and must
  not include the JWT bearer grant, and its response types must include
  `code`, with the same rules as `register.go`; a document that breaks
  them resolves to no client and is logged. Its scopes are narrowed to
  `ClientRegistration.ValidScopes` as well as `CIMDOptions.ValidScopes`.
  Python's `OAuthProxy` passes its valid scopes to its CIMD manager; the Go
  options are separate, so the provider applies both.
- When neither `ClientRegistration.ValidScopes` nor
  `CIMDOptions.ValidScopes` is set, the scopes a document names are
  narrowed to `RequiredScopes`, and with no required scopes a document
  client gets no scope, as Python's `OAuthProxy` gives its manager
  `valid_scopes or required_scopes`. A `DefaultScope` the server sets for
  a document that names none is kept
  (`TestDocumentScopesFallBackToTheRequiredScopes`).
- Documents are fetched through `auth/ssrf`: https only, every resolved
  address checked against private, loopback, link-local, and other
  internal ranges, connections pinned to the checked addresses, no
  redirects, at most 5120 bytes, and timeouts on each operation and the
  whole fetch.
- The document's `client_id` must equal the URL it was fetched from,
  ignoring a trailing slash.
- A `jwks_uri` in a document must be https with a host that is not a
  blocked IP literal when the document is fetched, and the key set is
  fetched through `auth/ssrf` too, at most 64 KiB, under the limits on
  fetches of new documents below. The verifier's fetch outlives the
  request, and a client can need a new verifier for each assertion by
  naming another algorithm or token endpoint, so without the limits
  requests that hang up at once would pile up connections
  (`TestJWKSFetchesShareTheDocumentFetchLimits`).
- Concurrent requests for one URL share one fetch. That fetch runs on
  `context.WithoutCancel` with its own 30-second deadline, so a client
  that disconnects cannot fail it for the others. No lock is held during
  a network call. The cache keeps at most 1000 documents and follows
  `Cache-Control`, `Expires`, `ETag`, and `Last-Modified`. When it is full
  it drops the document stored first, as Python does, so a new document
  is always cached, however long the others asked to be kept
  (`TestAFullCacheOfLongLivedDocumentsTakesANewOne`). The cost: documents
  an attacker publishes can push others out, which are then fetched again.
- **Departs from Python:** fetches are limited. Anyone can name a
  document on a host that answers slowly, and the fetch outlives the
  request that started it, so without limits requests that hang up at
  once would pile up connections and goroutines
  (`TestCIMDFetchesAreCapped`).
  - At most 256 fetches of documents that are not cached, and of key
    sets, run at once.
    Refreshes of cached documents may use 64 more slots, so slow fetches
    of new documents cannot starve them
    (`TestACachedDocumentsRefreshHasReservedSlots`).
  - At most 4 fetches run to one registrable domain, found with the
    Public Suffix List (`golang.org/x/net/publicsuffix`), so many
    hostnames under one domain share a limit: holding 256 slots takes 64
    domains.
  - At most 64 connections are open to one address. The count comes from
    `ssrf.Fetcher.Admit`, which sees each address the fetch dials, so a
    host whose DNS answers one address to a lookup and another to the
    fetch cannot charge its connections to someone else's address
    (`TestAdmitCountsTheAddressDialedNotAnEarlierLookup`). Many clients
    serve their documents from a shared CDN or static hosting address,
    so the limit is 16 domains' worth: a few slow domains on that
    address leave room for the others, and holding it takes 16 domains
    (`TestHoldingASharedAddressTakesManyDomains`).
  - A request past a limit resolves to no client without fetching. A
    failed fetch is remembered for 10 seconds, for up to 1000 URLs, and a
    request for that URL in that time fails without fetching; a refusal
    by a limit is not remembered.
  - A cached document that has expired is still served, for up to an
    hour past its expiry, when its refresh is refused by a limit or fails
    to reach the host or gets an error status, unless its response said
    `no-cache` or `must-revalidate`. A refresh that gets an invalid
    document, or a URL that is no longer safe to fetch, is not covered
    by the old document. A client that deletes its document can still
    authorize for up to that hour.
  - What is left: an attacker with enough domains can still hold every
    slot for new documents, so a client whose document is not cached is
    refused while the attack lasts.
- A fetch failure resolves to no client and is logged; the client sees an
  unknown client. Fetched text never reaches a response.
- A document client's redirect URI must match the document's
  `redirect_uris` and, when set, `CIMDOptions.AllowedRedirectPatterns`.

## Client authentication

- `client_secret_basic`, `client_secret_post`, and `none`, as in the SDK.
  Secrets are compared with `crypto/subtle.ConstantTimeCompare`, and an
  expired secret (`client_secret_expires_at`) is refused.
- Credentials are read from the form body and the `Authorization` header
  only, never from the URL query.
- `private_key_jwt` is accepted only for clients resolved from a document
  (`Options.CIMD`). Dynamic registration refuses `private_key_jwt`, since
  the server would hold no key for such a client.
- A `private_key_jwt` assertion must be signed with RS256, RS384, RS512,
  PS256, PS384, PS512, ES256, ES384, or ES512 (no `none`, no HMAC); name
  the client as `iss` and `sub` and the token endpoint as `aud`; and have
  an `exp` at most 300 seconds after its `iat`.
- Replayed assertions are refused by `jti`. It is keyed by client and
  `jti`, where Python keys by `jti` alone, so one client cannot use up
  another's `jti` values. An entry is kept until 30 seconds after the
  assertion's `exp`, where Python drops it at `exp`, so an assertion
  still accepted inside the 30-second clock skew cannot be replayed.
- **Departs from Python:** the in-process cache gives each client at most
  1,000 entries; past that, only that client's assertions are refused
  until older ones expire. The cache as a whole holds at most 100,000, and
  when it is full it forgets the entry that expires first instead of
  refusing every client. Python holds 10,000 for all clients and refuses
  everyone when it is full, so one client could lock all the others out.
  The cost: under a flood from many client IDs, an evicted assertion
  could be replayed until it expires. A replayed assertion only
  authenticates the client; the attacker still needs a code and its
  verifier, or a refresh token.
- **Departs from Python:** with `CIMDOptions.ReplayStore`, the `jti`
  values are kept in a `store.Store`, with a TTL, so replicas that share
  the store share them. Each is recorded with the store's `PutIfAbsent`,
  so of several requests that present one assertion at once, on one
  replica or many, only one accepts it. A store error answers 500, not a refusal. Without a store, each process
  keeps its own, as in Python, and N replicas accept an assertion up to N
  times.
- Assertion errors (`ClientAssertionError`) carry Python's messages,
  except that a key with an unsupported `kty` or `crv` is described
  without quoting the value, which comes from the fetched document. No
  other text from a fetched document or key set reaches the client.
- Failures are 401 `invalid_client` at the token endpoint and 401
  `unauthorized_client` at the revocation endpoint, as in Python. The
  messages distinguish an unknown client ID from a wrong secret, as
  Python's do; client IDs are not secret.

## Codes and tokens

- PKCE is required, with S256 only. The verifier's challenge is compared
  with `crypto/subtle.ConstantTimeCompare`.
- Codes, access tokens, refresh tokens, and client secrets are 32 bytes
  from `crypto/rand`, in hex.
- A code is bound to its client, its redirect URI, and its challenge. The
  token request must name the same redirect URI when the authorization
  request named one. Codes last five minutes.
- `StoreBackend` redeems a code and rotates a refresh token with the
  store's `Delete`, which reports whether this call removed a live value.
  Only the caller that wins the delete gets tokens, so a code or refresh
  token is used once even when two replicas race
  (`TestCodesAreRedeemedOnceAcrossReplicas`,
  `TestConcurrentRedemptionsGetOneToken`). Python's in-memory provider
  has no such race protection.
- Rotating a refresh token revokes it and its access token. A refresh
  request may only narrow the scopes.
- `StoreBackend` keys each code and token by its SHA-256 hash and leaves
  the code or token out of the stored record, so the store holds no
  usable code or token (`TestStoreBackendNeverStoresAUsableCredential`).
- **Departs from Python:** `StoreBackend` keeps only the SHA-256 hash of a
  client secret, and `GetClient` returns it in `Client.ClientSecretSHA256`;
  the provider compares the hash of the presented secret in constant
  time. Secrets are 256-bit random values, so a plain hash is enough.
- **Departs from Python:** a code redeemed a second time revokes the
  tokens it bought (RFC 6749 section 4.1.2), and a rotated refresh token
  presented again revokes the tokens that replaced it, and theirs in turn,
  up to 1,000 rotations (RFC 9700 section 4.14.2). Either means a copy is
  in someone else's hands. `StoreBackend` remembers each spent code for
  the code lifetime and each rotated refresh token for the refresh token
  lifetime, or 30 days when refresh tokens do not expire. The walk
  deletes each spent record as it revokes what the record names, so
  presenting the same spent token again costs one lookup
  (`TestReplayingTheStartOfALongRefreshChainIsCheapAfterTheFirstTime`).
- **Departs from Python:** an expired access token is deleted when it is
  presented, and its refresh token is kept. Python deletes both, so a
  client that sends an expired access token before it refreshes has to
  log in again.
- Access tokens are opaque and checked against the backend on every MCP
  request.
- **Departs from Python:** every token is bound to one server's RFC 8707
  `resource`. Python records the resource and never checks it, so two
  servers that share a store accepted each other's tokens.
  - Once `Routes` has served an MCP endpoint, `VerifyToken` accepts only a
    token whose resource is that endpoint's resource URL. A token without
    a resource is refused too, so a token issued by another provider over
    the same store is refused whether or not it names a resource. Before
    `Routes` is called, only a token without a resource is accepted.
  - The authorization request and the JWT bearer grant refuse a
    `resource` that is not one of the server's with `invalid_target`
    (RFC 8707 section 2), so the client learns at once. A request that
    names no resource is bound to the server's resource URL when it
    serves exactly one, so clients that leave `resource` out keep
    working; the backend's `AuthorizationParams.Resource` and
    `IdentityAssertionParams.Resource` then carry that URL, where Python
    passes none.
  - Resources are compared in the MCP specification's canonical form:
    the scheme and host lowercase, a default port dropped, and no
    trailing slash on the path, as the specification asks
    implementations not to depend on one. So
    `HTTPS://A.example.com:443/mcp/` matches `https://a.example.com/mcp`.

## Revocation

- The revocation endpoint authenticates the client first. A token that
  belongs to another client is ignored with 200, as RFC 7009 says.
- **Departs from Python:** the request need not carry a `client_secret`
  field. The SDK's `RevocationRequest` model requires one, even empty,
  even from a public client, so a public client that follows RFC 7009
  and RFC 6749 section 2.3.1 gets 400 and its token stays valid. A client
  that sends the field still works.

## The JWT bearer grant

- With `Options.IdentityAssertion`, the token endpoint accepts the
  SEP-990 JWT bearer grant from a client registered for it, and passes the
  assertion to `Backend.ExchangeIdentityAssertion`, which must verify it.
  `BaseBackend` refuses it.
- **Departs from Python FastMCP:** only a confidential client may use it;
  a client whose `token_endpoint_auth_method` is `none` gets
  `unauthorized_client`, "The JWT bearer grant requires a confidential
  client", which is the MCP SDK's rule. Python FastMCP allows public
  clients, so whoever holds a stolen ID-JAG could redeem it under the
  public client ID it names. `IdentityAssertionPublicClients` allows them.
- Dynamic registration and client ID metadata documents cannot ask for
  the grant; it needs a client registered out of band.

## HTTP

- Every endpoint refuses a body over 4 MiB with 413, from the declared
  length or while reading. Python's FastMCP token route has no limit.
- A malformed multipart body gets Starlette's 400 and message.
- The token, authorization redirect, and revocation responses have
  `Cache-Control: no-store`.
- The token, registration, and revocation endpoints answer CORS as
  Starlette's `CORSMiddleware` does: any origin, no credentials. Under
  `Server.Run`, fastmcp-go's `Host` and `Origin` checks put every provider
  route except GET, HEAD, and OPTIONS on `/.well-known/oauth-*` behind the
  MCP endpoint's rule, so a request whose `Origin` does not name the host
  is refused unless `AllowedOrigins` lists it. That includes
  `/.well-known/openid-configuration` from `WellKnownRoutes`.
- Backend and store errors answer 500 with a fixed body; their text never
  reaches the client.
- The unregistered-client page is rendered with `html/template`, so the
  client ID it shows is escaped, and is sent with `X-Frame-Options: DENY`.

## Keys

- `DeriveSigningKey` and `DeriveStorageKey` reproduce Python FastMCP's
  derivations (PBKDF2 with a million iterations, and HKDF), checked
  against `keys.json`. An empty `JWTSigningKey` or `UpstreamClientSecret`
  counts as unset, where Python would derive a key from the empty string.

## The OAuth proxy

`Proxy` ports Python FastMCP's `OAuthProxy` and `OIDCProxy`. The cross
language tests in `oauth/proxy_python_interop_test.go` register a client
on a Python proxy, finish its login on a Go proxy over the same Redis, and
have Python verify the Go proxy's token and refresh its grant.

### Tokens

- The proxy issues its own tokens, HS256 JWTs signed with the key
  `DeriveSigningKey` derives. A token carries `iss` (the proxy's issuer),
  `aud` (the MCP endpoint's resource URL), `client_id`, `scope`, `exp`,
  `iat`, and `jti`; a refresh token also carries `token_use: refresh` and
  `grant`, the grant's ID. `VerifyToken` accepts only an access token with
  all of them, signed with HS256 by that key, and refuses a refresh token,
  another resource's token, and an expired one. **Departs from Python:**
  a token without `exp` is refused.
- A token is a reference: its `jti` maps to the grant, whose record holds
  the upstream tokens, so retiring the mapping or ending the grant stops
  the token even though its signature still verifies.
- Upstream tokens never reach a client. The callback redirect carries the
  proxy's code, and the token endpoint answers with the proxy's tokens
  only. The tests check every client response for the upstream tokens.
- On each MCP request the grant's upstream access token, or the token
  `ProxyHooks.VerificationToken` names, goes to `TokenVerifier`. With
  `AlternateVerification`, the verified token takes the upstream access
  token's value, scopes, and expiry, and the proxy checks
  `RequiredScopes` against the upstream scopes when the verifier has no
  required scopes of its own, as for an ID token.
- An upstream access token that has expired, or expires within
  `TokenExpiryThreshold`, is refreshed during the request, under a lock
  per grant so that one process refreshes a grant once at a time. The
  locks are not shared by replicas: when a refresh fails, the proxy reads
  the grant again, since another replica may have rotated the upstream
  refresh token, and the grant as read decides. A grant that is gone or
  cannot be read then refuses the token, even when the upstream token
  still verifies within the threshold, since the grant may have been
  revoked. A process keeps at most 10,000 locks, dropping the least
  recently used.
- **Departs from Python:** a store failure while verifying a token
  answers 500 rather than refusing the token, so an outage is not
  reported to clients as a bad token. The exception is a store failure
  during a refresh while verifying, which refuses the token with 401, as
  in Python: the proxy cannot tell whether the grant still stands
  (`TestTransparentRefreshReportsStoreFailures`).

### Codes and refresh tokens

- The callback's code lasts five minutes, is bound to the client and its
  PKCE challenge, and is redeemed by deleting it, so only one of several
  requests that present it redeems it, across replicas. An upstream token
  response whose `expires_in` is not positive is refused before the code
  is used up.
- **Departs from Python:** a code also records the issuer and resource of
  the proxy that issued it, and a proxy refuses a code that names another
  (`TestProxyRefusesACodeAnotherProxyIssued`). Without this, two MCP
  servers whose proxies share a store and an upstream app redeem each
  other's codes, so a client authorized for one gets tokens for the
  other. Python's `ClientCode` has neither field, and pydantic ignores
  them when it reads a Go code; a code without them, which Python wrote,
  is accepted, so the binding holds only between Go proxies. A Go proxy
  and a Python proxy for different MCP servers still redeem each other's
  codes, so servers that mix the two must not share a store, or must give
  each server its own (`TestProxyRefusesACodeAnotherProxyIssued` covers
  only Go proxies).
- **Departs from Python:** a lifetime in an upstream token response,
  `expires_in` or `refresh_expires_in`, is capped at ten years, and a
  number past the int64 range reads as 2^62 seconds before the cap.
  Without the cap, a provider's `expires_in` above about 9.2 billion
  seconds overflows the store TTL to a negative duration, which the store
  refuses after the code is used up. A negative lifetime in a refresh
  while verifying reads as 0, so the upstream token counts as expired
  and is refreshed again, where it would otherwise overflow to an expiry
  centuries away. A stored refresh expiry, which a Python proxy can write
  past any `time.Duration`, is capped the same way, so it does not wrap
  to a one-second refresh token.
- A claims hook (`ExtractUpstreamClaims`) or scope hook
  (`TranslateScopesFromIDP`) that panics fails like one that returns an
  error. A refresh calls both after the upstream provider may have
  rotated its refresh token, and the rotated token is stored either way
  (`TestClientRefreshKeepsTheRotatedTokenWhenAHookPanics`,
  `TestHookPanicAfterARefreshKeepsTheRotatedToken`). The other hooks run
  before an upstream call or after the store.
- Refresh tokens are kept under their SHA-256 hash, never their value. A
  refresh is redeemed by deleting the hash after the upstream refresh
  succeeds, so a failed upstream refresh leaves the token usable and only
  one of several concurrent refreshes rotates it.
- **Departs from Python:** a client's refresh takes the grant's lock, the
  one a refresh while verifying takes, and under it checks that its
  refresh token is still live and reads the grant again. So concurrent
  refreshes of one grant in a process present the upstream refresh token
  once, and a client's refresh after a refresh while verifying presents
  the rotated upstream token
  (`TestProxyRefreshesUpstreamOnceForConcurrentRefreshes`). Python locks
  only the refresh while verifying, so the others present a spent
  upstream refresh token, which a rotating provider refuses and one with
  reuse detection, such as Auth0 or Okta, takes as a replay that ends the
  token family. The locks do not span replicas.
- A rotated refresh token is recorded under its hash. Presenting it again
  within 60 seconds is refused as a duplicate, such as a retried refresh.
  Later, it ends the grant: the proxy asks the upstream provider to revoke
  the upstream refresh token, writes an ended-grant marker, and deletes
  the grant's upstream tokens. **Departs from Python:** the rotation
  record is deleted once the grant has ended, as `StoreBackend` deletes
  spent records, so presenting the token again costs one lookup.
- The ended-grant marker is checked after a refresh writes the grant's
  tokens and when a token is verified, so a refresh that races the end of
  a grant cannot bring it back.
- Revoking a refresh token ends its grant, before its record is deleted,
  so a revocation interrupted by a store failure can be retried. Revoking
  an access token deletes its `jti` mapping. Revocation accepts only a
  token the proxy signed for the client that presents it.
- Upstream revocation is best effort, as in Python: a failure is logged.

### The callback

- The callback answers an unknown or expired transaction, or a request
  without a code or error, with a 400 page, and never redirects.
- **Departs from Python:** before it redirects, with a code or with an
  error, it resolves the transaction's client again and checks the
  redirect URI against that client's rule, so a pattern removed, or a
  client deleted, since the authorization request takes effect. Python
  checks only `AllowedClientRedirectURIs`.
- An error from the upstream provider goes on to the client's redirect
  URI, with the client's state and `iss`, when the transaction is known.
  **Departs from Python:** the error ends the transaction, so its state
  cannot be replayed at the callback to redirect a browser again for 15
  minutes without the upstream provider
  (`TestProxyCallbackErrorConsumesTheTransaction`).
- **Departs from Python:** a failed upstream token exchange answers a 500
  page without the provider's error text, which can carry internal
  details. The page is rendered with `html/template` and sent with
  `Cache-Control: no-store` and `X-Frame-Options: DENY`.

### Redirect URIs

Python FastMCP's proxy departs from the exact matching that OAuth 2.1
section 4.1.1 and the MCP specification ask for, and the port keeps each
departure for parity:

- With `AllowedClientRedirectURIs`, a client may use any redirect URI
  that matches a pattern, whether or not it registered it. A pattern such
  as `https://*.example.com/*` admits every host it matches.
- Without patterns, a loopback redirect URI matches a registered one on
  any port, as RFC 8252 section 7.3 allows for native apps.
- The upstream provider's client ID is accepted as a client that never
  registered, for clients that skip registration. It accepts any redirect
  URI the patterns allow, or, without patterns, any URI with a safe
  scheme, which a proxy allows only with the consent page, which shows
  the user that URI, or with `InsecureAllowAnyClientRedirectURI`.

Registration still refuses unsafe redirect URIs, as the provider does.

### Upstream requests

- The proxy sends its own PKCE challenge upstream unless
  `SkipPKCEForwarding` is set, and the client's `resource` unless
  `SkipResourceForwarding` is set. The client's PKCE challenge never
  leaves the proxy.
- Upstream requests do not follow redirects, are bounded by 30 seconds,
  and read at most 1 MiB. Client credentials go in a Basic header as
  authlib sends them, unescaped, or in the body.
- The `OIDCProxy` discovery document is fetched without following
  redirects, within 10 seconds by default and 1 MiB, and is kept for five
  minutes for up to 128 URLs; a failure is not kept. `NewOIDCProxy`
  refuses a document without an issuer, since the default verifier would
  then accept tokens without `iss`.
- **Departs from Python:** the strict checks refuse a document whose
  `issuer` is not one it could have been discovered from at the URL it
  was fetched from, ignoring the query (OpenID Connect Discovery 1.0
  section 4.3, RFC 8414 section 3.3). A host that serves a document
  naming another issuer would otherwise point the proxy's verifier at
  that issuer's tokens. Python does not check this, so the check accepts
  every form a real provider uses (`TestCheckIssuer`): the issuer with
  `/.well-known/openid-configuration` or
  `/.well-known/oauth-authorization-server` appended, or inserted after
  its host as RFC 8414 does; and an issuer with a path segment in braces,
  such as Azure's multi-tenant `https://login.microsoftonline.com/{tenantid}/v2.0`,
  where any one segment of the URL, such as `common`, stands for it.
  `DiscoveryOptions.SkipIssuerCheck` turns off only this check, for a
  provider that fits none of these; `SkipStrictChecks`, Python's
  `strict=False`, turns off every check. A document fetched through a
  redirect names the redirect's target, so it needs `SkipIssuerCheck`.
- The template is never passed to a verifier: `newOIDCVerifier` would
  pin `iss` to it literally, and every tenant's token names its own
  issuer, so the default verifier would refuse them all.
  **Departs from Python:** `NewOIDCProxy` refuses a templated issuer
  unless `NewTokenVerifier` or `Proxy.TokenVerifier` supplies the
  verifier, which must name the tenants it accepts
  (`TestMultiTenantProxyAcceptsTheTenantsItNames`). Accepting any tenant
  would let every Entra tenant's users in. Python builds the verifier,
  which then refuses every token.

### Consent

The consent page ports Python FastMCP's `ConsentMixin`
(`oauth/proxy_consent.go`). It closes the confused deputy that the MCP
security best practices describe: the upstream provider's consent screen
names the proxy's app, not the MCP client or its redirect URI, and GitHub
and Google skip it for an app the user approved before, so without the
proxy's own page one link gives an attacker a user's tokens.

- `ConsentRequired`, the zero value, shows the page on every
  authorization. `/authorize` stores the transaction and redirects to
  `/consent?txn_id=...`, never to the upstream provider.
- **The binding cookie.** Approving stores a fresh consent token on the
  transaction and sets a cookie, named for the transaction's hash and
  HMAC-signed, that carries it. The callback requires that cookie, with
  a code or with an error, before it does anything else, so a victim sent
  the upstream URL or the callback for an attacker's transaction gets a
  403 page, and the code never reaches the attacker's redirect URI
  (`TestCallbackRefusesABrowserThatDidNotApprove`). This is the spec's
  "state cookie set only after consent". **Departs from Python:** the
  error path checks the cookie too, where Python forwards an upstream
  error first, so the callback cannot redirect a browser that did not
  approve to a client's URI.
- **CSRF.** Each render stores a CSRF token under its SHA-256 in
  `mcp-consent-csrf-tokens`, Python's collection and record, for 15
  minutes, and sets a signed cookie, named for the token's hash, that
  names the transaction. A submission needs a stored token for the same
  transaction that has not expired, and the matching cookie in the
  browser (double submit), so an attacker's page cannot post the
  attacker's own form from a victim's browser
  (`TestConsentPageRefusesForgedSubmissions`). Separate keys and cookie
  names per render keep a reload from invalidating the form on screen.
  **Departs from Python:** the submission deletes the token before it
  acts and acts only when that delete removed it, so of concurrent
  submissions of one form only one acts
  (`TestOnlyOneSubmissionOfAConsentFormActs`); Python deletes it after.
- A browser keeps at most ten consent-state cookies; the oldest, by the
  time each carries, are expired.
- **Deny** sends `access_denied` with the client's state and `iss`
  through the same path as an upstream error. **Departs from Python:** it
  ends the transaction and re-checks the client's redirect rule, as the
  error path does.
- **Framing.** The page and its error pages carry `X-Frame-Options: DENY`
  and `Content-Security-Policy: frame-ancestors 'none'` headers, since a
  meta tag cannot carry `frame-ancestors`. The page's own policy, Python's
  default in a meta tag, allows no script, styles inline, and images
  over https; it leaves out `form-action` as Python does, because Chrome
  applies it to the redirects after the submission. `html/template`
  escapes every value and turns a URL with an unsafe scheme into
  `#ZgotmplZ` (`TestConsentPageShowsWhatTheUserApproves`).
- **Cookies** are `HttpOnly`, `SameSite=Lax` (sent on the upstream
  provider's top-level redirect back), `Path=/`, and over HTTPS
  `Secure` with the `__Host-` prefix, so a sibling subdomain cannot plant
  one. Over plain HTTP the prefix is `__`, as in Python. They are signed
  with HMAC-SHA256 under the upstream client secret, or the JWT signing
  key without one, in Python's format, so Go and Python replicas behind
  one host read each other's. Python's cookies from before its
  per-transaction cookies are not read.
- **`ConsentRemember`** remembers approvals and denials in signed list
  cookies of up to 25 keys, for a year. A key is the SHA-256 of the
  client ID, the normalized redirect URI, and the sorted scopes, Python's
  `_make_client_key` except that the redirect URI is taken exactly as the
  page showed it (`TestConsentKeyIsExactOnTheRedirectURI`). **Departs
  from Python**, which normalizes it, so one approval there covers
  variants such as another `;params`, fragment, or letter case. A
  remembered decision covers only what the page showed. It applies only
  when `Sec-Fetch-Site` is `same-origin`, `same-site`, or `none`, as in
  Python, so a page on a sibling subdomain counts as the proxy's site; a
  link
  from another site, or a browser that sends no header, gets the page. A
  silent approval sets the binding cookie as a click does.
  `ConsentRequired` neither sets nor reads these cookies.
- `/consent` is served only when the proxy shows the page.

**`InsecureAllowAnyClientRedirectURI` is not needed with the page.**
Python allows any redirect URI in every mode. With the page on, the
attack the flag guarded against needs the victim to read "Credentials
will be sent to: https://evil.example/cb" and click Allow in the browser
that started the flow; a victim sent a link to the upstream provider or
the callback has no binding cookie. That is the protection the MCP
security best practices ask of a proxy, so `NewProxy` accepts
`AllowedClientRedirectURIs` nil under `ConsentRequired` and
`ConsentRemember`, and the upstream client ID then accepts any safe
redirect URI, as in Python. The page does not protect a user who approves
a client they do not recognize; patterns still narrow what a client may
ask for, and the docs recommend them.

Two gaps remain without patterns, and the proxy closes both. An error at
`/authorize` would redirect before the page, so a link with a bad request
would make the proxy an open redirector (RFC 9700 section 4.11.2); the
proxy answers such an error with 400 when it has no patterns
(`TestAuthorizeErrorDoesNotRedirectToAnUncheckedURI`). A redirect URI
with userinfo, such as `https://claude.ai@evil.example/cb`, reads as one
host on the page and goes to another; the proxy refuses userinfo
whatever its patterns, and the page shows the host on a line of its own
(`TestProxyRefusesToRegisterRedirectURIsWithUserinfo`). **Both depart
from Python.**

The callback consumes the transaction with `Delete` before it issues a
code, so of two callbacks at once only one issues a code
(`TestOnlyOneCallbackForATransactionIssuesACode`). `/authorize` caps
`state` at 4096 bytes and `code_challenge` at 128, since the transaction
keeps them for 15 minutes; the redirect URI is capped at 2048 and the
scopes are a subset of the client's. Each render of the page still
stores a CSRF record: a signed token alone could not be spent once, and
`/authorize` already writes a transaction per request.

**Departs from Python:** without the page, under `ConsentExternal` or
`ConsentDisabled`, `NewProxy` refuses `AllowedClientRedirectURIs` nil
unless `InsecureAllowAnyClientRedirectURI` is set, which logs a warning.

The proxy's patterns also apply to every client resolved from a client
ID metadata document, on top of whatever its CIMD manager allows, at
authorization and at the callback. A manager the operator builds, such
as one with a shared `ReplayStore`, carries no patterns unless given
them, and without this a document listing an attacker's redirect URI
would bring the attack back (`TestProxyAppliesItsPatternsToDocumentClients`).
The proxy applies them in `Provider.client`, where every lookup of a
client goes, rather than refusing a manager without patterns, which
could not see a manager's patterns change later.

### Identity assertions

`ProxyOptions.IdentityAssertion` ports Python FastMCP's SEP-990 support
(`oauth/identity_assertion.go`, `oauth/proxy_identity.go`).

- The validator reads the JOSE header and payload without the signature
  first, refuses a `typ` other than `oauth-id-jag+jwt` and an `iss`
  outside `TrustedIssuers`, and only then fetches keys, so an untrusted
  issuer never causes a fetch. An issuer's discovery runs once; after a
  failure the issuer is refused for 30 seconds without another fetch.
- `auth.JWTVerifier` checks the signature with the issuer's JWKS, the
  configured asymmetric algorithm, `iss`, `aud` (the proxy's issuer with
  and without a trailing slash, or `Audience`), `exp`, and `nbf` with 30
  seconds of skew. The validator then requires `exp`, an `iat` at most 30
  seconds ahead, a lifetime of at most 300 seconds, a `sub`, the
  required scopes, `client_id` equal to the authenticated client, and
  `resource` equal to the MCP endpoint, before it records the `jti`, so
  an assertion presented by the wrong client is not spent for the right
  one.
- A refusal answers `invalid_grant`, "Invalid identity assertion"; the
  reason is logged and never sent.
- The access token is the proxy's HS256 JWT with `sub`, `fastmcp_grant:
  id_jag`, and `assertion_iss`, Python's claims, and no refresh token. It
  is verified from its own claims, since it names no upstream grant, and
  a proxy without `IdentityAssertion` refuses it.
- **Departs from Python:** accepted `jti`s (`mcp-id-jag-jtis`) and
  revoked tokens (`mcp-revoked-id-jag-tokens`) are kept in the proxy's
  store until they expire, so replicas that share the store share them.
  Python keeps both in its process. A `jti` is recorded with
  `store.Store.PutIfAbsent`, so of several presentations of one
  assertion at once, on one replica or many, only one gets a token
  (`TestIdentityAssertionIsAcceptedOnceWhenPresentedAtOnce`).
- **Departs from Python:** an assertion's scopes are limited to the
  proxy's `ValidScopes`, and its `exp` is checked again on the proxy's
  clock (`ProxyOptions.Now`), which also sets how long its `jti` is kept.
- **Departs from Python:** public clients, which every client registered
  with the proxy is, are refused with `unauthorized_client` unless
  `IdentityAssertion.PublicClients` is set, the SDK's rule and the
  provider's default. Whoever holds a stolen ID-JAG could otherwise
  redeem it under the public client ID it names.
- **Departs from Python:** an issuer's discovery document must pass the
  strict checks and the issuer check; Python reads `jwks_uri` from any
  JSON object. `JWKSURIs` names the keys of an issuer without a document.
- **Departs from Python:** an assertion's `resource` is compared in its
  canonical form, with its query; Python drops the query when the
  server's resource URL has none.
