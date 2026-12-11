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
- Documents are fetched through `auth/ssrf`: https only, every resolved
  address checked against private, loopback, link-local, and other
  internal ranges, connections pinned to the checked addresses, no
  redirects, at most 5120 bytes, and timeouts on each operation and the
  whole fetch.
- The document's `client_id` must equal the URL it was fetched from,
  ignoring a trailing slash.
- A `jwks_uri` in a document must be https with a host that is not a
  blocked IP literal when the document is fetched, and the key set is
  fetched through `auth/ssrf` too.
- Concurrent requests for one URL share one fetch. That fetch runs on
  `context.WithoutCancel` with its own 30-second deadline, so a client
  that disconnects cannot fail it for the others. No lock is held during
  a network call. The cache keeps at most 1000 documents and follows
  `Cache-Control`, `Expires`, `ETag`, and `Last-Modified`.
- **Departs from Python:** fetches are limited. Anyone can name a
  document on a host that answers slowly, and the fetch outlives the
  request that started it, so without limits requests that hang up at
  once would pile up connections and goroutines
  (`TestCIMDFetchesAreCapped`).
  - At most 256 fetches of documents that are not cached run at once.
    Refreshes of cached documents may use 64 more slots, so slow fetches
    of new documents cannot starve them
    (`TestACachedDocumentsRefreshHasReservedSlots`).
  - At most 4 fetches run to one registrable domain, found with the
    Public Suffix List (`golang.org/x/net/publicsuffix`), so many
    hostnames under one domain share a limit: holding 256 slots takes 64
    domains.
  - At most 4 connections are open to one address. The count comes from
    `ssrf.Fetcher.Admit`, which sees each address the fetch dials, so a
    host whose DNS answers one address to a lookup and another to the
    fetch cannot charge its connections to someone else's address
    (`TestAdmitCountsTheAddressDialedNotAnEarlierLookup`).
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
  the store share them. The store has no atomic insert, so the check is a
  `Get` then a `Put`: two replicas that receive the same assertion at the
  same moment can both accept it, and any later replay is refused. A
  store error answers 500, not a refusal. Without a store, each process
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
