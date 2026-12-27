//! Fixtures: a server over the in-memory provider or a provider that fails
//! or answers in a chosen way, its routes, and the steps of a flow.

use std::collections::HashSet;

use axum::{
    Router,
    body::Body,
    extract::DefaultBodyLimit,
    http::{HeaderMap, Request, StatusCode},
};
use base64::Engine as _;
use fastmcp::{
    AccessToken,
    auth::{AuthProvider as _, AuthRoute},
};
use fastmcp_oauth::{
    AuthorizationCode, AuthorizationParams, AuthorizationServer, AuthorizationServerBuilder,
    AuthorizeError, AuthorizeErrorCode, ClientInfo, ClientRegistrationOptions,
    IdentityAssertionParams, InMemoryOAuthProvider, OAuthProvider, ProviderError, RefreshToken,
    RegistrationError, RegistrationErrorCode, RevocableToken, TokenError, TokenErrorCode,
    TokenResponse,
};
use http_body_util::BodyExt as _;
use sha2::{Digest as _, Sha256};
use tower::ServiceExt as _;

pub(crate) const REDIRECT: &str = "http://localhost:3000/callback";
pub(crate) const VERIFIER: &str = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
/// The text of every failure the fixture provider returns, which no
/// response may contain.
pub(crate) const FAILURE: &str = "the token database at db.internal:5432 refused the password";

/// The PKCE S256 challenge of `verifier`.
pub(crate) fn challenge(verifier: &str) -> String {
    base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(Sha256::digest(verifier))
}

/// How the fixture provider answers, on top of the in-memory provider.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub(crate) enum Behavior {
    /// As the in-memory provider does.
    #[default]
    Normal,
    /// The named method fails with [`FAILURE`].
    Fail(&'static str),
    /// The codes it loads have expired.
    ExpiredCode,
    /// The refresh tokens it loads have expired.
    ExpiredRefresh,
    /// `authorize` answers with this location.
    Location(&'static str),
    /// `authorize`, the exchanges, and registration refuse with an OAuth
    /// error.
    Refuse,
    /// The identity assertion grant issues a token.
    Assertion,
}

/// An [`InMemoryOAuthProvider`] that answers as its [`Behavior`] says.
#[derive(Debug, Default)]
pub(crate) struct Fixture {
    pub(crate) inner: InMemoryOAuthProvider,
    pub(crate) behavior: Behavior,
    /// The `Debug` output of the last identity assertion it was given.
    pub(crate) printed_assertion: std::sync::Mutex<String>,
}

impl Fixture {
    pub(crate) fn new(behavior: Behavior) -> Self {
        Self {
            behavior,
            ..Self::default()
        }
    }

    fn fails(&self, method: &str) -> Result<(), ProviderError> {
        match self.behavior {
            Behavior::Fail(name) if name == method => Err(ProviderError::failed(FAILURE)),
            _ => Ok(()),
        }
    }

    fn refuses(&self) -> bool {
        self.behavior == Behavior::Refuse
    }
}

impl OAuthProvider for Fixture {
    async fn get_client(&self, client_id: &str) -> Result<Option<ClientInfo>, ProviderError> {
        self.fails("get_client")?;
        self.inner.get_client(client_id).await
    }

    async fn register_client(&self, client: ClientInfo) -> Result<(), ProviderError> {
        self.fails("register_client")?;
        if self.refuses() {
            let error = RegistrationError::new(RegistrationErrorCode::InvalidRedirectUri, "no");
            return Err(error.into());
        }
        self.inner.register_client(client).await
    }

    async fn authorize(
        &self,
        client: &ClientInfo,
        params: AuthorizationParams,
    ) -> Result<String, ProviderError> {
        self.fails("authorize")?;
        if self.refuses() {
            let error = AuthorizeError::new(AuthorizeErrorCode::AccessDenied, "the owner said no");
            return Err(error.into());
        }
        if let Behavior::Location(location) = self.behavior {
            return Ok(location.to_owned());
        }
        self.inner.authorize(client, params).await
    }

    async fn load_authorization_code(
        &self,
        client: &ClientInfo,
        code: &str,
    ) -> Result<Option<AuthorizationCode>, ProviderError> {
        self.fails("load_authorization_code")?;
        let code = self.inner.load_authorization_code(client, code).await?;
        let expired = self.behavior == Behavior::ExpiredCode;
        Ok(code.map(|mut code| {
            code.expires_at = if expired { 1.0 } else { code.expires_at };
            code
        }))
    }

    async fn exchange_authorization_code(
        &self,
        client: &ClientInfo,
        code: AuthorizationCode,
    ) -> Result<TokenResponse, ProviderError> {
        self.fails("exchange_authorization_code")?;
        if self.refuses() {
            return Err(TokenError::new(TokenErrorCode::InvalidTarget, "unknown resource").into());
        }
        self.inner.exchange_authorization_code(client, code).await
    }

    async fn load_refresh_token(
        &self,
        client: &ClientInfo,
        token: &str,
    ) -> Result<Option<RefreshToken>, ProviderError> {
        self.fails("load_refresh_token")?;
        let token = self.inner.load_refresh_token(client, token).await?;
        let expired = self.behavior == Behavior::ExpiredRefresh;
        Ok(token.map(|mut token| {
            token.expires_at = if expired { Some(1) } else { token.expires_at };
            token
        }))
    }

    async fn exchange_refresh_token(
        &self,
        client: &ClientInfo,
        token: RefreshToken,
        scopes: Vec<String>,
    ) -> Result<TokenResponse, ProviderError> {
        self.fails("exchange_refresh_token")?;
        if self.refuses() {
            return Err(TokenError::new(TokenErrorCode::InvalidGrant, "rotated already").into());
        }
        self.inner
            .exchange_refresh_token(client, token, scopes)
            .await
    }

    async fn load_access_token(&self, token: &str) -> Result<Option<AccessToken>, ProviderError> {
        self.fails("load_access_token")?;
        self.inner.load_access_token(token).await
    }

    async fn revoke_token(&self, token: RevocableToken) -> Result<(), ProviderError> {
        self.fails("revoke_token")?;
        self.inner.revoke_token(token).await
    }

    async fn exchange_identity_assertion(
        &self,
        client: &ClientInfo,
        params: IdentityAssertionParams,
    ) -> Result<TokenResponse, ProviderError> {
        *self.printed_assertion.lock().unwrap() = format!("{params:?}");
        if self.behavior == Behavior::Assertion {
            let mut tokens = TokenResponse::bearer(format!("for-{}", params.assertion));
            tokens.scope = params.scopes.map(|scopes| scopes.join(" "));
            return Ok(tokens);
        }
        self.inner.exchange_identity_assertion(client, params).await
    }
}

/// A builder for a server at `http://localhost:8000` with registration and
/// revocation.
pub(crate) fn builder<P: OAuthProvider>(provider: P) -> AuthorizationServerBuilder<P> {
    builder_at(provider, "http://localhost:8000")
}

/// A builder for a server at `base` with registration of `read` and
/// `write`, `read` by default, and revocation.
pub(crate) fn builder_at<P: OAuthProvider>(
    provider: P,
    base: &str,
) -> AuthorizationServerBuilder<P> {
    let registration = ClientRegistrationOptions::new()
        .valid_scopes(["read", "write"])
        .default_scopes(["read"]);
    AuthorizationServer::builder(provider, base)
        .client_registration(registration)
        .revocation(true)
}

/// A server over the fixture with `behavior`.
pub(crate) fn server(behavior: Behavior) -> AuthorizationServer<Fixture> {
    builder(Fixture::new(behavior)).build().unwrap()
}

/// The routes at their exact paths, the first for a path winning, and 404
/// elsewhere, with the body limit a `FastMCP` server gives them by default.
pub(crate) fn router(routes: Vec<AuthRoute>) -> Router {
    let mut paths = HashSet::new();
    let mut app = Router::new();
    for route in routes {
        if paths.insert(route.path().to_owned()) {
            app = app.route(route.path(), route.handler().clone());
        }
    }
    app.layer(DefaultBodyLimit::max(4 * 1024 * 1024))
}

/// The routes of `server` for an MCP endpoint at `/mcp`.
pub(crate) fn routes_of<P: OAuthProvider>(server: &AuthorizationServer<P>) -> Router {
    router(server.routes("/mcp"))
}

/// An answer, as a client reads it.
#[derive(Debug)]
pub(crate) struct Answer {
    pub(crate) status: StatusCode,
    pub(crate) headers: HeaderMap,
    pub(crate) body: String,
}

impl Answer {
    pub(crate) fn header(&self, name: &str) -> &str {
        self.headers.get(name).map_or("", |v| v.to_str().unwrap())
    }

    pub(crate) fn json(&self) -> serde_json::Value {
        serde_json::from_str(&self.body).unwrap()
    }

    /// The `error` and `error_description` of a JSON error body.
    pub(crate) fn error(&self) -> (String, String) {
        let body = self.json();
        let text = |key: &str| body[key].as_str().unwrap_or_default().to_owned();
        (text("error"), text("error_description"))
    }

    /// The value of `key` in the query of the `Location` header.
    pub(crate) fn location_param(&self, key: &str) -> Option<String> {
        let location = url::Url::parse(self.header("location")).unwrap();
        location
            .query_pairs()
            .find(|(k, _)| k == key)
            .map(|(_, v)| v.into_owned())
    }
}

pub(crate) async fn send(router: &Router, request: Request<Body>) -> Answer {
    let response = router.clone().oneshot(request).await.unwrap();
    let status = response.status();
    let headers = response.headers().clone();
    let body = response.into_body().collect().await.unwrap().to_bytes();
    Answer {
        status,
        headers,
        body: String::from_utf8_lossy(&body).into_owned(),
    }
}

pub(crate) fn get(uri: &str) -> Request<Body> {
    Request::get(uri).body(Body::empty()).unwrap()
}

/// A form POST to `uri` with `headers`.
pub(crate) fn post(uri: &str, body: &str, headers: &[(&str, &str)]) -> Request<Body> {
    let mut request =
        Request::post(uri).header("content-type", "application/x-www-form-urlencoded");
    for (name, value) in headers {
        request = request.header(*name, *value);
    }
    request.body(Body::from(body.to_owned())).unwrap()
}

/// A JSON POST to `uri`.
pub(crate) fn post_json(uri: &str, body: &str) -> Request<Body> {
    Request::post(uri)
        .header("content-type", "application/json")
        .body(Body::from(body.to_owned()))
        .unwrap()
}

/// `Basic` credentials for `user` and `password`.
pub(crate) fn basic(user: &str, password: &str) -> String {
    let encoded = base64::engine::general_purpose::STANDARD.encode(format!("{user}:{password}"));
    format!("Basic {encoded}")
}

/// A public client that registered [`REDIRECT`] and `read write`.
pub(crate) fn public_client(id: &str) -> ClientInfo {
    let mut client = ClientInfo::new(id);
    client.redirect_uris = Some(vec![REDIRECT.to_owned()]);
    client.token_endpoint_auth_method = Some("none".to_owned());
    client.scope = Some("read write".to_owned());
    client
}

/// A client that authenticates with `method` and `secret`.
pub(crate) fn confidential_client(id: &str, method: &str, secret: &str) -> ClientInfo {
    let mut client = public_client(id);
    client.token_endpoint_auth_method = Some(method.to_owned());
    client.client_secret = Some(secret.to_owned());
    client
}

/// Registers `clients` with the fixture of `server`.
pub(crate) async fn register(server: &AuthorizationServer<Fixture>, clients: Vec<ClientInfo>) {
    for client in clients {
        server
            .provider()
            .inner
            .register_client(client)
            .await
            .unwrap();
    }
}

/// The query of an authorization request by `client_id` for [`REDIRECT`]
/// with the challenge of [`VERIFIER`] and `extra`.
pub(crate) fn authorize_query(client_id: &str, extra: &str) -> String {
    let redirect = url::form_urlencoded::byte_serialize(REDIRECT.as_bytes()).collect::<String>();
    let challenge = challenge(VERIFIER);
    format!(
        "/authorize?response_type=code&client_id={client_id}&redirect_uri={redirect}&code_challenge={challenge}&code_challenge_method=S256&state=s{extra}"
    )
}

/// A code for `client_id`, from an authorization request with `extra`.
pub(crate) async fn code(router: &Router, client_id: &str, extra: &str) -> String {
    let answer = send(router, get(&authorize_query(client_id, extra))).await;
    answer.location_param("code").unwrap()
}

/// The form of a code exchange.
pub(crate) fn exchange(client_id: &str, code: &str, verifier: &str) -> String {
    let redirect = url::form_urlencoded::byte_serialize(REDIRECT.as_bytes()).collect::<String>();
    format!(
        "grant_type=authorization_code&client_id={client_id}&code={code}&redirect_uri={redirect}&code_verifier={verifier}"
    )
}

/// The tokens a public client `client_id` gets through the code flow.
pub(crate) async fn tokens(router: &Router, client_id: &str) -> serde_json::Value {
    let code = code(router, client_id, "&scope=read+write").await;
    let answer = send(
        router,
        post("/token", &exchange(client_id, &code, VERIFIER), &[]),
    )
    .await;
    answer.json()
}

/// A code that the in-memory provider under the fixture issued to the
/// public client `client_id`, without the fixture's refusals.
pub(crate) async fn direct_code(server: &AuthorizationServer<Fixture>, client_id: &str) -> String {
    let params = AuthorizationParams::new(challenge(VERIFIER), REDIRECT);
    let client = public_client(client_id);
    let location = server
        .provider()
        .inner
        .authorize(&client, params)
        .await
        .unwrap();
    let location = url::Url::parse(&location).unwrap();
    let (_, code) = location.query_pairs().find(|(k, _)| k == "code").unwrap();
    code.into_owned()
}

/// Tokens that the in-memory provider under the fixture issued to the
/// public client `client_id`, without the fixture's refusals.
pub(crate) async fn direct_tokens(
    server: &AuthorizationServer<Fixture>,
    client_id: &str,
) -> TokenResponse {
    let inner = &server.provider().inner;
    let client = public_client(client_id);
    let code = direct_code(server, client_id).await;
    let code = inner.load_authorization_code(&client, &code).await.unwrap();
    inner
        .exchange_authorization_code(&client, code.unwrap())
        .await
        .unwrap()
}
